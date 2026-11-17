// Package dictionary reads the sign dictionary: the list of glosses the avatar can play.
//
// The file format is the original project's dictionary.json:
//
//	{"lang": "ASL", "signs": {"HELLO": "<clip>", "NAME": "<clip>"}}
package dictionary

import (
	"encoding/json"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
)

// Dictionary re-reads its file when it changes, so new signs show up without a restart.
type Dictionary struct {
	path string

	mu     sync.Mutex
	mtime  time.Time
	loaded bool
	lang   contract.SignLang
	signs  []string
}

// New returns a dictionary backed by the file at path. A missing or unreadable file is an
// empty dictionary: every word is then fingerspelled.
func New(path string) *Dictionary { return &Dictionary{path: path} }

// Signs returns the sorted glosses for lang, or an empty list when the file is for another language.
func (d *Dictionary) Signs(lang contract.SignLang) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	info, err := os.Stat(d.path)
	if err != nil {
		return []string{}
	}
	if !d.loaded || !info.ModTime().Equal(d.mtime) {
		var file struct {
			Lang  contract.SignLang `json:"lang"`
			Signs map[string]string `json:"signs"`
		}
		raw, err := os.ReadFile(d.path)
		if err != nil || json.Unmarshal(raw, &file) != nil {
			return []string{}
		}
		d.signs = make([]string, 0, len(file.Signs))
		for gloss := range file.Signs {
			d.signs = append(d.signs, gloss)
		}
		sort.Strings(d.signs)
		d.lang, d.mtime, d.loaded = file.Lang, info.ModTime(), true
	}
	if d.lang != lang {
		return []string{}
	}
	return append([]string{}, d.signs...)
}
