package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/lyricsprovider"
	"github.com/makeasinger/api/internal/middleware"
	"github.com/makeasinger/api/internal/service"
)

type draftFakeChat struct{ answer string }

func (f draftFakeChat) ChatCompletion(context.Context, string, string, float64) (string, error) {
	return f.answer, nil
}
func (draftFakeChat) ChatStream(context.Context, string, string, float64, func(string) error) error {
	return errors.New("not used")
}
func (draftFakeChat) Temperatures() (float64, float64) { return 0.7, 0.7 }
func (draftFakeChat) IsConfigured() bool               { return true }

var _ client.ChatClient = draftFakeChat{}

const draftAnswer = `{"title":"Yaz Yağmuru","genre":"rock","structure":"standard","instruments":["drums","bass"],"density":"full","groove":"swing"}`

func draftApp(userID string, limit fiber.Handler) *fiber.App {
	svc := service.NewDraftService(lyricsprovider.Fixed(draftFakeChat{draftAnswer}), time.Second)
	h := NewDraftHandler(svc, validator.New())
	app := fiber.New()
	chain := []fiber.Handler{func(c *fiber.Ctx) error {
		if userID != "" {
			c.Locals("userId", userID)
		}
		return c.Next()
	}}
	if limit != nil {
		chain = append(chain, limit)
	}
	app.Post("/api/songs/draft", append(chain, h.Create)...)
	return app
}

func draftPost(t *testing.T, app *fiber.App, body string) (int, map[string]any, string) {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/songs/draft", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	_, _ = raw.ReadFrom(resp.Body)
	var got map[string]any
	_ = json.Unmarshal(raw.Bytes(), &got)
	return resp.StatusCode, got, raw.String()
}

const ideaBody = `{"idea":"yaz yağmuru","language":"tr","mood":"dreamy"}`

func TestDraftHandler_200(t *testing.T) {
	code, got, _ := draftPost(t, draftApp("u1", nil), ideaBody)
	if code != 200 || got["genre"] != "rock" || got["source"] != "ai" || got["title"] != "Yaz Yağmuru" {
		t.Fatalf("%d %v", code, got)
	}
	if v, present := got["sections"]; !present || v != nil {
		t.Fatalf("sections must be present and null for an idea: %v", got)
	}
}

func TestDraftHandler_LyricsGetSections(t *testing.T) {
	code, got, _ := draftPost(t, draftApp("u1", nil), `{"lyrics":"a\nb\n\nc","language":"tr","mood":"sad"}`)
	secs, _ := got["sections"].([]any)
	if code != 200 || len(secs) != 2 {
		t.Fatalf("%d %v", code, got)
	}
}

func TestDraftHandler_400BothFields(t *testing.T) {
	code, got, _ := draftPost(t, draftApp("u1", nil), `{"idea":"a","lyrics":"b","language":"tr","mood":"sad"}`)
	e, _ := got["error"].(map[string]any)
	d, _ := e["details"].(map[string]any)
	if code != 400 || e["code"] != "VALIDATION_ERROR" || d["idea"] == nil {
		t.Fatalf("%d %v", code, got)
	}
}

func TestDraftHandler_400BadBody(t *testing.T) {
	if code, _, _ := draftPost(t, draftApp("u1", nil), `{nope`); code != 400 {
		t.Fatalf("status %d", code)
	}
}

func TestDraftHandler_401(t *testing.T) {
	if code, _, _ := draftPost(t, draftApp("", nil), ideaBody); code != 401 {
		t.Fatalf("status %d", code)
	}
}

// A draft is free. The handler and the service it holds must not know
// credits at all: no field of a type from the credit package, none whose
// method set can spend or refund, whatever it is named. Wiring a spender in
// later fails this test. The body check below catches a charge field.
func TestDraftHandler_NoCreditSpender(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf(DraftHandler{}), reflect.TypeOf(service.DraftService{})} {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			for _, ft := range []reflect.Type{f.Type, reflect.PointerTo(f.Type)} {
				if strings.Contains(ft.String(), "credit") {
					t.Errorf("%s.%s has a credit type %s", typ.Name(), f.Name, ft)
				}
				for _, m := range []string{"Spend", "SpendCtx", "Refund", "Charge", "Debit"} {
					if _, ok := ft.MethodByName(m); ok {
						t.Errorf("%s.%s (%s) can %s", typ.Name(), f.Name, ft, m)
					}
				}
			}
			// An interface field is checked by its methods too (ClientSource
			// and the like); a nested struct is walked one level.
			if f.Type.Kind() == reflect.Interface {
				for j := 0; j < f.Type.NumMethod(); j++ {
					switch f.Type.Method(j).Name {
					case "Spend", "Refund", "Charge", "Debit":
						t.Errorf("%s.%s is an interface with %s", typ.Name(), f.Name, f.Type.Method(j).Name)
					}
				}
			}
		}
	}
}

func TestDraftHandler_NoCreditFieldsInTheAnswer(t *testing.T) {
	_, _, raw := draftPost(t, draftApp("u1", nil), ideaBody)
	for _, w := range []string{"balance", "credit", "charge", "cost"} {
		if strings.Contains(strings.ToLower(raw), w) {
			t.Fatalf("response mentions %q: %s", w, raw)
		}
	}
}

func TestDraftHandler_11thRequestIn1MinIs429(t *testing.T) {
	rdb := liveRedis(t)
	rl := middleware.NewRateLimiter(rdb, nil)
	app := draftApp("u1", rl.Limit("draft", 10, time.Minute))
	for i := 1; i <= 10; i++ {
		if code, _, _ := draftPost(t, app, ideaBody); code != 200 {
			t.Fatalf("request %d: %d", i, code)
		}
	}
	code, got, _ := draftPost(t, app, ideaBody)
	e, _ := got["error"].(map[string]any)
	d, _ := e["details"].(map[string]any)
	if code != 429 || e["code"] != "RATE_LIMITED" || d["retryAfterSeconds"] == nil {
		t.Fatalf("%d %v", code, got)
	}
}

func TestDraftHandler_StructureGivenIsReturned(t *testing.T) {
	code, got, _ := draftPost(t, draftApp("u1", nil), `{"idea":"a","language":"tr","mood":"sad","structure":"one_verse"}`)
	if code != 200 || got["structure"] != "one_verse" {
		t.Fatalf("%d %v", code, got)
	}
}

func TestDraftHandler_400InvalidStructure(t *testing.T) {
	code, got, _ := draftPost(t, draftApp("u1", nil), `{"idea":"a","language":"tr","mood":"sad","structure":"long"}`)
	e, _ := got["error"].(map[string]any)
	d, _ := e["details"].(map[string]any)
	if code != 400 || e["code"] != "VALIDATION_ERROR" || d["structure"] == nil {
		t.Fatalf("%d %v", code, got)
	}
}
