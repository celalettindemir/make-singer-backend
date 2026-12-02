package credit

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"regexp"
	"testing"
	"time"
)

// TestCreditsAPI_JSONUnchanged pins the bytes of GET /api/credits and of
// GET /api/credits/history for a user whose ledger holds every movement kind.
// The golden file was captured before the credit schema was renamed to
// English; it must not change when the stored names or values change.
// Set CREDITS_GOLDEN_UPDATE=1 to rewrite it.
func TestCreditsAPI_JSONUnchanged(t *testing.T) {
	// pgx decodes timestamptz into time.Local; pin UTC so the golden file does not depend on the machine's zone.
	prevLocal := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = prevLocal })
	s, _ := newStore(t)
	ctx := context.Background()
	const user = "11111111-1111-4111-8111-111111111111"
	soon := at(time.Hour)

	grant(t, s, user, "plan_refill", "golden-plan", LotPlan, 300, at(30*day))
	grant(t, s, user, "pack", "golden-pack", LotPack, 100, nil)
	grant(t, s, user, "campaign", "golden-campaign", LotCampaign, 20, at(14*day))
	grant(t, s, user, "campaign", "golden-campaign-short", LotCampaign, 7, soon)
	grant(t, s, user, "plan_refill", "golden-plan-short", LotPlan, 9, soon)
	grant(t, s, user, "admin", "golden-admin", LotAdmin, 15, at(60*day))

	if _, err := s.ExpireLots(ctx, lotNow.Add(2*time.Hour), 50); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Debit(ctx, user, "render", "golden-render", 12, Meta{Reason: "render_mix", ProjectID: "22222222-2222-4222-8222-222222222222"}, lotNow); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Debit(ctx, user, "master", "golden-master", 3, Meta{Reason: "master"}, lotNow); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SpendAction(ctx, user, OpLyricsGenerate, "golden-action", 2, 10*time.Minute, 12, lotNow); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Debit(ctx, user, "render", "golden-render-2", 32, Meta{Reason: "render_focus", ProjectID: "33333333-3333-4333-8333-333333333333"}, lotNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Refund(ctx, user, "render", "render_refund", "golden-render-2", lotNow, 168*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClawBackPack(ctx, user, "golden-pack", "golden-pack-refund", 10, lotNow); err != nil {
		t.Fatal(err)
	}
	userID := user
	next := "pro.monthly"
	if err := s.UpsertSubscription(ctx, Subscription{
		Store: "apple", OriginalID: "golden-orig", UserID: &userID, Product: "plus.monthly", Status: "active",
		PeriodEnd: *at(20 * day), AutoRenew: true, Env: "production", NextProduct: &next,
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(s, Settings{
		Enforce:     true,
		PlanCredits: map[Tier]int{TierPlus: 300, TierPro: 1000},
		Costs:       Costs{RenderMix: 12, RenderFocus: 32, RenderStems: 62, LyricsGenerate: 2, LyricsRewrite: 1, Master: 3, Import: 5},
	})
	svc.now = func() time.Time { return lotNow }

	summary, err := svc.Summary(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	all, err := svc.History(ctx, user, "", "")
	if err != nil {
		t.Fatal(err)
	}
	spend, err := svc.History(ctx, user, "", "spend")
	if err != nil {
		t.Fatal(err)
	}
	earn, err := svc.History(ctx, user, "", "earn")
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(map[string]any{
		"summary": summary, "history": all, "historySpend": spend, "historyEarn": earn,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	// The store token is random, movement ids come from a sequence and createdAt is the database clock.
	got = regexp.MustCompile(`"storeAccountToken": "[0-9a-f-]{36}"`).ReplaceAll(got, []byte(`"storeAccountToken": "<token>"`))
	got = regexp.MustCompile(`"id": "mv_\d+"`).ReplaceAll(got, []byte(`"id": "mv_<n>"`))
	got = regexp.MustCompile(`"createdAt": "[^"]+"`).ReplaceAll(got, []byte(`"createdAt": "<time>"`))
	got = append(got, '\n')

	const path = "testdata/credits_api.golden.json"
	if os.Getenv("CREDITS_GOLDEN_UPDATE") == "1" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("credits API JSON changed.\n got: %s\nwant: %s", got, want)
	}
}
