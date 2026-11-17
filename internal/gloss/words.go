package gloss

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/jsutil"
)

// Synonyms maps English word forms to the dictionary sign that carries the same meaning.
// The table comes from the original project's gloss module.
var Synonyms = map[string]string{
	"LARGE": "BIG", "HUGE": "BIG", "ENORMOUS": "BIG",
	"PURCHASE": "BUY", "BOUGHT": "BUY",
	"CHILDREN": "CHILD", "KIDS": "CHILD", "KID": "CHILD",
	"AUTOMOBILE": "CAR", "VEHICLE": "CAR",
	"WENT": "GO", "GOING": "GO", "GOES": "GO",
	"WALKED": "WALK", "RUNNING": "RUN", "RAN": "RUN",
	"ATE": "EAT", "EATING": "EAT", "DRANK": "DRINK", "DRINKING": "DRINK",
	"SAW": "SEE", "SEEN": "SEE", "WATCHED": "WATCH", "WATCHING": "WATCH",
	"LEARNING": "LEARN", "LEARNED": "LEARN", "WORKING": "WORK", "WORKED": "WORK",
	"HELPING": "HELP", "HELPED": "HELP", "UNDERSTOOD": "UNDERSTAND",
	"WANTED": "WANT", "WANTS": "WANT", "LIKED": "LIKE", "LIKES": "LIKE", "LOVED": "LOVE",
	"ME": "I", "WE": "WE", "US": "WE", "MINE": "MY", "YOURS": "YOUR",
	"MOM": "MOTHER", "DAD": "FATHER", "HI": "HELLO", "THANKS": "THANK-YOU",
	"YES": "YES", "NOPE": "NO", "OKAY": "OK",
	"ARRAYS": "ARRAY", "ELEMENTS": "ELEMENT", "VALUES": "VALUE", "NUMBERS": "NUMBER",
	"OPERATORS": "OPERATOR", "LOOPS": "LOOP", "FUNCTIONS": "FUNCTION", "VARIABLES": "VARIABLE",
	"INTEGERS": "INTEGER", "STRINGS": "STRING", "COMPARING": "COMPARE", "CHECKING": "CHECK",
	"REPEATING": "REPEAT", "SORTED": "SORT",
}

var stopwords = toSet("A AN THE AM IS ARE WAS WERE BE BEEN BEING TO OF DO DOES DID")

func toSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

var (
	soundTagRe   = regexp.MustCompile(`(?i)\[(?:music|applause|laughter|laughing|cheering|silence|inaudible|noise|speaker[` + jsutil.Space + `]*\d+)[^\]]*\]`)
	soundParenRe = regexp.MustCompile(`(?i)\((?:music|applause|laughter)\)`)
	markupRe     = regexp.MustCompile(`<[^>]*>`)
	speakerTagRe = regexp.MustCompile(`(?i)^[` + jsutil.Space + `]*(?:>>[` + jsutil.Space + `]*)?(?:(?:[A-Z][a-z]*|[A-Z]+)(?:[` + jsutil.Space + `]+[A-Z][a-z]*){0,2}|speaker[` + jsutil.Space + `]*\d+)[` + jsutil.Space + `]*:[` + jsutil.Space + `]*`)
	arrowsRe     = regexp.MustCompile(`>>|[♪♫]`)
)

// CleanText removes sound annotations, speaker tags, markup and music symbols from a caption.
func CleanText(text string) string {
	s := soundTagRe.ReplaceAllString(text, " ")
	s = soundParenRe.ReplaceAllString(s, " ")
	s = markupRe.ReplaceAllString(s, " ")
	s = speakerTagRe.ReplaceAllString(s, "")
	s = arrowsRe.ReplaceAllString(s, " ")
	return jsutil.Trim(jsutil.CollapseSpaces(s))
}

func isAlnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }
func isDigit(r rune) bool { return r >= '0' && r <= '9' }

// Words upper-cases text and splits it into words and numbers.
//
// The original uses one regular expression with a look-behind, which Go's regexp does not
// support, so this is the same grammar as a hand-written scanner:
//
//	number: [-+]? (digits ([.,] digits)* | "." digits) "%"?   (not directly after a letter)
//	word:   alnum+ (['’.-] alnum+)*
func Words(text string) []string {
	rs := []rune(jsutil.Upper(text))
	out := []string{}
	for i := 0; i < len(rs); {
		if end := scanNumber(rs, i); end > i {
			out = append(out, string(rs[i:end]))
			i = end
			continue
		}
		if end := scanWord(rs, i); end > i {
			out = append(out, string(rs[i:end]))
			i = end
			continue
		}
		i++
	}
	return out
}

func scanNumber(rs []rune, i int) int {
	if i > 0 && unicode.IsLetter(rs[i-1]) {
		return i
	}
	j := i
	if j < len(rs) && (rs[j] == '-' || rs[j] == '+') {
		j++
	}
	digits := func(k int) int {
		for k < len(rs) && isDigit(rs[k]) {
			k++
		}
		return k
	}
	switch {
	case j < len(rs) && isDigit(rs[j]):
		j = digits(j)
		for j+1 < len(rs) && (rs[j] == '.' || rs[j] == ',') && isDigit(rs[j+1]) {
			j = digits(j + 1)
		}
	case j+1 < len(rs) && rs[j] == '.' && isDigit(rs[j+1]):
		j = digits(j + 1)
	default:
		return i
	}
	if j < len(rs) && rs[j] == '%' {
		j++
	}
	return j
}

func scanWord(rs []rune, i int) int {
	j := i
	for j < len(rs) && isAlnum(rs[j]) {
		j++
	}
	if j == i {
		return i
	}
	for j+1 < len(rs) && strings.ContainsRune("'’.-", rs[j]) && isAlnum(rs[j+1]) {
		j++
		for j < len(rs) && isAlnum(rs[j]) {
			j++
		}
	}
	return j
}

var (
	curlyQuoteRe  = regexp.MustCompile(`[’‘]`)
	negationRe    = regexp.MustCompile(`(?i)\b(?:don't|doesn't|didn't|isn't|aren't|wasn't|weren't|can't|cannot|couldn't|won't|wouldn't|shouldn't)\b`)
	iAmRe         = regexp.MustCompile(`(?i)\bI'm\b`)
	pluralAreRe   = regexp.MustCompile(`(?i)\b(you|we|they)'re\b`)
	singularIsRe  = regexp.MustCompile(`(?i)\b(it|that|he|she)'s\b`)
	numberTokenRe = regexp.MustCompile(`^([-+]?)(\d[\d,]*)?(?:\.(\d+))?(%)?$`)
	leadingDigit  = regexp.MustCompile(`^\d`)
)

// FallbackTokens is the rule-based gloss used when the model is unavailable or returns
// unusable output: contractions become NOT, and articles and copulas are dropped.
func FallbackTokens(text string) []string {
	s := curlyQuoteRe.ReplaceAllString(text, "'")
	s = negationRe.ReplaceAllString(s, " NOT ")
	s = iAmRe.ReplaceAllString(s, "I")
	s = pluralAreRe.ReplaceAllString(s, "${1}")
	s = singularIsRe.ReplaceAllString(s, "${1}")
	out := []string{}
	for _, w := range Words(s) {
		if !stopwords[w] {
			out = append(out, w)
		}
	}
	return out
}

// NormalizeTokens makes every token something the player can show: a dictionary key, or
// FS:WORD made only of letters and digits. Numbers are spelled digit group by digit group.
func NormalizeTokens(tokens []string, dictionary map[string]bool) []string {
	out := []string{}
	for _, raw := range tokens {
		token := jsutil.Upper(jsutil.Trim(raw))
		if token == "" {
			continue
		}
		if dictionary[token] {
			out = append(out, token)
			continue
		}
		fingerspelled := strings.HasPrefix(token, "FS:")
		if fingerspelled {
			token = token[3:]
		}
		for _, word := range Words(token) {
			if m := numberTokenRe.FindStringSubmatch(word); m != nil {
				if m[1] == "-" {
					out = append(out, "FS:MINUS")
				} else if m[1] == "+" {
					out = append(out, "FS:PLUS")
				}
				if m[2] != "" {
					out = append(out, "FS:"+strings.ReplaceAll(m[2], ",", ""))
				} else {
					out = append(out, "FS:0")
				}
				if m[3] != "" {
					out = append(out, "FS:POINT", "FS:"+m[3])
				}
				if m[4] != "" {
					out = append(out, "FS:PERCENT")
				}
				continue
			}
			if !fingerspelled {
				if dictionary[word] && !leadingDigit.MatchString(word) {
					out = append(out, word)
					continue
				}
				if synonym, ok := Synonyms[word]; ok && dictionary[synonym] {
					out = append(out, synonym)
					continue
				}
			}
			// The player receives letters and digits, never punctuation it cannot animate.
			spelling := strings.Map(func(r rune) rune {
				if isAlnum(r) {
					return r
				}
				return -1
			}, word)
			if spelling != "" {
				out = append(out, "FS:"+spelling)
			}
		}
	}
	return out
}

// PrepareCaptions splits captions longer than 20 words into contiguous windows, sharing the
// caption's time in proportion to the words in each window.
func PrepareCaptions(captions []contract.Caption) []contract.Caption {
	out := []contract.Caption{}
	for index, caption := range captions {
		parts := jsutil.Fields(CleanText(caption.Text))
		if len(parts) <= 20 {
			out = append(out, caption)
			continue
		}
		end := caption.End
		if index+1 < len(captions) && captions[index+1].Start < end {
			end = captions[index+1].Start
		}
		n := float64(len(parts))
		for i := 0; i < len(parts); i += 20 {
			last := min(i+20, len(parts))
			out = append(out, contract.Caption{
				Start: caption.Start + (end-caption.Start)*float64(i)/n,
				End:   caption.Start + (end-caption.Start)*float64(last)/n,
				Text:  strings.Join(parts[i:last], " "),
			})
		}
	}
	return out
}
