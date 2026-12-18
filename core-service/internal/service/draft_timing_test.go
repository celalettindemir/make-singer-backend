package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/config"
	"github.com/makeasinger/api/internal/lyricsprovider"
	"github.com/makeasinger/api/internal/model"
)

// timedChat wraps the real provider client and records the draft call: how
// long the provider took and what it answered.
type timedChat struct {
	client.OptionChatClient
	mu  sync.Mutex
	dur time.Duration
	raw string
	err error
}

func (t *timedChat) ChatCompletionWith(ctx context.Context, s, u string, temp float64, o client.ChatOptions) (string, error) {
	start := time.Now()
	raw, err := t.OptionChatClient.ChatCompletionWith(ctx, s, u, temp, o)
	t.mu.Lock()
	t.dur, t.raw, t.err = time.Since(start), raw, err
	t.mu.Unlock()
	return raw, err
}

const timingPasted = `Yağmur yağıyor camın ardında
Bir ses duyuyorum uzaktan
Geçen yazdan kalan bir şarkı
Dönüp duruyor kalbimde

Gel de bir daha söyle bana
Gecenin sonuna kadar
Ellerim ellerinde kalsın
Sabaha kadar uyanık

Yağmur yağıyor camın ardında
Bir ses duyuyorum uzaktan
Geçen yazdan kalan bir şarkı
Dönüp duruyor kalbimde

Sokaklar ıslak ışıklar sönük
Adımlarım seni arıyor
Her köşede bir hatıra
Her hatırada bir yüzün

Gel de bir daha söyle bana
Gecenin sonuna kadar
Ellerim ellerinde kalsın
Sabaha kadar uyanık

Son kez bak gözlerime
Sonra bırak giden olsun
Şarkı bitsin ışık sönsün
Ben seni hep böyle sevdim`

// TestDraftTiming_RealProvider measures the draft call through the real
// provider client with the production draft settings. It costs a few cents
// and only runs with DRAFT_TIMING_CONFIRM=1; the provider keys come from the
// environment and are never printed. Target: every call under 5 s and valid.
func TestDraftTiming_RealProvider(t *testing.T) {
	if os.Getenv("DRAFT_TIMING_CONFIRM") != "1" {
		t.Skip("paid test: set DRAFT_TIMING_CONFIRM=1")
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	var real client.OptionChatClient
	var name string
	switch {
	case cfg.Lyrics.DefaultProvider == "openai" && cfg.OpenAI.APIKey != "":
		real, name = client.NewOpenAIClient(&cfg.OpenAI), "openai"
	case cfg.Lyrics.DefaultProvider == "anthropic" && cfg.Anthropic.APIKey != "":
		real, name = client.NewAnthropicClient(&cfg.Anthropic), "anthropic"
	case cfg.Groq.APIKey != "":
		real, name = client.NewGroqClient(&cfg.Groq), "groq"
	case cfg.OpenAI.APIKey != "":
		real, name = client.NewOpenAIClient(&cfg.OpenAI), "openai"
	case cfg.Anthropic.APIKey != "":
		real, name = client.NewAnthropicClient(&cfg.Anthropic), "anthropic"
	default:
		t.Fatal("no provider key in the environment")
	}
	t.Logf("provider %s, draft effort %q, max tokens %d", name, cfg.Draft.ReasoningEffort, cfg.Draft.MaxTokens)

	cases := []struct {
		name string
		req  model.SongDraftRequest
	}{
		{"idea 1", model.SongDraftRequest{Idea: "Yaz akşamında deniz kenarında eski bir dostu özleyen birinin şarkısı", Language: "tr", Mood: "dreamy"}},
		{"idea 2", model.SongDraftRequest{Idea: "Sabaha kadar dans etmek isteyen enerjik bir kalabalık için bir şarkı", Language: "tr", Mood: "energetic"}},
		{"idea 3", model.SongDraftRequest{Idea: "Annemin mutfağında kokan tarçın ve geçmiş zaman", Language: "tr", Mood: "sad"}},
		{"lyrics 1", model.SongDraftRequest{Lyrics: timingPasted, Language: "tr", Mood: "romantic"}},
		{"lyrics 2", model.SongDraftRequest{Lyrics: timingPasted, Language: "tr", Mood: "sad"}},
	}
	allOK := true
	for _, c := range cases {
		tc := &timedChat{OptionChatClient: real}
		svc := NewDraftService(lyricsprovider.Fixed(tc), 30*time.Second).
			WithChatOptions(client.ChatOptions{ReasoningEffort: cfg.Draft.ReasoningEffort, MaxTokens: cfg.Draft.MaxTokens})
		req := c.req
		start := time.Now()
		got, err := svc.Draft(context.Background(), &req)
		total := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		valid := tc.err == nil && got.Source == model.DraftSourceAI
		if valid && req.Lyrics != "" {
			var a draftAnswer
			valid = json.Unmarshal([]byte(extractJSON(tc.raw)), &a) == nil
			if valid {
				_, valid = aiSections(&a, req.Lyrics)
			}
		}
		under := tc.dur < 5*time.Second
		allOK = allOK && valid && under
		errNote := ""
		if tc.err != nil {
			errNote = " error=" + strings.SplitN(fmt.Sprint(tc.err), ":", 2)[0]
		}
		t.Logf("%-9s provider %5.2fs, total %5.2fs, valid=%v, source=%s, answer %d bytes%s",
			c.name, tc.dur.Seconds(), total.Seconds(), valid, got.Source, len(tc.raw), errNote)
	}
	if !allOK {
		t.Errorf("target missed: every call must be under 5 s and valid")
	}
}
