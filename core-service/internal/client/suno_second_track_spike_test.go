package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/makeasinger/api/internal/config"
)

// TestSunoSecondTrack_Spike is a paid, one-off check (about 22 Suno credits):
// does vocal separation and get-timestamped-lyrics work on the SECOND track of
// a generation? Run only with SUNO_SPIKE_CONFIRM=1 and SUNO_API_KEY. Set
// SUNO_SPIKE_TASK_ID to reuse an already generated task instead of paying again.
func TestSunoSecondTrack_Spike(t *testing.T) {
	if os.Getenv("SUNO_SPIKE_CONFIRM") != "1" || os.Getenv("SUNO_API_KEY") == "" {
		t.Skip("paid spike: set SUNO_SPIKE_CONFIRM=1 and SUNO_API_KEY")
	}
	cb := os.Getenv("SUNO_CALLBACK_URL")
	if cb == "" {
		cb = "https://makesinger.devcel.app/api/webhooks/suno/spike"
	}
	c := NewSunoClient(&config.SunoConfig{
		APIKey:      os.Getenv("SUNO_API_KEY"),
		BaseURL:     "https://api.sunoapi.org",
		Model:       "V6",
		CallbackURL: cb,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	dir := filepath.Join(os.TempDir(), "suno-spike")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	step := func(name string, start time.Time) {
		t.Logf("STEP %s took %s", name, time.Since(start).Round(time.Second))
	}

	taskID := os.Getenv("SUNO_SPIKE_TASK_ID")
	if taskID == "" {
		st := time.Now()
		var err error
		taskID, err = c.GenerateMusic(ctx, &GenerateMusicRequest{
			Style:       "turkish pop, warm, mid tempo",
			Title:       "Spike Sarki",
			Lyrics:      "[Verse]\nSabah olunca pencereden bakarim\nDenizin sesi gelir icime akarim\n\n[Chorus]\nSen yanimdayken dunya guzel\nBu sarki bitmesin hic gitmesin gece",
			VocalGender: "f",
		})
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		t.Logf("TASK_ID %s (reuse with SUNO_SPIKE_TASK_ID)", taskID)
		if _, err := c.WaitMusic(ctx, taskID, 10*time.Second, 15*time.Minute); err != nil {
			t.Fatalf("wait music (task %s): %v", taskID, err)
		}
		step("generate+wait", st)
	}

	// raw record-info: all sunoData
	var info struct {
		Response *struct {
			SunoData []struct {
				ID       string  `json:"id"`
				AudioURL string  `json:"audio_url"`
				Duration float64 `json:"duration"`
			} `json:"sunoData"`
		} `json:"response"`
	}
	if err := c.get(ctx, "/api/v1/generate/record-info?taskId="+url.QueryEscape(taskID), &info); err != nil {
		t.Fatalf("record-info: %v", err)
	}
	if info.Response == nil || len(info.Response.SunoData) < 2 {
		t.Fatalf("expected >= 2 tracks, got %+v", info.Response)
	}
	tracks := info.Response.SunoData
	t.Logf("IDS %q %q durations %.1f %.1f", tracks[0].ID, tracks[1].ID, tracks[0].Duration, tracks[1].Duration)

	download := func(name, u string) int {
		resp, err := http.Get(u)
		if err != nil {
			t.Fatalf("download %s: %v", name, err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("download %s: status %d err %v", name, resp.StatusCode, err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("FILE %s %d bytes", p, len(b))
		return len(b)
	}
	download("track1.mp3", tracks[0].AudioURL)
	download("track2.mp3", tracks[1].AudioURL)

	st := time.Now()
	sepID, err := c.SeparateVocal(ctx, taskID, tracks[1].ID)
	if err != nil {
		t.Fatalf("separate vocal: %v", err)
	}
	t.Logf("SEP_TASK_ID %s", sepID)
	sep, err := c.WaitSeparated(ctx, sepID, 5*time.Second, 5*time.Minute)
	step("separation", st)
	if err != nil || sep.VocalURL == "" || sep.InstrumentalURL == "" {
		t.Fatalf("separation failed: %v %+v", err, sep)
	}
	if n := download("track2-vocal.mp3", sep.VocalURL); n < 100<<10 {
		t.Errorf("vocal too small: %d", n)
	}
	if n := download("track2-instrumental.mp3", sep.InstrumentalURL); n < 100<<10 {
		t.Errorf("instrumental too small: %d", n)
	}

	st = time.Now()
	w1, err1 := c.TimestampedLyrics(ctx, taskID, tracks[0].ID)
	w2, err2 := c.TimestampedLyrics(ctx, taskID, tracks[1].ID)
	step("timestamps", st)
	t.Logf("TIMINGS track1 err=%v words=%d share=%.2f; track2 err=%v words=%d share=%.2f", err1, len(w1), spikeSuccessShare(w1), err2, len(w2), spikeSuccessShare(w2))
	if err2 != nil {
		t.Fatalf("timings of track 2: %v", err2)
	}
	if s := spikeSuccessShare(w2); s < 0.6 {
		t.Errorf("success share %.2f < 0.6", s)
	}
	if spikeSameTimings(w1, w2) {
		t.Errorf("timings of track 2 equal track 1")
	}
	t.Logf("first words track2: %s", fmt.Sprint(w2[:min(5, len(w2))]))
}

func spikeSuccessShare(w []AlignedWord) float64 {
	if len(w) == 0 {
		return 0
	}
	n := 0
	for _, x := range w {
		if x.Success {
			n++
		}
	}
	return float64(n) / float64(len(w))
}

func spikeSameTimings(a, b []AlignedWord) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	for i := range a {
		if a[i].StartS != b[i].StartS || a[i].EndS != b[i].EndS {
			return false
		}
	}
	return true
}
