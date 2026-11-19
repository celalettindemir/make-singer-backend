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

// normalize lower-cases with Turkish rules, folds accents, undoes
// digit/symbol swaps and returns the text. Repeat collapsing is separate
// (collapse) because words are tried in more than one collapsed form.
func normalize(text string) string {
	// Turkish lower case first: İ -> i and I -> ı, then the generic fold.
	text = strings.NewReplacer("İ", "i", "I", "ı").Replace(text)
	text = strings.ToLower(text)
	text = strings.ReplaceAll(text, "ı", "i")
	// NFD splits ç, ğ, ö, ş, ü and the French accents into base + mark.
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range norm.NFD.String(text) {
		if unicode.Is(unicode.Mn, r) {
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
