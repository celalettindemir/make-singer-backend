// Package contentfilter rejects offensive text in user-visible fields. It
// matches whole words (or explicit `root*` prefix patterns) against
// embedded tr/en/fr lists after normalizing case, accents, digit swaps and
// repeated letters, so "SİKTİR" and "s1ktir" are caught while "sikke" and
// "Scunthorpe" pass.
package contentfilter

import (
	"embed"
	"strings"
	"sync"
)

//go:embed lists/*.txt
var listFiles embed.FS

// Filter holds the compiled word lists. It is immutable after construction
// and safe for concurrent use.
type Filter struct {
	words    map[string]struct{}
	prefixes map[string]struct{}
	maxRoot  int
}

var (
	defaultOnce   sync.Once
	defaultFilter *Filter
)

// Default returns the filter built from the embedded lists; it is built once.
func Default() *Filter {
	defaultOnce.Do(func() {
		var sources []string
		entries, err := listFiles.ReadDir("lists")
		if err != nil {
			panic("contentfilter: embedded lists missing: " + err.Error())
		}
		for _, e := range entries {
			data, err := listFiles.ReadFile("lists/" + e.Name())
			if err != nil {
				panic("contentfilter: " + err.Error())
			}
			sources = append(sources, string(data))
		}
		defaultFilter = newFilter(sources...)
	})
	return defaultFilter
}

// newFilter compiles list sources: one entry per line, `root*` for a prefix
// pattern, `#` for comments. Entries are normalized like the input; an entry
// that still contains a separator is skipped (the matcher is word-based).
func newFilter(sources ...string) *Filter {
	f := &Filter{words: map[string]struct{}{}, prefixes: map[string]struct{}{}}
	for _, src := range sources {
		for _, line := range strings.Split(src, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			prefix := strings.HasSuffix(line, "*")
			line = strings.TrimSuffix(line, "*")
			parts := splitWords(normalize(line))
			if len(parts) != 1 {
				continue
			}
			// Entries are registered as written (runs of 3+ cut to 2); the
			// to-1 variant applies to the input only, otherwise "coon"
			// would block the ordinary word "con".
			form := collapse(parts[0], 2)
			if prefix {
				f.prefixes[form] = struct{}{}
				if n := len(form); n > f.maxRoot {
					f.maxRoot = n
				}
			} else {
				f.words[form] = struct{}{}
			}
		}
	}
	return f
}

// Offensive reports whether the text contains a listed word.
func (f *Filter) Offensive(text string) bool {
	return f.anyWord(splitWords(normalize(text)))
}

// OffensiveUsername is Offensive for user names, where "_" and "." are the
// only separators. The parts and the whole name are all tried.
func (f *Filter) OffensiveUsername(username string) bool {
	name := normalize(username)
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '_' || r == '.' })
	if f.anyWord(parts) {
		return true
	}
	return len(parts) > 1 && f.anyWord([]string{strings.Join(parts, "")})
}

func (f *Filter) anyWord(words []string) bool {
	for _, word := range words {
		for _, form := range variants(word) {
			if _, ok := f.words[form]; ok {
				return true
			}
			// Prefix patterns: the word starts with a listed root.
			for end := 1; end <= len(form) && end <= f.maxRoot; end++ {
				if _, ok := f.prefixes[form[:end]]; ok {
					return true
				}
			}
		}
	}
	return false
}
