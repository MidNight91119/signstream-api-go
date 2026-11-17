// Package captions parses and cleans captions: YouTube json3, WebVTT, and normalisation into
// sorted, non-overlapping cues of a sensible length for glossing.
package captions

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/jsutil"
)

var entities = map[string]string{"amp": "&", "lt": "<", "gt": ">", "quot": `"`, "apos": "'", "nbsp": " ", "#39": "'"}

var entityRe = regexp.MustCompile(`(?i)&(#x[0-9a-f]+|#\d+|[a-z]+);`)

// DecodeEntities decodes the HTML entities YouTube leaves in caption text.
func DecodeEntities(s string) string {
	return entityRe.ReplaceAllStringFunc(s, func(m string) string {
		k := strings.ToLower(m[1 : len(m)-1])
		if v, ok := entities[k]; ok {
			return v
		}
		if strings.HasPrefix(k, "#x") {
			if n, err := strconv.ParseInt(k[2:], 16, 32); err == nil {
				return string(rune(n))
			}
			return m
		}
		if strings.HasPrefix(k, "#") {
			if n, err := strconv.ParseInt(k[1:], 10, 32); err == nil {
				return string(rune(n))
			}
		}
		return m
	})
}

var (
	tagRe        = regexp.MustCompile(`<[^>]+>`)
	annotationRe = regexp.MustCompile(`(?i)\[[^\]]*\]|\([^)]*(music|applause|laughter|laughs)[^)]*\)`)
	speakerRe    = regexp.MustCompile(`(?m)^[` + jsutil.Space + `]*(>>|-)[` + jsutil.Space + `]*`)
)

// CleanText decodes entities and strips tags like <c> and [Music], speaker arrows and extra spaces.
func CleanText(raw string) string {
	s := DecodeEntities(raw)
	s = tagRe.ReplaceAllString(s, " ")
	s = annotationRe.ReplaceAllString(s, " ")
	s = speakerRe.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "♪", " ")
	return jsutil.Trim(jsutil.CollapseSpaces(s))
}

// ParseJSON3 reads YouTube timedtext in fmt=json3. Unexpected input gives no captions.
func ParseJSON3(raw []byte) []contract.Caption {
	var doc struct {
		Events []struct {
			TStartMs    *float64 `json:"tStartMs"`
			DDurationMs float64  `json:"dDurationMs"`
			Segs        []struct {
				UTF8 string `json:"utf8"`
			} `json:"segs"`
		} `json:"events"`
	}
	out := []contract.Caption{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return out
	}
	for _, ev := range doc.Events {
		if len(ev.Segs) == 0 || ev.TStartMs == nil {
			continue
		}
		var text strings.Builder
		for _, s := range ev.Segs {
			text.WriteString(s.UTF8)
		}
		if jsutil.Trim(text.String()) == "" {
			continue
		}
		start := *ev.TStartMs / 1000
		out = append(out, contract.Caption{Start: start, End: start + ev.DDurationMs/1000, Text: text.String()})
	}
	return out
}

func vttTime(t string) (float64, error) {
	total := 0.0
	for _, part := range strings.Split(strings.Replace(jsutil.Trim(t), ",", ".", 1), ":") {
		part = strings.TrimSpace(part)
		n := 0.0 // an empty part counts as zero, as it does in the original parser
		if part != "" {
			var err error
			if n, err = strconv.ParseFloat(part, 64); err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
				return 0, fmt.Errorf("Bad VTT timestamp: %s", t)
			}
		}
		total = total*60 + n
	}
	return total, nil
}

var (
	newlineRe  = regexp.MustCompile(`\r\n?`)
	blankRunRe = regexp.MustCompile(`\n{2,}`)
)

// ParseVTT is a minimal WebVTT parser: cue timings and text. NOTE/STYLE/REGION blocks and cue
// settings are ignored.
func ParseVTT(vtt string) ([]contract.Caption, error) {
	text := newlineRe.ReplaceAllString(strings.TrimPrefix(vtt, "\xef\xbb\xbf"), "\n")
	if !strings.HasPrefix(text, "WEBVTT") {
		return nil, errors.New("Not a WebVTT file (missing WEBVTT header)")
	}
	out := []contract.Caption{}
	for _, block := range blankRunRe.Split(text, -1) {
		var lines []string
		for _, l := range strings.Split(block, "\n") {
			if l != "" {
				lines = append(lines, l)
			}
		}
		i := -1
		for k, l := range lines {
			if strings.Contains(l, "-->") {
				i = k
				break
			}
		}
		if i == -1 {
			continue
		}
		parts := strings.Split(lines[i], "-->")
		toFields := jsutil.Fields(parts[1])
		cueText := strings.Join(lines[i+1:], " ")
		if jsutil.Trim(cueText) == "" {
			continue
		}
		to := ""
		if len(toFields) > 0 {
			to = toFields[0]
		}
		start, err := vttTime(parts[0])
		if err != nil {
			return nil, err
		}
		end, err := vttTime(to)
		if err != nil {
			return nil, err
		}
		out = append(out, contract.Caption{Start: start, End: end, Text: cueText})
	}
	return out, nil
}

func vttStamp(sec float64) string {
	ms := int64(jsutil.Round(math.Max(0, sec) * 1000))
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3_600_000, ms/60_000%60, ms/1000%60, ms%1000)
}

// ToVTT exports a sign track's gloss as a WebVTT subtitle track for learners: one cue per
// segment, fingerspelling shown as fs-WORD, empty segments skipped.
func ToVTT(segments []contract.Segment) string {
	lines := []string{"WEBVTT", ""}
	for _, s := range segments {
		if len(s.Signs) == 0 || !(s.End > s.Start) {
			continue
		}
		glosses := make([]string, len(s.Signs))
		for i, g := range s.Signs {
			if rest, ok := strings.CutPrefix(g.Gloss, "FS:"); ok {
				glosses[i] = "fs-" + rest
			} else {
				glosses[i] = g.Gloss
			}
		}
		lines = append(lines, vttStamp(s.Start)+" --> "+vttStamp(s.End)+"\n"+strings.Join(glosses, " "), "")
	}
	return strings.Join(lines, "\n")
}

// Options tunes Normalize. Zero values use the defaults (1s and 8s).
type Options struct {
	// MinDuration: cues shorter than this (seconds) are merged into the next one.
	MinDuration float64
	// MaxDuration: cues longer than this (seconds) are split.
	MaxDuration float64
}

func round3(n float64) float64 { return jsutil.Round(n*1000) / 1000 }

var clauseRe = regexp.MustCompile(`[^.!?;,]+[.!?;,]*`)

// splitLong splits one long cue at punctuation (or word boundaries), sharing time by text length.
func splitLong(c contract.Caption, maxDuration float64) []contract.Caption {
	dur := c.End - c.Start
	if dur <= maxDuration {
		return []contract.Caption{c}
	}
	pieces := int(math.Ceil(dur / maxDuration))
	var parts []string
	for _, p := range clauseRe.FindAllString(c.Text, -1) {
		if p = jsutil.Trim(p); p != "" {
			parts = append(parts, p)
		}
	}
	if len(clauseRe.FindAllString(c.Text, -1)) == 0 {
		parts = []string{c.Text}
	}
	if len(parts) < pieces {
		words := strings.Split(c.Text, " ")
		per := int(math.Ceil(float64(len(words)) / float64(pieces)))
		parts = nil
		for k := 0; k*per < len(words); k++ {
			parts = append(parts, strings.Join(words[k*per:min((k+1)*per, len(words))], " "))
		}
	} else {
		// Group clauses into `pieces` roughly equal chunks.
		target := float64(jsutil.Len(c.Text)) / float64(pieces)
		var grouped []string
		cur := ""
		for _, p := range parts {
			if cur != "" && float64(jsutil.Len(cur+" "+p)) > target*1.15 {
				grouped = append(grouped, cur)
				cur = p
			} else if cur != "" {
				cur = cur + " " + p
			} else {
				cur = p
			}
		}
		if cur != "" {
			grouped = append(grouped, cur)
		}
		parts = grouped
	}
	total := 0
	for _, p := range parts {
		total += jsutil.Len(p)
	}
	if total == 0 {
		total = 1
	}
	t := c.Start
	out := make([]contract.Caption, len(parts))
	for k, p := range parts {
		end := c.End
		if k != len(parts)-1 {
			end = t + dur*float64(jsutil.Len(p))/float64(total)
		}
		out[k] = contract.Caption{Start: round3(t), End: round3(end), Text: p}
		t = end
	}
	return out
}

// Normalize cleans text, drops empty cues, sorts, removes overlaps (rolling auto-captions
// overlap), merges cues shorter than about 1s into their neighbour, and splits cues longer
// than about 8s.
func Normalize(cues []contract.Caption, opts Options) []contract.Caption {
	minDuration, maxDuration := opts.MinDuration, opts.MaxDuration
	if minDuration == 0 {
		minDuration = 1
	}
	if maxDuration == 0 {
		maxDuration = 8
	}

	cleaned := make([]contract.Caption, 0, len(cues))
	for _, c := range cues {
		text := CleanText(c.Text)
		if text == "" {
			continue
		}
		cleaned = append(cleaned, contract.Caption{Start: c.Start, End: math.Max(c.End, c.Start), Text: text})
	}
	sort.SliceStable(cleaned, func(i, j int) bool { return cleaned[i].Start < cleaned[j].Start })

	for i := 0; i+1 < len(cleaned); i++ {
		if cleaned[i].End > cleaned[i+1].Start {
			cleaned[i].End = cleaned[i+1].Start
		}
	}

	merged := []contract.Caption{}
	var pending *contract.Caption
	for _, c := range cleaned {
		c := c
		if pending != nil {
			if c.Start-pending.End < 0.75 {
				pending = &contract.Caption{Start: pending.Start, End: c.End, Text: pending.Text + " " + c.Text}
			} else {
				merged = append(merged, *pending)
				pending = &c
			}
		} else {
			pending = &c
		}
		if pending.End-pending.Start >= minDuration {
			merged = append(merged, *pending)
			pending = nil
		}
	}
	if pending != nil {
		if n := len(merged); n > 0 && pending.Start-merged[n-1].End < 0.75 {
			last := merged[n-1]
			merged[n-1] = contract.Caption{Start: last.Start, End: pending.End, Text: last.Text + " " + pending.Text}
		} else {
			merged = append(merged, *pending)
		}
	}

	out := []contract.Caption{}
	for _, c := range merged {
		out = append(out, splitLong(c, maxDuration)...)
	}
	return out
}
