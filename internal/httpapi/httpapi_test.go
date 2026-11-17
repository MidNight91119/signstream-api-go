package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/cache"
	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/gloss"
	"github.com/MidNight91119/signstream-api-go/internal/jobs"
	"github.com/MidNight91119/signstream-api-go/internal/pipeline"
	"github.com/MidNight91119/signstream-api-go/internal/ratelimit"
	"github.com/MidNight91119/signstream-api-go/internal/upstream"
	"github.com/MidNight91119/signstream-api-go/internal/youtube"
)

const video = "abcdefghijk"
const adminSecret = "admin-secret-3"

type harness struct {
	t       *testing.T
	handler http.Handler
	jobs    *jobs.Manager
	cache   *cache.Cache
	gate    chan struct{}

	mu          sync.Mutex
	logs        []string
	transcripts atomic.Int32
	discovers   atomic.Int32
	signRefs    atomic.Int32
}

type option func(*Services, *harness)

func setup(t *testing.T, opts ...option) *harness {
	t.Helper()
	h := &harness{t: t}
	store, err := cache.Open(":memory:", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	h.cache = store
	logf := func(line string) {
		h.mu.Lock()
		h.logs = append(h.logs, line)
		h.mu.Unlock()
	}
	s := Services{
		HasCerebras: true,
		HasExa:      true,
		AdminSecret: adminSecret,
		Cache:       store,
		Dictionary: func(l contract.SignLang) []string {
			if l == contract.ASL {
				return []string{"HELLO", "NAME"}
			}
			return []string{}
		},
		Discover: func(_ context.Context, q string) ([]contract.DiscoverResult, error) {
			h.discovers.Add(1)
			return []contract.DiscoverResult{{VideoID: "aaaaaaaaaaa", Title: q, URL: "https://www.youtube.com/watch?v=aaaaaaaaaaa", Thumbnail: "https://i.ytimg.com/vi/aaaaaaaaaaa/hqdefault.jpg"}}, nil
		},
		SignReference: func(_ context.Context, word string) ([]contract.SignReference, error) {
			h.signRefs.Add(1)
			return []contract.SignReference{{Title: word, URL: "https://www.handspeak.com/word/x/", Source: "handspeak.com"}}, nil
		},
		Log: logf,
	}
	for _, o := range opts {
		o(&s, h)
	}
	if s.Cache != store {
		h.cache = s.Cache
	}
	h.jobs = jobs.New(jobs.Options{Cache: h.cache, Log: logf, Deps: h.deps()})
	s.Jobs = h.jobs
	h.handler = New(s)
	return h
}

func (h *harness) deps() pipeline.Deps {
	dictionary := []string{"HELLO", "MY", "NAME", "TODAY", "LEARN", "HOT"}
	return pipeline.Deps{
		MaxVideoSeconds: 900,
		BatchSize:       2,
		Dictionary:      func(contract.SignLang) []string { return dictionary },
		GetTranscript: func(context.Context, string) (youtube.Transcript, error) {
			h.transcripts.Add(1)
			if h.gate != nil {
				<-h.gate
			}
			return youtube.Transcript{VideoID: video, Title: "Volcanoes 101", DurationSec: 180, Captions: []contract.Caption{
				{Start: 0, End: 2, Text: "Hello my name is Bob"},
				{Start: 2, End: 4, Text: "Today we learn about volcanoes"},
				{Start: 4, End: 6, Text: "Volcanoes are hot"},
			}}, nil
		},
		GetContext: func(context.Context, string, string, string) *contract.VideoContext {
			return &contract.VideoContext{Topic: "Volcanoes", Names: []string{"Bob"}, Terms: []contract.Term{}}
		},
		TextToSigns: func(_ context.Context, captions []contract.Caption, opts gloss.Options) ([]contract.Segment, error) {
			out := []contract.Segment{}
			for _, c := range captions {
				seg := contract.Segment{Start: c.Start, End: c.End, Text: c.Text, Signs: []contract.Sign{}}
				for i, w := range strings.Fields(c.Text) {
					g := "FS:" + strings.ToUpper(w)
					for _, d := range opts.Dictionary {
						if d == strings.ToUpper(w) {
							g = d
						}
					}
					seg.Signs = append(seg.Signs, contract.Sign{Gloss: g, Start: c.Start + float64(i)*0.1, Duration: 0.1})
				}
				out = append(out, seg)
			}
			return out, nil
		},
	}
}

type response struct {
	status int
	header http.Header
	body   string
}

func (r response) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.body), &m); err != nil {
		t.Fatalf("not a JSON object: %q", r.body)
	}
	return m
}

func (h *harness) do(method, path string, body io.Reader, headers map[string]string) response {
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return response{rec.Code, rec.Header(), rec.Body.String()}
}

func (h *harness) get(path string, headers ...map[string]string) response {
	var hd map[string]string
	if len(headers) > 0 {
		hd = headers[0]
	}
	return h.do(http.MethodGet, path, nil, hd)
}

func TestHealthReportsKeysWithoutValues(t *testing.T) {
	h := setup(t)
	r := h.get("/api/health")
	if r.status != 200 || r.body != `{"ok":true,"cerebras":true,"exa":true}` {
		t.Fatalf("got %d %s", r.status, r.body)
	}
}

func TestSignTrackProcessingThenReadyWithOneJob(t *testing.T) {
	h := setup(t)
	h.gate = make(chan struct{})
	var wg sync.WaitGroup
	results := make([]response, 2)
	for i, path := range []string{"/api/sign-track?videoId=" + video, "/api/sign-track?videoId=" + video + "&lang=ASL"} {
		wg.Add(1)
		go func() { defer wg.Done(); results[i] = h.get(path) }()
	}
	wg.Wait()
	for _, r := range results {
		m := r.json(t)
		if m["status"] != "processing" {
			t.Fatalf("want processing, got %v", m)
		}
		if _, ok := m["progress"].(float64); !ok {
			t.Fatalf("progress missing: %v", m)
		}
	}
	close(h.gate)
	h.jobs.Wait(video, contract.ASL)
	if n := h.transcripts.Load(); n != 1 {
		t.Fatalf("want one job, transcript fetched %d times", n)
	}
	m := h.get("/api/sign-track?videoId=" + video).json(t)
	if m["status"] != "ready" || len(m["segments"].([]any)) != 3 {
		t.Fatalf("want ready track with 3 segments, got %v", m)
	}
}

func TestSignTrackValidation(t *testing.T) {
	h := setup(t)
	for _, path := range []string{"/api/sign-track?videoId=bad", "/api/sign-track?videoId=" + video + "&lang=BSL", "/api/sign-track"} {
		if r := h.get(path); r.status != 400 || r.json(t)["error"] != "BAD_REQUEST" {
			t.Errorf("%s: got %d %s", path, r.status, r.body)
		}
	}
}

func TestNewVideosAreRateLimitedButCachedOnesAreNot(t *testing.T) {
	h := setup(t, func(s *Services, _ *harness) { s.NewVideos = ratelimit.New(1, time.Minute, nil) })
	if r := h.get("/api/sign-track?videoId=" + video); r.status != 200 {
		t.Fatal(r.body)
	}
	h.jobs.Wait(video, contract.ASL)
	r := h.get("/api/sign-track?videoId=bbbbbbbbbbb")
	if r.status != 429 || r.json(t)["error"] != "RATE_LIMITED" {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	if r := h.get("/api/sign-track?videoId=" + video); r.status != 200 {
		t.Fatalf("cached video was limited: %d", r.status)
	}
	if r := h.get("/api/sign-track?videoId=bbbbbbbbbbb", map[string]string{"X-Forwarded-For": "5.6.7.8"}); r.status != 200 {
		t.Fatalf("other IP was limited: %d", r.status)
	}
}

func TestRefreshNeedsAdminSecret(t *testing.T) {
	h := setup(t)
	h.get("/api/sign-track?videoId=" + video)
	h.jobs.Wait(video, contract.ASL)
	if r := h.get("/api/sign-track?videoId=" + video + "&refresh=1"); r.status != 403 {
		t.Fatalf("got %d", r.status)
	}
	r := h.get("/api/sign-track?videoId="+video+"&refresh=1", map[string]string{"X-Admin-Secret": adminSecret})
	if r.json(t)["status"] != "processing" {
		t.Fatalf("refresh did not restart: %s", r.body)
	}
	h.jobs.Wait(video, contract.ASL)
	if n := h.transcripts.Load(); n != 2 {
		t.Fatalf("want 2 builds, got %d", n)
	}
}

func TestVTTExport(t *testing.T) {
	h := setup(t)
	if r := h.get("/api/sign-track/" + video + "/vtt"); r.status != 404 {
		t.Fatalf("missing track: got %d", r.status)
	}
	if h.transcripts.Load() != 0 {
		t.Fatal("the VTT route must never start a job")
	}
	h.gate = make(chan struct{})
	h.get("/api/sign-track?videoId=" + video)
	if r := h.get("/api/sign-track/" + video + "/vtt"); r.status != 409 || r.json(t)["error"] != "NOT_READY" {
		t.Fatalf("processing track: got %d %s", r.status, r.body)
	}
	close(h.gate)
	h.jobs.Wait(video, contract.ASL)
	r := h.get("/api/sign-track/" + video + "/vtt")
	if r.status != 200 || !strings.HasPrefix(r.header.Get("Content-Type"), "text/vtt") {
		t.Fatalf("got %d %s", r.status, r.header.Get("Content-Type"))
	}
	if !strings.HasPrefix(r.body, "WEBVTT\n") || !strings.Contains(r.body, "00:00:00.000 --> 00:00:02.000\nHELLO MY NAME fs-IS fs-BOB") {
		t.Fatalf("body: %q", r.body)
	}
	if r.header.Get("Content-Disposition") != `inline; filename="abcdefghijk.asl.vtt"` {
		t.Fatalf("disposition: %q", r.header.Get("Content-Disposition"))
	}
	if r := h.get("/api/sign-track/short/vtt"); r.status != 400 {
		t.Fatalf("bad id: %d", r.status)
	}
	if r := h.get("/api/sign-track/" + video + "/vtt?lang=BSL"); r.status != 400 {
		t.Fatalf("bad lang: %d", r.status)
	}
}

const vtt = "WEBVTT\n\n00:00:00.000 --> 00:00:02.000\nHello my name is Bob\n\n00:00:02.000 --> 00:00:04.000\nToday we learn\n"

func TestCaptionUpload(t *testing.T) {
	h := setup(t)
	if r := h.do(http.MethodPost, "/api/captions/"+video, strings.NewReader(vtt), nil); r.status != 403 {
		t.Fatalf("without secret: %d", r.status)
	}
	r := h.do(http.MethodPost, "/api/captions/"+video, strings.NewReader(vtt), map[string]string{"X-Admin-Secret": adminSecret, "Content-Type": "text/vtt"})
	if r.status != 202 || r.json(t)["source"] != "manual" {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	track, _ := h.jobs.Wait(video, contract.ASL)
	if track.Status != "ready" || track.Source != "manual" || h.transcripts.Load() != 0 {
		t.Fatalf("manual track: %+v (transcripts %d)", track, h.transcripts.Load())
	}

	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	fw, _ := mw.CreateFormFile("file", "captions.vtt")
	fw.Write([]byte(vtt))
	mw.Close()
	r = h.do(http.MethodPost, "/api/captions/"+video, &form, map[string]string{"X-Admin-Secret": adminSecret, "Content-Type": mw.FormDataContentType()})
	if r.status != 202 {
		t.Fatalf("form upload: %d %s", r.status, r.body)
	}
	h.jobs.Wait(video, contract.ASL)

	if r := h.do(http.MethodPost, "/api/captions/"+video, strings.NewReader("hello"), map[string]string{"X-Admin-Secret": adminSecret}); r.status != 400 {
		t.Fatalf("not WebVTT: %d", r.status)
	}
	if r := h.do(http.MethodPost, "/api/captions/"+video, strings.NewReader("WEBVTT\n"), map[string]string{"X-Admin-Secret": adminSecret}); r.status != 400 || r.json(t)["message"] != "The file has no captions" {
		t.Fatalf("empty file: %d %s", r.status, r.body)
	}
}

func TestCaptionUploadWhileBusy(t *testing.T) {
	h := setup(t)
	h.gate = make(chan struct{})
	h.get("/api/sign-track?videoId=" + video)
	r := h.do(http.MethodPost, "/api/captions/"+video, strings.NewReader(vtt), map[string]string{"X-Admin-Secret": adminSecret})
	if r.status != 409 || r.json(t)["error"] != "BUSY" {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	close(h.gate)
	h.jobs.Wait(video, contract.ASL)
}

func TestSignsList(t *testing.T) {
	h := setup(t)
	if r := h.get("/api/signs"); r.body != `["HELLO","NAME"]` {
		t.Fatalf("ASL: %s", r.body)
	}
	if r := h.get("/api/signs?lang=ISL"); r.body != `[]` {
		t.Fatalf("ISL: %s", r.body)
	}
}

func TestDiscoverValidatesCachesAndLimits(t *testing.T) {
	h := setup(t, func(s *Services, _ *harness) { s.DiscoverLimit = ratelimit.New(1, time.Minute, nil) })
	if r := h.get("/api/discover?q=a"); r.status != 400 {
		t.Fatalf("short q: %d", r.status)
	}
	r := h.get("/api/discover?q=volcanoes")
	var list []contract.DiscoverResult
	json.Unmarshal([]byte(r.body), &list)
	if len(list) != 1 || list[0].VideoID != "aaaaaaaaaaa" {
		t.Fatalf("got %s", r.body)
	}
	if r := h.get("/api/discover?q=Volcanoes"); r.status != 200 {
		t.Fatalf("cached search was limited: %d", r.status)
	}
	if h.discovers.Load() != 1 {
		t.Fatalf("want 1 Exa call, got %d", h.discovers.Load())
	}
	if r := h.get("/api/discover?q=lava"); r.status != 429 {
		t.Fatalf("want 429, got %d", r.status)
	}
}

func TestDiscoverWithoutExaAndOnFailure(t *testing.T) {
	off := setup(t, func(s *Services, _ *harness) { s.Discover = nil })
	if r := off.get("/api/discover?q=volcanoes"); r.status != 503 || r.json(t)["error"] != "EXA_DISABLED" {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	failing := setup(t, func(s *Services, _ *harness) {
		s.Discover = func(context.Context, string) ([]contract.DiscoverResult, error) { return nil, errors.New("exa down") }
	})
	if r := failing.get("/api/discover?q=volcanoes"); r.status != 502 || r.json(t)["error"] != "UPSTREAM_ERROR" {
		t.Fatalf("got %d %s", r.status, r.body)
	}
}

func TestSignReferenceValidatesAndCachesForever(t *testing.T) {
	h := setup(t)
	if r := h.get("/api/sign-reference?word=%3Cscript%3E"); r.status != 400 {
		t.Fatalf("bad word: %d", r.status)
	}
	var list []contract.SignReference
	json.Unmarshal([]byte(h.get("/api/sign-reference?word=volcano").body), &list)
	if len(list) != 1 || list[0].Source != "handspeak.com" {
		t.Fatalf("got %+v", list)
	}
	h.get("/api/sign-reference?word=Volcano")
	if h.signRefs.Load() != 1 {
		t.Fatalf("want 1 Exa call, got %d", h.signRefs.Load())
	}
}

func TestExaTimeoutAndBusy(t *testing.T) {
	slow := setup(t, func(s *Services, _ *harness) {
		s.ExaTimeout = 20 * time.Millisecond
		s.Discover = func(ctx context.Context, _ string) ([]contract.DiscoverResult, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
	})
	if r := slow.get("/api/discover?q=volcanoes"); r.status != 504 || r.json(t)["error"] != "UPSTREAM_TIMEOUT" {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	busy := setup(t, func(s *Services, _ *harness) {
		s.SignReference = func(context.Context, string) ([]contract.SignReference, error) {
			return nil, &upstream.StatusError{Service: "exa", Status: 429}
		}
	})
	r := busy.get("/api/sign-reference?word=lava")
	if r.status != 503 || r.json(t)["error"] != "UPSTREAM_BUSY" || r.header.Get("Retry-After") != "60" {
		t.Fatalf("got %d %s %v", r.status, r.body, r.header)
	}
}

func TestExaDeduplicatesIdenticalRequests(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	h := setup(t, func(s *Services, _ *harness) {
		s.Discover = func(context.Context, string) ([]contract.DiscoverResult, error) {
			calls.Add(1)
			<-release
			return []contract.DiscoverResult{}, nil
		}
	})
	var wg sync.WaitGroup
	results := make([]response, 2)
	for i, q := range []string{"lava", "Lava"} {
		wg.Add(1)
		go func() { defer wg.Done(); results[i] = h.get("/api/discover?q=" + q) }()
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 || results[0].body != "[]" || results[1].body != "[]" {
		t.Fatalf("calls %d, bodies %q %q", calls.Load(), results[0].body, results[1].body)
	}
}

func TestEmptyAnswersCachedFiveMinutesAndFailuresNotCached(t *testing.T) {
	now := time.Unix(0, 0)
	clock := func() time.Time { return now }
	store, _ := cache.Open(":memory:", clock)
	defer store.Close()
	var calls atomic.Int32
	h := setup(t, func(s *Services, _ *harness) {
		s.Cache = store
		s.SignReference = func(context.Context, string) ([]contract.SignReference, error) {
			calls.Add(1)
			return nil, nil
		}
	})
	h.get("/api/sign-reference?word=zzz")
	now = now.Add(4 * time.Minute)
	h.get("/api/sign-reference?word=zzz")
	if calls.Load() != 1 {
		t.Fatalf("empty answer not cached: %d calls", calls.Load())
	}
	now = now.Add(2 * time.Minute)
	h.get("/api/sign-reference?word=zzz")
	if calls.Load() != 2 {
		t.Fatalf("empty answer cached too long: %d calls", calls.Load())
	}

	var failures atomic.Int32
	f := setup(t, func(s *Services, _ *harness) {
		s.Discover = func(context.Context, string) ([]contract.DiscoverResult, error) {
			failures.Add(1)
			return nil, errors.New("down")
		}
	})
	f.get("/api/discover?q=lava")
	f.get("/api/discover?q=lava")
	if failures.Load() != 2 {
		t.Fatalf("failure was cached: %d calls", failures.Load())
	}
}

func TestCORS(t *testing.T) {
	for origin, want := range map[string]bool{
		"https://www.youtube.com":                       true,
		"chrome-extension://" + strings.Repeat("a", 32): true,
		"http://localhost:3000":                         true,
		"https://evil.example":                          false,
		"http://localhost.evil.example":                 false,
		"chrome-extension://" + strings.Repeat("z", 32): false,
	} {
		if got := IsAllowedOrigin(origin, nil); got != want {
			t.Errorf("IsAllowedOrigin(%q) = %v", origin, got)
		}
	}
	if !IsAllowedOrigin("https://signstream.example", []string{"https://signstream.example"}) {
		t.Error("configured origin not allowed")
	}
	h := setup(t)
	if got := h.get("/api/health", map[string]string{"Origin": "https://www.youtube.com"}).header.Get("Access-Control-Allow-Origin"); got != "https://www.youtube.com" {
		t.Errorf("allowed origin header: %q", got)
	}
	if got := h.get("/api/health", map[string]string{"Origin": "https://evil.example"}).header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("disallowed origin got header %q", got)
	}
	pre := h.do(http.MethodOptions, "/api/sign-track", nil, map[string]string{"Origin": "http://localhost:3000"})
	if pre.status != 204 || !strings.Contains(pre.header.Get("Access-Control-Allow-Headers"), "x-admin-secret") {
		t.Errorf("preflight: %d %v", pre.status, pre.header)
	}
}

func TestNotFoundAndSecretsNeverLeak(t *testing.T) {
	h := setup(t)
	if r := h.get("/api/nope"); r.status != 404 || r.body != `{"error":"NOT_FOUND","message":"GET /api/nope"}` {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	var bodies []string
	for _, p := range []string{"/api/sign-track?videoId=" + video, "/api/signs", "/api/discover?q=volcanoes", "/api/sign-reference?word=lava", "/api/nope"} {
		bodies = append(bodies, h.get(p).body)
	}
	h.jobs.Wait(video, contract.ASL)
	bodies = append(bodies, h.get("/api/sign-track?videoId="+video).body)
	h.mu.Lock()
	all := strings.Join(append(bodies, h.logs...), "\n")
	h.mu.Unlock()
	if strings.Contains(all, adminSecret) {
		t.Fatal("admin secret leaked")
	}
}
