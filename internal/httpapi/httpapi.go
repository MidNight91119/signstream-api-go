// Package httpapi is the HTTP API. Routes, status codes and error bodies match the original
// TypeScript server, so its web app and browser extension work against this one unchanged.
//
//	GET  /api/health
//	GET  /api/sign-track?videoId=&lang=&refresh=1
//	GET  /api/sign-track/{videoId}/vtt
//	POST /api/captions/{videoId}
//	GET  /api/signs?lang=
//	GET  /api/discover?q=
//	GET  /api/sign-reference?word=
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/cache"
	"github.com/MidNight91119/signstream-api-go/internal/captions"
	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/jobs"
	"github.com/MidNight91119/signstream-api-go/internal/jsutil"
	"github.com/MidNight91119/signstream-api-go/internal/ratelimit"
	"github.com/MidNight91119/signstream-api-go/internal/upstream"
	"github.com/MidNight91119/signstream-api-go/internal/youtube"
)

// Services is everything the API needs. It is built from real services in cmd/api and from
// fakes in tests, so tests need no network or keys.
type Services struct {
	// HasCerebras and HasExa are reported by /api/health. Keys themselves never reach this package.
	HasCerebras bool
	HasExa      bool
	// AdminSecret enables ?refresh=1 and caption uploads. Empty disables both.
	AdminSecret    string
	AllowedOrigins []string

	Cache      *cache.Cache
	Jobs       *jobs.Manager
	Dictionary func(lang contract.SignLang) []string
	// Discover and SignReference are nil when Exa is not configured.
	Discover      func(ctx context.Context, q string) ([]contract.DiscoverResult, error)
	SignReference func(ctx context.Context, word string) ([]contract.SignReference, error)

	// NewVideos limits uncached videos per client IP; DiscoverLimit limits uncached searches.
	NewVideos     *ratelimit.Limiter
	DiscoverLimit *ratelimit.Limiter

	Log func(line string)
	// ExaTimeout is the longest wait for one Exa search before answering 504 (default 8s).
	ExaTimeout time.Duration
}

// Empty Exa answers are cached briefly, so one bad moment does not stick for an hour (or forever).
const emptyTTL = 5 * time.Minute

// maxCaptionUpload bounds POST /api/captions bodies.
const maxCaptionUpload = 5 << 20

var extensionOrigin = regexp.MustCompile(`^chrome-extension://[a-p]{32}$`)
var localOrigin = regexp.MustCompile(`^http://(localhost|127\.0\.0\.1)(:\d+)?$`)

// IsAllowedOrigin reports whether a browser origin may call the API. YouTube (the extension's
// content script), any Chrome extension and localhost are always allowed.
func IsAllowedOrigin(origin string, extra []string) bool {
	for _, e := range extra {
		if e == origin {
			return true
		}
	}
	switch origin {
	case "https://www.youtube.com", "https://youtube.com", "https://m.youtube.com":
		return true
	}
	return extensionOrigin.MatchString(origin) || localOrigin.MatchString(origin)
}

type pendingLookup struct {
	done chan struct{}
	body []byte
	err  error
}

type api struct {
	Services
	mu      sync.Mutex
	pending map[string]*pendingLookup
}

// New returns the API handler.
func New(s Services) http.Handler {
	if s.Log == nil {
		s.Log = func(line string) { slog.Info(line) }
	}
	if s.ExaTimeout == 0 {
		s.ExaTimeout = 8 * time.Second
	}
	if s.NewVideos == nil {
		s.NewVideos = ratelimit.New(20, time.Hour, nil)
	}
	if s.DiscoverLimit == nil {
		s.DiscoverLimit = ratelimit.New(30, time.Hour, nil)
	}
	return &api{Services: s, pending: map[string]*pendingLookup{}}
}

func (a *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			a.Log(fmt.Sprintf("error %s %s: %v", r.Method, r.URL.Path, rec))
			writeError(w, http.StatusInternalServerError, "INTERNAL", "Something went wrong")
		}
	}()

	path := r.URL.Path
	if strings.HasPrefix(path, "/api/") {
		if origin := r.Header.Get("Origin"); origin != "" && IsAllowedOrigin(origin, a.AllowedOrigins) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		w.Header().Add("Vary", "Origin")
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "GET,POST,OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "content-type,x-admin-secret")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}

	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case get && path == "/api/health":
		writeJSON(w, http.StatusOK, contract.Health{OK: true, Cerebras: a.HasCerebras, Exa: a.HasExa})
	case get && path == "/api/sign-track":
		a.signTrack(w, r)
	case get && path == "/api/signs":
		a.signs(w, r)
	case get && path == "/api/discover":
		a.discover(w, r)
	case get && path == "/api/sign-reference":
		a.signReference(w, r)
	default:
		if id, ok := param(path, "/api/sign-track/", "/vtt"); ok && get {
			a.signTrackVTT(w, r, id)
			return
		}
		if id, ok := param(path, "/api/captions/", ""); ok && r.Method == http.MethodPost {
			a.uploadCaptions(w, r, id)
			return
		}
		writeError(w, http.StatusNotFound, "NOT_FOUND", r.Method+" "+path)
	}
}

// param extracts the single path segment between prefix and suffix.
func param(path, prefix, suffix string) (string, bool) {
	rest, ok := strings.CutPrefix(path, prefix)
	if !ok {
		return "", false
	}
	if suffix != "" {
		if rest, ok = strings.CutSuffix(rest, suffix); !ok {
			return "", false
		}
	}
	return rest, rest != "" && !strings.Contains(rest, "/")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Something went wrong")
		return
	}
	writeRaw(w, status, body)
}

func writeRaw(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(body)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, contract.APIError{Error: code, Message: message})
}

func bad(w http.ResponseWriter, message string) {
	writeError(w, http.StatusBadRequest, "BAD_REQUEST", message)
}

func clientIP(r *http.Request) string {
	if first := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]); first != "" {
		return first
	}
	if real := r.Header.Get("X-Real-Ip"); real != "" {
		return real
	}
	return "unknown"
}

func (a *api) isAdmin(r *http.Request) bool {
	return a.AdminSecret != "" && r.Header.Get("X-Admin-Secret") == a.AdminSecret
}

// videoID validates an id and writes the 400 itself when it is wrong.
func videoID(w http.ResponseWriter, value string, present bool) bool {
	if !present {
		bad(w, "Invalid input: expected string, received undefined")
		return false
	}
	if !youtube.ValidVideoID(value) {
		bad(w, "videoId must be an 11-character YouTube id")
		return false
	}
	return true
}

// lang reads ?lang= (default ASL) and writes the 400 itself when it is wrong.
func lang(w http.ResponseWriter, r *http.Request) (contract.SignLang, bool) {
	raw := "ASL"
	if r.URL.Query().Has("lang") {
		raw = r.URL.Query().Get("lang")
	}
	l, ok := contract.ParseSignLang(raw)
	if !ok {
		bad(w, "lang must be ASL or ISL")
	}
	return l, ok
}

func (a *api) signTrack(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := q.Get("videoId")
	if !videoID(w, id, q.Has("videoId")) {
		return
	}
	l, ok := lang(w, r)
	if !ok {
		return
	}
	refresh := q.Get("refresh") == "1"
	if refresh && !a.isAdmin(r) {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "refresh needs the admin secret")
		return
	}

	var found jobs.Lookup
	have := false
	if !refresh {
		found, have = a.Jobs.Lookup(id, l, jobs.LookupOptions{NoStart: true})
	}
	if !have {
		// Only a request that may start a new job counts against the new-video limit.
		if !refresh && !a.NewVideos.Hit(clientIP(r)) {
			writeError(w, http.StatusTooManyRequests, "RATE_LIMITED", "Too many new videos from this address; try again later")
			return
		}
		found, _ = a.Jobs.Lookup(id, l, jobs.LookupOptions{Refresh: refresh})
	}
	a.writeTrack(w, http.StatusOK, found.Track)
}

func (a *api) writeTrack(w http.ResponseWriter, status int, track contract.SignTrack) {
	if err := track.Validate(); err != nil {
		panic(fmt.Errorf("invalid sign track: %w", err))
	}
	writeJSON(w, status, track)
}

// signTrackVTT serves the gloss as a subtitle track for learners. It only serves tracks that
// already exist, so it never spends provider credits.
func (a *api) signTrackVTT(w http.ResponseWriter, r *http.Request, id string) {
	if !videoID(w, id, true) {
		return
	}
	l, ok := lang(w, r)
	if !ok {
		return
	}
	found, have := a.Jobs.Lookup(id, l, jobs.LookupOptions{NoStart: true})
	if !have || found.Track.Status == contract.StatusError {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "No sign track for this video yet; request /api/sign-track first")
		return
	}
	if found.Track.Status != contract.StatusReady {
		writeError(w, http.StatusConflict, "NOT_READY", "The sign track is still processing")
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s.%s.vtt"`, id, strings.ToLower(string(l))))
	w.WriteHeader(http.StatusOK)
	io.WriteString(w, captions.ToVTT(found.Track.Segments))
}

func (a *api) uploadCaptions(w http.ResponseWriter, r *http.Request, id string) {
	if !a.isAdmin(r) {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "Uploading captions needs the admin secret")
		return
	}
	if !videoID(w, id, true) {
		return
	}
	l, ok := lang(w, r)
	if !ok {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxCaptionUpload)
	var vtt string
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType == "multipart/form-data" {
		file, _, err := r.FormFile("file")
		if err != nil {
			bad(w, `Send the .vtt file in a form field named "file"`)
			return
		}
		defer file.Close()
		raw, err := io.ReadAll(file)
		if err != nil {
			bad(w, "Could not read the uploaded file")
			return
		}
		vtt = string(raw)
	} else {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			bad(w, "The upload is too large or could not be read")
			return
		}
		vtt = string(raw)
	}

	cues, err := captions.ParseVTT(vtt)
	if err != nil {
		bad(w, err.Error())
		return
	}
	cues = captions.Normalize(cues, captions.Options{})
	if len(cues) == 0 {
		bad(w, "The file has no captions")
		return
	}
	track, ok := a.Jobs.StartManual(id, l, youtube.Transcript{
		VideoID:      id,
		Title:        r.URL.Query().Get("title"),
		DurationSec:  cues[len(cues)-1].End,
		Captions:     cues,
		LanguageCode: "en",
	})
	if !ok {
		writeError(w, http.StatusConflict, "BUSY", "This video is already processing; try again shortly")
		return
	}
	a.writeTrack(w, http.StatusAccepted, track)
}

func (a *api) signs(w http.ResponseWriter, r *http.Request) {
	l, ok := lang(w, r)
	if !ok {
		return
	}
	list := a.Dictionary(l)
	if list == nil {
		list = []string{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (a *api) discover(w http.ResponseWriter, r *http.Request) {
	q := jsutil.Trim(r.URL.Query().Get("q"))
	if n := jsutil.Len(q); n < 2 || n > 100 {
		bad(w, "q must be 2–100 characters")
		return
	}
	var run func(ctx context.Context) (any, int, error)
	if a.Discover != nil {
		run = func(ctx context.Context) (any, int, error) {
			results, err := a.Discover(ctx, q)
			if err != nil {
				return nil, 0, err
			}
			for _, item := range results {
				if err := item.Validate(); err != nil {
					return nil, 0, err
				}
			}
			if results == nil {
				results = []contract.DiscoverResult{}
			}
			return results, len(results), nil
		}
	}
	ip := clientIP(r)
	a.exaLookup(w, cache.DiscoverKey(q), time.Hour, "Search", run, func() bool { return a.DiscoverLimit.Hit(ip) })
}

var wordRe = regexp.MustCompile(`^[A-Za-z][A-Za-z' -]{0,39}$`)

func (a *api) signReference(w http.ResponseWriter, r *http.Request) {
	word := jsutil.Trim(r.URL.Query().Get("word"))
	if !wordRe.MatchString(word) {
		bad(w, "word must be 1–40 letters")
		return
	}
	var run func(ctx context.Context) (any, int, error)
	if a.SignReference != nil {
		run = func(ctx context.Context) (any, int, error) {
			results, err := a.SignReference(ctx, word)
			if err != nil {
				return nil, 0, err
			}
			for _, item := range results {
				if err := item.Validate(); err != nil {
					return nil, 0, err
				}
			}
			if results == nil {
				results = []contract.SignReference{}
			}
			return results, len(results), nil
		}
	}
	a.exaLookup(w, cache.SignReferenceKey(word), 0, "Sign reference lookup", run, nil)
}

// exaLookup is a cached, deduplicated, time-limited Exa lookup with friendly errors.
//
// Identical requests that arrive together share one paid call: the first one starts it and
// the rest wait for its result. run returns the list to send and its length; ttl zero caches
// a non-empty answer forever. allow, when set, is the rate limit for starting a new search.
func (a *api) exaLookup(w http.ResponseWriter, key string, ttl time.Duration, label string, run func(context.Context) (any, int, error), allow func() bool) {
	var cached json.RawMessage
	if found, _ := a.Cache.Get(key, &cached); found {
		writeRaw(w, http.StatusOK, cached)
		return
	}
	if run == nil {
		writeError(w, http.StatusServiceUnavailable, "EXA_DISABLED", label+" is not configured")
		return
	}

	a.mu.Lock()
	p := a.pending[key]
	if p == nil {
		if allow != nil && !allow() {
			a.mu.Unlock()
			writeError(w, http.StatusTooManyRequests, "RATE_LIMITED", "Too many searches from this address; try again later")
			return
		}
		p = &pendingLookup{done: make(chan struct{})}
		a.pending[key] = p
		go func() {
			// The search belongs to every waiting request, so it does not use one request's context.
			ctx, cancel := context.WithTimeout(context.Background(), a.ExaTimeout)
			defer cancel()
			defer func() {
				if rec := recover(); rec != nil {
					p.err = fmt.Errorf("panic: %v", rec)
				}
				a.mu.Lock()
				delete(a.pending, key)
				a.mu.Unlock()
				close(p.done)
			}()
			results, count, err := run(ctx)
			if err != nil {
				if ctx.Err() == context.DeadlineExceeded {
					err = errTimeout{a.ExaTimeout}
				}
				p.err = err
				return
			}
			if p.body, p.err = json.Marshal(results); p.err != nil {
				return
			}
			cacheFor := ttl
			if count == 0 {
				cacheFor = emptyTTL
			}
			if err := a.Cache.Set(key, json.RawMessage(p.body), cacheFor); err != nil {
				a.Log("cache write failed for " + label + ": " + err.Error())
			}
		}()
	}
	a.mu.Unlock()

	<-p.done
	if p.err == nil {
		writeRaw(w, http.StatusOK, p.body)
		return
	}
	a.Log("exa " + strings.ToLower(label) + " failed: " + p.err.Error())
	var timeout errTimeout
	if errors.As(p.err, &timeout) {
		writeError(w, http.StatusGatewayTimeout, "UPSTREAM_TIMEOUT", label+" took too long; try again")
		return
	}
	if limited, _, _ := upstream.RateLimit(p.err); limited {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, "UPSTREAM_BUSY", label+" is busy right now; try again in a minute")
		return
	}
	writeError(w, http.StatusBadGateway, "UPSTREAM_ERROR", label+" failed; try again")
}

type errTimeout struct{ after time.Duration }

func (e errTimeout) Error() string {
	return fmt.Sprintf("timed out after %dms", e.after.Milliseconds())
}
