package exa

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/upstream"
)

func fixed(res Response, err error, seen *SearchOptions) Search {
	return func(_ context.Context, _ string, opts SearchOptions) (Response, error) {
		if seen != nil {
			*seen = opts
		}
		return res, err
	}
}

func output(raw string) *struct {
	Content json.RawMessage `json:"content"`
} {
	return &struct {
		Content json.RawMessage `json:"content"`
	}{json.RawMessage(raw)}
}

func TestVideoContext(t *testing.T) {
	var seen SearchOptions
	structured := `{"topic":"Volcanoes","names":["Bob"],"terms":[{"term":"magma","meaning":"molten rock"}]}`
	ctx := VideoContext(context.Background(), fixed(Response{Output: output(structured)}, nil, &seen), "Volcanoes 101", "A lesson", 0, nil)
	if ctx == nil || ctx.Topic != "Volcanoes" || ctx.Terms[0].Term != "magma" || seen.OutputSchema == nil {
		t.Fatalf("%+v %+v", ctx, seen)
	}
	asString, _ := json.Marshal(structured)
	if ctx := VideoContext(context.Background(), fixed(Response{Output: output(string(asString))}, nil, nil), "T", "", 0, nil); ctx == nil || ctx.Topic != "Volcanoes" {
		t.Fatal("string output not accepted")
	}
	invalid := Response{Output: output(`{"topic":1}`), Results: []Result{{Highlights: []string{"Lava is hot."}}}}
	if ctx := VideoContext(context.Background(), fixed(invalid, nil, nil), "T", "", 0, nil); ctx == nil || ctx.Topic != "Lava is hot." {
		t.Fatalf("highlight fallback: %+v", ctx)
	}
	var reported error
	if VideoContext(context.Background(), fixed(Response{}, errors.New("down"), nil), "T", "", 0, func(e error) { reported = e }) != nil || reported == nil {
		t.Fatal("error not handled")
	}
	slow := func(ctx context.Context, _ string, _ SearchOptions) (Response, error) {
		<-ctx.Done()
		return Response{}, ctx.Err()
	}
	if VideoContext(context.Background(), slow, "T", "", 10*time.Millisecond, func(e error) { reported = e }) != nil || !strings.Contains(reported.Error(), "timed out") {
		t.Fatalf("timeout: %v", reported)
	}
	if VideoContext(context.Background(), nil, "T", "", 0, nil) != nil || VideoContext(context.Background(), fixed(Response{}, nil, nil), "  ", "", 0, nil) != nil {
		t.Fatal("no key or no title must give nil")
	}
}

func TestDiscover(t *testing.T) {
	var seen SearchOptions
	res := Response{Results: []Result{
		{Title: " Lava ", URL: "https://www.youtube.com/watch?v=aaaaaaaaaaa&t=1", Highlights: []string{"hot"}},
		{URL: "https://youtube.com/watch?v=aaaaaaaaaaa"},
		{URL: "https://www.youtube.com/shorts/bbbbbbbbbbb"},
		{URL: "https://m.youtube.com/watch?v=ccccccccccc"},
	}}
	got, _ := Discover(context.Background(), fixed(res, nil, &seen), "lava")
	if len(got) != 2 || got[0].Title != "Lava" || got[0].URL != "https://www.youtube.com/watch?v=aaaaaaaaaaa" || got[1].Title != "Untitled video" || got[0].Snippet != "hot" {
		t.Fatalf("%+v", got)
	}
	if seen.IncludeDomains[0] != "youtube.com" || seen.NumResults != 10 {
		t.Fatalf("%+v", seen)
	}
}

func TestSignReferences(t *testing.T) {
	res := Response{Results: []Result{
		{Title: "Lava in ASL", URL: "https://www.handspeak.com/word/lava/", Highlights: []string{strings.Repeat("hot rock ", 60)}},
		{Title: "Z", URL: "https://www.lifeprint.com/asl101/pages-signs/z/z.htm"},
		{Title: "Lava", URL: "https://evil.example/lava"},
		{URL: "https://signasl.org/sign/lava-flow"},
	}}
	got, _ := SignReferences(context.Background(), fixed(res, nil, nil), "lava")
	if len(got) != 2 || got[0].Source != "handspeak.com" || !strings.HasSuffix(got[0].Highlight, "…") || got[1].Title != `How to sign "lava"` {
		t.Fatalf("%+v", got)
	}
	multi := Response{Results: []Result{{URL: "https://www.signingsavvy.com/sign/thank+you/1"}}}
	if got, _ := SignReferences(context.Background(), fixed(multi, nil, nil), "thank you"); len(got) != 1 {
		t.Fatal("multi-word phrase in URL not matched")
	}
}

func TestRESTClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "k" || r.URL.Path != "/search" {
			t.Errorf("bad request %s %v", r.URL.Path, r.Header)
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["query"] == "busy" {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(429)
			return
		}
		if body["type"] != "auto" || body["contents"].(map[string]any)["highlights"] != true {
			t.Errorf("body %v", body)
		}
		io.WriteString(w, `{"results":[{"title":"T","url":"https://www.youtube.com/watch?v=aaaaaaaaaaa"}]}`)
	}))
	defer srv.Close()
	search := NewSearchAt("k", srv.URL, srv.Client())
	got, err := Discover(context.Background(), search, "lava")
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %+v", err, got)
	}
	_, err = search(context.Background(), "busy", SearchOptions{Type: "auto"})
	if limited, wait, ok := upstream.RateLimit(err); !limited || !ok || wait != 3*time.Second {
		t.Fatalf("429 not reported: %v", err)
	}
	if NewSearch("") != nil {
		t.Fatal("search without a key")
	}
}
