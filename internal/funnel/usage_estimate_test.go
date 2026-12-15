package funnel

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func estimateFixture(at time.Time) RequestLog {
	return RequestLog{ID: "missing", At: at, KeyID: "client", ConnectionID: "connection", AccountID: "upstream", Provider: "custom", Model: "gpt-6.3-astra", Transport: "WS", Status: 499, Tokens: &Tokens{}, Cost: &Cost{Note: missingUsageNote}}
}

func TestMissingUsageRangeUsesNearbyMeasuredRequests(t *testing.T) {
	at := now()
	r := estimateFixture(at)
	d := diskState{}
	for i := 1; i <= 20; i++ {
		peer := r
		peer.ID, peer.At = fmt.Sprint(i), at.Add(-time.Duration(i)*time.Minute)
		peer.Status = 200
		peer.Tokens = &Tokens{Input: 100, Total: 100}
		peer.Cost = &Cost{Priced: true, Min: float64(i), Max: float64(i)}
		d.Requests = append(d.Requests, peer)
	}
	// Neither different clients, models, accounts, inferred costs nor old data
	// may inflate a client's reference range.
	for _, field := range []string{"client", "connection", "account", "model", "inferred", "old", "farther", "invalid", "transport"} {
		peer := d.Requests[0]
		peer.ID = field
		peer.Cost = &Cost{Priced: true, Min: 1000, Max: 1000}
		switch field {
		case "client":
			peer.KeyID = "other"
		case "connection":
			peer.ConnectionID = "other"
		case "account":
			peer.AccountID = "other"
		case "model":
			peer.Model = "gpt-6.2-sol"
		case "inferred":
			peer.Cost.Estimated = true
		case "old":
			peer.At = at.Add(-73 * time.Hour)
		case "farther":
			peer.At = at.Add(-time.Hour)
		case "invalid":
			peer.Cost.Max = math.Inf(1)
		case "transport":
			peer.Transport = "SSE"
		}
		d.Requests = append(d.Requests, peer)
	}
	cost := d.estimateMissingUsage(r)
	if cost == nil || !cost.Priced || !cost.Estimated || cost.Min != 0 || cost.Max != 18 || cost.Model != r.Model || cost.Input != 0 || r.Tokens.Total != 0 {
		t.Fatalf("unexpected rough range: %+v", cost)
	}
}

func TestMissingUsageDoesNotInventEvidence(t *testing.T) {
	r := estimateFixture(now())
	d := diskState{}
	for i := 0; i < 2; i++ {
		peer := r
		peer.ID = fmt.Sprint(i)
		peer.Status = 200
		peer.Tokens = &Tokens{Input: 100, Total: 100}
		peer.Cost = &Cost{Priced: true, Min: 1, Max: 1}
		d.Requests = append(d.Requests, peer)
	}
	if d.estimateMissingUsage(r) != nil {
		t.Fatal("two samples should not produce an estimate")
	}
	peer := d.Requests[0]
	peer.ID = "third"
	d.Requests = append(d.Requests, peer)
	for _, kind := range []string{"reported zero", "unclassified", "missing price", "subscription"} {
		candidate := r
		switch kind {
		case "reported zero":
			candidate.Cost = &Cost{Priced: true}
		case "unclassified":
			candidate.Tokens = &Tokens{Unclassified: 10, Total: 10}
		case "missing price":
			candidate.Cost = &Cost{Model: r.Model, Note: "No verified model price"}
		case "subscription":
			candidate.Provider = "codex"
		}
		if d.estimateMissingUsage(candidate) != nil {
			t.Fatalf("%s was replaced with an inferred cost", kind)
		}
	}
}

func TestMissingUsageBackfillAndNewRequestsPreserveTotals(t *testing.T) {
	dir := t.TempDir()
	const admin = "missing-usage-test-admin"
	store, err := NewStore(dir, admin)
	if err != nil {
		t.Fatal(err)
	}
	at := now().Truncate(time.Hour).Add(-30 * time.Minute)
	app := &App{store: store}
	r := estimateFixture(at)
	app.logRequest(r)
	// These prices are also backfilled on restart, before they are used as
	// reference data for the earlier request without a usage report.
	for i := 0; i < 3; i++ {
		peer := r
		peer.ID, peer.At, peer.Status = fmt.Sprint(i), at.Add(time.Duration(i+1)*time.Second), 200
		peer.Tokens = &Tokens{Input: 1000, Output: 100, Total: 1100}
		peer.Cost = &Cost{Model: r.Model, Tier: "default", Note: "No verified model price"}
		app.logRequest(peer)
	}
	for pass := 0; pass < 2; pass++ {
		store, err = NewStore(dir, admin)
		if err != nil {
			t.Fatal(err)
		}
		state := store.read()
		missing := state.Requests[0]
		if !missing.Cost.Estimated || missing.Cost.Min != 0 || math.Abs(missing.Cost.Max-.012) > 1e-10 || *missing.Tokens != (Tokens{}) || missing.Status != 499 {
			t.Fatalf("backfill changed measured data: %+v %+v", missing, missing.Cost)
		}
		for name, usage := range map[string]UsageTotals{
			"client":   state.KeyUsage[r.KeyID],
			"account":  state.AccountUsage[r.ConnectionID][r.AccountID],
			"daily":    state.Daily[at.Format("2006-01-02")+"|custom"].UsageTotals,
			"hourly":   state.Hourly[at.Truncate(time.Hour).Format(time.RFC3339)+"|custom"].UsageTotals,
			"key day":  state.KeyDaily[at.Format("2006-01-02")+"|custom|client"].UsageTotals,
			"key hour": state.KeyHourly[at.Truncate(time.Hour).Format(time.RFC3339)+"|custom|client"].UsageTotals,
		} {
			if usage.Requests != 4 || usage.Unpriced != 0 || usage.EstimatedRequests != 1 || usage.Tokens.Total != 3300 || !usage.Cost.Estimated || math.Abs(usage.Cost.Min-.036) > 1e-10 || math.Abs(usage.Cost.Max-.048) > 1e-10 {
				t.Fatalf("%s counted incorrectly on restart %d: %+v", name, pass, usage)
			}
		}
	}
	app.store = store
	r.ID, r.At = "new missing request", now()
	app.logRequest(r)
	state := store.read()
	if !state.Requests[len(state.Requests)-1].Cost.Estimated || state.KeyUsage[r.KeyID].Requests != 5 || state.KeyUsage[r.KeyID].EstimatedRequests != 2 || state.KeyUsage[r.KeyID].Tokens.Total != 3300 {
		t.Fatal("new requests without usage were not estimated consistently")
	}
}
