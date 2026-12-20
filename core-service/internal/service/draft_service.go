package service

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/i18n"
	"github.com/makeasinger/api/internal/lyricsprovider"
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
	// opts are the draft call's own settings (low effort, small cap); the
	// lyrics calls never see them.
	opts    client.ChatOptions
	hasOpts bool
}

// WithChatOptions gives the draft call its own model settings. It only takes
// effect on providers that implement client.OptionChatClient.
func (s *DraftService) WithChatOptions(o client.ChatOptions) *DraftService {
	s.opts, s.hasOpts = o, true
	return s
}

// PinnedSource always hands out one provider's client, and falls back to
// another source while that client is not configured (no API key).
type PinnedSource struct {
	Name     lyricsprovider.Name
	Client   client.ChatClient
	Fallback ClientSource
}

// Active implements ClientSource.
func (p PinnedSource) Active(ctx context.Context) (lyricsprovider.Name, client.ChatClient) {
	if p.Client != nil && p.Client.IsConfigured() {
		return p.Name, p.Client
	}
	return p.Fallback.Active(ctx)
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
	case lyrics != "" && len(pastedLines(req.Lyrics)) > model.DraftMaxLyricLines:
		d["lyrics"] = "at most 96 lines"
	}
	switch req.Language {
	case model.LanguageTR, model.LanguageEN, model.LanguageFR:
	default:
		d["language"] = "must be tr, en or fr"
	}
	if req.Structure != "" && !slices.Contains(model.ValidStructures, req.Structure) {
		d["structure"] = "must be one_verse, simple, standard, extended or chorus_first"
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
		input = req.Lyrics
	}

	out := &model.SongDraft{Source: model.DraftSourceFallback}
	applyDraftDefaults(out, req.Structure)
	out.Title = fallbackTitle(input, req.Language)

	var ans *draftAnswer
	reason := "not_configured"
	if _, c := s.source.Active(ctx); c != nil && c.IsConfigured() {
		cctx, cancel := context.WithTimeout(ctx, s.timeout)
		var raw string
		var err error
		if oc, ok := c.(client.OptionChatClient); ok && s.hasOpts {
			raw, err = oc.ChatCompletionWith(cctx, draftSystemPrompt(withSections, req.Structure), draftUserPrompt(req), 0.4, s.opts)
		} else {
			raw, err = c.ChatCompletion(cctx, draftSystemPrompt(withSections, req.Structure), draftUserPrompt(req), 0.4)
		}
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
		// The title stands on its own (review M-8): the AI's is kept when it
		// is valid (1-40 characters), also when the style falls back.
		if t := strings.TrimSpace(ans.Title); t != "" && len([]rune(t)) <= model.DraftTitleMaxRunes {
			out.Title = t
		}
		if ok := applyDraftStyle(out, ans, req.Structure); ok {
			out.Source = model.DraftSourceAI
		} else {
			applyDraftDefaults(out, req.Structure)
			reason = "out_of_list"
		}
	}

	if withSections {
		out.Sections = checkedSections(ans, input)
	}
	log.Printf("draft: source=%s reason=%s", out.Source, reason)
	return out, nil
}

// applyDraftDefaults sets the fallback style; the user's structure, when
// given, wins over the default.
func applyDraftDefaults(d *model.SongDraft, structure model.Structure) {
	d.Genre = model.GenrePop
	d.Structure = model.StructureSimple
	if structure != "" {
		d.Structure = structure
	}
	d.Instruments = []model.Instrument{model.InstrumentDrums, model.InstrumentBass, model.InstrumentPiano, model.InstrumentGuitar}
	d.Density = model.DensityMedium
	d.Groove = model.GrooveStraight
}

// applyDraftStyle sets the five style fields from the answer; it changes
// nothing and returns false unless every one is a listed value. A structure
// the user picked is kept and the answer's own is ignored.
func applyDraftStyle(d *model.SongDraft, a *draftAnswer, picked model.Structure) bool {
	genre, structure := model.Genre(a.Genre), model.Structure(a.Structure)
	if picked != "" {
		structure = picked
	}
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

// checkedSections returns the AI's grouping when its lines are exactly the
// pasted lines in order (ends of a line ignored) and it respects the limits,
// else SplitLyrics. Either way the lines in the answer are the pasted ones,
// byte for byte. intro and instrumental are not sung, so a section the model
// labels so becomes a verse.
func checkedSections(a *draftAnswer, input string) []model.DraftSection {
	if secs, ok := aiSections(a, input); ok {
		return secs
	}
	return SplitLyrics(input)
}

// aiSections is the model's grouping when it is usable.
func aiSections(a *draftAnswer, input string) ([]model.DraftSection, bool) {
	if a != nil && len(a.Sections) >= 1 && len(a.Sections) <= model.DraftMaxSections {
		want := pastedLines(input)
		next := 0
		out := make([]model.DraftSection, 0, len(a.Sections))
		ok := true
		for _, s := range a.Sections {
			typ := model.SectionType(s.Type)
			if !slices.Contains(model.ValidSectionTypes, typ) || len(s.Lines) < 1 || len(s.Lines) > model.DraftMaxSectionLen {
				ok = false
				break
			}
			if typ == model.SectionIntro || typ == model.SectionInstrumental {
				typ = model.SectionVerse
			}
			lines := make([]string, len(s.Lines))
			for i, l := range s.Lines {
				if next >= len(want) || strings.TrimSpace(l) != strings.TrimSpace(want[next]) {
					ok = false
					break
				}
				lines[i] = want[next]
				next++
			}
			if !ok {
				break
			}
			out = append(out, model.DraftSection{Type: typ, Lines: lines})
		}
		if ok && next == len(want) {
			return out, true
		}
	}
	return nil, false
}

// fallbackTitle is the first non-blank line, cut to 40 characters at a word
// boundary. It is never empty: when the cut leaves nothing (a line of
// punctuation) the first 40 characters are used, and without any text the
// catalog's default title in the request's language (fr uses English: the
// catalog has tr and en).
func fallbackTitle(input string, lang model.Language) string {
	lines := pastedLines(input)
	if len(lines) == 0 {
		return defaultDraftTitle(lang)
	}
	first := strings.TrimSpace(lines[0])
	r := []rune(first)
	if len(r) <= model.DraftTitleMaxRunes {
		return first
	}
	cut := r[:model.DraftTitleMaxRunes]
	if r[model.DraftTitleMaxRunes] != ' ' {
		if i := slices.Index(reverseRunes(cut), ' '); i >= 0 && i < len(cut)-1 {
			cut = cut[:len(cut)-1-i]
		}
	}
	if t := strings.TrimRight(strings.TrimSpace(string(cut)), ",.;:-"); t != "" {
		return t
	}
	if t := strings.TrimSpace(string(r[:model.DraftTitleMaxRunes])); t != "" {
		return t
	}
	return defaultDraftTitle(lang)
}

func defaultDraftTitle(lang model.Language) string {
	if lang == model.LanguageTR {
		return i18n.Message(i18n.TR, i18n.KeyDraftDefaultTitle)
	}
	return i18n.Message(i18n.EN, i18n.KeyDraftDefaultTitle)
}

func reverseRunes(r []rune) []rune {
	out := make([]rune, len(r))
	for i, c := range r {
		out[len(r)-1-i] = c
	}
	return out
}
