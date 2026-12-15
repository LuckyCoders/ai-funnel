package funnel

import (
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWeeklyBudgetCalendarAndSettlement(t *testing.T) {
	at := time.Date(2027, 1, 3, 23, 59, 59, 0, time.UTC)
	if got := budgetWeekStart(at).Format(time.DateOnly); got != "2026-12-28" {
		t.Fatal(got)
	}
	if got := budgetWeekStart(time.Date(2027, 1, 4, 1, 0, 0, 0, time.FixedZone("plus2", 7200))).Format(time.DateOnly); got != "2026-12-28" {
		t.Fatal("week must use UTC", got)
	}
	d := diskState{KeyBudgetUsage: map[string]KeyBudgetUsage{}, KeyBudgetReservations: map[string]KeyBudgetReservation{}}
	for _, day := range []string{"2026-12-27", "2026-12-28", "2027-01-01", "2027-01-03", "2027-01-04"} {
		d.KeyBudgetUsage[budgetDayKey("one", day)] = KeyBudgetUsage{Tokens: 10, CostMicros: 20}
	}
	d.KeyBudgetReservations["pending"] = KeyBudgetReservation{KeyID: "one", Day: "2026-12-31", Month: "2026-12", Tokens: 5, CostMicros: 7, Unknown: true, UnboundedTokens: true, TrackTokens: true, TrackCost: true}
	used, reserved, unknown := weeklyBudgetUsage(d, "one", at)
	if used.Tokens != 30 || used.CostMicros != 60 || reserved.Tokens != 5 || unknown.CostMicros != 7 {
		t.Fatal(used, reserved, unknown)
	}
	limit := int64(100)
	if !slices.Contains(unresolvedBudgetLimits(d, Key{ID: "one", WeeklyTokenLimit: &limit}, at), "weekly_token_limit") {
		t.Fatal("unresolved prior-month usage did not block current week")
	}
	settleKeyBudget(&d, "pending", &Tokens{Total: 8}, &Cost{Priced: true, Max: 0.000009})
	used, reserved, _ = weeklyBudgetUsage(d, "one", at)
	if used.Tokens != 38 || used.CostMicros != 69 || reserved.Tokens != 0 {
		t.Fatal("settlement lost original week", used, reserved)
	}
	used, reserved, _ = weeklyBudgetUsage(d, "one", at.Add(time.Second))
	if used.Tokens != 10 || reserved.Tokens != 0 {
		t.Fatal("Monday did not reset", used, reserved)
	}
	d.KeyBudgetUsage[budgetDayKey("one", "2027-01-01")] = KeyBudgetUsage{Tokens: math.MaxInt64}
	used, _, _ = weeklyBudgetUsage(d, "one", at)
	if used.Tokens != math.MaxInt64 {
		t.Fatal("weekly total overflow", used)
	}
}

func TestWeeklyKeySettingsPersistAndEnforce(t *testing.T) {
	app := keyRouteFixture(t, http.NotFoundHandler())
	for _, body := range []string{`{"weeklyTokenLimit":0,"weeklyCostLimitUSD":0.25}`, `{"weeklyTokenLimit":0}`} {
		response := keyRouteCall(app, "PATCH", "/api/keys/one", app.store.Admin, body)
		if response.Code != 200 {
			t.Fatal(response.Code, response.Body.String())
		}
	}
	restored, err := NewStore(app.store.dir, app.store.Admin)
	if err != nil {
		t.Fatal(err)
	}
	key := restored.read().Keys["one"]
	if key.WeeklyTokenLimit == nil || *key.WeeklyTokenLimit != 0 || key.WeeklyCostLimitUSD == nil || *key.WeeklyCostLimitUSD != 0.25 {
		t.Fatal("weekly settings did not persist", key)
	}
	_, err = reserveKeyBudget(restored, "one", "weekly-denied", "codex", "gpt-6-luna", "/v1/responses", []byte(`{"model":"gpt-6-luna","input":"hello","max_output_tokens":1}`))
	var exceeded *keyBudgetExceeded
	if !errors.As(err, &exceeded) || exceeded.Limits[0].Code != "weekly_token_limit" || exceeded.Limits[0].ResetsAt != budgetWeekStart(now()).AddDate(0, 0, 7) {
		t.Fatalf("weekly admission: %v", err)
	}
	quota := keyRouteCall(app, "GET", "/keys/one/v1/usage/me", "client-one", "")
	if quota.Code != 200 || !strings.Contains(quota.Body.String(), `"id":"weekly_token_limit"`) || quota.Header().Get("X-Funnel-Key-Weekly-Token-Limit-Primary-Window-Minutes") != "10080" {
		t.Fatal(quota.Body.String(), quota.Header())
	}
	for _, body := range []string{`{"weeklyTokenLimit":-1}`, `{"weeklyTokenLimit":1.5}`, `{"weeklyCostLimitUSD":-0.1}`} {
		if r := keyRouteCall(app, "PATCH", "/api/keys/one", app.store.Admin, body); r.Code != 400 {
			t.Fatal("invalid weekly limit accepted", r.Code)
		}
	}
	responseCost := keyRouteCall(app, "PATCH", "/api/keys/one", app.store.Admin, `{"weeklyTokenLimit":null,"weeklyCostLimitUSD":0}`)
	if responseCost.Code != 200 {
		t.Fatal(responseCost.Body.String())
	}
	_, err = reserveKeyBudget(app.store, "one", "weekly-cost-denied", "codex", "gpt-6-luna", "/v1/responses", []byte(`{"model":"gpt-6-luna","input":"hello","max_output_tokens":1}`))
	if !errors.As(err, &exceeded) || exceeded.Limits[0].Code != "weekly_cost_limit" {
		t.Fatalf("weekly USD admission: %v", err)
	}
	response := keyRouteCall(app, "PATCH", "/api/keys/one", app.store.Admin, `{"weeklyTokenLimit":null,"weeklyCostLimitUSD":null}`)
	if response.Code != 200 || app.store.read().Keys["one"].hasBudget() {
		t.Fatal("removing weekly caps failed", response.Body.String())
	}
}
