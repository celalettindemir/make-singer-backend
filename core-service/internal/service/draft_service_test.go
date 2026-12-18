package service

import (
	"context"
	"errors"
	"reflect"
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
