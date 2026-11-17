// Package cerebras is a minimal client for the Cerebras Inference chat completions endpoint,
// which is OpenAI-compatible. It also wraps calls in the account-wide request budget.
package cerebras

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/budget"
	"github.com/MidNight91119/signstream-api-go/internal/gloss"
	"github.com/MidNight91119/signstream-api-go/internal/jsutil"
	"github.com/MidNight91119/signstream-api-go/internal/upstream"
)

// DefaultBaseURL is the public Cerebras Inference API.
const DefaultBaseURL = "https://api.cerebras.ai/v1"

// Client calls the chat completions endpoint. It does not retry: the gloss translator and the
// budget own retry and pacing decisions.
type Client struct {
	APIKey  string
	BaseURL string
	HTTP    *http.Client
}

// New returns a client with a 15 second timeout per call.
func New(apiKey string) *Client {
	return &Client{APIKey: apiKey, BaseURL: DefaultBaseURL, HTTP: &http.Client{Timeout: 15 * time.Second}}
}

// Complete performs one chat completion.
func (c *Client) Complete(ctx context.Context, req gloss.Request) (gloss.Completion, error) {
	var out gloss.Completion
	body, err := json.Marshal(req)
	if err != nil {
		return out, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(httpReq)
	if err != nil {
		return out, fmt.Errorf("cerebras request failed: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return out, upstream.FromResponse("cerebras", res)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&out); err != nil {
		return out, fmt.Errorf("cerebras response: %w", err)
	}
	return out, nil
}

// EstimateTokens is the up-front token estimate for one gloss call; the budget replaces it with
// real usage when the call returns. Measured during the hackathon: a 40-caption batch used
// about 5k tokens (about 1k prompt, 2-4k completion including reasoning).
func EstimateTokens(req gloss.Request) int {
	promptChars := 0
	for _, m := range req.Messages {
		promptChars += jsutil.Len(m.Content)
	}
	segments := 0
	if n := len(req.Messages); n > 0 {
		var batch struct {
			Segments []json.RawMessage `json:"segments"`
		}
		if json.Unmarshal([]byte(req.Messages[n-1].Content), &batch) == nil {
			segments = len(batch.Segments)
		}
	}
	return (promptChars+3)/4 + 90*segments + 1500
}

// Budgeted sends every call (including the translator's retries) through the shared budget.
func Budgeted(b *budget.Budget, complete gloss.CompleteFunc) gloss.CompleteFunc {
	return func(ctx context.Context, req gloss.Request) (gloss.Completion, error) {
		var out gloss.Completion
		err := b.Run(ctx, EstimateTokens(req), func() (int, error) {
			var err error
			out, err = complete(ctx, req)
			if err != nil || out.Usage == nil {
				return -1, err
			}
			return out.Usage.TotalTokens, nil
		})
		return out, err
	}
}
