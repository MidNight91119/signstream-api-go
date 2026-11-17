// Package contract defines the data that crosses the HTTP boundary.
//
// Field names and validation rules match the zod schemas of the original TypeScript project
// (packages/shared/src/schemas.ts), so its web app and browser extension can talk to this
// server unchanged.
package contract

import (
	"errors"
	"fmt"
	"net/url"
)

// SignLang is a supported sign language.
type SignLang string

const (
	ASL SignLang = "ASL"
	ISL SignLang = "ISL"
)

// ParseSignLang accepts exactly "ASL" or "ISL".
func ParseSignLang(s string) (SignLang, bool) {
	switch SignLang(s) {
	case ASL, ISL:
		return SignLang(s), true
	}
	return "", false
}

// Caption is one timed caption cue. Times are in seconds.
type Caption struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

func (c Caption) Validate() error {
	if c.Start < 0 || c.End < 0 {
		return errors.New("caption times must be non-negative")
	}
	if c.End < c.Start {
		return errors.New("end must be >= start")
	}
	return nil
}

// Sign is one sign in a track. Gloss is a dictionary key such as "STORE", or "FS:BOB" for fingerspelling.
type Sign struct {
	Gloss     string  `json:"gloss"`
	Start     float64 `json:"start"`
	Duration  float64 `json:"duration"`
	NonManual string  `json:"nonManual,omitempty"`
}

func (s Sign) Validate() error {
	if s.Gloss == "" {
		return errors.New("gloss must not be empty")
	}
	if s.Start < 0 {
		return errors.New("sign start must be non-negative")
	}
	if !(s.Duration > 0) {
		return errors.New("sign duration must be positive")
	}
	switch s.NonManual {
	case "", "question", "negation", "emphasis":
		return nil
	}
	return fmt.Errorf("unknown nonManual %q", s.NonManual)
}

// Segment is one caption with the signs that render it.
type Segment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
	Signs []Sign  `json:"signs"`
}

func (s Segment) Validate() error {
	if s.Start < 0 || s.End < 0 {
		return errors.New("segment times must be non-negative")
	}
	if s.Signs == nil {
		return errors.New("segment signs must be an array")
	}
	for _, sign := range s.Signs {
		if err := sign.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// TrackError is why a sign track could not be built.
type TrackError string

const (
	ErrNoCaptions       TrackError = "NO_CAPTIONS"
	ErrVideoUnavailable TrackError = "VIDEO_UNAVAILABLE"
	ErrLiveNotSupported TrackError = "LIVE_NOT_SUPPORTED"
	ErrVideoTooLong     TrackError = "VIDEO_TOO_LONG"
	ErrGlossFailed      TrackError = "GLOSS_FAILED"
	ErrInternal         TrackError = "INTERNAL"
)

const (
	SourceYouTube = "youtube-captions"
	SourceManual  = "manual"

	StatusProcessing = "processing"
	StatusReady      = "ready"
	StatusError      = "error"
)

// SignTrack is the sign track for one video.
type SignTrack struct {
	VideoID  string     `json:"videoId"`
	Lang     SignLang   `json:"lang"`
	Source   string     `json:"source"`
	Status   string     `json:"status"`
	Progress *float64   `json:"progress,omitempty"`
	Error    TrackError `json:"error,omitempty"`
	Segments []Segment  `json:"segments"`
}

func (t SignTrack) Validate() error {
	if t.VideoID == "" {
		return errors.New("videoId must not be empty")
	}
	if _, ok := ParseSignLang(string(t.Lang)); !ok {
		return errors.New("lang must be ASL or ISL")
	}
	if t.Source != SourceYouTube && t.Source != SourceManual {
		return fmt.Errorf("unknown source %q", t.Source)
	}
	if t.Status != StatusProcessing && t.Status != StatusReady && t.Status != StatusError {
		return fmt.Errorf("unknown status %q", t.Status)
	}
	if t.Progress != nil && (*t.Progress < 0 || *t.Progress > 1) {
		return errors.New("progress must be between 0 and 1")
	}
	switch t.Error {
	case "", ErrNoCaptions, ErrVideoUnavailable, ErrLiveNotSupported, ErrVideoTooLong, ErrGlossFailed, ErrInternal:
	default:
		return fmt.Errorf("unknown error code %q", t.Error)
	}
	if t.Segments == nil {
		return errors.New("segments must be an array")
	}
	for _, s := range t.Segments {
		if err := s.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Float returns a pointer to f, for the optional progress field.
func Float(f float64) *float64 { return &f }

// Term is one piece of jargon and what it means.
type Term struct {
	Term    string `json:"term"`
	Meaning string `json:"meaning"`
}

// VideoContext is background about a video, found with Exa.
type VideoContext struct {
	Topic string   `json:"topic"`
	Names []string `json:"names"`
	Terms []Term   `json:"terms"`
}

// DiscoverResult is one item of GET /api/discover.
type DiscoverResult struct {
	VideoID   string `json:"videoId"`
	Title     string `json:"title"`
	URL       string `json:"url"`
	Snippet   string `json:"snippet"`
	Thumbnail string `json:"thumbnail"`
}

func (d DiscoverResult) Validate() error {
	if d.VideoID == "" {
		return errors.New("videoId must not be empty")
	}
	if !isURL(d.URL) || !isURL(d.Thumbnail) {
		return errors.New("url and thumbnail must be URLs")
	}
	return nil
}

// SignReference is one item of GET /api/sign-reference.
type SignReference struct {
	Title     string `json:"title"`
	URL       string `json:"url"`
	Source    string `json:"source"`
	Highlight string `json:"highlight,omitempty"`
}

func (s SignReference) Validate() error {
	if !isURL(s.URL) {
		return errors.New("url must be a URL")
	}
	return nil
}

// Health is the GET /api/health response.
type Health struct {
	OK       bool `json:"ok"`
	Cerebras bool `json:"cerebras"`
	Exa      bool `json:"exa"`
}

// APIError is the body of every non-2xx response.
type APIError struct {
	Error   string `json:"error"`
	Message string `json:"message,omitempty"`
}

func isURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme != "" && u.Host != ""
}
