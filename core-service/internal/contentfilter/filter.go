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
	lists []*wordList
}

// wordList is one language's compiled list with its own normalization.
type wordList struct {
	mode     mode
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
		sources := map[string]string{}
		entries, err := listFiles.ReadDir("lists")
		if err != nil {
			panic("contentfilter: embedded lists missing: " + err.Error())
		}
		for _, e := range entries {
			data, err := listFiles.ReadFile("lists/" + e.Name())
			if err != nil {
				panic("contentfilter: " + err.Error())
			}
			sources[e.Name()] = string(data)
		}
		defaultFilter = newFilter(sources)
	})
	return defaultFilter
}

// newFilter compiles list sources keyed by file name ("tr.txt"): one entry
// per line, `root*` for a prefix pattern, `#` for comments. Entries are
// normalized like the input, with the list's own mode; an entry that still
// contains a separator is skipped (the matcher is word-based).
func newFilter(sources map[string]string) *Filter {
	f := &Filter{}
	for name, src := range sources {
		l := &wordList{mode: modeFor(name), words: map[string]struct{}{}, prefixes: map[string]struct{}{}}
		for _, line := range strings.Split(src, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			prefix := strings.HasSuffix(line, "*")
			line = strings.TrimSuffix(line, "*")
			parts := splitWords(normalize(line, l.mode))
			if len(parts) != 1 {
				continue
			}
			// Entries are registered as written (runs of 3+ cut to 2); the
			// to-1 variant applies to the input only, otherwise "coon"
			// would block the ordinary word "con".
			form := collapse(parts[0], 2)
			if prefix {
				l.prefixes[form] = struct{}{}
				if n := len(form); n > l.maxRoot {
					l.maxRoot = n
				}
			} else {
				l.words[form] = struct{}{}
			}
		}
		f.lists = append(f.lists, l)
	}
	return f
}

// Offensive reports whether the text contains a listed word.
func (f *Filter) Offensive(text string) bool {
	for _, l := range f.lists {
		if l.anyWord(splitWords(normalize(text, l.mode))) {
			return true
		}
	}
	return false
}

// OffensiveUsername is Offensive for user names, where "_" and "." are the
// only separators. The parts and the whole name are all tried.
func (f *Filter) OffensiveUsername(username string) bool {
	for _, l := range f.lists {
		name := normalize(username, l.mode)
		parts := strings.FieldsFunc(name, func(r rune) bool { return r == '_' || r == '.' })
		if l.anyWord(parts) {
			return true
		}
		if len(parts) > 1 && l.anyWord([]string{strings.Join(parts, "")}) {
			return true
		}
	}
	return false
}

func (l *wordList) anyWord(words []string) bool {
	for _, word := range words {
		for _, form := range variants(word) {
			if _, ok := l.words[form]; ok {
				return true
			}
			// Prefix patterns: the word starts with a listed root.
			for end := 1; end <= len(form) && end <= l.maxRoot; end++ {
				if _, ok := l.prefixes[form[:end]]; ok {
					return true
				}
			}
		}
	}
	return false
}
