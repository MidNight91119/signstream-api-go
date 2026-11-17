package pipeline

import (
	"context"
	"testing"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/gloss"
	"github.com/MidNight91119/signstream-api-go/internal/testutil"
	"github.com/MidNight91119/signstream-api-go/internal/youtube"
)

// Glossing in batches of two captions (with the look-ahead cue and ClipOverlaps) must give the
// same track as the original pipeline did.
func TestParityBatchedTracks(t *testing.T) {
	p := testutil.LoadParity(t)
	var dictionary []string
	p.Section(t, "dictionary", &dictionary)
	var cases []struct {
		Captions []contract.Caption `json:"captions"`
		Track    any                `json:"track"`
	}
	p.Section(t, "batched", &cases)
	tr := &gloss.Translator{Log: func(string, ...any) {}}
	for i, c := range cases {
		track, _ := Build(context.Background(), "abcdefghijk", contract.ASL, Deps{
			GetTranscript: func(context.Context, string) (youtube.Transcript, error) {
				return youtube.Transcript{VideoID: "abcdefghijk", Title: "t", DurationSec: 60, Captions: c.Captions}, nil
			},
			GetContext:      func(context.Context, string, string, string) *contract.VideoContext { return nil },
			TextToSigns:     tr.Translate,
			Dictionary:      func(contract.SignLang) []string { return dictionary },
			MaxVideoSeconds: 900,
			BatchSize:       2,
		}, nil, "")
		if track.Status != contract.StatusReady {
			t.Fatalf("case %d: status %s (%s)", i, track.Status, track.Error)
		}
		testutil.JSONClose(t, "batched track", c.Track, track)
	}
}
