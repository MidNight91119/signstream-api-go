// Package exa holds the three Exa features: video context, /discover and /sign-reference.
//
// Every function takes a small Search function, so tests use a fake and production uses the
// REST client. Exa is never allowed to block glossing for long: context has a timeout and
// returns nil on any failure.
package exa

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/jsutil"
	"github.com/MidNight91119/signstream-api-go/internal/upstream"
)

// Result is one search hit.
type Result struct {
	Title      string   `json:"title"`
	URL        string   `json:"url"`
	Highlights []string `json:"highlights"`
}

// Contents asks Exa for page excerpts.
type Contents struct {
	Highlights bool `json:"highlights"`
}

// SearchOptions is the part of Exa's search request this service uses.
type SearchOptions struct {
	Type           string         `json:"type"`
	NumResults     int            `json:"numResults"`
	IncludeDomains []string       `json:"includeDomains,omitempty"`
	SystemPrompt   string         `json:"systemPrompt,omitempty"`
	OutputSchema   map[string]any `json:"outputSchema,omitempty"`
	Contents       *Contents      `json:"contents,omitempty"`
}

// Response is the part of Exa's answer this service reads.
type Response struct {
	Results []Result `json:"results"`
	// Output is the structured output when OutputSchema was given.
	Output *struct {
		Content json.RawMessage `json:"content"`
	} `json:"output"`
}

// Search is the one Exa call this service makes.
type Search func(ctx context.Context, query string, opts SearchOptions) (Response, error)

// DefaultBaseURL is the public Exa API.
const DefaultBaseURL = "https://api.exa.ai"

// NewSearch returns a Search backed by Exa's REST API, or nil when there is no key.
func NewSearch(apiKey string) Search {
	if apiKey == "" {
		return nil
	}
	return NewSearchAt(apiKey, DefaultBaseURL, &http.Client{Timeout: 20 * time.Second})
}

// NewSearchAt is NewSearch with an explicit endpoint and HTTP client.
func NewSearchAt(apiKey, baseURL string, client *http.Client) Search {
	return func(ctx context.Context, query string, opts SearchOptions) (Response, error) {
		var out Response
		payload := struct {
			Query string `json:"query"`
			SearchOptions
		}{query, opts}
		body, err := json.Marshal(payload)
		if err != nil {
			return out, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/search", bytes.NewReader(body))
		if err != nil {
			return out, err
		}
		req.Header.Set("x-api-key", apiKey)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return out, fmt.Errorf("exa request failed: %w", err)
		}
		defer res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode > 299 {
			io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
			return out, upstream.FromResponse("exa", res)
		}
		if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&out); err != nil {
			return out, fmt.Errorf("exa response: %w", err)
		}
		return out, nil
	}
}

// contextSchema is the JSON schema for contract.VideoContext, sent as Exa's outputSchema.
var contextSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"topic": map[string]any{"type": "string"},
		"names": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"terms": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"term":    map[string]any{"type": "string"},
					"meaning": map[string]any{"type": "string"},
				},
				"required":             []string{"term", "meaning"},
				"additionalProperties": false,
			},
		},
	},
	"required":             []string{"topic", "names", "terms"},
	"additionalProperties": false,
}

// parseContext accepts structured output as a JSON object or as a JSON string holding one.
// Every field of VideoContext must be present with the right type.
func parseContext(raw json.RawMessage) (*contract.VideoContext, bool) {
	var asString string
	if json.Unmarshal(raw, &asString) == nil {
		raw = json.RawMessage(asString)
	}
	var v struct {
		Topic *string   `json:"topic"`
		Names *[]string `json:"names"`
		Terms *[]struct {
			Term    *string `json:"term"`
			Meaning *string `json:"meaning"`
		} `json:"terms"`
	}
	if json.Unmarshal(raw, &v) != nil || v.Topic == nil || v.Names == nil || v.Terms == nil {
		return nil, false
	}
	ctx := &contract.VideoContext{Topic: *v.Topic, Names: *v.Names, Terms: []contract.Term{}}
	for _, t := range *v.Terms {
		if t.Term == nil || t.Meaning == nil {
			return nil, false
		}
		ctx.Terms = append(ctx.Terms, contract.Term{Term: *t.Term, Meaning: *t.Meaning})
	}
	return ctx, true
}

// VideoContext finds background on a video's topic, names and terms. It falls back to the
// highlights as the topic when structured output is missing or invalid, and returns nil
// (after calling onError, if given) on any failure, so glossing continues without context.
func VideoContext(ctx context.Context, search Search, title, description string, timeout time.Duration, onError func(error)) *contract.VideoContext {
	if search == nil || jsutil.Trim(title) == "" {
		return nil
	}
	if timeout == 0 {
		timeout = 4 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := search(ctx, jsutil.Trim(title+". "+jsutil.Slice(description, 0, 200)), SearchOptions{
		Type:         "auto",
		NumResults:   5,
		SystemPrompt: "Find background on this video's topic, people, places and technical terms.",
		OutputSchema: contextSchema,
		Contents:     &Contents{Highlights: true},
	})
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("timed out after %dms", timeout.Milliseconds())
		}
		if onError != nil {
			onError(err)
		}
		return nil
	}
	if res.Output != nil {
		if parsed, ok := parseContext(res.Output.Content); ok {
			return parsed
		}
	}
	var all []string
	for _, r := range res.Results {
		all = append(all, r.Highlights...)
	}
	highlights := jsutil.Trim(jsutil.Slice(strings.Join(all, " "), 0, 1500))
	if highlights == "" {
		return nil
	}
	return &contract.VideoContext{Topic: highlights, Names: []string{}, Terms: []contract.Term{}}
}

var (
	ytID   = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	ytHost = regexp.MustCompile(`(^|\.)youtube\.com$`)
)

// YouTubeWatchID extracts the video id from youtube.com/watch?v= URLs only (not Shorts,
// channels or playlists).
func YouTubeWatchID(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || !ytHost.MatchString(strings.ToLower(u.Hostname())) || u.Path != "/watch" {
		return "", false
	}
	id := u.Query().Get("v")
	return id, ytID.MatchString(id)
}

// Discover finds YouTube videos about a topic (GET /api/discover).
func Discover(ctx context.Context, search Search, q string) ([]contract.DiscoverResult, error) {
	res, err := search(ctx, q, SearchOptions{
		Type:           "auto",
		IncludeDomains: []string{"youtube.com"},
		NumResults:     10,
		Contents:       &Contents{Highlights: true},
	})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []contract.DiscoverResult{}
	for _, r := range res.Results {
		videoID, ok := YouTubeWatchID(r.URL)
		if !ok || seen[videoID] {
			continue
		}
		seen[videoID] = true
		title := jsutil.Trim(r.Title)
		if title == "" {
			title = "Untitled video"
		}
		out = append(out, contract.DiscoverResult{
			VideoID:   videoID,
			Title:     title,
			URL:       "https://www.youtube.com/watch?v=" + videoID,
			Snippet:   Excerpt(first(r.Highlights), 280),
			Thumbnail: "https://i.ytimg.com/vi/" + videoID + "/hqdefault.jpg",
		})
	}
	return out, nil
}

// SignReferenceDomains are the trusted ASL reference sites.
var SignReferenceDomains = []string{"handspeak.com", "lifeprint.com", "signingsavvy.com", "signasl.org"}

func domainOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return ""
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	for _, d := range SignReferenceDomains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return d
		}
	}
	return ""
}

func first(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return list[0]
}

// Excerpt keeps a short, readable piece of a highlight (highlights can be whole pages), cut at
// a word boundary. Empty input gives "".
func Excerpt(text string, max int) string {
	t := jsutil.Trim(jsutil.CollapseSpaces(text))
	if t == "" || jsutil.Len(t) <= max {
		return t
	}
	cut := jsutil.Slice(t, 0, max)
	at := jsutil.Len(cut[:strings.LastIndex(cut, " ")+1]) - 1 // index of the last space, in UTF-16 units; -1 if none
	if floor := int(float64(max) * 0.6); at < floor {
		at = floor
	}
	return jsutil.TrimEnd(jsutil.Slice(cut, 0, at)) + "…"
}

var urlSeparators = strings.NewReplacer("-", " ", "_", " ", "+", " ")

// mentionsWord: a reference page is about the word when the word is in its title or URL
// (Exa returns near misses such as the letter "Z" for a nonsense word).
func mentionsWord(r Result, word string) bool {
	w := strings.ToLower(jsutil.Trim(word))
	decoded, err := url.PathUnescape(r.URL)
	if err != nil {
		decoded = r.URL
	}
	return strings.Contains(strings.ToLower(r.Title), w) || strings.Contains(urlSeparators.Replace(strings.ToLower(decoded)), w)
}

// SignReferences finds how-to-sign pages for a word (GET /api/sign-reference), only from the
// trusted ASL sites.
func SignReferences(ctx context.Context, search Search, word string) ([]contract.SignReference, error) {
	res, err := search(ctx, "how to sign "+word+" in ASL", SearchOptions{
		Type:           "auto",
		IncludeDomains: SignReferenceDomains,
		NumResults:     3,
		Contents:       &Contents{Highlights: true},
	})
	if err != nil {
		return nil, err
	}
	out := []contract.SignReference{}
	for _, r := range res.Results {
		source := domainOf(r.URL)
		if source == "" || !mentionsWord(r, word) {
			continue
		}
		title := jsutil.Trim(r.Title)
		if title == "" {
			title = `How to sign "` + word + `"`
		}
		out = append(out, contract.SignReference{Title: title, URL: r.URL, Source: source, Highlight: Excerpt(first(r.Highlights), 280)})
	}
	return out, nil
}
