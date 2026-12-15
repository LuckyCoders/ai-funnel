package funnel

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestBudgetUnknownUsageBeforeLimitsIsNotFree(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"model":"common","output":[]}`)) }))
	if response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`); response.Code != 200 {
		t.Fatal(response.Code)
	}
	state := app.store.read()
	var requestID string
	for id, pending := range state.KeyBudgetReservations {
		if pending.KeyID == "one" {
			requestID = id
			if !pending.UnboundedTokens || !pending.UnboundedCost {
				t.Fatal("missing usage was treated as zero")
			}
		}
	}
	if requestID == "" {
		t.Fatal("unlimited request lost its unknown usage")
	}
	if err := app.store.change(func(d *diskState) error {
		key := d.Keys["one"]
		limit := int64(10000)
		key.DailyTokenLimit = &limit
		d.Keys[key.ID] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`)
	if response.Code != 429 || !strings.Contains(response.Body.String(), "key_budget_unresolved") {
		t.Fatalf("unknown prior usage became free: %d %s", response.Code, response.Body)
	}
	settlement := keyRouteCall(app, "POST", "/api/keys/one/budgets/"+requestID+"/settle", app.store.Admin, `{"id":"verified-old-usage","tokens":15,"costMicros":3,"reason":"Verified upstream report"}`)
	if settlement.Code != 200 {
		t.Fatalf("settlement: %d %s", settlement.Code, settlement.Body)
	}
	if response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`); response.Code != 200 {
		t.Fatalf("settled prior usage still blocks: %d %s", response.Code, response.Body)
	}
}

func TestBudgetUnfinishedUnlimitedRequestSurvivesRestartAsUnknown(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	if _, err := reserveKeyBudget(app.store, "one", "in-flight-unlimited", "custom", "common", "/v1/responses", []byte(`{"model":"common"}`)); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewStore(app.store.dir, app.store.Admin)
	if err != nil {
		t.Fatal(err)
	}
	state := restarted.read()
	pending, exists := state.KeyBudgetReservations["in-flight-unlimited"]
	if !exists || !pending.Unknown || !pending.UnboundedTokens || !pending.UnboundedCost || !state.KeyBudgetAdmissions["in-flight-unlimited"].Done {
		t.Fatalf("restart freed unknown prior execution: %+v", pending)
	}
}

func TestBudgetUnpricedPriorUsageBlocksOnlyCostLimits(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"model":"common","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`))
	}))
	if keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`).Code != 200 {
		t.Fatal("initial request")
	}
	if err := app.store.change(func(d *diskState) error {
		key := d.Keys["one"]
		limit := 1.0
		key.DailyCostLimitUSD = &limit
		d.Keys[key.ID] = key
		for id, conn := range d.Connections {
			conn.Models = append(conn.Models, "gpt-6-luna")
			d.Connections[id] = conn
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"gpt-6-luna"}`)
	if response.Code != 429 || !strings.Contains(response.Body.String(), "daily_cost_limit") {
		t.Fatalf("unknown prior price became free: %d %s", response.Code, response.Body)
	}
	state := app.store.read()
	if got := state.KeyBudgetUsage[budgetDayKey("one", now().Format(time.DateOnly))]; got.Tokens != 15 {
		t.Fatal("known tokens were lost")
	}
	for _, pending := range state.KeyBudgetReservations {
		if pending.UnboundedTokens || !pending.UnboundedCost {
			t.Fatal("known tokens became unknown with their price")
		}
	}
}

func TestBudgetSDKRetriesReserveEachAttemptAndWaitForAllUsage(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	body := []byte(`{"model":"gpt-6-luna","max_output_tokens":10}`)
	bound := int64(len(body)) + 10
	limit := 2 * bound
	if err := app.store.change(func(d *diskState) error {
		key := d.Keys["one"]
		key.DailyTokenLimit = &limit
		d.Keys[key.ID] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reserveKeyBudget(app.store, "one", "sdk-request", "codex", "gpt-6-luna", "/v1/responses", body); err != nil {
		t.Fatal(err)
	}
	if err := app.admitBudgetAttempt("sdk-request"); err != nil {
		t.Fatal(err)
	}
	if err := app.admitBudgetAttempt("sdk-request"); err != nil {
		t.Fatal(err)
	}
	if err := app.admitBudgetAttempt("sdk-request"); !errors.Is(err, errKeyBudgetExceeded) {
		t.Fatalf("unreserved third SDK retry was admitted: %v", err)
	}
	if err := app.store.change(func(d *diskState) error {
		recordKeyBudget(d, RequestLog{ID: "first-attempt", ParentID: "sdk-request", KeyID: "one", At: now(), Tokens: &Tokens{Total: 10}, Cost: &Cost{Priced: true, Max: .000001}})
		finishKeyBudget(d, "sdk-request")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := app.store.read().KeyBudgetReservations["sdk-request"]; got.Tokens != 2*bound-10 || !got.Unknown {
		t.Fatalf("completion freed unreported retry: %+v", got)
	}
	if err := app.store.change(func(d *diskState) error {
		recordKeyBudget(d, RequestLog{ID: "second-attempt", ParentID: "sdk-request", KeyID: "one", At: now().Add(24 * time.Hour), Tokens: &Tokens{Total: 20}, Cost: &Cost{Priced: true, Max: .000002}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	state := app.store.read()
	if _, exists := state.KeyBudgetReservations["sdk-request"]; exists {
		t.Fatal("all reported SDK attempts retained a reserve")
	}
	if got := state.KeyBudgetUsage[budgetDayKey("one", now().Format(time.DateOnly))]; got.Tokens != 30 || got.CostMicros != 3 {
		t.Fatalf("SDK retries lost original period: %+v", got)
	}
}

func TestBudgetSummaryDoesNotReturnChartHistory(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	response := keyRouteCall(app, "GET", "/api/keys/one/budgets", app.store.Admin, "")
	if response.Code != 200 {
		t.Fatal(response.Code)
	}
	var summary map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if _, exists := summary["daily"]; exists {
		t.Fatal("budget summary loaded chart history")
	}
	if summary["budgets"] == nil || summary["pending"] == nil || summary["settlements"] == nil {
		t.Fatal("budget summary is incomplete")
	}
}

func TestBudgetRetryAttemptsKeepAdmissionPeriodAndUnknownReserve(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	admitted := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	if err := app.store.change(func(d *diskState) error {
		ensureBudgetAdmission(d, "parent", "one", admitted)
		d.KeyBudgetReservations["parent"] = KeyBudgetReservation{KeyID: "one", At: admitted, Day: "2026-12-31", Month: "2026-12", Tokens: 100, CostMicros: 100, TrackTokens: true, TrackCost: true}
		// A failed attempt without usage must remain reserved after a later success.
		recordKeyBudget(d, RequestLog{ID: "failed-attempt", ParentID: "parent", KeyID: "one", At: admitted, UsageMissing: true, Tokens: &Tokens{}, Cost: &Cost{}})
		recordKeyBudget(d, RequestLog{ID: "success", ParentID: "parent", KeyID: "one", At: admitted.Add(2 * time.Second), Tokens: &Tokens{Total: 30}, Cost: &Cost{Max: .00002, Priced: true}})
		finishKeyBudget(d, "parent")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	state := app.store.read()
	if pending := state.KeyBudgetReservations["parent"]; !pending.Unknown || pending.Tokens != 70 || pending.CostMicros != 80 {
		t.Fatalf("unknown attempt reserve = %+v", pending)
	}
	// Delayed authoritative usage resolves the failed attempt exactly once.
	restarted, err := NewStore(app.store.dir, app.store.Admin)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.change(func(d *diskState) error {
		late := RequestLog{ID: "failed-attempt", ParentID: "parent", KeyID: "one", At: admitted.Add(3 * time.Second), Tokens: &Tokens{Total: 5}, Cost: &Cost{Max: .000003, Priced: true}}
		recordKeyBudget(d, late)
		recordKeyBudget(d, late)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	state = restarted.read()
	if _, exists := state.KeyBudgetReservations["parent"]; exists {
		t.Fatal("reconciled attempts kept a reserve")
	}
	for _, period := range []string{budgetDayKey("one", "2026-12-31"), budgetMonthKey("one", "2026-12")} {
		if got := state.KeyBudgetUsage[period]; got.Tokens != 35 || got.CostMicros != 23 {
			t.Fatalf("admission-period usage = %+v", got)
		}
	}
	if got := state.KeyBudgetUsage[budgetDayKey("one", "2027-01-01")]; got.Tokens != 0 {
		t.Fatal("retry leaked into a different day")
	}
}

func TestBudgetAdministrativeSettlementIsScopedAuditedAndIdempotent(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	at := now()
	if err := app.store.change(func(d *diskState) error {
		ensureBudgetAdmission(d, "unknown-request", "one", at)
		d.KeyBudgetReservations["unknown-request"] = KeyBudgetReservation{KeyID: "one", At: at, Day: at.Format(time.DateOnly), Month: at.Format("2006-01"), Tokens: 100, CostMicros: 100, TrackTokens: true, TrackCost: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	path := "/api/keys/one/budgets/unknown-request/settle"
	body := `{"id":"settlement-op","tokens":25,"costMicros":10,"reason":"Verified upstream usage report"}`
	if response := keyRouteCall(app, "POST", path, "client-one", body); response.Code != 401 {
		t.Fatal("client key could settle dashboard budget")
	}
	if response := keyRouteCall(app, "POST", path, app.store.Admin, body); response.Code != 409 {
		t.Fatal("active request could be settled")
	}
	if err := app.store.change(func(d *diskState) error { finishKeyBudget(d, "unknown-request"); return nil }); err != nil {
		t.Fatal(err)
	}
	if response := keyRouteCall(app, "POST", "/api/keys/two/budgets/unknown-request/settle", app.store.Admin, body); response.Code != 404 {
		t.Fatal("settlement crossed key boundary")
	}
	for i := 0; i < 2; i++ {
		response := keyRouteCall(app, "POST", path, app.store.Admin, body)
		if response.Code != 200 {
			t.Fatalf("settlement: %d %s", response.Code, response.Body)
		}
	}
	if response := keyRouteCall(app, "POST", path, app.store.Admin, `{"id":"different-op","tokens":0,"costMicros":0,"reason":"different"}`); response.Code != 409 {
		t.Fatal("conflicting settlement replaced audit")
	}
	restarted, err := NewStore(app.store.dir, app.store.Admin)
	if err != nil {
		t.Fatal(err)
	}
	app.store = restarted
	if response := keyRouteCall(app, "POST", path, app.store.Admin, body); response.Code != 200 {
		t.Fatal("idempotency lost on restart")
	}
	if err := restarted.change(func(d *diskState) error {
		d.Requests = nil
		recordKeyBudget(d, RequestLog{ID: "late-after-admin", ParentID: "unknown-request", KeyID: "one", At: at, Tokens: &Tokens{Total: 200}, Cost: &Cost{Max: .1, Priced: true}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	state := restarted.read()
	if got := state.KeyBudgetUsage[budgetDayKey("one", at.Format(time.DateOnly))]; got.Tokens != 25 || got.CostMicros != 10 {
		t.Fatalf("settlement charged more than once: %+v", got)
	}
	if len(state.KeyBudgetSettlements) != 1 || state.KeyBudgetSettlements["unknown-request"].Reservation.Tokens != 100 {
		t.Fatal("settlement audit lost original reservation")
	}
}

func TestBudgetEstimatedCostNeverSettlesUnknownUsage(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	app.logRequest(RequestLog{ID: "estimated-budget", KeyID: "one", Provider: "custom", At: now(), Status: 200, Tokens: &Tokens{}, Cost: &Cost{Priced: true, Estimated: true, Max: 0.05}})
	check := func(store *Store) {
		t.Helper()
		d := store.read()
		pending, ok := d.KeyBudgetReservations["estimated-budget"]
		if !ok || !pending.Unknown || !pending.UnboundedTokens || !pending.UnboundedCost {
			t.Fatalf("reference estimate settled unknown usage: %+v", pending)
		}
		if usage := d.KeyBudgetUsage[budgetDayKey("one", now().Format(time.DateOnly))]; usage.Tokens != 0 || usage.CostMicros != 0 {
			t.Fatal("reference estimate entered measured budget ledger")
		}
	}
	check(app.store)
	restarted, err := NewStore(app.store.dir, app.store.Admin)
	if err != nil {
		t.Fatal(err)
	}
	check(restarted)
}
