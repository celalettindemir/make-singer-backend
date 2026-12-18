package model

import (
	"slices"
	"testing"

	"github.com/go-playground/validator/v10"
)

func TestLyricsJobRequest_GenerateForCarriesHumLines(t *testing.T) {
	r := &LyricsJobRequest{HumLines: []string{"Oy şeftaşım", "Sarı sarı"}}
	song := []LyricsSongSection{{Type: SectionVerse, Lyrics: "x"}}
	sec := LyricsJobSection{Index: 0}
	if got := r.GenerateFor(sec, song).HumLines; !slices.Equal(got, r.HumLines) {
		t.Errorf("GenerateFor HumLines = %v", got)
	}
	if got := r.RewriteFor(sec, song).HumLines; !slices.Equal(got, r.HumLines) {
		t.Errorf("RewriteFor HumLines = %v", got)
	}
}

func TestLyricsJobRequest_FitLinesValidation(t *testing.T) {
	long := make([]int, 33)
	for i := range long {
		long[i] = 8
	}
	cases := []struct {
		name string
		fit  []int
		ok   bool
	}{
		{"absent", nil, true},
		{"four lines", []int{8, 8, 7, 9}, true},
		{"empty", []int{}, false},
		{"zero", []int{0}, false},
		{"41", []int{41}, false},
		{"33 entries", long, false},
		{"32 entries", long[:32], true},
	}
	v := validator.New()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := LyricsJobRequest{
				ProjectID: "p", Mode: LyricsModeGenerate, Genre: GenrePop, Vibes: []string{"sad"},
				Song:     []LyricsSongSection{{Type: SectionVerse}},
				Sections: []LyricsJobSection{{Index: 0, FitLines: c.fit}},
			}
			if err := v.Struct(&req); (err == nil) != c.ok {
				t.Fatalf("err = %v, want ok=%v", err, c.ok)
			}
		})
	}
}

func TestLyricsJobRequest_ForCopiesFitLines(t *testing.T) {
	r := &LyricsJobRequest{}
	sec := LyricsJobSection{Index: 0, FitLines: []int{7, 7}}
	song := []LyricsSongSection{{Type: SectionVerse}}
	if got := r.GenerateFor(sec, song).FitLines; !slices.Equal(got, sec.FitLines) {
		t.Errorf("GenerateFor FitLines = %v", got)
	}
	if got := r.RewriteFor(sec, song).FitLines; !slices.Equal(got, sec.FitLines) {
		t.Errorf("RewriteFor FitLines = %v", got)
	}
}
