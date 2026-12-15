package funnel

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	sdkusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestReserveKeyBudgetSerializesConcurrentRequests(t *testing.T) {
	store, err := NewStore(t.TempDir(), "key-budget-concurrency-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(defaultBudgetOutputTokens + 256)
	key := Key{ID: "budget-key", Enabled: true, DailyTokenLimit: &limit}
	if err := store.change(func(d *diskState) error {
		d.Keys[key.ID] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"model":"gpt-6-luna","input":"hello"}`)
	const attempts = 12
	var wait sync.WaitGroup
	var mu sync.Mutex
	reserved := 0
	for i := 0; i < attempts; i++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			_, err := reserveKeyBudget(store, key.ID, string(rune('a'+index)), "codex", "gpt-6-luna", "/v1/responses", body)
			if err == nil {
				mu.Lock()
				reserved++
				mu.Unlock()
			} else if !errors.Is(err, errKeyBudgetExceeded) {
				t.Errorf("reserve returned unexpected error: %v", err)
			}
		}(i)
	}
	wait.Wait()
	if reserved != 1 {
		t.Fatalf("successful reservations = %d, want 1", reserved)
	}
	if got := len(store.read().KeyBudgetReservations); got != 1 {
		t.Fatalf("persisted reservations = %d, want 1", got)
	}
}

func TestDailyKeyLimitUsesGatewayQuotaFormat(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	fail(c, 429, dailyKeyLimitMessage)
	var body struct {
		Error struct {
			Type, Code, Reason string
			ResetsAt           int64 `json:"resets_at"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 429 || body.Error.Type != "usage_limit_reached" || body.Error.Code != "spend_limit_reached" || body.Error.Reason != "daily_request_limit" || body.Error.ResetsAt <= now().Unix() || w.Header().Get("Retry-After") == "" {
		t.Fatalf("unexpected quota response: %s", w.Body)
	}
	// An upstream/transient 429 must retain its retryable classification.
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	fail(c, 429, "Upstream temporarily overloaded")
	if strings.Contains(w.Body.String(), "spend_limit_reached") {
		t.Fatal("transient error reclassified as key quota")
	}
}

func TestKeyBudgetBlocksAllPeriodsAndRetryAfter(t *testing.T) {
	at := now()
	limit := int64(100)
	costLimit := 0.0001
	key := Key{DailyTokenLimit: &limit, MonthlyTokenLimit: &limit, DailyCostLimitUSD: &costLimit, MonthlyCostLimitUSD: &costLimit}
	blocks := budgetBlocks(key, at, KeyBudgetUsage{90, 90}, KeyBudgetUsage{90, 90}, KeyBudgetUsage{5, 5}, KeyBudgetUsage{5, 5}, KeyBudgetUsage{6, 6})
	if len(blocks) != 4 {
		t.Fatalf("blocking limits = %+v", blocks)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	failKeyBudget(c, &keyBudgetExceeded{Limits: blocks})
	if w.Code != 429 {
		t.Fatalf("status = %d", w.Code)
	}
	seconds, err := strconv.ParseInt(w.Header().Get("Retry-After"), 10, 64)
	want := int64(math.Ceil(blocks[1].ResetsAt.Sub(at).Seconds()))
	if err != nil || seconds > want || seconds < want-2 {
		t.Fatalf("Retry-After = %d, want about %d (%v)", seconds, want, err)
	}
	var response struct {
		Error struct {
			Code         string
			Type         string
			Reason       string
			ResetsAtUnix int64 `json:"resets_at"`
			Limits       []keyBudgetBlock
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Error.Code != "spend_limit_reached" || response.Error.Type != "usage_limit_reached" || response.Error.Reason != "key_budget_exceeded" || response.Error.ResetsAtUnix != blocks[1].ResetsAt.Unix() || len(response.Error.Limits) != 4 {
		t.Fatalf("response = %s (%v)", w.Body, err)
	}
	// Each kind must independently block, including an explicitly zero budget.
	for _, only := range []Key{{DailyTokenLimit: &limit}, {MonthlyTokenLimit: &limit}, {DailyCostLimitUSD: &costLimit}, {MonthlyCostLimitUSD: &costLimit}} {
		if got := budgetBlocks(only, at, KeyBudgetUsage{101, 101}, KeyBudgetUsage{101, 101}, KeyBudgetUsage{}, KeyBudgetUsage{}, KeyBudgetUsage{}); len(got) != 1 {
			t.Fatalf("individual limit = %+v", got)
		}
	}
	zero := int64(0)
	if got := budgetBlocks(Key{DailyTokenLimit: &zero}, at, KeyBudgetUsage{}, KeyBudgetUsage{}, KeyBudgetUsage{}, KeyBudgetUsage{}, KeyBudgetUsage{Tokens: 1}); len(got) != 1 {
		t.Fatal("zero budget did not block")
	}
	maxLimit := int64(math.MaxInt64)
	if got := budgetBlocks(Key{DailyTokenLimit: &maxLimit}, at, KeyBudgetUsage{Tokens: maxLimit - 1}, KeyBudgetUsage{}, KeyBudgetUsage{Tokens: 1}, KeyBudgetUsage{}, KeyBudgetUsage{Tokens: 1}); len(got) != 1 {
		t.Fatal("large limit overflow bypassed budget")
	}
}

func TestKeyBudgetSettlementUsesAdmissionPeriod(t *testing.T) {
	admitted := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	d := diskState{KeyBudgetUsage: map[string]KeyBudgetUsage{}, KeyBudgetReservations: map[string]KeyBudgetReservation{
		"stream": {KeyID: "key", Day: "2026-12-31", Month: "2026-12", At: admitted, Tokens: 50, CostMicros: 50, TrackTokens: true, TrackCost: true},
	}}
	// Upstream can report more than reserved; record the entire amount once.
	tokens, cost := Tokens{Total: 200}, Cost{Max: 0.0002, Priced: true}
	settleKeyBudget(&d, "stream", &tokens, &cost)
	settleKeyBudget(&d, "stream", &tokens, &cost)
	if len(d.KeyBudgetReservations) != 0 {
		t.Fatal("settled reservation retained")
	}
	for _, key := range []string{budgetDayKey("key", "2026-12-31"), budgetMonthKey("key", "2026-12")} {
		if got := d.KeyBudgetUsage[key]; got.Tokens != 200 || got.CostMicros != 200 {
			t.Fatalf("usage = %+v", got)
		}
	}
	snapshot := keyBudgetSnapshot(d, "key", admitted.Add(2*time.Second))
	if got := snapshot["day"].(map[string]KeyBudgetUsage)["used"]; got.Tokens != 0 || got.CostMicros != 0 {
		t.Fatalf("new day inherited old usage: %+v", got)
	}
	if got := snapshot["month"].(map[string]KeyBudgetUsage)["used"]; got.Tokens != 0 || got.CostMicros != 0 {
		t.Fatalf("new month inherited old usage: %+v", got)
	}
}

func TestKeyBudgetMissingUsageRetainsReservation(t *testing.T) {
	d := diskState{KeyBudgetUsage: map[string]KeyBudgetUsage{}, KeyBudgetReservations: map[string]KeyBudgetReservation{
		"request": {KeyID: "key", Day: "2026-12-14", Month: "2026-12", Tokens: 100, CostMicros: 50, TrackTokens: true, TrackCost: true},
	}}
	recordKeyBudget(&d, RequestLog{ID: "request", KeyID: "key", UsageMissing: true, Tokens: &Tokens{}, Cost: &Cost{}})
	if pending := d.KeyBudgetReservations["request"]; !pending.Unknown || pending.Tokens != 100 || pending.CostMicros != 50 {
		t.Fatalf("missing usage freed reservation: %+v", pending)
	}
	// A later authoritative usage callback reconciles the same reservation.
	tokens, cost := Tokens{Total: 20}, Cost{Max: 0.00001, Priced: true}
	settleKeyBudget(&d, "request", &tokens, &cost)
	if len(d.KeyBudgetReservations) != 0 {
		t.Fatal("late usage did not reconcile reservation")
	}
}

func TestKeyBudgetEnablingLimitsIncludesPriorUsage(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"common","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`))
	}))
	if response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`); response.Code != 200 {
		t.Fatalf("initial request: %s", response.Body)
	}
	if err := app.store.change(func(d *diskState) error {
		key := d.Keys["one"]
		limit := int64(16)
		key.DailyTokenLimit = &limit
		d.Keys[key.ID] = key
		// The budget must not rely on retained Activity records.
		d.Requests = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/keys/one/v1/responses", "/providers/custom/alpha/v1/responses"} {
		response := keyRouteCall(app, "POST", path, "client-one", `{"model":"common","max_output_tokens":1}`)
		if response.Code != 429 {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body)
		}
	}
	if got := app.store.read().Usage[usageID("one")]; got != 1 {
		t.Fatalf("rejected budgets consumed request cap: %d", got)
	}
	if response := keyRouteCall(app, "GET", "/keys/one/v1/models", "client-one", ""); response.Code != 200 {
		t.Fatalf("budget blocked discovery: %s", response.Body)
	}
}

func TestKeyBudgetDuplicateUsageAfterActivityCleanupAndRestart(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir, "budget-deduplication-admin")
	if err != nil {
		t.Fatal(err)
	}
	at := now()
	entry := RequestLog{ID: "execution", KeyID: "key", At: at, Tokens: &Tokens{Total: 30}, Cost: &Cost{Max: 0.00001, Priced: true, Version: "original-price"}}
	app := &App{store: store}
	app.logRequest(entry)
	if err := store.change(func(d *diskState) error { d.Requests = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	store, err = NewStore(dir, store.Admin)
	if err != nil {
		t.Fatal(err)
	}
	app.store = store
	app.logRequest(entry)
	state := store.read()
	if got := state.KeyBudgetUsage[budgetDayKey("key", at.Format(time.DateOnly))]; got.Tokens != 30 || got.CostMicros != 10 {
		t.Fatalf("duplicate changed ledger: %+v", got)
	}
	if state.KeyBudgetRecorded[entry.ID].PriceVersion != "original-price" {
		t.Fatal("budget lost original price version")
	}
}

func TestKeyBudgetCustomAndNativeMissingUsage(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"common","output":[]}`))
	}))
	if err := app.store.change(func(d *diskState) error {
		key := d.Keys["one"]
		limit := int64(10000)
		key.DailyTokenLimit = &limit
		d.Keys[key.ID] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`); response.Code != 200 {
		t.Fatalf("custom request: %s", response.Body)
	}
	state := app.store.read()
	if len(state.KeyBudgetReservations) != 1 {
		t.Fatal("missing custom usage released reservation")
	}
	for _, pending := range state.KeyBudgetReservations {
		if !pending.Unknown || pending.Tokens == 0 {
			t.Fatalf("missing usage is not visibly reserved: %+v", pending)
		}
	}
	// SDK failures with no token breakdown are equally uncertain.
	if _, err := reserveKeyBudget(app.store, "one", "native", "codex", "gpt-6-luna", "/v1/responses", []byte(`{"model":"gpt-6-luna","max_output_tokens":1}`)); err != nil {
		t.Fatal(err)
	}
	app.HandleUsage(context.Background(), sdkusage.Record{APIKey: app.usageIdentity("one", "codex", "HTTP", "native"), RequestID: "native-execution", Provider: "codex", Model: "gpt-6-luna", RequestedAt: now(), Failed: true})
	if pending := app.store.read().KeyBudgetReservations["native"]; !pending.Unknown || pending.Tokens == 0 || pending.CostMicros == 0 {
		t.Fatalf("missing native usage released reservation: %+v", pending)
	}
}

func TestKeyBudgetEnabledAfterWebsocketHandshakeBlocksNextTurn(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	grant := Grant{ConnectionID: "codex"}
	conn := Connection{ID: "codex", Provider: "codex", Enabled: true}
	if err := app.store.change(func(d *diskState) error {
		d.Connections[conn.ID] = conn
		key := d.Keys["one"]
		key.Grants = []Grant{grant}
		d.Keys[key.ID] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	access := &websocketAccess{app: app}
	ctx := context.WithValue(context.Background(), websocketPolicyKey{}, websocketPolicy{connection: conn, grant: grant, principal: "fixture"})
	turn := func() int {
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"model":"fixture-model"}`))
		r.Header.Set("Authorization", "Bearer client-one")
		_, err := access.Authenticate(ctx, r)
		if err == nil {
			return 200
		}
		return err.StatusCode
	}
	if status := turn(); status != 200 {
		t.Fatalf("first turn: %d", status)
	}
	if err := app.store.change(func(d *diskState) error {
		key := d.Keys["one"]
		limit := int64(1000)
		key.DailyTokenLimit = &limit
		d.Keys[key.ID] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if status := turn(); status != 409 {
		t.Fatalf("existing socket bypassed newly enabled budget: %d", status)
	}
	if got := app.store.read().Usage[usageID("one")]; got != 1 {
		t.Fatalf("blocked turn consumed request allowance: %d", got)
	}
}

func TestKeyBudgetPreDispatchTransportSetupFailureReleasesReservation(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("invalid proxy configuration contacted upstream")
	}))
	if err := app.store.change(func(d *diskState) error {
		key := d.Keys["one"]
		limit := int64(10000)
		key.DailyTokenLimit = &limit
		key.Grants = key.Grants[:1]
		d.Keys[key.ID] = key
		conn := d.Connections["alpha"]
		conn.ProxyURL = "http://invalid-proxy"
		d.Connections[conn.ID] = conn
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	response := keyRouteCall(app, "POST", "/providers/custom/alpha/v1/responses", "client-one", `{"model":"common"}`)
	if response.Code != 502 {
		t.Fatalf("setup failure: %d %s", response.Code, response.Body)
	}
	state := app.store.read()
	if len(state.KeyBudgetReservations) != 0 || state.Usage[usageID("one")] != 0 {
		t.Fatal("failure before dispatch consumed allowance")
	}
}

func TestReserveKeyBudgetRejectsUnpricedCostAndSettlesOnce(t *testing.T) {
	store, err := NewStore(t.TempDir(), "key-budget-settle-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	costLimit := 1.0
	key := Key{ID: "budget-key", Enabled: true, DailyCostLimitUSD: &costLimit}
	if err := store.change(func(d *diskState) error {
		d.Keys[key.ID] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"model":"unknown-model","input":"hello"}`)
	if _, err := reserveKeyBudget(store, key.ID, "unpriced", "custom", "unknown-model", "/v1/responses", body); !errors.Is(err, errKeyBudgetUnpriced) {
		t.Fatalf("unpriced model error = %v", err)
	}

	body = []byte(`{"model":"gpt-6-luna","input":"hello","max_output_tokens":32}`)
	if _, err := reserveKeyBudget(store, key.ID, "request-id", "codex", "gpt-6-luna", "/v1/responses", body); err != nil {
		t.Fatal(err)
	}
	reservation := store.read().KeyBudgetReservations["request-id"]
	if reservation.CostMicros == 0 {
		t.Fatal("priced request reserved no estimated cost")
	}
	actualTokens := Tokens{Input: 5, Output: 5, Total: 10}
	actualCost := Cost{Max: 0.00001, Priced: true}
	if err := store.change(func(d *diskState) error {
		settleKeyBudget(d, "request-id", &actualTokens, &actualCost)
		settleKeyBudget(d, "request-id", &actualTokens, &actualCost)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	state := store.read()
	if _, ok := state.KeyBudgetReservations["request-id"]; ok {
		t.Fatal("settled reservation was not released")
	}
	period := reservation.At.Format("2006-01-02")
	usage := state.KeyBudgetUsage[budgetDayKey(key.ID, period)]
	if usage.CostMicros != 10 {
		t.Fatalf("settled cost micros = %d, want 10", usage.CostMicros)
	}
}

func TestReserveKeyBudgetSurvivesStoreRestart(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir, "key-budget-restart-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(100_000)
	key := Key{ID: "budget-key", Enabled: true, DailyTokenLimit: &limit}
	if err := store.change(func(d *diskState) error {
		d.Keys[key.ID] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reserveKeyBudget(store, key.ID, "pending", "codex", "gpt-6-luna", "/v1/responses", []byte(`{"model":"gpt-6-luna","input":"hello"}`)); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(dir, "key-budget-restart-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	if pending, ok := reopened.read().KeyBudgetReservations["pending"]; !ok || !pending.Unknown {
		t.Fatal("pending reservation was lost or not marked unknown after restart")
	}
}
