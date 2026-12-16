package funnel

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	sdkusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestActualHTTPContinuationKeepsLimitsAndModeValidation(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp-actual","model":"common","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
	}))
	patch := keyRouteCall(app, "PATCH", "/api/keys/one", app.store.Admin, `{"budgetMode":"actual","weeklyTokenLimit":4}`)
	if patch.Code != 200 {
		t.Fatal(patch.Code, patch.Body)
	}
	if bad := keyRouteCall(app, "PATCH", "/api/keys/one", app.store.Admin, `{"budgetMode":"typo"}`); bad.Code != 400 {
		t.Fatal("invalid mode accepted")
	}
	for _, body := range []string{`{"model":"common","input":"first"}`, `{"model":"common","previous_response_id":"resp-actual","input":"second"}`} {
		response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", body)
		if response.Code != 200 {
			t.Fatal(response.Code, response.Body)
		}
	}
	if response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common","input":"third"}`); response.Code != 429 {
		t.Fatal("cap not enforced", response.Code, response.Body)
	}
	key := app.store.read().Keys["one"]
	if key.WeeklyTokenLimit == nil || *key.WeeklyTokenLimit != 4 || key.BudgetMode != "actual" {
		t.Fatal("settings changed")
	}
}

func TestActualBudgetAdmitsUntilRecordedLimitAndEstimatesMissingHTTP(t *testing.T) {
	store, err := NewStore(t.TempDir(), "actual-budget-admin")
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(10)
	err = store.change(func(d *diskState) error {
		d.Keys["k"] = Key{ID: "k", Enabled: true, BudgetMode: "actual", WeeklyTokenLimit: &limit}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"model":"gpt-6.1-sol","previous_response_id":"resp-1","tools":[{"type":"web_search"}],"max_output_tokens":32000}`)
	for _, id := range []string{"a", "b"} {
		got, e := reserveKeyBudget(store, "k", id, "codex", "gpt-6.1-sol", "/v1/responses", body)
		if e != nil || !bytes.Equal(got, body) {
			t.Fatal(e, string(got))
		}
	}
	if err := store.change(func(d *diskState) error {
		recordKeyBudget(d, RequestLog{ID: "receipt-a", ParentID: "a", KeyID: "k", At: now(), Tokens: &Tokens{Total: 15}, Cost: &Cost{Priced: true}})
		finishKeyBudget(d, "a")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = reserveKeyBudget(store, "k", "c", "codex", "gpt-6.1-sol", "/v1/responses", body)
	if !errors.Is(err, errKeyBudgetExceeded) {
		t.Fatal("overshoot must block next request", err)
	}
	if err := store.change(func(d *diskState) error { finishKeyBudget(d, "b"); return nil }); err != nil {
		t.Fatal(err)
	}
	hold := store.read().KeyBudgetReservations["b"]
	if hold.Tokens <= 0 || hold.CostMicros <= 0 || hold.UnboundedTokens || hold.UnboundedCost || !hold.Unknown {
		t.Fatal("missing HTTP usage must keep an estimate", hold)
	}
	restored, err := NewStore(store.dir, store.Admin)
	if err != nil || restored.read().Keys["k"].BudgetMode != "actual" || restored.read().KeyBudgetReservations["b"] != hold {
		t.Fatal("mode did not persist", err)
	}
}

func TestActualBudgetZeroCapsAndLateSocketReceipts(t *testing.T) {
	store, err := NewStore(t.TempDir(), "actual-late-admin")
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(100)
	at := now().Add(-time.Minute)
	if err := store.change(func(d *diskState) error {
		d.Keys["k"] = Key{ID: "k", Enabled: true, BudgetMode: "actual", WeeklyTokenLimit: &limit}
		for i, id := range []string{"actualws-socket-first", "actualws-socket-second"} {
			admission := ensureBudgetAdmission(d, id, "k", at.Add(time.Duration(i)*time.Second))
			admission.Dispatched = true
			d.KeyBudgetAdmissions[id] = admission
			finishKeyBudget(d, id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{store: store, usageOwner: "owner"}
	record := sdkusage.Record{APIKey: a.usageIdentity("k", "codex", "WS", "actualws-socket"), RequestID: "late-first", Provider: "codex", Model: "gpt-6.1-sol", RequestedAt: at.Add(time.Millisecond), Detail: sdkusage.Detail{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}}
	a.HandleUsage(context.Background(), record)
	a.HandleUsage(context.Background(), record)
	d := store.read()
	if _, ok := d.KeyBudgetReservations["actualws-socket-first"]; ok {
		t.Fatal("late receipt did not reconcile first turn")
	}
	if _, ok := d.KeyBudgetReservations["actualws-socket-second"]; !ok {
		t.Fatal("late receipt erased second turn")
	}
	used, _, _ := weeklyBudgetUsage(d, "k", now())
	if used.Tokens != 15 {
		t.Fatal("duplicate receipt was charged", used)
	}
	for _, field := range []string{"dailyTokenLimit", "weeklyTokenLimit", "monthlyTokenLimit", "dailyCostLimitUSD", "weeklyCostLimitUSD", "monthlyCostLimitUSD"} {
		t.Run(field, func(t *testing.T) {
			key := Key{ID: "zero", Enabled: true, BudgetMode: "actual"}
			var zero int64
			var cost float64
			switch field {
			case "dailyTokenLimit":
				key.DailyTokenLimit = &zero
			case "weeklyTokenLimit":
				key.WeeklyTokenLimit = &zero
			case "monthlyTokenLimit":
				key.MonthlyTokenLimit = &zero
			case "dailyCostLimitUSD":
				key.DailyCostLimitUSD = &cost
			case "weeklyCostLimitUSD":
				key.WeeklyCostLimitUSD = &cost
			case "monthlyCostLimitUSD":
				key.MonthlyCostLimitUSD = &cost
			}
			if !errors.Is(actualBudgetCheck(d, key, now()), errKeyBudgetExceeded) {
				t.Fatal("zero cap admitted work")
			}
		})
	}
}

func TestActualModePreservesLegacyFiniteUnknownReserves(t *testing.T) {
	at := now().UTC()
	limit := int64(10)
	key := Key{ID: "k", BudgetMode: "actual", WeeklyTokenLimit: &limit}
	d := diskState{Keys: map[string]Key{"k": key}, KeyBudgetUsage: map[string]KeyBudgetUsage{}, KeyBudgetReservations: map[string]KeyBudgetReservation{
		"legacy": {KeyID: "k", Day: at.Format(time.DateOnly), Month: at.Format("2006-01"), At: at, Tokens: 6, Unknown: true, TrackTokens: true},
	}}
	if err := actualBudgetCheck(d, key, at); err != nil {
		t.Fatal("bounded historical uncertainty blocked the whole key", err)
	}
	quotas := keyQuotas(d, key, at)
	if len(quotas) != 1 || quotas[0].Reserved != 6 || quotas[0].Remaining == nil || *quotas[0].Remaining != 4 {
		t.Fatal("legacy reserve was lost", quotas)
	}
	d.KeyBudgetUsage[budgetDayKey("k", at.Format(time.DateOnly))] = KeyBudgetUsage{Tokens: 4}
	if !errors.Is(actualBudgetCheck(d, key, at), errKeyBudgetExceeded) {
		t.Fatal("historical hold was not enforced")
	}
}

func TestActualCustomWebsocketKeepsHistorySessionAndLimits(t *testing.T) {
	f := newCustomWSFixture(t, nil)
	f.edit(t, func(d *diskState) {
		k := d.Keys["client"]
		limit := int64(30)
		k.BudgetMode = "actual"
		k.WeeklyTokenLimit = &limit
		d.Keys[k.ID] = k
	})
	ws := f.dial(t)
	customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":"hi"}`)
	customWSRead(t, ws, "response.completed", 0)
	customWSSend(t, ws, `{"type":"response.create","previous_response_id":"resp_fixture","input":"next"}`)
	customWSRead(t, ws, "response.completed", 0)
	customWSSend(t, ws, `{"type":"response.create","input":"blocked"}`)
	customWSRead(t, ws, "error", 429)
	if f.upgrades.Load() != 1 || f.requests.Load() != 2 {
		t.Fatal("session lost or quota bypassed", f.upgrades.Load(), f.requests.Load())
	}
}

func TestWSHoldRestartAndLateReceipts(t *testing.T) {
	store, err := NewStore(t.TempDir(), "ws-hold-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	limit := 100.0
	key := Key{ID: "k", Enabled: true, BudgetMode: "actual", WeeklyCostLimitUSD: &limit}
	if err = store.change(func(d *diskState) error { d.Keys[key.ID] = key; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"codex", "custom"} {
		id := "turn-" + provider
		if _, err = reserveTurnBudget(store, key.ID, id, provider, "gpt-6.3-astra", "/v1/responses", []byte(`{"previous_response_id":"resp_prev"}`), provider); err != nil {
			t.Fatal(err)
		}
		if _, ok := store.read().KeyBudgetReservations[id]; ok {
			t.Fatal("early hold")
		}
		if err = store.change(func(d *diskState) error {
			a := d.KeyBudgetAdmissions[id]
			a.ExpectedAttempts = 2
			d.KeyBudgetAdmissions[id] = a
			finishKeyBudget(d, id)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		d := store.read()
		p := d.KeyBudgetReservations[id]
		if p.CostMicros <= 0 || p.Tokens <= 0 || p.UnboundedTokens || p.UnboundedCost || actualBudgetCheck(d, key, now()) != nil {
			t.Fatal(p)
		}
		low := key
		capUSD := float64(p.CostMicros) / 1e6
		low.WeeklyCostLimitUSD = &capUSD
		if !errors.Is(actualBudgetCheck(d, low, now()), errKeyBudgetExceeded) {
			t.Fatal("hold ignored")
		}
		store, err = NewStore(store.dir, store.Admin)
		if err != nil || store.read().KeyBudgetReservations[id] != p {
			t.Fatal("restart", err)
		}
		if err = store.change(func(d *diskState) error {
			r := RequestLog{ID: id + "-1", ParentID: id, KeyID: key.ID, At: now(), UsageMissing: true}
			recordKeyBudget(d, r)
			if d.KeyBudgetReservations[id] != p {
				t.Error("missing callback changed estimate")
			}
			r.Tokens = &Tokens{Total: 10}
			r.Cost = &Cost{Priced: true, Max: 0.01}
			r.UsageMissing = false
			recordKeyBudget(d, r)
			recordKeyBudget(d, r)
			if d.KeyBudgetReservations[id].CostMicros != p.CostMicros/2 {
				t.Error("retry reserve")
			}
			r.ID = id + "-2"
			recordKeyBudget(d, r)
			if _, ok := d.KeyBudgetReservations[id]; ok {
				t.Error("stale hold")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	used, reserved, _ := weeklyBudgetUsage(store.read(), key.ID, now())
	if used.CostMicros != 40000 || reserved.CostMicros != 0 {
		t.Fatal(used, reserved)
	}
}

func TestWSHoldLegacyMigration(t *testing.T) {
	at := now()
	d := diskState{Keys: map[string]Key{"k": {ID: "k", BudgetMode: "actual"}}, Requests: []RequestLog{{At: at, KeyID: "k", Transport: "WS", Provider: "codex", Model: "m", Status: 200, Tokens: &Tokens{Total: 42}, Cost: &Cost{Priced: true, Max: 0.25}}}}
	for _, id := range []string{"actualws-old-turn", "http"} {
		a := ensureBudgetAdmission(&d, id, "k", at)
		a.Dispatched = true
		d.KeyBudgetAdmissions[id] = a
	}
	d.migrateBudgetAdmissions()
	p := d.KeyBudgetReservations["actualws-old-turn"]
	if p.CostMicros != 250000 || p.Tokens != 42 || p.UnboundedCost || !d.KeyBudgetReservations["http"].UnboundedCost {
		t.Fatal(d.KeyBudgetReservations)
	}
	if d.migrateBudgetAdmissions() {
		t.Fatal("migration not idempotent")
	}
}

func TestActualHTTPRecoveryAndLateReceipt(t *testing.T) {
	at := now()
	limit := 200.0
	key := Key{ID: "key", BudgetMode: "actual", WeeklyCostLimitUSD: &limit}
	for _, transport := range []string{"HTTP", "SSE"} {
		state := diskState{Keys: map[string]Key{key.ID: key}}
		previous := RequestLog{At: at.Add(-time.Minute), KeyID: key.ID, Provider: "codex", Model: "model", Transport: "SSE", Status: 200, Tokens: &Tokens{Total: 500}, Cost: &Cost{Priced: true, Max: 0.25}}
		other := previous
		other.Model, other.Cost = "other", &Cost{Priced: true, Max: 999}
		failed := RequestLog{At: at.Add(time.Second), ID: "missing", KeyID: key.ID, Provider: "codex", Model: "model", Transport: transport, Status: 200}
		state.Requests = []RequestLog{previous, other}
		admission := ensureBudgetAdmission(&state, failed.ID, key.ID, at)
		admission.Dispatched = true
		state.KeyBudgetAdmissions[failed.ID] = admission
		finishKeyBudget(&state, failed.ID)
		if !state.KeyBudgetReservations[failed.ID].UnboundedCost {
			t.Fatal("missing identity must not borrow another model's history")
		}
		state.Requests = append(state.Requests, failed)
		if !state.migrateBudgetAdmissions() {
			t.Fatal("migration did not recover the old hold")
		}
		hold := state.KeyBudgetReservations[failed.ID]
		if hold.CostMicros != 250000 || hold.Tokens != 500 || hold.UnboundedCost || hold.UnboundedTokens || actualBudgetCheck(state, key, at) != nil || state.migrateBudgetAdmissions() {
			t.Fatal(transport, hold)
		}
		failed.Tokens, failed.Cost = &Tokens{Total: 17}, &Cost{Priced: true, Max: 0.02}
		recordKeyBudget(&state, failed)
		recordKeyBudget(&state, failed)
		used, reserved, _ := weeklyBudgetUsage(state, key.ID, at)
		if used.Tokens != 17 || used.CostMicros != 20000 || reserved != (KeyBudgetUsage{}) || len(state.KeyBudgetReservations) != 0 {
			t.Fatal(used, reserved)
		}
	}
}

func TestConnectorEstimateAcrossKeysAndTransports(t *testing.T) {
	at := now()
	state := diskState{Keys: map[string]Key{"target": {ID: "target", BudgetMode: "actual"}}}
	sample := RequestLog{KeyID: "other", ConnectionID: "one", Provider: "custom", Model: "model", Transport: "SSE", At: at.Add(-100 * time.Hour), Status: 200, Tokens: &Tokens{Total: 120}, Cost: &Cost{Priced: true, Max: 0.03}}
	for index := 0; index < 30; index++ {
		state.Requests = append(state.Requests, sample)
	}
	for _, field := range []string{"connection", "model", "missing", "estimated", "failed"} {
		bad := sample
		bad.Cost = &Cost{Priced: true, Max: 100}
		switch field {
		case "connection":
			bad.ConnectionID = "two"
		case "model":
			bad.Model = "another"
		case "missing":
			bad.UsageMissing = true
		case "estimated":
			bad.Cost.Estimated = true
		case "failed":
			bad.Status = 500
		}
		state.Requests = append(state.Requests, bad)
	}
	admission := ensureBudgetAdmission(&state, "request", "target", at)
	admission.estimateTurn(&state, "one", "custom", "model", bytes.Repeat([]byte(" "), 1000000))
	if admission.EstimateTokens != 120 || admission.EstimateMicros != 30000 {
		t.Fatal(admission)
	}
	fallback := KeyBudgetAdmission{}
	fallback.estimateTurn(&state, "two", "codex", "gpt-6.3-astra", bytes.Repeat([]byte(" "), 1000000))
	if fallback.EstimateTokens != 129024 || fallback.EstimateMicros <= 0 {
		t.Fatal(fallback)
	}
}

func TestConnectorRepricesOldActualHoldsOnce(t *testing.T) {
	at := now()
	state := diskState{Keys: map[string]Key{"target": {ID: "target", BudgetMode: "actual"}}}
	sample := RequestLog{KeyID: "target", ConnectionID: "codex", Provider: "codex", Model: "model", Transport: "WS", At: at.Add(-time.Minute), Status: 200, Tokens: &Tokens{Total: 120}, Cost: &Cost{Priced: true, Max: 0.03}}
	state.Requests = []RequestLog{sample}
	id := "actualws-socket-turn"
	admission := ensureBudgetAdmission(&state, id, "target", at)
	admission.Dispatched, admission.Done, admission.ExpectedAttempts = true, true, 2
	admission.EstimateMicros, admission.EstimateTokens = 54000000, 3400000
	state.KeyBudgetAdmissions[id] = admission
	state.KeyBudgetReservations = map[string]KeyBudgetReservation{id: {KeyID: "target", At: at, Unknown: true, CostMicros: 108000000, Tokens: 6800000}}
	state.migrateBudgetAdmissions()
	hold := state.KeyBudgetReservations[id]
	if hold.CostMicros != 60000 || hold.Tokens != 240 {
		t.Fatal(hold)
	}
	sample.Cost.Max = 10
	if state.migrateBudgetAdmissions() || state.KeyBudgetReservations[id] != hold {
		t.Fatal("hold drifted on restart")
	}
}
