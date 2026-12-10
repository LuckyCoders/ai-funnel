package funnel

import (
	"math"
	"testing"
)

func TestAccountUsageUpgradeAndPersistence(t *testing.T) {
	dir := t.TempDir()
	const admin = "account-usage-test-admin"
	store, err := NewStore(dir, admin)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.change(func(d *diskState) error {
		d.AccountUsage = nil // State written before per-account totals existed.
		d.Requests = []RequestLog{
			{At: now(), ConnectionID: "a", AccountID: "shared", Provider: "custom", Tokens: &Tokens{Input: 100, Total: 100}, Cost: &Cost{Min: .1, Max: .1, Priced: true}},
			{At: now(), ConnectionID: "b", AccountID: "shared", Provider: "custom", Tokens: &Tokens{Input: 200, Total: 200}, Cost: &Cost{Min: .2, Max: .2, Priced: true}},
			{At: now(), ConnectionID: "a", AccountID: "backup", Provider: "custom", Tokens: &Tokens{}, Cost: &Cost{}},
			{At: now(), ConnectionID: "a", AccountID: "shared", Provider: "custom"},
			{At: now(), ConnectionID: "a", Provider: "custom", Tokens: &Tokens{Total: 50}, Cost: &Cost{Min: .5, Max: .5, Priced: true}},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for iteration := range 2 {
		store, err = NewStore(dir, admin)
		if err != nil {
			t.Fatal(err)
		}
		usage := store.read().AccountUsage
		if len(usage) != 2 || len(usage["a"]) != 2 || len(usage["b"]) != 1 {
			t.Fatalf("account attribution changed: %+v", usage)
		}
		if v := usage["a"]["shared"]; v.Requests != 1+iteration || v.Tokens.Total != int64(100+50*iteration) || math.Abs(v.Cost.Min-(.1+.05*float64(iteration))) > 1e-9 || v.Unpriced != 0 {
			t.Fatalf("account a/shared usage lost or duplicated on restart: %+v", v)
		}
		if v := usage["b"]["shared"]; v.Requests != 1 || v.Tokens.Total != 200 || v.Cost.Min != .2 {
			t.Fatalf("account usage leaked across connections: %+v", v)
		}
		if v := usage["a"]["backup"]; v.Requests != 1 || v.Unpriced != 1 {
			t.Fatalf("usage without a price was lost: %+v", v)
		}
		if iteration == 0 {
			// Evicted source logs must not reset totals or prevent later usage.
			if err := store.change(func(d *diskState) error {
				d.Requests = nil
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			app := &App{store: store}
			app.logRequest(RequestLog{ID: "later", At: now(), ConnectionID: "a", AccountID: "shared", Provider: "custom", Tokens: &Tokens{Input: 50, Total: 50}, Cost: &Cost{Min: .05, Max: .05, Priced: true}})
		}
	}
}
