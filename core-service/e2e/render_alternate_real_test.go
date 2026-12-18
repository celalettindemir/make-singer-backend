package e2e

import (
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
	"github.com/makeasinger/api/internal/model"
)

// waitRender polls a render job until it succeeds; it fails the test when the
// job fails, is canceled or runs past 20 minutes.
func waitRender(t *testing.T, app *fiber.App, jobID string, headers map[string]string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Minute)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("job %s timed out after 20 minutes", jobID)
		}
		time.Sleep(5 * time.Second)
		resp, err := doRequest(app, http.MethodGet, "/api/render/status/"+jobID, "", headers)
		if err != nil {
			t.Fatalf("status request failed: %v", err)
		}
		st := parseJSON(t, resp)
		switch model.JobStatus(st["status"].(string)) {
		case model.JobStatusFailed, model.JobStatusCanceled:
			t.Fatalf("job %s: %v", jobID, st["error"])
		case model.JobStatusSucceeded:
			return
		}
	}
}

// TestRenderAlternate_RealSuno runs a vocal render, then the first extra
// version from its unused second track, then asks the quote again. Paid:
// the first render and the separation of the second track (about 22 plus 10
// Suno credits); it needs R2 and an audio-service like the vocal e2e.
func TestRenderAlternate_RealSuno(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real Suno API test in short mode")
	}
	if os.Getenv("SUNO_E2E_CONFIRM") != "1" {
		t.Skip("paid Suno test skipped; set SUNO_E2E_CONFIRM=1 to run it")
	}

	app, cleanup := setupRealApp(t)
	defer cleanup()
	headers := map[string]string{"Authorization": "Bearer " + generateTokenFor(t, "e2e-test-user")}

	sections := []model.GuideSection{
		{ID: "v", Type: "verse", Lines: []string{"Sabah oldu yine sensiz", "Pencereden doğdu güneş"}},
		{ID: "c", Type: "chorus", Lines: []string{"Gel bu gece yanıma", "Sar beni kollarına"}},
	}
	hash := model.LyricsHash(sections)
	body := fmt.Sprintf(`{
		"projectId": "%s",
		"brief": {
			"genre": "pop", "vibes": ["warm"],
			"bpm": {"mode": "fixed", "value": 100}, "key": {"mode": "auto"},
			"structure": [{"id": "v", "type": "verse", "bars": 8}, {"id": "c", "type": "chorus", "bars": 8}]
		},
		"arrangement": {"instruments": ["drums", "bass", "piano"], "density": "medium", "groove": "straight"},
		"vocal": {
			"voice": "female", "title": "Sabah",
			"sections": [
				{"id": "v", "type": "verse", "lines": ["Sabah oldu yine sensiz", "Pencereden doğdu güneş"]},
				{"id": "c", "type": "chorus", "lines": ["Gel bu gece yanıma", "Sar beni kollarına"]}
			]
		}
	}`, uuid.New().String())

	resp, err := doRequest(app, http.MethodPost, "/api/render/start", body, headers)
	if err != nil {
		t.Fatalf("start request failed: %v", err)
	}
	assertStatus(t, resp, http.StatusAccepted)
	sourceID, _ := parseJSON(t, resp)["jobId"].(string)
	waitRender(t, app, sourceID, headers)

	quotePath := "/api/render/alternate/" + sourceID + "?lyricsHash=" + hash
	resp, err = doRequest(app, http.MethodGet, quotePath, "", headers)
	if err != nil {
		t.Fatalf("quote request failed: %v", err)
	}
	assertStatus(t, resp, http.StatusOK)
	quote := parseJSON(t, resp)
	if quote["available"] != true || quote["cost"] != float64(10) {
		t.Fatalf("quote = %v, want available at 10", quote)
	}

	resp, err = doRequest(app, http.MethodPost, "/api/render/alternate/"+sourceID, fmt.Sprintf(`{"lyricsHash":"%s"}`, hash), headers)
	if err != nil {
		t.Fatalf("alternate start failed: %v", err)
	}
	assertStatus(t, resp, http.StatusAccepted)
	altID, _ := parseJSON(t, resp)["jobId"].(string)
	waitRender(t, app, altID, headers)

	resp, err = doRequest(app, http.MethodGet, "/api/render/result/"+altID, "", headers)
	if err != nil {
		t.Fatalf("result request failed: %v", err)
	}
	assertStatus(t, resp, http.StatusOK)
	stems, _ := parseJSON(t, resp)["stems"].([]any)
	if len(stems) == 0 {
		t.Fatal("expected stems in the alternate result")
	}
	if first, _ := stems[0].(map[string]any); first["instrument"] != "vocal" {
		t.Fatalf("expected the first stem to be the vocal: %v", first)
	}

	resp, err = doRequest(app, http.MethodGet, quotePath, "", headers)
	if err != nil {
		t.Fatalf("second quote failed: %v", err)
	}
	assertStatus(t, resp, http.StatusOK)
	again := parseJSON(t, resp)
	if again["available"] != false || again["reason"] != "used" {
		t.Fatalf("second quote = %v, want used", again)
	}
}
