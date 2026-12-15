package funnel

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func TestConfirmedUsageRequiresFinalReportedUsage(t *testing.T) {
	base := RequestLog{Status: 200, Tokens: &Tokens{Input: 100, Total: 100}, Cost: &Cost{Priced: true}}
	for _, tc := range []struct {
		name string
		edit func(*RequestLog)
		want bool
	}{
		{"reported", func(*RequestLog) {}, true},
		{"no price", func(r *RequestLog) { r.Cost = &Cost{} }, true},
		{"unknown outcome", func(r *RequestLog) { r.Status = 0 }, false},
		{"interrupted", func(r *RequestLog) { r.Status = 499 }, false},
		{"error after headers", func(r *RequestLog) { r.ErrorCode = "custom_upstream_incomplete" }, false},
		{"no tokens", func(r *RequestLog) { r.Tokens = nil }, false},
		{"no cost", func(r *RequestLog) { r.Cost = nil }, false},
		{"missing report", func(r *RequestLog) { r.Cost = &Cost{Note: missingUsageNote} }, false},
		{"inferred", func(r *RequestLog) { r.Cost = &Cost{Priced: true, Estimated: true} }, false},
		{"unclassified", func(r *RequestLog) { r.Tokens = &Tokens{Unclassified: 100, Total: 100} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := base
			tc.edit(&r)
			if got := confirmedUsage(r); got != tc.want {
				t.Fatalf("confirmedUsage = %v, want %v", got, tc.want)
			}
		})
	}
}

func reportingFixture(t *testing.T) (*App, RequestLog) {
	t.Helper()
	store, err := NewStore(t.TempDir(), "confirmed-usage-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	app := &App{store: store}
	at := now().Truncate(time.Hour).Add(-30 * time.Minute)
	base := estimateFixture(at)
	for i := 0; i < 3; i++ {
		r := base
		r.ID, r.Status = fmt.Sprint(i), 200
		r.Tokens = &Tokens{Input: 1000, Output: 100, Total: 1100}
		cost := estimateCostAt("custom", r.Model, "default", *r.Tokens, r.At)
		r.Cost = &cost
		app.logRequest(r)
	}
	partial := base
	partial.ID, partial.ErrorCode = "partial", "client_closed_request"
	partial.Tokens = &Tokens{Input: 500, Total: 500}
	cost := estimateCostAt("custom", partial.Model, "default", *partial.Tokens, partial.At)
	partial.Cost = &cost
	app.logRequest(partial)
	app.logRequest(base)
	return app, base
}

func TestConfirmedUsageSurvivesRestartAndLogEviction(t *testing.T) {
	app, base := reportingFixture(t)
	for pass := 0; pass < 3; pass++ {
		if pass == 1 {
			if err := app.store.change(func(d *diskState) error { d.Requests = nil; return nil }); err != nil {
				t.Fatal(err)
			}
		}
		store, err := NewStore(app.store.dir, app.store.Admin)
		if err != nil {
			t.Fatal(err)
		}
		app.store = store
		d := store.read()
		values := []UsageTotals{d.KeyUsage[base.KeyID], d.AccountUsage[base.ConnectionID][base.AccountID]}
		for _, series := range d.usageSeries() {
			key, _ := series.bucket(base.At, base.Provider, base.KeyID, base.ConnectionID)
			values = append(values, series.m[key].UsageTotals)
		}
		for _, all := range values {
			if all.Requests != 5 || all.Tokens.Total != 3800 || all.EstimatedRequests != 1 || all.Confirmed == nil {
				t.Fatalf("combined totals changed: %+v", all)
			}
			confirmed := all.Confirmed
			if confirmed.Requests != 3 || confirmed.Tokens.Total != 3300 || confirmed.EstimatedRequests != 0 || confirmed.Unpriced != 0 || confirmed.Cost.Estimated || math.Abs(confirmed.Cost.Min-.036) > 1e-10 || confirmed.Cost.Min != confirmed.Cost.Max {
				t.Fatalf("confirmed totals incorrect on pass %d: %+v", pass, confirmed)
			}
		}
	}
}

func TestConfirmedUsageLegacyMigrationKeepsUnverifiableHistoryInCombinedTotals(t *testing.T) {
	app, base := reportingFixture(t)
	err := app.store.change(func(d *diskState) error {
		historical := base
		historical.ID, historical.Status = "evicted measured", 200
		historical.Tokens = &Tokens{Input: 100, Total: 100}
		historical.Cost = &Cost{Priced: true, Input: 10, Min: 10, Max: 10}
		d.recordUsage(historical)
		orphan := base
		orphan.ID = "evicted rough estimate"
		orphan.Cost = &Cost{Priced: true, Estimated: true, Max: 999}
		d.recordUsage(orphan)
		// Simulate old aggregate JSON, before the independent split existed.
		for _, series := range d.usageSeries() {
			for key, v := range series.m {
				v.Confirmed = nil
				series.m[key] = v
			}
		}
		for key, v := range d.KeyUsage {
			v.Confirmed = nil
			d.KeyUsage[key] = v
		}
		for _, accounts := range d.AccountUsage {
			for account, v := range accounts {
				v.Confirmed = nil
				accounts[account] = v
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		store, err := NewStore(app.store.dir, app.store.Admin)
		if err != nil {
			t.Fatal(err)
		}
		app.store = store
		all := store.read().KeyUsage[base.KeyID]
		confirmed := all.Confirmed
		if all.Requests != 7 || all.EstimatedRequests != 2 || all.Tokens.Total != 3900 || math.Abs(all.Cost.Min-10.040) > 1e-10 || confirmed == nil || confirmed.Requests != 3 || confirmed.Tokens.Total != 3300 || math.Abs(confirmed.Cost.Min-.036) > 1e-10 || confirmed.Cost.Min != confirmed.Cost.Max {
			t.Fatalf("legacy split lost combined history or confirmed unverifiable requests: %+v, %+v", all, confirmed)
		}
	}
}

func TestConfirmedUsageRepricingUpdatesBothViews(t *testing.T) {
	app, base := reportingFixture(t)
	unknown := base
	unknown.ID, unknown.Status = "previously unpriced", 200
	unknown.Tokens = &Tokens{Input: 1000, Total: 1000}
	unknown.Cost = &Cost{Model: unknown.Model, Note: "No verified model price"}
	app.logRequest(unknown)
	before := app.store.read().KeyUsage[base.KeyID].Confirmed
	if before.Unpriced != 1 {
		t.Fatalf("reported usage without a price disappeared: %+v", before)
	}
	store, err := NewStore(app.store.dir, app.store.Admin)
	if err != nil {
		t.Fatal(err)
	}
	after := store.read().KeyUsage[base.KeyID].Confirmed
	if after.Unpriced != 0 || after.Requests != 4 || after.Tokens.Total != 4300 || math.Abs(after.Cost.Min-.044) > 1e-10 {
		t.Fatalf("price backfill did not update confirmed totals: %+v", after)
	}
}
