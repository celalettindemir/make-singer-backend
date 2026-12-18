package service

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/makeasinger/api/internal/model"
)

// ErrDraftInvalid is wrapped by *DraftInvalidError.
var ErrDraftInvalid = errors.New("invalid song draft request")

// DraftInvalidError carries the field errors of a rejected draft request.
type DraftInvalidError struct{ Details map[string]string }

func (e *DraftInvalidError) Error() string { return ErrDraftInvalid.Error() }
func (e *DraftInvalidError) Unwrap() error { return ErrDraftInvalid }

// DraftService sets up a quick song from an idea or pasted lyrics. It never
// fails for an AI reason: any provider problem returns the defaults.
type DraftService struct {
	source  ClientSource
	timeout time.Duration
}

// NewDraftService creates a draft service; timeout is the AI budget.
func NewDraftService(src ClientSource, timeout time.Duration) *DraftService {
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	return &DraftService{source: src, timeout: timeout}
}

type draftAnswer struct {
	Title       string   `json:"title"`
	Genre       string   `json:"genre"`
	Structure   string   `json:"structure"`
	Instruments []string `json:"instruments"`
	Density     string   `json:"density"`
	Groove      string   `json:"groove"`
	Sections    []struct {
		Type  string   `json:"type"`
		Lines []string `json:"lines"`
	} `json:"sections"`
}

func nonBlankLines(text string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func validateDraftRequest(req *model.SongDraftRequest) error {
	d := map[string]string{}
	idea, lyrics := strings.TrimSpace(req.Idea), strings.TrimSpace(req.Lyrics)
	switch {
	case idea != "" && lyrics != "":
		d["idea"] = "send either idea or lyrics, not both"
		d["lyrics"] = "send either idea or lyrics, not both"
	case idea == "" && lyrics == "":
		d["idea"] = "idea or lyrics is required"
	case idea != "" && len([]rune(req.Idea)) > model.DraftIdeaMaxRunes:
		d["idea"] = "at most 500 characters"
	case lyrics != "" && len([]rune(req.Lyrics)) > model.DraftLyricsMaxRunes:
		d["lyrics"] = "at most 5000 characters"
	case lyrics != "" && len(nonBlankLines(req.Lyrics)) > model.DraftMaxLyricLines:
		d["lyrics"] = "at most 96 lines"
	}
	switch req.Language {
	case model.LanguageTR, model.LanguageEN, model.LanguageFR:
	default:
		d["language"] = "must be tr, en or fr"
	}
	if !slices.Contains(model.ValidMoods, req.Mood) {
		d["mood"] = "must be sad, energetic, romantic or dreamy"
	}
	if len(d) > 0 {
		return &DraftInvalidError{Details: d}
	}
	return nil
}

// Draft answers a draft request. The only error is *DraftInvalidError.
func (s *DraftService) Draft(ctx context.Context, req *model.SongDraftRequest) (*model.SongDraft, error) {
	if err := validateDraftRequest(req); err != nil {
		return nil, err
	}
	withSections := strings.TrimSpace(req.Lyrics) != ""
	input := strings.TrimSpace(req.Idea)
	if withSections {
		input = strings.TrimSpace(req.Lyrics)
	}

	out := &model.SongDraft{Source: model.DraftSourceFallback}
	applyDraftDefaults(out)
	out.Title = fallbackTitle(input)

	var ans *draftAnswer
	reason := "not_configured"
	if _, c := s.source.Active(ctx); c != nil && c.IsConfigured() {
		cctx, cancel := context.WithTimeout(ctx, s.timeout)
		raw, err := c.ChatCompletion(cctx, draftSystemPrompt(withSections), draftUserPrompt(req), 0.4)
		cancel()
		switch {
		case err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded):
			reason = "timeout"
		case err != nil:
			reason = "provider_error"
		default:
			var a draftAnswer
			if jerr := json.Unmarshal([]byte(extractJSON(raw)), &a); jerr != nil {
				reason = "bad_json"
			} else {
				ans, reason = &a, ""
			}
		}
	}

	if ans != nil {
		if t := strings.TrimSpace(ans.Title); t != "" && len([]rune(t)) <= model.DraftTitleMaxRunes {
			out.Title = t
		}
		if ok := applyDraftStyle(out, ans); ok {
			out.Source = model.DraftSourceAI
		} else {
			applyDraftDefaults(out)
			reason = "out_of_list"
		}
	}

	if withSections {
		out.Sections = checkedSections(ans, input)
	}
	log.Printf("draft: source=%s reason=%s", out.Source, reason)
	return out, nil
}

func applyDraftDefaults(d *model.SongDraft) {
	d.Genre = model.GenrePop
	d.Structure = model.StructureSimple
	d.Instruments = []model.Instrument{model.InstrumentDrums, model.InstrumentBass, model.InstrumentPiano, model.InstrumentGuitar}
	d.Density = model.DensityMedium
	d.Groove = model.GrooveStraight
}

// applyDraftStyle sets the five style fields from the answer; it changes
// nothing and returns false unless every one is a listed value.
func applyDraftStyle(d *model.SongDraft, a *draftAnswer) bool {
	genre, structure := model.Genre(a.Genre), model.Structure(a.Structure)
	density, groove := model.Density(a.Density), model.Groove(a.Groove)
	if !slices.Contains(model.ValidGenres, genre) ||
		!slices.Contains(model.ValidStructures, structure) ||
		!slices.Contains([]model.Density{model.DensityMinimal, model.DensityMedium, model.DensityFull}, density) ||
		!slices.Contains([]model.Groove{model.GrooveStraight, model.GrooveSwing, model.GrooveHalfTime}, groove) ||
		len(a.Instruments) < 1 || len(a.Instruments) > 6 {
		return false
	}
	var inst []model.Instrument
	for _, s := range a.Instruments {
		i := model.Instrument(s)
		if !slices.Contains(model.DraftInstruments, i) || slices.Contains(inst, i) {
			return false
		}
		inst = append(inst, i)
	}
	d.Genre, d.Structure, d.Density, d.Groove, d.Instruments = genre, structure, density, groove, inst
	return true
}

// checkedSections returns the AI's sections when they hold exactly the
// input's lines in order and respect the limits, else SplitLyrics.
func checkedSections(a *draftAnswer, input string) []model.DraftSection {
	if a != nil && len(a.Sections) >= 1 && len(a.Sections) <= model.DraftMaxSections {
		want := nonBlankLines(input)
		var got []string
		out := make([]model.DraftSection, 0, len(a.Sections))
		ok := true
		for _, s := range a.Sections {
			typ := model.SectionType(s.Type)
			if !slices.Contains(model.ValidSectionTypes, typ) || len(s.Lines) < 1 || len(s.Lines) > model.DraftMaxSectionLen {
				ok = false
				break
			}
			lines := make([]string, len(s.Lines))
			for i, l := range s.Lines {
				lines[i] = strings.TrimSpace(l)
			}
			got = append(got, lines...)
			out = append(out, model.DraftSection{Type: typ, Lines: lines})
		}
		if ok && slices.Equal(got, want) {
			return out
		}
	}
	return SplitLyrics(input)
}

// fallbackTitle is the first non-blank line, cut to 40 characters at a word
// boundary.
func fallbackTitle(input string) string {
	lines := nonBlankLines(input)
	if len(lines) == 0 {
		return ""
	}
	r := []rune(lines[0])
	if len(r) <= model.DraftTitleMaxRunes {
		return lines[0]
	}
	cut := r[:model.DraftTitleMaxRunes]
	if r[model.DraftTitleMaxRunes] != ' ' {
		if i := slices.Index(reverseRunes(cut), ' '); i >= 0 && i < len(cut)-1 {
			cut = cut[:len(cut)-1-i]
		}
	}
	return strings.TrimRight(strings.TrimSpace(string(cut)), ",.;:-")
}

func reverseRunes(r []rune) []rune {
	out := make([]rune, len(r))
	for i, c := range r {
		out[len(r)-1-i] = c
	}
	return out
}
