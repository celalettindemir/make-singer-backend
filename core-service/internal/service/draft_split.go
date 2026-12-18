package service

import (
	"strings"

	"github.com/makeasinger/api/internal/model"
)

const (
	splitLongBlock = 16 // a block over this many lines is cut into chunks
	splitChunk     = 8
)

// lineBreaks turns every line break of pasted text (CRLF, a lone CR, U+2028)
// into LF.
var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n")

// pastedLines is the line rule of the draft (spec 19 section 5.1; contract
// `createSongDraft`): the text is split at CRLF, CR, LF and U+2028; a line
// with only whitespace is blank and is dropped (it separates blocks in
// SplitLyrics); every other line is returned byte for byte, tabs and
// trailing spaces included. A comparison with the model's echo ignores
// whitespace at the ends of a line (sameLine), because the answer that is
// sent back is always the pasted line itself, never the model's copy.
func pastedLines(text string) []string {
	var out []string
	for _, l := range strings.Split(lineBreaks.Replace(text), "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// SplitLyrics is the fallback section split of pasted lyrics: blocks on
// blank lines, a block repeated verbatim (edges trimmed, Turkish
// case-folded) is a chorus, every other block a verse. A block over 16
// lines is cut into 8-line chunks; while more than 12 sections remain, the
// shortest adjacent pair is merged. Lines are never changed or reordered.
func SplitLyrics(text string) []model.DraftSection {
	var blocks [][]string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			blocks = append(blocks, cur)
			cur = nil
		}
	}
	for _, line := range strings.Split(lineBreaks.Replace(text), "\n") {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		cur = append(cur, line)
	}
	flush()

	keys := make([]string, len(blocks))
	seen := map[string]int{}
	for i, b := range blocks {
		trimmed := make([]string, len(b))
		for j, l := range b {
			trimmed[j] = strings.TrimSpace(l)
		}
		keys[i] = foldTR(strings.Join(trimmed, "\n"))
		seen[keys[i]]++
	}

	var out []model.DraftSection
	for i, b := range blocks {
		typ := model.SectionVerse
		if seen[keys[i]] > 1 {
			typ = model.SectionChorus
		}
		if len(b) <= splitLongBlock {
			out = append(out, model.DraftSection{Type: typ, Lines: b})
			continue
		}
		for len(b) > 0 {
			n := min(splitChunk, len(b))
			out = append(out, model.DraftSection{Type: typ, Lines: b[:n:n]})
			b = b[n:]
		}
	}

	for len(out) > model.DraftMaxSections {
		best := 0
		for i := 1; i < len(out)-1; i++ {
			if len(out[i].Lines)+len(out[i+1].Lines) < len(out[best].Lines)+len(out[best+1].Lines) {
				best = i
			}
		}
		merged := model.DraftSection{
			Type:  out[best].Type,
			Lines: append(append([]string{}, out[best].Lines...), out[best+1].Lines...),
		}
		out = append(out[:best], append([]model.DraftSection{merged}, out[best+2:]...)...)
	}
	return out
}
