package service

import (
	"fmt"
	"strings"
	"testing"

	"github.com/makeasinger/api/internal/model"
)

func TestSplitLyrics_RepeatedBlockIsChorus(t *testing.T) {
	got := SplitLyrics("x\ny\n\nc1\nc2\n\nz\nw\n\nc1\nc2")
	want := []model.SectionType{"verse", "chorus", "verse", "chorus"}
	if len(got) != len(want) {
		t.Fatalf("sections = %v", got)
	}
	for i, s := range got {
		if s.Type != want[i] {
			t.Errorf("section %d type = %s, want %s", i, s.Type, want[i])
		}
	}
}

func TestSplitLyrics_CapsAt12Sections(t *testing.T) {
	var blocks, flat []string
	for i := 0; i < 30; i++ {
		l1, l2 := fmt.Sprintf("satir %d a", i), fmt.Sprintf("satir %d b", i)
		blocks = append(blocks, l1+"\n"+l2)
		flat = append(flat, l1, l2)
	}
	got := SplitLyrics(strings.Join(blocks, "\n\n"))
	if len(got) > 12 {
		t.Fatalf("%d sections", len(got))
	}
	var all []string
	for _, s := range got {
		if len(s.Lines) > 32 || len(s.Lines) == 0 {
			t.Errorf("section of %d lines", len(s.Lines))
		}
		all = append(all, s.Lines...)
	}
	if strings.Join(all, "|") != strings.Join(flat, "|") {
		t.Errorf("lines changed or reordered")
	}
}

func TestSplitLyrics_LongBlockCutInto8LineChunks(t *testing.T) {
	var lines []string
	for i := 0; i < 20; i++ {
		lines = append(lines, fmt.Sprintf("l%d", i))
	}
	got := SplitLyrics(strings.Join(lines, "\n"))
	if len(got) != 3 || len(got[0].Lines) != 8 || len(got[2].Lines) != 4 {
		t.Fatalf("got %v", got)
	}
}

func TestSplitLyrics_FoldsTurkishCaseAndKeepsLinesRaw(t *testing.T) {
	got := SplitLyrics("  A\nb\n\nKIŞ\n\nçay\n\nkış  \n")
	// "KIŞ" and "kış  " are the same block, "A\nb" differs.
	if len(got) != 4 || got[1].Type != "chorus" || got[3].Type != "chorus" || got[0].Type != "verse" {
		t.Fatalf("got %v", got)
	}
	if got[0].Lines[0] != "  A" || got[3].Lines[0] != "kış  " {
		t.Errorf("lines were changed: %q %q", got[0].Lines[0], got[3].Lines[0])
	}
}
