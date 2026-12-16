package funnel

import (
	"testing"
	"time"
)

func TestBudgetLegacyEstimateMigration(t *testing.T) {
	at := now().Add(-time.Hour)
	for _, scenario := range []string{"actual", "strict", "unmatched", "no price", "unrelated model"} {
		t.Run(scenario, func(t *testing.T) {
			key := Key{ID: "client", BudgetMode: "actual"}
			if scenario == "strict" {
				key.BudgetMode = "strict"
			}
			sample := RequestLog{ID: "sample", KeyID: "other", ConnectionID: "one", Provider: "codex", Model: "model", Status: 200, Tokens: &Tokens{Total: 120}, Cost: &Cost{Priced: scenario != "no price", Max: 0.03}}
			if scenario == "unrelated model" {
				sample.Model = "other"
			}
			source := RequestLog{ID: "request", KeyID: key.ID, ConnectionID: "one", Provider: "codex", Model: "model", Status: 200}
			if scenario == "unmatched" {
				source.ID = "unrelated"
			}
			state := diskState{Keys: map[string]Key{key.ID: key}, Requests: []RequestLog{sample, source}}
			admission := ensureBudgetAdmission(&state, "request", key.ID, at)
			admission.Done, admission.Dispatched, admission.ExpectedAttempts = true, true, 1
			admission.AttemptTokens, admission.AttemptCostMicros = 300000, 800000
			state.KeyBudgetAdmissions["request"] = admission
			hold := KeyBudgetReservation{KeyID: key.ID, At: at, Day: at.Format(time.DateOnly), Month: at.Format("2006-01"), Tokens: 300000, CostMicros: 800000, Unknown: true, TrackTokens: true, TrackCost: true}
			state.KeyBudgetReservations = map[string]KeyBudgetReservation{"request": hold}
			state.migrateBudgetAdmissions()
			if scenario != "actual" {
				if state.KeyBudgetReservations["request"] != hold || len(state.KeyBudgetSettlements) != 0 {
					t.Fatal("unsafe conversion")
				}
				return
			}
			if state.migrateBudgetAdmissions() || len(state.KeyBudgetReservations) != 0 || !state.KeyBudgetSettlements["request"].Estimated {
				t.Fatal("not idempotent")
			}
			for _, period := range []string{"day", "week", "month"} {
				values := keyBudgetSnapshot(state, key.ID, at)[period].(map[string]KeyBudgetUsage)
				if values["estimated"] != (KeyBudgetUsage{Tokens: 120, CostMicros: 30000}) || values["used"] != values["estimated"] || values["reserved"] != (KeyBudgetUsage{}) {
					t.Fatal(values)
				}
			}
		})
	}
}

func TestBudgetMissingLogRoute(t *testing.T) {
	at := now().Add(-time.Hour)
	for _, scenario := range []string{"matched", "different model", "different connection", "different provider", "one side", "missing model", "outside window", "incomplete original"} {
		t.Run(scenario, func(t *testing.T) {
			before := RequestLog{ID: "before", KeyID: "client", ConnectionID: "one", Provider: "codex", Model: "model", At: at.Add(-time.Minute)}
			after := before
			after.ID, after.At = "after", at.Add(time.Minute)
			switch scenario {
			case "different model":
				after.Model = "another"
			case "different connection":
				after.ConnectionID = "two"
			case "different provider":
				after.Provider = "custom"
			case "one side":
				after.At = at.Add(-time.Second)
			case "missing model":
				after.Model = ""
			case "outside window":
				after.At = at.Add(5*time.Minute + time.Second)
			}
			sample := RequestLog{KeyID: "other", ConnectionID: "one", Provider: "codex", Model: "model", At: at, Status: 200, Tokens: &Tokens{Total: 160161}, Cost: &Cost{Priced: true, Max: 0.01853}}
			state := diskState{Requests: []RequestLog{before, after, sample}, Keys: map[string]Key{"client": {ID: "client", BudgetMode: "actual"}}}
			if scenario == "incomplete original" {
				state.Requests = append(state.Requests, RequestLog{ID: "lost", KeyID: "client", At: at})
			}
			admission := ensureBudgetAdmission(&state, "lost", "client", at)
			admission.Done, admission.Dispatched = true, true
			admission.AttemptTokens, admission.AttemptCostMicros = 89081, 50275
			state.KeyBudgetAdmissions["lost"] = admission
			hold := KeyBudgetReservation{KeyID: "client", At: at, Day: at.Format(time.DateOnly), Month: at.Format("2006-01"), Tokens: 89081, CostMicros: 50275, Unknown: true, TrackTokens: true, TrackCost: true}
			state.KeyBudgetReservations = map[string]KeyBudgetReservation{"lost": hold}
			state.migrateBudgetAdmissions()
			if scenario != "matched" {
				if state.KeyBudgetReservations["lost"] != hold || len(state.KeyBudgetSettlements) != 0 {
					t.Fatal("ambiguous route settled")
				}
				return
			}
			result := state.KeyBudgetSettlements["lost"]
			if !result.Estimated || result.Tokens != 89081 || result.CostMicros != 18530 || state.migrateBudgetAdmissions() {
				t.Fatal(result)
			}
		})
	}
}

func TestBudgetTimedEstimateLateReceipts(t *testing.T) {
	at := time.Date(2026, 11, 30, 23, 50, 0, 0, time.UTC)
	finished := at.Add(time.Hour)
	state := diskState{Keys: map[string]Key{"key": {ID: "key", BudgetMode: "actual"}}}
	admission := ensureBudgetAdmission(&state, "request", "key", at)
	admission.Dispatched, admission.ConnectorEstimate, admission.ExpectedAttempts = true, true, 2
	admission.EstimateTokens, admission.EstimateMicros = 120, 30000
	state.KeyBudgetAdmissions["request"] = admission
	finishKeyBudget(&state, "request")
	admission = state.KeyBudgetAdmissions["request"]
	admission.FinishedUnix = finished.Unix()
	state.KeyBudgetAdmissions["request"] = admission
	due := finished.Add(budgetReceiptGrace)
	if state.closeEstimates(due.Add(-time.Second)) || !state.closeEstimates(due) || state.closeEstimates(due) {
		t.Fatal("wrong grace period")
	}
	finishKeyBudget(&state, "request")
	if len(state.KeyBudgetReservations) != 0 {
		t.Fatal("reopened on repeated finish")
	}
	receipt := RequestLog{ID: "first", ParentID: "request", At: due, KeyID: "key", Tokens: &Tokens{Total: 55}, Cost: &Cost{Priced: true, Max: 0.01}}
	recordKeyBudget(&state, receipt)
	if state.KeyBudgetReservations["request"].Tokens != 120 || !state.closeEstimates(due) {
		t.Fatal("missing second attempt")
	}
	recordKeyBudget(&state, receipt)
	if !state.KeyBudgetSettlements["request"].Estimated {
		t.Fatal("duplicate reopened estimate")
	}
	receipt.ID = "second"
	receipt.Cost = &Cost{}
	recordKeyBudget(&state, receipt)
	if !state.closeEstimates(due) || state.KeyBudgetSettlements["request"].Tokens != 0 {
		t.Fatal("expected cost-only estimate")
	}
	receipt.Cost = &Cost{Priced: true, Max: 0.02}
	recordKeyBudget(&state, receipt)
	recordKeyBudget(&state, receipt)
	if len(state.KeyBudgetReservations)+len(state.KeyBudgetSettlements) != 0 {
		t.Fatal("late receipts not reconciled")
	}
	for _, period := range []string{budgetDayKey("key", "2026-11-30"), budgetMonthKey("key", "2026-11")} {
		if state.KeyBudgetUsage[period] != (KeyBudgetUsage{Tokens: 110, CostMicros: 30000}) {
			t.Fatal(state.KeyBudgetUsage)
		}
	}
	if len(state.KeyBudgetUsage) != 2 {
		t.Fatal("charged wrong period")
	}
}
