// Package revision identifies what a sign track was built from: the gloss rules and prompt,
// the dictionary and the model. A cached track whose revision differs from the current one
// is stale.
package revision

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/MidNight91119/signstream-api-go/internal/gloss"
)

// RulesVersion is bumped by hand whenever the word rules or timing in internal/gloss change.
const RulesVersion = "go-1"

func short(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:12]
}

// Gloss hashes the prompt and the rules version.
func Gloss() string {
	return short(RulesVersion + "\n" + gloss.SystemPrompt(nil, nil))
}

// Dictionary hashes the glosses used for a build.
func Dictionary(glosses []string) string {
	sorted := append([]string{}, glosses...)
	sort.Strings(sorted)
	return short(strings.Join(sorted, "\n"))
}
