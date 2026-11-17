package gloss

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/upstream"
)

var testDict = []string{"HELLO", "MY", "NAME", "STORE", "TOMORROW", "I", "GO", "NOT", "UNDERSTAND", "DOG", "BIG"}

func captionsN(n int) []contract.Caption {
	out := make([]contract.Caption, n)
	for i := range out {
		out[i] = contract.Caption{Start: float64(i) * 3, End: float64(i)*3 + 2.5, Text: fmt.Sprintf("hello number %d", i)}
	}
	return out
}

func answer(content string) Completion {
	var c Completion
	c.Choices = append(c.Choices, struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	}{FinishReason: "stop"})
	c.Choices[0].Message.Content = content
	c.Usage = &Usage{PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30}
	return c
}

// echo answers every batch with HELLO for each index.
func echo(req Request) Completion {
	var batch struct {
		Segments []batchItem `json:"segments"`
	}
	json.Unmarshal([]byte(req.Messages[1].Content), &batch)
	type seg struct {
		Index  int      `json:"index"`
		Tokens []string `json:"tokens"`
	}
	out := struct {
		Segments []seg `json:"segments"`
	}{}
	for _, item := range batch.Segments {
		out.Segments = append(out.Segments, seg{item.Index, []string{"HELLO", "fs:bob"}})
	}
	raw, _ := json.Marshal(out)
	return answer(string(raw))
}

type recorder struct {
	mu     sync.Mutex
	events []string
}

func (r *recorder) log(event string, attrs ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event+" "+fmt.Sprint(attrs...))
}

func (r *recorder) count(prefix string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, e := range r.events {
		if strings.HasPrefix(e, prefix) {
			n++
		}
	}
	return n
}

func noWait(context.Context, time.Duration) error { return nil }

func TestModelAnswerIsUsedAndRequestIsStrict(t *testing.T) {
	var seen Request
	tr := &Translator{Log: (&recorder{}).log, Complete: func(_ context.Context, req Request) (Completion, error) {
		seen = req
		return echo(req), nil
	}}
	segs, err := tr.Translate(context.Background(), captionsN(3), Options{Lang: contract.ASL, Dictionary: testDict})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range segs {
		if len(s.Signs) != 2 || s.Signs[0].Gloss != "HELLO" || s.Signs[1].Gloss != "FS:BOB" {
			t.Fatalf("signs: %+v", s.Signs)
		}
	}
	if seen.Model != "gpt-oss-120b" || seen.Temperature != 0 || !seen.ResponseFormat.JSONSchema.Strict || seen.ResponseFormat.Type != "json_schema" {
		t.Fatalf("request: %+v", seen)
	}
	if !strings.Contains(seen.Messages[0].Content, `"UNDERSTAND"`) {
		t.Fatal("prompt is missing the dictionary")
	}
	raw, _ := json.Marshal(seen)
	if strings.Count(string(raw), `"additionalProperties":false`) != 2 {
		t.Fatalf("every schema object needs additionalProperties false: %s", raw)
	}
}

func TestInvalidOutputRetriedOnceThenFallback(t *testing.T) {
	for name, bad := range map[string]Completion{
		"not json": answer("{nope"),
		"truncated": func() Completion {
			c := echo(Request{Messages: []Message{{}, {Content: `{"segments":[{"index":0,"text":"x"}]}`}}})
			c.Choices[0].FinishReason = "length"
			return c
		}(),
		"wrong indices":     answer(`{"segments":[{"index":7,"tokens":["HELLO"]}]}`),
		"duplicate indices": answer(`{"segments":[{"index":0,"tokens":["HELLO"]},{"index":0,"tokens":["HELLO"]}]}`),
		"extra field":       answer(`{"segments":[{"index":0,"tokens":["HELLO"],"x":1}]}`),
		"omitted content":   answer(`{"segments":[{"index":0,"tokens":[]}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			rec := &recorder{}
			tr := &Translator{Log: rec.log, Complete: func(context.Context, Request) (Completion, error) {
				calls.Add(1)
				return bad, nil
			}}
			segs, err := tr.Translate(context.Background(), captionsN(1), Options{Lang: contract.ASL, Dictionary: testDict})
			if err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 2 {
				t.Fatalf("want exactly one retry, got %d calls", calls.Load())
			}
			if rec.count("gloss.fallback") != 1 || segs[0].Signs[0].Gloss != "HELLO" {
				t.Fatalf("fallback not used: %v %+v", rec.events, segs)
			}
		})
	}
}

func TestValidAnswerOnRetryIsAccepted(t *testing.T) {
	var calls atomic.Int32
	tr := &Translator{Log: (&recorder{}).log, Complete: func(_ context.Context, req Request) (Completion, error) {
		if calls.Add(1) == 1 {
			return answer("garbage"), nil
		}
		return echo(req), nil
	}}
	segs, _ := tr.Translate(context.Background(), captionsN(1), Options{Lang: contract.ASL, Dictionary: testDict})
	if segs[0].Signs[1].Gloss != "FS:BOB" {
		t.Fatalf("retry answer not used: %+v", segs[0].Signs)
	}
}

func TestRateLimitRetriesWithBackoffThenFallsBack(t *testing.T) {
	var delays []time.Duration
	var calls atomic.Int32
	rec := &recorder{}
	tr := &Translator{Log: rec.log,
		Wait: func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil },
		Complete: func(context.Context, Request) (Completion, error) {
			calls.Add(1)
			return Completion{}, &upstream.StatusError{Service: "cerebras", Status: 429}
		}}
	segs, _ := tr.Translate(context.Background(), captionsN(1), Options{Lang: contract.ASL, Dictionary: testDict})
	if calls.Load() != 4 || fmt.Sprint(delays) != "[1s 2s 4s]" {
		t.Fatalf("calls %d delays %v", calls.Load(), delays)
	}
	if rec.count("gloss.fallback") != 1 || len(segs[0].Signs) == 0 {
		t.Fatal("did not fall back after rate limits")
	}
}

func TestRateLimitRecovers(t *testing.T) {
	var calls atomic.Int32
	tr := &Translator{Log: (&recorder{}).log, Wait: noWait, Complete: func(_ context.Context, req Request) (Completion, error) {
		if calls.Add(1) == 1 {
			return Completion{}, &upstream.StatusError{Service: "cerebras", Status: 429}
		}
		return echo(req), nil
	}}
	segs, _ := tr.Translate(context.Background(), captionsN(1), Options{Lang: contract.ASL, Dictionary: testDict})
	if segs[0].Signs[1].Gloss != "FS:BOB" {
		t.Fatal("answer after 429 was lost")
	}
}

func TestProviderErrorIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	rec := &recorder{}
	tr := &Translator{Log: rec.log, Complete: func(context.Context, Request) (Completion, error) {
		calls.Add(1)
		return Completion{}, errors.New("HTTP 500")
	}}
	tr.Translate(context.Background(), captionsN(1), Options{Lang: contract.ASL, Dictionary: testDict})
	if calls.Load() != 1 || !strings.Contains(strings.Join(rec.events, "\n"), "provider-error") {
		t.Fatalf("calls %d events %v", calls.Load(), rec.events)
	}
}

func TestBatchesKeepOrderAndCapConcurrency(t *testing.T) {
	var inFlight, peak atomic.Int32
	var calls atomic.Int32
	tr := &Translator{Log: (&recorder{}).log, Complete: func(_ context.Context, req Request) (Completion, error) {
		calls.Add(1)
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		inFlight.Add(-1)
		return echo(req), nil
	}}
	caps := captionsN(200)
	segs, err := tr.Translate(context.Background(), caps, Options{Lang: contract.ASL, Dictionary: testDict})
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 10 || peak.Load() > 4 {
		t.Fatalf("calls %d, peak concurrency %d", calls.Load(), peak.Load())
	}
	for i, s := range segs {
		if s.Start != caps[i].Start {
			t.Fatalf("segment %d out of order", i)
		}
	}
}

func TestFreeTierUsesSequential60CaptionBatches(t *testing.T) {
	var sizes []int
	var mu sync.Mutex
	tr := &Translator{Free: true, Log: (&recorder{}).log, Complete: func(_ context.Context, req Request) (Completion, error) {
		var batch struct{ Segments []batchItem }
		json.Unmarshal([]byte(req.Messages[1].Content), &batch)
		mu.Lock()
		sizes = append(sizes, len(batch.Segments))
		mu.Unlock()
		return echo(req), nil
	}}
	tr.Translate(context.Background(), captionsN(130), Options{Lang: contract.ASL, Dictionary: testDict})
	if fmt.Sprint(sizes) != "[60 60 10]" {
		t.Fatalf("batch sizes %v", sizes)
	}
}

func TestDictionaryIsEnforcedOnModelTokens(t *testing.T) {
	tr := &Translator{Log: (&recorder{}).log, Complete: func(context.Context, Request) (Completion, error) {
		return answer(`{"segments":[{"index":0,"tokens":["VOLCANO","HELLO","3.5%"]}]}`), nil
	}}
	segs, _ := tr.Translate(context.Background(), []contract.Caption{{Start: 0, End: 8, Text: "hello volcano"}}, Options{Lang: contract.ASL, Dictionary: testDict})
	var got []string
	for _, s := range segs[0].Signs {
		got = append(got, s.Gloss)
	}
	if strings.Join(got, " ") != "FS:VOLCANO HELLO FS:3 FS:POINT FS:5 FS:PERCENT" {
		t.Fatalf("got %v", got)
	}
}

func TestInputValidation(t *testing.T) {
	tr := &Translator{}
	ctx := context.Background()
	if _, err := tr.Translate(ctx, []contract.Caption{{Start: 2, End: 3}, {Start: 1, End: 2}}, Options{Lang: contract.ASL}); err == nil {
		t.Error("unsorted captions accepted")
	}
	if _, err := tr.Translate(ctx, []contract.Caption{{Start: 2, End: 1}}, Options{Lang: contract.ASL}); err == nil {
		t.Error("end before start accepted")
	}
	if _, err := tr.Translate(ctx, nil, Options{Lang: contract.ASL, Dictionary: []string{"bad key"}}); err == nil {
		t.Error("bad dictionary key accepted")
	}
	if _, err := tr.Translate(ctx, nil, Options{Lang: contract.ISL}); !errors.Is(err, ErrUnsupportedLanguage) {
		t.Errorf("ISL: %v", err)
	}
}

func TestEmptyAndMusicCaptionsNeedNoProviderCall(t *testing.T) {
	tr := &Translator{Log: (&recorder{}).log, Complete: func(context.Context, Request) (Completion, error) {
		t.Fatal("provider called for captions without content")
		return Completion{}, nil
	}}
	segs, err := tr.Translate(context.Background(), []contract.Caption{{Start: 0, End: 1, Text: ""}, {Start: 1, End: 2, Text: "[Music]"}, {Start: 2, End: 2, Text: "♪"}}, Options{Lang: contract.ASL})
	if err != nil || len(segs) != 3 {
		t.Fatalf("%v %d", err, len(segs))
	}
}
