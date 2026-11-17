package exa

import (
	"testing"

	"github.com/MidNight91119/signstream-api-go/internal/testutil"
)

func TestParityWithOriginal(t *testing.T) {
	p := testutil.LoadParity(t)
	var excerpts [][2]string
	p.Section(t, "excerpt", &excerpts)
	for _, c := range excerpts {
		if got := Excerpt(c[0], 280); got != c[1] {
			t.Errorf("Excerpt(%.40q…) = %q, want %q", c[0], got, c[1])
		}
	}
	var ids [][2]string
	p.Section(t, "youtubeWatchId", &ids)
	for _, c := range ids {
		got, ok := YouTubeWatchID(c[0])
		if !ok {
			got = ""
		}
		if got != c[1] {
			t.Errorf("YouTubeWatchID(%q) = %q, want %q", c[0], got, c[1])
		}
	}
}
