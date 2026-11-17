package gloss

import (
	"context"
	"testing"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/testutil"
)

type stringCase struct {
	In  string
	Out any
}

func (c *stringCase) UnmarshalJSON(b []byte) error { return unmarshalPair(b, &c.In, &c.Out) }

func TestParityWithOriginalWordRules(t *testing.T) {
	p := testutil.LoadParity(t)
	var dictionary []string
	p.Section(t, "dictionary", &dictionary)
	dict := map[string]bool{}
	for _, d := range dictionary {
		dict[d] = true
	}

	for _, section := range []struct {
		name string
		fn   func(string) any
	}{
		{"glossClean", func(s string) any { return CleanText(s) }},
		{"words", func(s string) any { return Words(s) }},
		{"fallback", func(s string) any { return FallbackTokens(s) }},
		{"fallbackNormalized", func(s string) any { return NormalizeTokens(FallbackTokens(CleanText(s)), dict) }},
	} {
		var cases []stringCase
		p.Section(t, section.name, &cases)
		for _, c := range cases {
			testutil.JSONClose(t, section.name+"("+c.In+")", c.Out, section.fn(c.In))
		}
	}

	var normalize [][2][]string
	p.Section(t, "normalize", &normalize)
	for _, c := range normalize {
		testutil.JSONClose(t, "normalize", c[1], NormalizeTokens(c[0], dict))
	}
}

func TestParityTiming(t *testing.T) {
	var cases []struct {
		Captions []contract.Caption `json:"captions"`
		Tokens   [][]string         `json:"tokens"`
		Segments any                `json:"segments"`
		Summary  any                `json:"summary"`
	}
	testutil.LoadParity(t).Section(t, "timeSigns", &cases)
	for i, c := range cases {
		segments := TimeSigns(c.Captions, c.Tokens)
		testutil.JSONClose(t, "timeSigns case "+string(rune('0'+i)), c.Segments, segments)
		testutil.JSONClose(t, "timingSummary case "+string(rune('0'+i)), c.Summary, TimingSummary(c.Tokens, segments))
	}
}

func TestParityPrompt(t *testing.T) {
	var cases []struct {
		Dictionary []string               `json:"dictionary"`
		Context    *contract.VideoContext `json:"context"`
		Prompt     string                 `json:"prompt"`
	}
	testutil.LoadParity(t).Section(t, "prompts", &cases)
	for _, c := range cases {
		if got := SystemPrompt(c.Dictionary, c.Context); got != c.Prompt {
			t.Errorf("prompt differs from the original:\nwant %q\n got %q", c.Prompt, got)
		}
	}
}

// With no provider, a whole track is the rule-based fallback plus timing: it must match the
// original byte for byte (within float tolerance).
func TestParityFallbackTracks(t *testing.T) {
	p := testutil.LoadParity(t)
	var dictionary []string
	p.Section(t, "dictionary", &dictionary)
	var tracks []struct {
		Captions []contract.Caption `json:"captions"`
		Prepared any                `json:"prepared"`
		Segments any                `json:"segments"`
	}
	p.Section(t, "tracks", &tracks)
	tr := &Translator{Log: func(string, ...any) {}}
	for i, c := range tracks {
		testutil.JSONClose(t, "prepareCaptions", c.Prepared, PrepareCaptions(c.Captions))
		got, err := tr.Translate(context.Background(), c.Captions, Options{Lang: contract.ASL, Dictionary: dictionary})
		if err != nil {
			t.Fatalf("track %d: %v", i, err)
		}
		testutil.JSONClose(t, "fallback track", c.Segments, got)
	}
}
