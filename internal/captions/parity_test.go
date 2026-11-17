package captions

import (
	"encoding/json"
	"testing"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/testutil"
)

func TestParityWithOriginal(t *testing.T) {
	p := testutil.LoadParity(t)

	var clean [][2]string
	p.Section(t, "cleanCaption", &clean)
	for _, c := range clean {
		if got := CleanText(c[0]); got != c[1] {
			t.Errorf("CleanText(%q) = %q, want %q", c[0], got, c[1])
		}
	}

	var norm [][2]json.RawMessage
	p.Section(t, "normalizeCaptions", &norm)
	for _, c := range norm {
		var in []contract.Caption
		var want any
		json.Unmarshal(c[0], &in)
		json.Unmarshal(c[1], &want)
		testutil.JSONClose(t, "Normalize("+string(c[0])+")", want, Normalize(in, Options{}))
	}

	var vtts [][2]json.RawMessage
	p.Section(t, "parseVtt", &vtts)
	for _, c := range vtts {
		var in string
		var want any
		json.Unmarshal(c[0], &in)
		json.Unmarshal(c[1], &want)
		got, err := ParseVTT(in)
		if err != nil {
			t.Fatalf("ParseVTT(%q): %v", in, err)
		}
		testutil.JSONClose(t, "ParseVTT", want, got)
	}

	var tracks []struct {
		Segments []contract.Segment `json:"segments"`
		VTT      string             `json:"vtt"`
	}
	p.Section(t, "tracks", &tracks)
	for _, tr := range tracks {
		if got := ToVTT(tr.Segments); got != tr.VTT {
			t.Errorf("ToVTT differs:\nwant %q\n got %q", tr.VTT, got)
		}
	}
}
