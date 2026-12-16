package funnel

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestKeyQuotaEndpointIsolationAndAccounting(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("quota read contacted upstream") }))
	err := app.store.change(func(d *diskState) error {
		k := d.Keys["one"]
		limit := int64(1000)
		cost := 2.5
		requests := 10
		k.DailyTokenLimit = &limit
		k.MonthlyCostLimitUSD = &cost
		k.DailyLimit = &requests
		d.Keys[k.ID] = k
		day, month := now().UTC().Format(time.DateOnly), now().UTC().Format("2006-01")
		d.KeyBudgetUsage = map[string]KeyBudgetUsage{budgetDayKey(k.ID, day): {Tokens: 200}, budgetMonthKey(k.ID, month): {CostMicros: 1000000}}
		d.KeyBudgetReservations = map[string]KeyBudgetReservation{"pending": {KeyID: k.ID, Day: day, Month: month, Tokens: 100, CostMicros: 250000}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	dashboard := keyRouteCall(app, "GET", "/api/state", app.store.Admin, "")
	var state struct {
		Keys []struct {
			ID     string
			Quotas []keyQuota
		}
	}
	if err := json.Unmarshal(dashboard.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, key := range state.Keys {
		if key.ID == "one" {
			found = true
			if len(key.Quotas) != 3 || *key.Quotas[0].UsedPercent != 30 || *key.Quotas[1].UsedPercent != 50 {
				t.Fatal(key.Quotas)
			}
		}
	}
	if !found {
		t.Fatal("key missing from dashboard")
	}
	for _, path := range []string{"/keys/one/v1/usage/me", "/providers/custom/alpha/v1/usage/me"} {
		response := keyRouteCall(app, "GET", path, "client-one", "")
		if response.Code != 200 {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body)
		}
		var data struct {
			Quotas  []keyQuota
			Periods []struct {
				Limit struct{ Amount string } `json:"effective_usage_limit"`
			} `json:"usage_periods"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		if len(data.Quotas) != 3 || len(data.Periods) != 1 || data.Periods[0].Limit.Amount != "2.500000" {
			t.Fatal(response.Body.String())
		}
		for _, q := range data.Quotas {
			if q.ID == "daily_token_limit" && (q.Remaining == nil || *q.Remaining != 700 || q.Reserved != 100) {
				t.Fatalf("bad token quota: %+v", q)
			}
		}
		if response.Header().Get("X-Funnel-Key-Daily-Token-Limit-Primary-Used-Percent") != "30.00" {
			t.Fatal(response.Header())
		}
	}
	for _, secret := range []string{"", "client-two", app.store.Admin} {
		if r := keyRouteCall(app, "GET", "/keys/one/v1/usage/me", secret, ""); r.Code != 401 {
			t.Fatalf("wrong token accepted: %d", r.Code)
		}
	}
	app.store.change(func(d *diskState) error {
		r := d.KeyBudgetReservations["pending"]
		r.UnboundedTokens = true
		d.KeyBudgetReservations["pending"] = r
		return nil
	})
	r := keyRouteCall(app, "GET", "/keys/one/v1/usage/me", "client-one", "")
	if !strings.Contains(r.Body.String(), `"remaining":null`) || !strings.Contains(r.Body.String(), `"reached":true`) {
		t.Fatal(r.Body.String())
	}
}
