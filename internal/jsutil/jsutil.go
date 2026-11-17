// Package jsutil holds small helpers that reproduce JavaScript string and number behaviour.
//
// The original API is TypeScript. Where its output depends on JS semantics (UTF-16 string
// length, which characters count as whitespace, how Math.round breaks ties) the Go port uses
// these helpers so both servers return the same bytes for the same input.
package jsutil

import (
	"math"
	"regexp"
	"strings"
	"unicode/utf16"
)

// Space is a regexp character class body matching what JavaScript's \s matches.
// Go's \s is ASCII only, so captions containing a no-break space would otherwise differ.
const Space = `\s\x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`

var (
	spaces    = regexp.MustCompile(`[` + Space + `]+`)
	trimLeft  = regexp.MustCompile(`^[` + Space + `]+`)
	trimRight = regexp.MustCompile(`[` + Space + `]+$`)
)

// Trim is String.prototype.trim.
func Trim(s string) string {
	return trimRight.ReplaceAllString(trimLeft.ReplaceAllString(s, ""), "")
}

// TrimEnd is String.prototype.trimEnd.
func TrimEnd(s string) string { return trimRight.ReplaceAllString(s, "") }

// CollapseSpaces is s.replace(/\s+/g, " ").
func CollapseSpaces(s string) string { return spaces.ReplaceAllString(s, " ") }

// Fields is s.split(/\s+/).filter(Boolean).
func Fields(s string) []string {
	out := []string{}
	for _, p := range spaces.Split(s, -1) {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Len is String.prototype.length: the number of UTF-16 code units.
func Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// Slice is s.slice(from, to) for non-negative indices, counted in UTF-16 code units.
func Slice(s string, from, to int) string {
	u := utf16.Encode([]rune(s))
	if to > len(u) {
		to = len(u)
	}
	if from > to {
		from = to
	}
	return string(utf16.Decode(u[from:to]))
}

// Round is Math.round: ties go towards positive infinity.
func Round(x float64) float64 { return math.Floor(x + 0.5) }

// Upper is toUpperCase for the text this service handles.
func Upper(s string) string { return strings.ToUpper(s) }
