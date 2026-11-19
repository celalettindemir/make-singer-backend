package contentfilter

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// digitSwap undoes the usual letter-for-symbol substitutions ("s1ktir").
var digitSwap = map[rune]rune{
	'0': 'o', '1': 'i', '3': 'e', '4': 'a', '5': 's', '7': 't', '@': 'a', '$': 's',
}

// mode says how much a list's language folds: the Turkish list keeps the
// dotless ı distinct from i (so "sık" is not "sik"); the English list keeps
// accents (so "râpé" is not "rape"); the French list folds both.
type mode struct {
	foldDotless  bool // ı -> i
	stripAccents bool // drop combining marks (ç ğ ö ş ü, French accents)
}

// modeFor picks the mode from a list file name ("tr.txt").
func modeFor(name string) mode {
	switch strings.TrimSuffix(name, ".txt") {
	case "tr":
		return mode{foldDotless: false, stripAccents: true}
	case "en":
		return mode{foldDotless: true, stripAccents: false}
	default:
		return mode{foldDotless: true, stripAccents: true}
	}
}

// normalize lower-cases with Turkish rules, applies the mode's folding, undoes
// digit/symbol swaps and returns the text. Repeat collapsing is separate
// (collapse) because words are tried in more than one collapsed form.
func normalize(text string, m mode) string {
	// Turkish lower case first: İ -> i and I -> ı.
	text = strings.NewReplacer("İ", "i", "I", "ı").Replace(text)
	text = strings.ToLower(text)
	if m.foldDotless {
		text = strings.ReplaceAll(text, "ı", "i")
	}
	if m.stripAccents {
		text = norm.NFD.String(text)
	} else {
		text = norm.NFC.String(text)
	}
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if m.stripAccents && unicode.Is(unicode.Mn, r) {
			continue
		}
		if swapped, ok := digitSwap[r]; ok {
			r = swapped
		}
		b.WriteRune(r)
	}
	return b.String()
}

// splitWords splits on every rune that is not a letter or digit.
func splitWords(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// collapse reduces runs of identical letters longer than max to max.
func collapse(word string, max int) string {
	var b strings.Builder
	var prev rune
	run := 0
	for _, r := range word {
		if r == prev {
			run++
		} else {
			prev, run = r, 1
		}
		if run <= max {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// variants returns the forms of a word to look up: runs of 3+ cut to 2
// (the plan's rule) and every run cut to 1 ("siiiiktir" -> "siktir").
func variants(word string) []string {
	two, one := collapse(word, 2), collapse(word, 1)
	if two == one {
		return []string{two}
	}
	return []string{two, one}
}
