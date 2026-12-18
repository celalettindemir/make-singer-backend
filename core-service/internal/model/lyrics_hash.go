package model

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// LyricsHash is the R-REN-08 hash of the lyrics a render was made from: the
// SHA-256 hex of the canonical text, one block per section
// (id "\n" type "\n" lines joined by "\n"), the blocks joined by U+001E.
func LyricsHash(sections []GuideSection) string {
	blocks := make([]string, 0, len(sections))
	for _, s := range sections {
		blocks = append(blocks, s.ID+"\n"+s.Type+"\n"+strings.Join(s.Lines, "\n"))
	}
	sum := sha256.Sum256([]byte(strings.Join(blocks, "\u001E")))
	return hex.EncodeToString(sum[:])
}
