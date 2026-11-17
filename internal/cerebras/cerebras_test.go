package cerebras

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MidNight91119/signstream-api-go/internal/budget"
	"github.com/MidNight91119/signstream-api-go/internal/gloss"
	"github.com/MidNight91119/signstream-api-go/internal/upstream"
)

func TestCompleteAndBudget(t *testing.T) {
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key" || r.URL.Path != "/chat/completions" {
			t.Errorf("bad request %s", r.URL.Path)
		}
		var req gloss.Request
		json.NewDecoder(r.Body).Decode(&req)
		if req.Stream || req.ResponseFormat.JSONSchema.Name != "gloss_batch" {
			t.Errorf("request %+v", req)
		}
		if status != 200 {
			w.WriteHeader(status)
			io.WriteString(w, `{"error":"echoing key"}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}],"usage":{"total_tokens":1234}}`)
	}))
	defer srv.Close()
	c := &Client{APIKey: "key", BaseURL: srv.URL, HTTP: srv.Client()}
	b := budget.New(budget.Options{PerMinute: 10, Concurrency: 1})
	complete := Budgeted(b, c.Complete)
	req := gloss.Request{Model: "m", Messages: []gloss.Message{{Role: "system", Content: "s"}, {Role: "user", Content: `{"segments":[{"index":0,"text":"x"}]}`}}, ResponseFormat: gloss.ResponseFormat{JSONSchema: gloss.JSONSchema{Name: "gloss_batch"}}}
	out, err := complete(context.Background(), req)
	if err != nil || out.Usage.TotalTokens != 1234 || b.Stats().TokensLastMinute != 1234 {
		t.Fatalf("%v %+v %+v", err, out, b.Stats())
	}
	status = 429
	_, err = complete(context.Background(), req)
	if limited, _, _ := upstream.RateLimit(err); !limited || b.Stats().RateLimited != 1 {
		t.Fatalf("429 not reported: %v", err)
	}
}

func TestEstimateTokens(t *testing.T) {
	req := gloss.Request{Messages: []gloss.Message{{Content: "12345678"}, {Content: `{"segments":[1,2]}`}}}
	// ceil(26/4) + 90*2 + 1500
	if got := EstimateTokens(req); got != 7+180+1500 {
		t.Fatalf("got %d", got)
	}
}
