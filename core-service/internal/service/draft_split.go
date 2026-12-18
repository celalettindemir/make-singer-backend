package service

import (
	"strings"

	"github.com/makeasinger/api/internal/model"
)

const (
	splitLongBlock = 16 // a block over this many lines is cut into chunks
	splitChunk     = 8
)

// SplitLyrics is the fallback section split of pasted lyrics: blocks on
// blank lines, a block repeated verbatim (trimmed, Turkish case-folded) is a
// chorus, every other block a verse. A block over 16 lines is cut into
// 8-line chunks; while more than 12 sections remain, the shortest adjacent
// pair is merged. Lines are trimmed, never changed otherwise or reordered.
func SplitLyrics(text string) []model.DraftSection {
	var blocks [][]string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			blocks = append(blocks, cur)
			cur = nil
		}
	}
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			flush()
			continue
		}
		cur = append(cur, line)
	}
	flush()

	keys := make([]string, len(blocks))
	seen := map[string]int{}
	for i, b := range blocks {
		keys[i] = foldTR(strings.Join(b, "\n"))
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
