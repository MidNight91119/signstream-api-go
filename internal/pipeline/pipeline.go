// Package pipeline builds a sign track for one video: captions, then Exa context, then gloss,
// reporting progress along the way. Every dependency is injected, so tests run without
// YouTube, Exa or Cerebras.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/gloss"
	"github.com/MidNight91119/signstream-api-go/internal/jsutil"
	"github.com/MidNight91119/signstream-api-go/internal/youtube"
)

// Deps are the steps of the pipeline.
type Deps struct {
	GetTranscript func(ctx context.Context, videoID string) (youtube.Transcript, error)
	// GetContext returns nil when there is no background for the video.
	GetContext  func(ctx context.Context, videoID, title, description string) *contract.VideoContext
	TextToSigns func(ctx context.Context, captions []contract.Caption, opts gloss.Options) ([]contract.Segment, error)
	Dictionary  func(lang contract.SignLang) []string
	// MaxVideoSeconds is the longest video that is glossed.
	MaxVideoSeconds float64
	// BatchSize is the number of captions per gloss call (default 40). Progress is reported
	// after each batch.
	BatchSize int
	Now       func() time.Time
}

// Metrics describes one finished job. It holds counts and timings only: no caption text, no keys.
type Metrics struct {
	VideoID  string
	Lang     contract.SignLang
	Status   string
	Error    contract.TrackError
	Captions int
	Signs    int
	// Fingerspelled is the share of signs that are fingerspelled (FS:...), from 0 to 1.
	Fingerspelled float64
	ExaMs         int64
	GlossMs       int64
	TotalMs       int64
	Context       bool
}

// Error is a pipeline failure with the code reported on the track.
type Error struct {
	Code    contract.TrackError
	Message string
}

func (e *Error) Error() string { return e.Message }

// ErrorCode maps any error to the code reported on the track.
func ErrorCode(err error) contract.TrackError {
	var terr *youtube.Error
	if errors.As(err, &terr) {
		return terr.Code
	}
	var perr *Error
	if errors.As(err, &perr) {
		return perr.Code
	}
	return contract.ErrInternal
}

// Progress receives the progress (0 to 1) and, once glossing has started, the segments
// glossed so far, so the avatar can start before the whole video is done.
type Progress func(progress float64, segments []contract.Segment)

// Build runs the pipeline. It never returns an error: failures become an error track.
func Build(ctx context.Context, videoID string, lang contract.SignLang, deps Deps, onProgress Progress, source string) (track contract.SignTrack, metrics Metrics) {
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	if onProgress == nil {
		onProgress = func(float64, []contract.Segment) {}
	}
	if source == "" {
		source = contract.SourceYouTube
	}
	t0 := now()
	metrics = Metrics{VideoID: videoID, Lang: lang, Status: contract.StatusProcessing}

	failed := func(err error) (contract.SignTrack, Metrics) {
		code := ErrorCode(err)
		metrics.Status = contract.StatusError
		metrics.Error = code
		metrics.TotalMs = now().Sub(t0).Milliseconds()
		return contract.SignTrack{VideoID: videoID, Lang: lang, Source: source, Status: contract.StatusError, Error: code, Segments: []contract.Segment{}}, metrics
	}
	// A panic in one job must not take the server down; it becomes an INTERNAL error track.
	defer func() {
		if r := recover(); r != nil {
			track, metrics = failed(fmt.Errorf("panic: %v", r))
		}
	}()

	transcript, err := deps.GetTranscript(ctx, videoID)
	if err != nil {
		return failed(err)
	}
	if transcript.DurationSec > deps.MaxVideoSeconds {
		return failed(&Error{contract.ErrVideoTooLong, fmt.Sprintf("Videos longer than %.0f minutes are not supported yet", jsutil.Round(deps.MaxVideoSeconds/60))})
	}
	metrics.Captions = len(transcript.Captions)
	onProgress(0.15, nil)

	tExa := now()
	videoContext := deps.GetContext(ctx, videoID, transcript.Title, transcript.Description)
	metrics.ExaMs = now().Sub(tExa).Milliseconds()
	metrics.Context = videoContext != nil
	onProgress(0.25, nil)

	tGloss := now()
	batchSize := deps.BatchSize
	if batchSize <= 0 {
		batchSize = 40
	}
	dictionary := deps.Dictionary(lang)
	segments := []contract.Segment{}
	captions := transcript.Captions
	for i := 0; i < len(captions); i += batchSize {
		batch := captions[i:min(i+batchSize, len(captions))]
		var next *contract.Caption
		input := batch
		if i+batchSize < len(captions) {
			next = &captions[i+batchSize]
			// The translator times each slice on its own; an empty look-ahead cue lets it time the
			// slice's last caption against the real next caption, exactly as in a whole-track call.
			input = append(append([]contract.Caption{}, batch...), contract.Caption{Start: next.Start, End: next.Start, Text: ""})
		}
		glossed, err := deps.TextToSigns(ctx, input, gloss.Options{Lang: lang, Dictionary: dictionary, Context: videoContext})
		if err != nil {
			return failed(&Error{contract.ErrGlossFailed, "Gloss failed: " + err.Error()})
		}
		if n := len(glossed); next != nil && n > 0 && glossed[n-1].Text == "" && glossed[n-1].Start == next.Start {
			glossed = glossed[:n-1]
		}
		segments = append(segments, glossed...)
		boundary := math.Inf(1)
		if next != nil {
			boundary = next.Start
		}
		ClipOverlaps(segments, boundary)
		done := math.Min(1, float64(i+len(batch))/float64(len(captions)))
		onProgress(0.25+0.75*done, append([]contract.Segment{}, segments...))
	}
	metrics.GlossMs = now().Sub(tGloss).Milliseconds()

	fingerspelled := 0
	for _, s := range segments {
		metrics.Signs += len(s.Signs)
		for _, sign := range s.Signs {
			if strings.HasPrefix(sign.Gloss, "FS:") {
				fingerspelled++
			}
		}
	}
	if metrics.Signs > 0 {
		metrics.Fingerspelled = float64(fingerspelled) / float64(metrics.Signs)
	}
	metrics.Status = contract.StatusReady
	metrics.TotalMs = now().Sub(t0).Milliseconds()
	return contract.SignTrack{VideoID: videoID, Lang: lang, Source: source, Status: contract.StatusReady, Progress: contract.Float(1), Segments: segments}, metrics
}

// ClipOverlaps is the safety net for batch boundaries and overlapping source captions: no sign
// may run into the next sign, and none may pass boundary (the start of the first caption not
// glossed yet, or +Inf), so a partial snapshot never shows a sign the final track would cut.
// Signs left with no time are dropped. It rewrites segments in place without touching the
// sign slices of earlier snapshots.
func ClipOverlaps(segments []contract.Segment, boundary float64) []contract.Segment {
	const minDuration = 0.05
	nextStart := boundary
	for s := len(segments) - 1; s >= 0; s-- {
		seg := segments[s]
		kept := make([]contract.Sign, 0, len(seg.Signs))
		changed := false
		for k := len(seg.Signs) - 1; k >= 0; k-- {
			sign := seg.Signs[k]
			end := math.Min(sign.Start+sign.Duration, nextStart)
			if end-sign.Start < minDuration {
				changed = true
				continue
			}
			if end != sign.Start+sign.Duration {
				sign.Duration = end - sign.Start
				changed = true
			}
			kept = append(kept, sign)
			nextStart = sign.Start
		}
		if changed {
			for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
				kept[i], kept[j] = kept[j], kept[i]
			}
			seg.Signs = kept
			segments[s] = seg
		}
	}
	return segments
}

// FormatMetrics is the one log line per job.
func FormatMetrics(m Metrics) string {
	status := "status=" + m.Status
	if m.Error != "" {
		status += "(" + string(m.Error) + ")"
	}
	context := "no"
	if m.Context {
		context = "yes"
	}
	return strings.Join([]string{
		fmt.Sprintf("job %s:%s", m.VideoID, m.Lang),
		status,
		fmt.Sprintf("captions=%d", m.Captions),
		fmt.Sprintf("signs=%d", m.Signs),
		fmt.Sprintf("fs=%.0f%%", jsutil.Round(m.Fingerspelled*100)),
		"context=" + context,
		fmt.Sprintf("exa=%dms", m.ExaMs),
		fmt.Sprintf("gloss=%dms", m.GlossMs),
		fmt.Sprintf("total=%dms", m.TotalMs),
	}, " ")
}
