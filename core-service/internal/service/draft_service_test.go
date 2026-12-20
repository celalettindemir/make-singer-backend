package service

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/lyricsprovider"
	"github.com/makeasinger/api/internal/model"
)

type fakeChat struct {
	answer     string
	err        error
	block      bool
	configured bool
	calls      atomic.Int32
}

func (f *fakeChat) ChatCompletion(ctx context.Context, system, user string, temperature float64) (string, error) {
	f.calls.Add(1)
	if f.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return f.answer, f.err
}
func (f *fakeChat) ChatStream(context.Context, string, string, float64, func(string) error) error {
	return errors.New("not used")
}
func (f *fakeChat) Temperatures() (float64, float64) { return 0.7, 0.7 }
func (f *fakeChat) IsConfigured() bool               { return f.configured }

var _ client.ChatClient = (*fakeChat)(nil)

func newFake(answer string) *fakeChat { return &fakeChat{answer: answer, configured: true} }

func draftSvc(f client.ChatClient, timeout time.Duration) *DraftService {
	return NewDraftService(lyricsprovider.Fixed(f), timeout)
}

func ideaReq() *model.SongDraftRequest {
	return &model.SongDraftRequest{Idea: "yaz yagmuru", Language: model.LanguageTR, Mood: model.MoodDreamy}
}

func assertDefaults(t *testing.T, got *model.SongDraft) {
	t.Helper()
	if got.Source != "fallback" || got.Genre != "pop" || got.Structure != "simple" ||
		!reflect.DeepEqual(got.Instruments, []model.Instrument{"drums", "bass", "piano", "guitar"}) ||
		got.Density != "medium" || got.Groove != "straight" {
		t.Fatalf("not the defaults: %+v", got)
	}
}

func TestDraft_AIAnswerUsed(t *testing.T) {
	f := newFake(`{"title":"Yaz Yağmuru","genre":"rock","structure":"standard","instruments":["drums","bass","guitar"],"density":"full","groove":"straight"}`)
	got, err := draftSvc(f, time.Second).Draft(context.Background(), ideaReq())
	if err != nil {
		t.Fatal(err)
	}
	if got.Source != "ai" || got.Genre != "rock" || got.Structure != "standard" || got.Sections != nil || got.Title != "Yaz Yağmuru" {
		t.Fatalf("got %+v", got)
	}
	if got.Density != "full" || len(got.Instruments) != 3 {
		t.Fatalf("got %+v", got)
	}
}

func TestDraft_OutOfListValueFallsBack(t *testing.T) {
	for name, answer := range map[string]string{
		"genre":      `{"title":"T","genre":"kpop","structure":"standard","instruments":["drums"],"density":"full","groove":"swing"}`,
		"instrument": `{"title":"T","genre":"rock","structure":"standard","instruments":["drums","woodwinds"],"density":"full","groove":"swing"}`,
		"structure":  `{"title":"T","genre":"rock","structure":"long","instruments":["drums"],"density":"full","groove":"swing"}`,
		"missing":    `{"title":"T","genre":"rock"}`,
		"duplicate":  `{"title":"T","genre":"rock","structure":"standard","instruments":["drums","drums"],"density":"full","groove":"swing"}`,
		"notjson":    `uzgunum`,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := draftSvc(newFake(answer), time.Second).Draft(context.Background(), ideaReq())
			if err != nil {
				t.Fatal(err)
			}
			assertDefaults(t, got)
			if name != "notjson" && got.Title != "T" {
				t.Errorf("valid title dropped: %q", got.Title)
			}
		})
	}
}

func TestDraft_TimeoutReturnsDefaults(t *testing.T) {
	start := time.Now()
	got, err := draftSvc(&fakeChat{block: true, configured: true}, 50*time.Millisecond).Draft(context.Background(), ideaReq())
	if err != nil || time.Since(start) > time.Second {
		t.Fatalf("err %v after %v", err, time.Since(start))
	}
	assertDefaults(t, got)
	if got.Title != "yaz yagmuru" {
		t.Errorf("title = %q", got.Title)
	}
}

func TestDraft_ProviderErrorFallsBack(t *testing.T) {
	got, err := draftSvc(&fakeChat{err: errors.New("boom"), configured: true}, time.Second).Draft(context.Background(), ideaReq())
	if err != nil {
		t.Fatal(err)
	}
	assertDefaults(t, got)
}

func TestDraft_ChangedLinesFallBackToSplit(t *testing.T) {
	f := newFake(`{"title":"T","genre":"rock","structure":"standard","instruments":["drums"],"density":"full","groove":"swing",
		"sections":[{"type":"verse","lines":["a","B"]},{"type":"chorus","lines":["c","d"]}]}`)
	req := &model.SongDraftRequest{Lyrics: "a\nb\n\nc\nd", Language: model.LanguageTR, Mood: model.MoodSad}
	got, err := draftSvc(f, time.Second).Draft(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	want := []model.DraftSection{{Type: "verse", Lines: []string{"a", "b"}}, {Type: "verse", Lines: []string{"c", "d"}}}
	if !reflect.DeepEqual(got.Sections, want) {
		t.Fatalf("sections = %+v", got.Sections)
	}
	if got.Source != "ai" {
		t.Errorf("a section mismatch alone must not set fallback, source = %s", got.Source)
	}
}

func TestDraft_MatchingSectionsKept(t *testing.T) {
	f := newFake(`{"title":"T","genre":"rock","structure":"standard","instruments":["drums"],"density":"full","groove":"swing",
		"sections":[{"type":"verse","lines":["a"," b "]},{"type":"chorus","lines":["c","d"]}]}`)
	req := &model.SongDraftRequest{Lyrics: "a\nb\n\nc\nd", Language: model.LanguageTR, Mood: model.MoodSad}
	got, _ := draftSvc(f, time.Second).Draft(context.Background(), req)
	want := []model.DraftSection{{Type: "verse", Lines: []string{"a", "b"}}, {Type: "chorus", Lines: []string{"c", "d"}}}
	if !reflect.DeepEqual(got.Sections, want) {
		t.Fatalf("sections = %+v", got.Sections)
	}
}

func TestDraft_IdeaNeverGetsSections(t *testing.T) {
	f := newFake(`{"title":"T","genre":"rock","structure":"standard","instruments":["drums"],"density":"full","groove":"swing","sections":[{"type":"verse","lines":["a"]}]}`)
	got, _ := draftSvc(f, time.Second).Draft(context.Background(), ideaReq())
	if got.Sections != nil {
		t.Fatalf("sections = %+v", got.Sections)
	}
}

func TestDraft_EmptyInput(t *testing.T) {
	cases := map[string]*model.SongDraftRequest{
		"blank idea":  {Idea: "   ", Language: "tr", Mood: "sad"},
		"both":        {Idea: "x", Lyrics: "y", Language: "tr", Mood: "sad"},
		"neither":     {Language: "tr", Mood: "sad"},
		"idea long":   {Idea: string(make([]rune, 501)) + "x", Language: "tr", Mood: "sad"},
		"bad mood":    {Idea: "x", Language: "tr", Mood: "angry"},
		"bad lang":    {Idea: "x", Language: "de", Mood: "sad"},
		"too many ln": {Lyrics: repeatLines(97), Language: "tr", Mood: "sad"},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake("{}")
			_, err := draftSvc(f, time.Second).Draft(context.Background(), req)
			var inv *DraftInvalidError
			if !errors.Is(err, ErrDraftInvalid) || !errors.As(err, &inv) || len(inv.Details) == 0 {
				t.Fatalf("err = %v", err)
			}
			if f.calls.Load() != 0 {
				t.Fatal("the AI was called")
			}
		})
	}
}

func repeatLines(n int) string {
	s := ""
	for i := 0; i < n; i++ {
		s += "l\n"
	}
	return s
}

func TestDraft_MockProviderFallsBack(t *testing.T) {
	for _, c := range []client.ChatClient{nil, &fakeChat{configured: false}} {
		got, err := draftSvc(c, time.Second).Draft(context.Background(), ideaReq())
		if err != nil {
			t.Fatal(err)
		}
		assertDefaults(t, got)
	}
}

func TestDraft_TitleCutAtWordBoundary(t *testing.T) {
	req := &model.SongDraftRequest{Idea: "bu cok uzun bir fikir cumlesi ve kirk karakteri kesinlikle asiyor", Language: "tr", Mood: "sad"}
	got, _ := draftSvc(&fakeChat{err: errors.New("x"), configured: true}, time.Second).Draft(context.Background(), req)
	if got.Title != "bu cok uzun bir fikir cumlesi ve kirk" || len([]rune(got.Title)) > 40 {
		t.Fatalf("title = %q", got.Title)
	}
}

// optFake is a provider that takes per-call options and records them.
type optFake struct {
	fakeChat
	plain atomic.Int32
	opts  client.ChatOptions
	user  string
}

func (f *optFake) ChatCompletion(ctx context.Context, s, u string, t float64) (string, error) {
	f.plain.Add(1)
	return f.fakeChat.ChatCompletion(ctx, s, u, t)
}

func (f *optFake) ChatCompletionWith(ctx context.Context, s, u string, t float64, o client.ChatOptions) (string, error) {
	f.opts, f.user = o, u
	return f.fakeChat.ChatCompletion(ctx, s, u, t)
}

var _ client.OptionChatClient = (*optFake)(nil)

const goodStyle = `"genre":"rock","structure":"standard","instruments":["drums"],"density":"full","groove":"swing"`

func TestDraft_UsesItsOwnFastSettings(t *testing.T) {
	f := &optFake{fakeChat: *newFake(`{"title":"T",` + goodStyle + `}`)}
	svc := draftSvc(f, time.Second).WithChatOptions(client.ChatOptions{ReasoningEffort: "minimal", MaxTokens: 1500})
	if _, err := svc.Draft(context.Background(), ideaReq()); err != nil {
		t.Fatal(err)
	}
	if f.opts.ReasoningEffort != "minimal" || f.opts.MaxTokens != 1500 || f.plain.Load() != 0 {
		t.Fatalf("opts = %+v, plain calls = %d", f.opts, f.plain.Load())
	}
}

func TestDraft_IdeaWithBlankLyricsSendsTheIdea(t *testing.T) {
	f := &optFake{fakeChat: *newFake(`{"title":"T",` + goodStyle + `}`)}
	req := &model.SongDraftRequest{Idea: "deniz kenarı", Lyrics: "   ", Language: "tr", Mood: "sad"}
	got, err := draftSvc(f, time.Second).WithChatOptions(client.ChatOptions{}).Draft(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.user, "Idea:\ndeniz kenarı") || strings.Contains(f.user, "Lyrics:") || got.Sections != nil {
		t.Fatalf("prompt = %q sections = %v", f.user, got.Sections)
	}
}

func TestDraft_FallbackTitleNeverEmpty(t *testing.T) {
	fail := &fakeChat{err: errors.New("x"), configured: true}
	cases := []struct {
		name, text, lang, want string
	}{
		{"punctuation only over 40", strings.Repeat("-", 45), "tr", strings.Repeat("-", 40)},
		{"blank-ish tr", " ", "tr", "Yeni şarkı"},
		{"blank-ish en", " ", "en", "New song"},
		{"blank-ish fr uses en", " ", "fr", "New song"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := fallbackTitle(c.text, model.Language(c.lang)); got != c.want {
				t.Fatalf("title = %q, want %q", got, c.want)
			}
		})
	}
	got, _ := draftSvc(fail, time.Second).Draft(context.Background(),
		&model.SongDraftRequest{Lyrics: strings.Repeat(".", 45), Language: "tr", Mood: "sad"})
	if got.Title == "" {
		t.Fatal("empty title")
	}
}

// The title is valid on its own (review M-8): a valid AI title survives an
// off-list style, an over-long or blank one is replaced by the text's.
func TestDraft_FallbackKeepsOnlyAValidAITitle(t *testing.T) {
	bad := `"genre":"nope","structure":"standard","instruments":["drums"],"density":"full","groove":"swing"`
	for title, want := range map[string]string{
		"AI Title":              "AI Title",
		strings.Repeat("x", 41): "yaz yagmuru",
		"   ":                   "yaz yagmuru",
	} {
		got, _ := draftSvc(newFake(`{"title":`+strconv.Quote(title)+`,`+bad+`}`), time.Second).Draft(context.Background(), ideaReq())
		if got.Source != "fallback" || got.Title != want {
			t.Fatalf("title %q: source %s title %q", title, got.Source, got.Title)
		}
	}
}

func TestDraft_SungSectionsNeverGetIntroOrInstrumental(t *testing.T) {
	f := newFake(`{"title":"T",` + goodStyle + `,"sections":[{"type":"intro","lines":["a"]},{"type":"instrumental","lines":["b"]},{"type":"bridge","lines":["c"]}]}`)
	req := &model.SongDraftRequest{Lyrics: "a\nb\nc", Language: "tr", Mood: "sad"}
	got, _ := draftSvc(f, time.Second).Draft(context.Background(), req)
	want := []model.DraftSection{{Type: "verse", Lines: []string{"a"}}, {Type: "verse", Lines: []string{"b"}}, {Type: "bridge", Lines: []string{"c"}}}
	if !reflect.DeepEqual(got.Sections, want) {
		t.Fatalf("sections = %+v", got.Sections)
	}
	if strings.Contains(draftSystemPrompt(true, ""), "intro") || strings.Contains(draftSystemPrompt(true, ""), "instrumental") {
		t.Fatal("the prompt offers intro or instrumental")
	}
}

// Pasted lines come back byte for byte; only blank lines are dropped.
func TestDraft_PastedLinesComeBackExact(t *testing.T) {
	long := strings.Repeat("ş", 500)
	cases := []struct {
		name, in string
		want     [][]string // sections
	}{
		{"crlf", "a\r\nb\r\n\r\nc", [][]string{{"a", "b"}, {"c"}}},
		{"lone cr", "a\rb\r\rc", [][]string{{"a", "b"}, {"c"}}},
		{"u2028", "a b  c", [][]string{{"a", "b"}, {"c"}}},
		{"tabs and trailing spaces kept", "\tla la  \n\t\tb \t", [][]string{{"\tla la  ", "\t\tb \t"}}},
		{"emoji", "ay 🌙 gece\n💛", [][]string{{"ay 🌙 gece", "💛"}}},
		{"500 chars", long + "\nx", [][]string{{long, "x"}}},
		{"whitespace-only lines are separators", "a\n \t \nb", [][]string{{"a"}, {"b"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := &model.SongDraftRequest{Lyrics: c.in, Language: "tr", Mood: "sad"}
			// Fallback split.
			got, err := draftSvc(&fakeChat{err: errors.New("x"), configured: true}, time.Second).Draft(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(sectionLines(got.Sections), c.want) {
				t.Fatalf("fallback sections = %q", sectionLines(got.Sections))
			}
			// An AI answer that echoes the lines with edges trimmed is accepted,
			// but the answer still carries the pasted bytes.
			var secs []string
			for _, s := range c.want {
				var ls []string
				for _, l := range s {
					ls = append(ls, strconv.Quote(strings.TrimSpace(l)))
				}
				secs = append(secs, `{"type":"verse","lines":[`+strings.Join(ls, ",")+`]}`)
			}
			f := newFake(`{"title":"T",` + goodStyle + `,"sections":[` + strings.Join(secs, ",") + `]}`)
			got, _ = draftSvc(f, time.Second).Draft(context.Background(), req)
			if !reflect.DeepEqual(sectionLines(got.Sections), c.want) {
				t.Fatalf("ai sections = %q", sectionLines(got.Sections))
			}
		})
	}
}

func sectionLines(ss []model.DraftSection) [][]string {
	var out [][]string
	for _, s := range ss {
		out = append(out, s.Lines)
	}
	return out
}

func TestDraft_LineCountLimit(t *testing.T) {
	for n, ok := range map[int]bool{96: true, 97: false} {
		req := &model.SongDraftRequest{Lyrics: strings.ReplaceAll(repeatLines(n), "\n", "\r\n"), Language: "tr", Mood: "sad"}
		_, err := draftSvc(&fakeChat{err: errors.New("x"), configured: true}, time.Second).Draft(context.Background(), req)
		if ok != (err == nil) {
			t.Fatalf("%d lines: err = %v", n, err)
		}
	}
}

func TestDraft_OnlyBlankLinesIsInvalid(t *testing.T) {
	for _, in := range []string{"\n\n\n", "\r\n \r\n", "   \t", "\r\r"} {
		req := &model.SongDraftRequest{Lyrics: in, Language: "tr", Mood: "sad"}
		_, err := draftSvc(&fakeChat{configured: true}, time.Second).Draft(context.Background(), req)
		if !errors.Is(err, ErrDraftInvalid) {
			t.Fatalf("%q: err = %v", in, err)
		}
	}
}

func TestPinnedSource_UsesItsClientWhenConfigured(t *testing.T) {
	pinned, other := newFake(`{}`), newFake(`{}`)
	src := PinnedSource{Name: lyricsprovider.Groq, Client: pinned, Fallback: lyricsprovider.Fixed(other)}
	name, c := src.Active(context.Background())
	if name != lyricsprovider.Groq || c != client.ChatClient(pinned) {
		t.Fatalf("got %q %v, want the pinned groq client", name, c)
	}
}

func TestPinnedSource_FallsBackWithoutAKey(t *testing.T) {
	pinned, other := &fakeChat{configured: false}, newFake(`{}`)
	src := PinnedSource{Name: lyricsprovider.Groq, Client: pinned, Fallback: lyricsprovider.Fixed(other)}
	if _, c := src.Active(context.Background()); c != client.ChatClient(other) {
		t.Fatalf("got %v, want the fallback client", c)
	}
	if _, c := (PinnedSource{Fallback: lyricsprovider.Fixed(other)}).Active(context.Background()); c != client.ChatClient(other) {
		t.Fatalf("nil client: got %v, want the fallback client", c)
	}
}

func TestDraft_GivenStructureKeptOnAIPath(t *testing.T) {
	// The model's own structure (or none at all) never overrides the user's.
	for _, answer := range []string{
		`{"title":"T","genre":"rock","structure":"extended","instruments":["drums"],"density":"full","groove":"swing"}`,
		`{"title":"T","genre":"rock","instruments":["drums"],"density":"full","groove":"swing"}`,
	} {
		req := ideaReq()
		req.Structure = model.StructureOneVerse
		got, err := draftSvc(newFake(answer), time.Second).Draft(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if got.Source != "ai" || got.Structure != "one_verse" || got.Genre != "rock" {
			t.Fatalf("got %+v", got)
		}
	}
}

func TestDraft_GivenStructureKeptOnFallbackPaths(t *testing.T) {
	for name, f := range map[string]*fakeChat{
		"provider error": {err: errors.New("boom"), configured: true},
		"not configured": {configured: false},
		"out of list":    newFake(`{"title":"T","genre":"kpop","instruments":["drums"],"density":"full","groove":"swing"}`),
	} {
		req := ideaReq()
		req.Structure = model.StructureExtended
		got, err := draftSvc(f, time.Second).Draft(context.Background(), req)
		if err != nil {
			t.Fatal(name, err)
		}
		if got.Source != "fallback" || got.Structure != "extended" {
			t.Fatalf("%s: got %+v", name, got)
		}
	}
}

func TestDraft_InvalidStructureRejected(t *testing.T) {
	req := ideaReq()
	req.Structure = "long"
	_, err := draftSvc(newFake("{}"), time.Second).Draft(context.Background(), req)
	var inv *DraftInvalidError
	if !errors.As(err, &inv) || inv.Details["structure"] == "" {
		t.Fatalf("err = %v", err)
	}
}

func TestDraft_PromptAsksForStructureOnlyWhenNotGiven(t *testing.T) {
	if !strings.Contains(draftSystemPrompt(false, ""), `"structure"`) {
		t.Fatal("absent: the model must be asked for a structure")
	}
	if strings.Contains(draftSystemPrompt(false, model.StructureSimple), `"structure"`) {
		t.Fatal("given: the model must not be asked for a structure")
	}
}

func TestDraft_AbsentStructureStillPicksByAI(t *testing.T) {
	f := newFake(`{"title":"T","genre":"rock","structure":"standard","instruments":["drums"],"density":"full","groove":"swing"}`)
	got, _ := draftSvc(f, time.Second).Draft(context.Background(), ideaReq())
	if got.Structure != "standard" {
		t.Fatalf("got %+v", got)
	}
}
