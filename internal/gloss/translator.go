// Package gloss turns English captions into timed ASL gloss.
//
// A caption such as "I am going to the store tomorrow" becomes TOMORROW STORE I GO. The model
// (Cerebras) does the translation; this package batches the calls, checks every answer, and
// falls back to simple word rules whenever the model is missing, rate limited or wrong, so a
// video always gets a track.
package gloss

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/jsutil"
	"github.com/MidNight91119/signstream-api-go/internal/upstream"
)

// Message is one chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request is the chat completion request sent for one batch.
type Request struct {
	Model          string         `json:"model"`
	Temperature    int            `json:"temperature"`
	Messages       []Message      `json:"messages"`
	ResponseFormat ResponseFormat `json:"response_format"`
	Stream         bool           `json:"stream"`
}

// ResponseFormat asks for strict structured output.
type ResponseFormat struct {
	Type       string     `json:"type"`
	JSONSchema JSONSchema `json:"json_schema"`
}

type JSONSchema struct {
	Name   string         `json:"name"`
	Strict bool           `json:"strict"`
	Schema map[string]any `json:"schema"`
}

// Usage is the token count the provider reports.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Completion is the part of the provider's answer this package reads.
type Completion struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage `json:"usage"`
}

// CompleteFunc performs one chat completion.
type CompleteFunc func(ctx context.Context, req Request) (Completion, error)

// Options are the per-video inputs.
type Options struct {
	Lang       contract.SignLang
	Dictionary []string
	Context    *contract.VideoContext
}

// ErrUnsupportedLanguage is returned for any language other than ASL.
var ErrUnsupportedLanguage = errors.New("ISL grammar is not implemented; request ASL")

// Translator glosses captions. The zero value works and uses only the word rules.
type Translator struct {
	// Model defaults to gpt-oss-120b.
	Model string
	// Complete calls the model. Nil means "no provider": every batch uses the word rules.
	Complete CompleteFunc
	// Free selects free-trial pacing: 60-caption batches, one call at a time.
	Free bool
	// BatchSize and Concurrency override the tier defaults when positive (max 60 and 4).
	BatchSize   int
	Concurrency int
	// Wait sleeps between rate-limit retries. Tests replace it.
	Wait func(ctx context.Context, d time.Duration) error
	// Log receives one event per call, retry, fallback and video. It never gets caption text.
	Log func(event string, attrs ...any)
}

var dictionaryKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9_-]*$`)

func validate(captions []contract.Caption, opts Options) error {
	for i, c := range captions {
		if err := c.Validate(); err != nil {
			return fmt.Errorf("caption %d: %w", i, err)
		}
		if i > 0 && !(c.Start > captions[i-1].Start) {
			return errors.New("Caption starts must be strictly increasing")
		}
	}
	if _, ok := contract.ParseSignLang(string(opts.Lang)); !ok {
		return errors.New("lang must be ASL or ISL")
	}
	for _, key := range opts.Dictionary {
		if !dictionaryKeyRe.MatchString(key) {
			return fmt.Errorf("invalid dictionary key %q", key)
		}
	}
	return nil
}

type batchItem struct {
	Index int    `json:"index"`
	Text  string `json:"text"`
}

// Translate returns one segment per (prepared) caption, in order.
func (t *Translator) Translate(ctx context.Context, captions []contract.Caption, opts Options) ([]contract.Segment, error) {
	started := time.Now()
	if err := validate(captions, opts); err != nil {
		return nil, err
	}
	if opts.Lang != contract.ASL {
		return nil, ErrUnsupportedLanguage
	}
	log := t.Log
	if log == nil {
		log = func(event string, attrs ...any) { slog.Info(event, attrs...) }
	}
	wait := t.Wait
	if wait == nil {
		wait = sleep
	}
	model := t.Model
	if model == "" {
		model = "gpt-oss-120b"
	}
	batchSize, concurrency := 20, 4
	if t.Free {
		batchSize = 60
	}
	if t.BatchSize > 0 {
		batchSize = min(t.BatchSize, 60)
	}
	if t.Concurrency > 0 {
		concurrency = min(t.Concurrency, 4)
	}
	if t.Free {
		concurrency = 1
	}

	prepared := PrepareCaptions(captions)
	dictionary := make(map[string]bool, len(opts.Dictionary))
	for _, key := range opts.Dictionary {
		dictionary[key] = true
	}
	allTokens := make([][]string, len(prepared))
	var active []batchItem
	for index, caption := range prepared {
		allTokens[index] = []string{}
		if text := CleanText(caption.Text); text != "" {
			active = append(active, batchItem{Index: index, Text: text})
		}
	}

	var totalTokens, fallbackBatches atomic.Int64
	system := ""
	if t.Complete != nil {
		system = SystemPrompt(opts.Dictionary, opts.Context)
	}
	// A fixed pool of workers takes batches from a queue in caption order, so batches start in
	// order (earlier captions are glossed first when the rate budget makes calls wait).
	batches := make(chan int)
	var wg sync.WaitGroup
	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batchIndex := range batches {
				batch := active[batchIndex*batchSize : min((batchIndex+1)*batchSize, len(active))]
				// Each batch writes only its own indices of allTokens, so no lock is needed.
				if t.Complete != nil && t.translateBatch(ctx, batchIndex, batch, model, system, dictionary, allTokens, &totalTokens, wait, log) {
					continue
				}
				fallbackBatches.Add(1)
				for _, item := range batch {
					allTokens[item.Index] = NormalizeTokens(FallbackTokens(item.Text), dictionary)
				}
			}
		}()
	}
	for batchIndex := 0; batchIndex*batchSize < len(active); batchIndex++ {
		batches <- batchIndex
	}
	close(batches)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	segments := TimeSigns(prepared, allTokens)
	for i, s := range segments {
		if err := s.Validate(); err != nil {
			return nil, fmt.Errorf("segment %d: %w", i, err)
		}
		if s.End < s.Start {
			return nil, fmt.Errorf("segment %d: Caption end precedes start", i)
		}
	}
	summary := TimingSummary(allTokens, segments)
	log("gloss.video",
		"model", model,
		"elapsedMs", time.Since(started).Milliseconds(),
		"totalTokens", totalTokens.Load(),
		"fallbackBatches", fallbackBatches.Load(),
		"segments", len(segments),
		"droppedFillers", summary.DroppedFillers,
		"droppedContent", summary.DroppedContent,
		"denseFingerspelling", summary.DenseFingerspelling,
	)
	return segments, nil
}

// translateBatch asks the model for one batch and reports whether its answer was accepted.
// An invalid answer is retried once; a 429 is retried three times with exponential backoff.
func (t *Translator) translateBatch(
	ctx context.Context, batchIndex int, batch []batchItem, model, system string,
	dictionary map[string]bool, allTokens [][]string, totalTokens *atomic.Int64,
	wait func(context.Context, time.Duration) error, log func(string, ...any),
) bool {
	req := Request{
		Model:       model,
		Temperature: 0,
		Messages: []Message{
			{Role: "system", Content: system},
			{Role: "user", Content: compactJSON(struct {
				Segments []batchItem `json:"segments"`
			}{batch})},
		},
		ResponseFormat: ResponseFormat{Type: "json_schema", JSONSchema: JSONSchema{Name: "gloss_batch", Strict: true, Schema: batchSchema}},
	}
	invalid, rateRetries := 0, 0
	for {
		if ctx.Err() != nil {
			return false
		}
		callStarted := time.Now()
		response, err := t.Complete(ctx, req)
		if err != nil {
			limited, _, _ := upstream.RateLimit(err)
			if limited && rateRetries < 3 {
				delay := time.Second << rateRetries
				rateRetries++
				log("gloss.retry", "batch", batchIndex, "status", 429, "delayMs", delay.Milliseconds())
				if wait(ctx, delay) != nil {
					return false
				}
				continue
			}
			reason := "provider-error"
			if limited {
				reason = "rate-limit"
			}
			log("gloss.fallback", "batch", batchIndex, "reason", reason)
			return false
		}
		elapsed := time.Since(callStarted)
		var usage Usage
		if response.Usage != nil {
			usage = *response.Usage
		}
		totalTokens.Add(int64(usage.TotalTokens))
		log("gloss.call",
			"model", model,
			"batch", batchIndex,
			"elapsedMs", elapsed.Milliseconds(),
			"prompt_tokens", usage.PromptTokens,
			"completion_tokens", usage.CompletionTokens,
			"total_tokens", usage.TotalTokens,
			"tokensPerSecond", float64(usage.CompletionTokens)/math.Max(elapsed.Seconds(), 0.001),
		)
		tokens, err := acceptAnswer(response, batch, dictionary)
		if err == nil {
			for index, list := range tokens {
				allTokens[index] = list
			}
			return true
		}
		if invalid == 0 {
			invalid++
			continue
		}
		log("gloss.fallback", "batch", batchIndex, "reason", "invalid-output")
		return false
	}
}

// acceptAnswer checks a model answer against the batch it was asked about and returns the
// normalised tokens per caption index.
func acceptAnswer(response Completion, batch []batchItem, dictionary map[string]bool) (map[int][]string, error) {
	if len(response.Choices) == 0 {
		return nil, errors.New("empty gloss response")
	}
	choice := response.Choices[0]
	if choice.FinishReason != "" && choice.FinishReason != "stop" {
		return nil, errors.New("Incomplete gloss response")
	}
	var parsed struct {
		Segments *[]struct {
			Index  *float64  `json:"index"`
			Tokens *[]string `json:"tokens"`
		} `json:"segments"`
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(choice.Message.Content)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&parsed); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("unexpected data after the gloss JSON")
	}
	if parsed.Segments == nil {
		return nil, errors.New("gloss response has no segments")
	}
	texts := make(map[int]string, len(batch))
	for _, item := range batch {
		texts[item.Index] = item.Text
	}
	out := make(map[int][]string, len(batch))
	for _, segment := range *parsed.Segments {
		if segment.Index == nil || segment.Tokens == nil {
			return nil, errors.New("gloss segment needs index and tokens")
		}
		index := *segment.Index
		if index < 0 || index != math.Trunc(index) || index > math.MaxInt32 {
			return nil, errors.New("gloss segment index must be a non-negative whole number")
		}
		if len(*segment.Tokens) > 100 {
			return nil, errors.New("too many tokens in one gloss segment")
		}
		for _, token := range *segment.Tokens {
			if jsutil.Len(token) > 200 {
				return nil, errors.New("gloss token too long")
			}
		}
		text, asked := texts[int(index)]
		if _, duplicate := out[int(index)]; !asked || duplicate {
			return nil, errors.New("Gloss response did not cover the batch indices exactly")
		}
		tokens := NormalizeTokens(*segment.Tokens, dictionary)
		if len(tokens) == 0 && len(FallbackTokens(text)) > 0 {
			return nil, errors.New("Gloss response omitted caption content")
		}
		out[int(index)] = tokens
	}
	if len(out) != len(batch) {
		return nil, errors.New("Gloss response did not cover the batch indices exactly")
	}
	return out, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
