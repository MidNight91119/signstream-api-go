package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/gloss"
	"github.com/MidNight91119/signstream-api-go/internal/youtube"
)

func deps(t *testing.T) (*Deps, *int, *int) {
	exaCalls, glossCalls := 0, 0
	d := &Deps{
		MaxVideoSeconds: 900,
		BatchSize:       2,
		Dictionary:      func(contract.SignLang) []string { return []string{"HELLO"} },
		GetTranscript: func(context.Context, string) (youtube.Transcript, error) {
			return youtube.Transcript{Title: "Volcanoes", DurationSec: 180, Captions: []contract.Caption{
				{Start: 0, End: 2, Text: "Hello my name is Bob"}, {Start: 2, End: 4, Text: "x"}, {Start: 4, End: 6, Text: "y"},
			}}, nil
		},
		GetContext: func(context.Context, string, string, string) *contract.VideoContext {
			exaCalls++
			return &contract.VideoContext{Topic: "Volcanoes"}
		},
		TextToSigns: func(_ context.Context, caps []contract.Caption, opts gloss.Options) ([]contract.Segment, error) {
			glossCalls++
			if opts.Context == nil || opts.Context.Topic != "Volcanoes" {
				t.Error("context not passed to the gloss")
			}
			out := []contract.Segment{}
			for _, c := range caps {
				out = append(out, contract.Segment{Start: c.Start, End: c.End, Text: c.Text, Signs: []contract.Sign{{Gloss: "FS:BOB", Start: c.Start, Duration: 0.4}}})
			}
			return out, nil
		},
	}
	return d, &exaCalls, &glossCalls
}

func TestBuildReadyTrackWithRisingProgress(t *testing.T) {
	d, _, glossCalls := deps(t)
	var progress []float64
	track, m := Build(context.Background(), "v", contract.ASL, *d, func(p float64, _ []contract.Segment) { progress = append(progress, p) }, "")
	if track.Status != "ready" || len(track.Segments) != 3 || *glossCalls != 2 || track.Source != contract.SourceYouTube {
		t.Fatalf("track %+v gloss calls %d", track, *glossCalls)
	}
	for i := 1; i < len(progress); i++ {
		if progress[i] <= progress[i-1] {
			t.Fatalf("progress not rising: %v", progress)
		}
	}
	if progress[len(progress)-1] != 1 || m.Fingerspelled != 1 || !m.Context {
		t.Fatalf("progress %v metrics %+v", progress, m)
	}
}

func TestErrors(t *testing.T) {
	d, exaCalls, glossCalls := deps(t)
	long := *d
	long.MaxVideoSeconds = 60
	if track, _ := Build(context.Background(), "v", contract.ASL, long, nil, ""); track.Error != contract.ErrVideoTooLong || *exaCalls != 0 || *glossCalls != 0 {
		t.Fatalf("too long: %+v", track)
	}
	noCaps := *d
	noCaps.GetTranscript = func(context.Context, string) (youtube.Transcript, error) {
		return youtube.Transcript{}, &youtube.Error{Code: contract.ErrNoCaptions}
	}
	if track, _ := Build(context.Background(), "v", contract.ASL, noCaps, nil, ""); track.Error != contract.ErrNoCaptions || len(track.Segments) != 0 || track.Segments == nil {
		t.Fatalf("no captions: %+v", track)
	}
	failing := *d
	failing.TextToSigns = func(context.Context, []contract.Caption, gloss.Options) ([]contract.Segment, error) {
		return nil, errors.New("x")
	}
	if track, _ := Build(context.Background(), "v", contract.ASL, failing, nil, ""); track.Error != contract.ErrGlossFailed {
		t.Fatalf("gloss failure: %+v", track)
	}
	unknown := *d
	unknown.GetTranscript = func(context.Context, string) (youtube.Transcript, error) {
		return youtube.Transcript{}, errors.New("?")
	}
	if track, _ := Build(context.Background(), "v", contract.ASL, unknown, nil, ""); track.Error != contract.ErrInternal {
		t.Fatalf("unknown: %+v", track)
	}
	panicking := *d
	panicking.GetContext = func(context.Context, string, string, string) *contract.VideoContext { panic("boom") }
	if track, _ := Build(context.Background(), "v", contract.ASL, panicking, nil, ""); track.Error != contract.ErrInternal {
		t.Fatalf("panic: %+v", track)
	}
}

func TestContextIsOptional(t *testing.T) {
	d, _, _ := deps(t)
	d.GetContext = func(context.Context, string, string, string) *contract.VideoContext { return nil }
	d.TextToSigns = func(_ context.Context, caps []contract.Caption, _ gloss.Options) ([]contract.Segment, error) {
		return []contract.Segment{}, nil
	}
	if track, m := Build(context.Background(), "v", contract.ASL, *d, nil, ""); track.Status != "ready" || m.Context {
		t.Fatalf("%+v %+v", track, m)
	}
}

func TestFormatMetricsHasNoCaptionText(t *testing.T) {
	d, _, _ := deps(t)
	_, m := Build(context.Background(), "abcdefghijk", contract.ASL, *d, nil, "")
	line := FormatMetrics(m)
	if strings.Contains(line, "Bob") || !strings.HasPrefix(line, "job abcdefghijk:ASL status=ready captions=3 signs=3 fs=100% context=yes") {
		t.Fatalf("line %q", line)
	}
}

func TestClipOverlaps(t *testing.T) {
	// B would end 0.02s after it starts once C begins, so it is dropped; A is shortened to C's
	// start; C is cut at the boundary (the first caption not glossed yet).
	segs := []contract.Segment{
		{Signs: []contract.Sign{{Gloss: "A", Start: 0, Duration: 1}, {Gloss: "B", Start: 0.5, Duration: 1}}},
		{Signs: []contract.Sign{{Gloss: "C", Start: 0.52, Duration: 1.6}}},
	}
	original := segs[0].Signs
	ClipOverlaps(segs, 2)
	got := segs[0].Signs
	if len(got) != 1 || got[0].Gloss != "A" || got[0].Duration != 0.52 || segs[1].Signs[0].Duration != 1.48 {
		t.Fatalf("got %+v %+v", got, segs[1].Signs)
	}
	if len(original) != 2 || original[1].Duration != 1 {
		t.Fatal("ClipOverlaps changed an earlier snapshot's signs")
	}
	clean := []contract.Segment{{Signs: []contract.Sign{{Gloss: "A", Start: 0, Duration: 1}}}}
	before := &clean[0].Signs[0]
	ClipOverlaps(clean, 5)
	if &clean[0].Signs[0] != before {
		t.Fatal("a clean track was rewritten")
	}
}
