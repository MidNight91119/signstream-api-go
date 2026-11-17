// Package youtube fetches timed English captions for a YouTube video.
package youtube

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/MidNight91119/signstream-api-go/internal/captions"
	"github.com/MidNight91119/signstream-api-go/internal/contract"
)

// Error is a transcript failure with the code the API reports for the track.
type Error struct {
	Code    contract.TrackError
	Message string
}

func (e *Error) Error() string { return e.Message }

func fail(code contract.TrackError, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// CaptionTrack is one caption track YouTube offers for a video.
type CaptionTrack struct {
	URL          string
	LanguageCode string
	// Kind is "asr" for auto-generated tracks.
	Kind string
}

// Details is what the transcript step needs to know about a video.
type Details struct {
	VideoID     string
	Title       string
	Description string
	DurationSec float64
	IsLive      bool
	Playable    bool
	Tracks      []CaptionTrack
}

// Source is where video details and caption files come from: YouTube in production, fakes in tests.
type Source interface {
	Details(ctx context.Context, videoID string) (Details, error)
	// Track returns the json3 body of a caption track.
	Track(ctx context.Context, url string) ([]byte, error)
}

// Transcript is a video's cleaned captions and the details needed to gloss them.
type Transcript struct {
	VideoID     string
	Title       string
	Description string
	DurationSec float64
	Captions    []contract.Caption
	// LanguageCode and Auto say which track was used, for logs.
	LanguageCode string
	Auto         bool
}

var videoIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

// ValidVideoID reports whether s has the shape of a YouTube video id.
func ValidVideoID(s string) bool { return videoIDRe.MatchString(s) }

// PickTrack chooses manual English first, then auto-generated English.
func PickTrack(tracks []CaptionTrack) (CaptionTrack, bool) {
	var auto *CaptionTrack
	for i, t := range tracks {
		if t.LanguageCode != "en" && !strings.HasPrefix(t.LanguageCode, "en-") {
			continue
		}
		if t.Kind != "asr" {
			return t, true
		}
		if auto == nil {
			auto = &tracks[i]
		}
	}
	if auto != nil {
		return *auto, true
	}
	return CaptionTrack{}, false
}

// GetTranscript loads a video's captions. Every failure is an *Error with a track error code.
func GetTranscript(ctx context.Context, videoID string, source Source) (Transcript, error) {
	if !ValidVideoID(videoID) {
		return Transcript{}, fail(contract.ErrVideoUnavailable, "Invalid YouTube video id: %s", videoID)
	}
	details, err := source.Details(ctx, videoID)
	if err != nil {
		return Transcript{}, fail(contract.ErrVideoUnavailable, "Could not load video %s: %v", videoID, err)
	}
	if details.IsLive {
		return Transcript{}, fail(contract.ErrLiveNotSupported, "Live streams are not supported")
	}
	if !details.Playable && len(details.Tracks) == 0 {
		return Transcript{}, fail(contract.ErrVideoUnavailable, "Video %s is unavailable", videoID)
	}
	track, ok := PickTrack(details.Tracks)
	if !ok {
		return Transcript{}, fail(contract.ErrNoCaptions, "This video has no English captions")
	}
	raw, err := source.Track(ctx, track.URL)
	if err != nil {
		if terr, ok := err.(*Error); ok {
			return Transcript{}, terr
		}
		return Transcript{}, fail(contract.ErrInternal, "Caption download failed: %v", err)
	}
	cues := captions.Normalize(captions.ParseJSON3(raw), captions.Options{})
	if len(cues) == 0 {
		return Transcript{}, fail(contract.ErrNoCaptions, "The caption track is empty")
	}
	return Transcript{
		VideoID:      videoID,
		Title:        details.Title,
		Description:  details.Description,
		DurationSec:  details.DurationSec,
		Captions:     cues,
		LanguageCode: track.LanguageCode,
		Auto:         track.Kind == "asr",
	}, nil
}
