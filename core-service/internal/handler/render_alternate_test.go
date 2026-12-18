package handler

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v2"
	"github.com/hibiken/asynq"
	"github.com/makeasinger/api/internal/config"
	"github.com/makeasinger/api/internal/credit"
	"github.com/makeasinger/api/internal/jobs"
	"github.com/makeasinger/api/internal/middleware"
	"github.com/makeasinger/api/internal/model"
	"github.com/makeasinger/api/internal/service"
)

const altSourceJobID = "6f1c2a10-0000-4000-8000-0000000000b1"

type altHarness struct {
	app  *fiber.App
	fake *credit.FakeSpender
	repo *jobs.MemoryStore
	hash string
}

func newAltHarness(t *testing.T, limit fiber.Handler) *altHarness {
	t.Helper()
	rdb := liveRedis(t)
	repo := jobs.NewMemoryStore(nil)
	aq := asynq.NewClient(asynq.RedisClientOpt{Addr: "localhost:6379", DB: 12})
	t.Cleanup(func() { _ = aq.Close() })
	fake := &credit.FakeSpender{Bal: 302}
	svc := service.NewRenderService(repo, aq, nil, &config.R2Config{}).WithCredits(fake).
		WithAlternate(true, 312*time.Hour, service.AlternateCosts{Mix: 23, Alternate: 10})
	h := NewRenderHandler(svc, validator.New())
	app := fiber.New()
	if limit == nil {
		limit = middleware.NewRateLimiter(rdb, nil).RenderLimit(5)
	}
	app.Get("/alternate/:jobId", asUser("kullanici-a"), h.QuoteAlternate)
	app.Post("/alternate/:jobId", asUser("kullanici-a"), limit, h.StartAlternate)
	app.Post("/start", asUser("kullanici-a"), limit, h.Start)

	sections := []model.GuideSection{{ID: "verse-0", Type: "verse", Lines: []string{"Merhaba", "dünya"}}}
	payload, _ := json.Marshal(&model.RenderJobPayload{
		OwnerID: "kullanici-a", ProjectID: "11111111-1111-4111-8111-111111111111", StemMode: model.StemModeMix,
		Vocal: &model.VocalRequest{Voice: model.VoiceFemale, Sections: sections},
	})
	result, _ := json.Marshal(&model.RenderResultRecord{
		ID: "r1", Alternate: &model.AlternateTrackRecord{TaskID: "t1", AudioID: "a2", GeneratedAt: time.Now().Add(-time.Hour)},
	})
	job := &model.Job{ID: altSourceJobID, Type: model.JobTypeRender, OwnerID: "kullanici-a", Status: model.JobStatusQueued, Payload: payload}
	if err := repo.Create(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if err := repo.Update(t.Context(), altSourceJobID, func(j *model.Job) error {
		j.Status, j.Result = model.JobStatusSucceeded, result
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return &altHarness{app: app, fake: fake, repo: repo, hash: model.LyricsHash(sections)}
}

func (h *altHarness) do(t *testing.T, method, path, body string) (int, map[string]any, http.Header) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", "en")
	resp, err := h.app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("body %q: %v", raw, err)
	}
	return resp.StatusCode, out, resp.Header
}

func keysOf(m map[string]any) []string {
	var k []string
	for key := range m {
		k = append(k, key)
	}
	return k
}

func sameKeys(t *testing.T, got map[string]any, example string) {
	t.Helper()
	var want map[string]any
	if err := json.Unmarshal([]byte(example), &want); err != nil {
		t.Fatal(err)
	}
	g, w := keysOf(got), keysOf(want)
	if len(g) != len(w) {
		t.Fatalf("keys %v, want %v", g, w)
	}
	for k := range want {
		if _, ok := got[k]; !ok {
			t.Fatalf("keys %v, want %v", g, w)
		}
	}
}

// The examples of the contract (native/api/examples), copied verbatim.
const (
	exQuote = `{"available": true, "cost": 10, "availableUntil": "2026-12-31T09:22:30Z", "reason": null}`
	exUsed  = `{"available": false, "cost": 23, "availableUntil": null, "reason": "used"}`
	exStart = `{"jobId": "4e7d1c2a-9b3f-4a68-8d51-0c2e6f7a9b13", "status": "queued", "estimatedDuration": 45, "createdAt": "2026-12-19T10:05:00Z", "balance": 302}`
	ex409   = `{"error": {"code": "ALTERNATE_UNAVAILABLE", "message": "The first extra version is no longer available.", "details": {"reason": "used", "cost": 23}}}`
)

func TestRenderAlternate_QuoteMatchesExample(t *testing.T) {
	h := newAltHarness(t, nil)
	code, body, _ := h.do(t, http.MethodGet, "/alternate/"+altSourceJobID+"?lyricsHash="+h.hash, "")
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	sameKeys(t, body, exQuote)
	if body["available"] != true || body["cost"] != float64(10) || body["reason"] != nil {
		t.Errorf("body = %v", body)
	}
	if _, err := time.Parse(time.RFC3339, body["availableUntil"].(string)); err != nil {
		t.Errorf("availableUntil = %v", body["availableUntil"])
	}
	// Another hash: refused, shaped like the "used" example.
	other := strings.Repeat("0", 64)
	_, body, _ = h.do(t, http.MethodGet, "/alternate/"+altSourceJobID+"?lyricsHash="+other, "")
	sameKeys(t, body, exUsed)
	if body["available"] != false || body["cost"] != float64(23) || body["availableUntil"] != nil || body["reason"] != "lyrics_changed" {
		t.Errorf("body = %v", body)
	}
	for _, s := range []string{"t1", "a2", "taskId", "audioId"} {
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), s) {
			t.Errorf("quote leaks %q", s)
		}
	}
}

func TestRenderAlternate_BadHashIs400(t *testing.T) {
	h := newAltHarness(t, nil)
	for _, q := range []string{"", "?lyricsHash=abc", "?lyricsHash=" + strings.Repeat("A", 64)} {
		if code, _, _ := h.do(t, http.MethodGet, "/alternate/"+altSourceJobID+q, ""); code != 400 {
			t.Errorf("quote %q: %d, want 400", q, code)
		}
	}
	for _, b := range []string{`{}`, `{"lyricsHash":"abc"}`, `{"lyricsHash":"` + strings.Repeat("A", 64) + `"}`, `nope`} {
		if code, _, _ := h.do(t, http.MethodPost, "/alternate/"+altSourceJobID, b); code != 400 {
			t.Errorf("start %q: %d, want 400", b, code)
		}
	}
	if len(h.fake.Spends) != 0 {
		t.Errorf("spends = %+v", h.fake.Spends)
	}
}

func TestRenderAlternate_ForeignOrUnknownIs404(t *testing.T) {
	h := newAltHarness(t, nil)
	other := "6f1c2a10-0000-4000-8000-0000000000ff"
	if code, _, _ := h.do(t, http.MethodGet, "/alternate/"+other+"?lyricsHash="+h.hash, ""); code != 404 {
		t.Errorf("unknown quote: %d", code)
	}
	if code, _, _ := h.do(t, http.MethodPost, "/alternate/"+other, `{"lyricsHash":"`+h.hash+`"}`); code != 404 {
		t.Errorf("unknown start: %d", code)
	}
}

func TestRenderAlternate_Start202ThenRefused409(t *testing.T) {
	h := newAltHarness(t, nil)
	body := `{"lyricsHash":"` + h.hash + `","projectName":"Gece Yarısı"}`
	code, got, _ := h.do(t, http.MethodPost, "/alternate/"+altSourceJobID, body)
	if code != 202 {
		t.Fatalf("%d %v", code, got)
	}
	sameKeys(t, got, exStart)
	if got["status"] != "queued" || got["balance"] != float64(302) || got["estimatedDuration"] != float64(45) {
		t.Errorf("body = %v", got)
	}
	if len(h.fake.Spends) != 1 || h.fake.Spends[0].Op != credit.OpRenderAlternate {
		t.Errorf("spends = %+v", h.fake.Spends)
	}

	code, got, _ = h.do(t, http.MethodPost, "/alternate/"+altSourceJobID, body)
	if code != 409 {
		t.Fatalf("%d %v", code, got)
	}
	var want map[string]any
	_ = json.Unmarshal([]byte(ex409), &want)
	e := got["error"].(map[string]any)
	we := want["error"].(map[string]any)
	if e["code"] != we["code"] || !reflect.DeepEqual(e["details"], we["details"]) {
		t.Errorf("409 body = %v, want %v", got, want)
	}
	if e["message"] != we["message"] {
		t.Errorf("message = %v", e["message"])
	}
	if len(h.fake.Spends) != 1 {
		t.Errorf("a refused start spent: %+v", h.fake.Spends)
	}
}

func TestRenderAlternate_Insufficient402(t *testing.T) {
	h := newAltHarness(t, nil)
	h.fake.Insufficient, h.fake.Required, h.fake.Bal = true, 10, 4
	code, got, _ := h.do(t, http.MethodPost, "/alternate/"+altSourceJobID, `{"lyricsHash":"`+h.hash+`"}`)
	d, _ := got["error"].(map[string]any)["details"].(map[string]any)
	if code != 402 || d["required"] != float64(10) {
		t.Fatalf("%d %v", code, got)
	}
}

func TestRenderAlternate_SixthStartInTheHourIs429(t *testing.T) {
	h := newAltHarness(t, nil)
	body := `{"lyricsHash":"` + h.hash + `"}`
	// Normal and alternate starts share one bucket of 5 per hour.
	for i := 1; i <= 5; i++ {
		var code int
		if i <= 2 {
			code, _, _ = h.do(t, http.MethodPost, "/start", validRenderBody)
			if code != 202 {
				t.Fatalf("start %d: %d", i, code)
			}
			continue
		}
		code, _, _ = h.do(t, http.MethodPost, "/alternate/"+altSourceJobID, body)
		if code != 202 && code != 409 {
			t.Fatalf("alternate %d: %d", i, code)
		}
	}
	code, got, hdr := h.do(t, http.MethodPost, "/alternate/"+altSourceJobID, body)
	d, _ := got["error"].(map[string]any)["details"].(map[string]any)
	if code != 429 || d["retryAfterSeconds"] == nil || hdr.Get("Retry-After") == "" {
		t.Fatalf("%d %v %v", code, got, hdr)
	}
}
