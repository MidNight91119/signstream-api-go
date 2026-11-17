package gloss

import (
	"math"
	"strings"
	"unicode/utf8"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
)

var (
	fillers   = toSet("I MY THAT FS:I FS:MY FS:THAT")
	negations = toSet("NOT FS:NOT")
	short     = toSet("I YOU MY")
)

const (
	minSign = 0.25
	maxSign = 1.2
	// Decimal caption timestamps accumulate tiny errors when sign durations are added.
	epsilon = 1e-8
)

// SignWeight is the relative time a sign needs: fingerspelling grows with its length, and
// short pronouns take less than a full sign.
func SignWeight(gloss string) float64 {
	if rest, ok := strings.CutPrefix(gloss, "FS:"); ok {
		return 0.35 * float64(utf8.RuneCountInString(rest))
	}
	if short[gloss] {
		return 0.6
	}
	return 1
}

// TimeSigns places each caption's glosses inside its time window.
//
// Signs share the caption window by weight, each between 0.25s and 1.2s. When a caption is too
// dense, fillers are dropped first, then trailing content (negation is kept). Signs may run up
// to 0.5s past the caption only into a real gap before the next caption.
func TimeSigns(captions []contract.Caption, tokens [][]string) []contract.Segment {
	segments := make([]contract.Segment, len(captions))
	for index, caption := range captions {
		end := caption.End
		if index+1 < len(captions) {
			end = math.Min(caption.End+0.5, captions[index+1].Start)
		}
		available := math.Max(0, end-caption.Start)
		windowEnd := math.Min(caption.End, end)
		window := math.Max(0, windowEnd-caption.Start)

		var glosses []string
		if index < len(tokens) {
			glosses = append(glosses, tokens[index]...)
		}
		for caption.Start+float64(len(glosses))*minSign > windowEnd+epsilon {
			filler := -1
			for i, g := range glosses {
				if fillers[g] {
					filler = i
					break
				}
			}
			if filler < 0 {
				break
			}
			glosses = append(glosses[:filler], glosses[filler+1:]...)
		}
		// Shortcut: trim trailing content, preserving NOT.
		for len(glosses) > 0 && caption.Start+float64(len(glosses))*minSign > end+epsilon {
			trailing := len(glosses) - 1
			for trailing >= 0 && negations[glosses[trailing]] {
				trailing--
			}
			if trailing < 0 {
				trailing = len(glosses) - 1
			}
			glosses = append(glosses[:trailing], glosses[trailing+1:]...)
		}

		segment := contract.Segment{Start: caption.Start, End: caption.End, Text: caption.Text, Signs: []contract.Sign{}}
		if window == 0 || available == 0 || len(glosses) == 0 {
			segments[index] = segment
			continue
		}

		n := float64(len(glosses))
		weights := make([]float64, len(glosses))
		weightSum := 0.0
		for i, g := range glosses {
			weights[i] = SignWeight(g)
			weightSum += weights[i]
		}
		durations := make([]float64, len(glosses))
		total := 0.0
		for i, w := range weights {
			durations[i] = math.Min(maxSign, math.Max(minSign, window*w/weightSum))
			total += durations[i]
		}
		if total > available && total > n*minSign {
			excess := total - n*minSign
			for i, d := range durations {
				durations[i] = minSign + (d-minSign)*(available-n*minSign)/excess
			}
		}
		used := 0.0
		for _, d := range durations {
			used += d
		}
		// Idle time belongs inside the caption; overflow is only used when signs need it.
		cursor := caption.Start + math.Max(0, (window-used)/2)
		for i, g := range glosses {
			start := cursor
			if start+minSign > end+epsilon {
				continue
			}
			duration := math.Max(minSign, math.Min(durations[i], end-start))
			cursor += duration
			segment.Signs = append(segment.Signs, contract.Sign{Gloss: g, Start: start, Duration: duration})
		}
		segments[index] = segment
	}
	return segments
}

// Summary counts what timing had to leave out, without caption text or names.
type Summary struct {
	DroppedFillers      int `json:"droppedFillers"`
	DroppedContent      int `json:"droppedContent"`
	DenseFingerspelling int `json:"denseFingerspelling"`
}

// TimingSummary compares the tokens that went in with the signs that came out.
func TimingSummary(tokens [][]string, segments []contract.Segment) Summary {
	var s Summary
	for index, segment := range segments {
		var before []string
		if index < len(tokens) {
			before = tokens[index]
		}
		count := func(glosses []string) int {
			n := 0
			for _, g := range glosses {
				if fillers[g] {
					n++
				}
			}
			return n
		}
		after := make([]string, len(segment.Signs))
		for i, sign := range segment.Signs {
			after[i] = sign.Gloss
			if rest, ok := strings.CutPrefix(sign.Gloss, "FS:"); ok && sign.Duration/float64(utf8.RuneCountInString(rest)) < 0.12 {
				s.DenseFingerspelling++
			}
		}
		dropped := count(before) - count(after)
		s.DroppedFillers += dropped
		s.DroppedContent += len(before) - len(segment.Signs) - dropped
	}
	return s
}
