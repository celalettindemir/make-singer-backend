package model

import "testing"

func TestLyricsHash_ContractVector(t *testing.T) {
	sections := []GuideSection{
		{ID: "verse-0", Type: "verse", Lines: []string{"Merhaba", "dünya"}},
		{ID: "chorus-1", Type: "chorus"},
	}
	const want = "cccbb05c6223fed5c8504f5259cdb5f9b49a1455f0ca5b8c6f164e447e61ccf9"
	if got := LyricsHash(sections); got != want {
		t.Fatalf("hash = %s, want %s", got, want)
	}
	sections[1].Lines = []string{}
	if got := LyricsHash(sections); got != want {
		t.Fatalf("empty lines hash = %s, want %s", got, want)
	}
}
