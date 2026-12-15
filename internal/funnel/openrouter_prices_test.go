package funnel

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLoadOpenRouterGeminiPrices(t *testing.T) {
	previous := openRouterRates.Load()
	t.Cleanup(func() { openRouterRates.Store(previous) })
	openRouterRates.Store(nil)
	store, err := NewStore(t.TempDir(), "openrouter-reprice-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	model := "models/GEMINI-3.8-FLASH"
	at := now()
	tokens := Tokens{Input: 1000, CacheRead: 500, Output: 100, Reasoning: 50, Total: 1650}
	cost := estimateCost("custom", model, "", tokens, at)
	app := &App{store: store}
	app.logRequest(RequestLog{ID: "unpriced-alias", At: at, Provider: "custom", Model: model, ConnectionID: "custom-connection", AccountID: "account", KeyID: "key", Tokens: &tokens, Cost: &cost})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/models/google/gemini-3.8-flash/endpoints":
			w.Write([]byte(`{"data":{"endpoints":[{"tag":"google-ai-studio","pricing":{"prompt":"0.00000075","completion":"0.00000375","input_cache_read":"0.000000075"}},{"tag":"google-ai-studio/flex","pricing":{"prompt":"0.000000375","completion":"0.000001875","input_cache_read":"0.0000000375"}},{"tag":"google-ai-studio/priority","pricing":{"prompt":"0.00000135","completion":"0.00000675","input_cache_read":"0.000000135"}}]}}`))
		case "/api/v1/models/google/gemini-3.8-flash:batch/endpoints":
			w.Write([]byte(`{"data":{"endpoints":[{"tag":"google-vertex/global","pricing":{"prompt":"0.000000375","completion":"0.000001875","input_cache_read":"0.0000000375"}}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	if e := loadOpenRouterPrices(context.Background(), server.URL+"/api/v1"); e != nil {
		t.Fatal(e)
	}
	set := openRouterRates.Load()
	if set == nil || set.asOf != now().Format("2006-01-02") {
		t.Fatalf("prices not loaded: %+v", set)
	}
	for tier, want := range map[string]rate{
		"standard": {.75, 3.75, .075, 0, 0},
		"flex":     {.375, 1.875, .0375, 0, 0},
		"batch":    {.375, 1.875, .0375, 0, 0},
		"priority": {1.35, 6.75, .135, 0, 0},
	} {
		got := set.models["google/gemini-3.8-flash"][tier]
		if math.Abs(got.input-want.input) > 1e-9 || math.Abs(got.output-want.output) > 1e-9 || math.Abs(got.read-want.read) > 1e-9 {
			t.Fatalf("%s = %+v, want %+v", tier, got, want)
		}
	}
	for range 2 {
		store, err = NewStore(store.dir, store.Admin)
		if err != nil {
			t.Fatal(err)
		}
		state := store.read()
		request := state.Requests[0]
		if !request.Cost.Priced || request.Model != model || request.Cost.Model != model {
			t.Fatalf("retained alias was not priced: %+v", request)
		}
		for name, totals := range map[string]UsageTotals{
			"key":     state.KeyUsage["key"],
			"account": state.AccountUsage["custom-connection"]["account"],
			"daily":   state.Daily[at.Format("2006-01-02")+"|custom"].UsageTotals,
		} {
			if totals.Requests != 1 || totals.Unpriced != 0 || math.Abs(totals.Cost.Min-.00135) > 1e-10 {
				t.Fatalf("%s totals after repricing: %+v", name, totals)
			}
		}
	}
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer failing.Close()
	if e := loadOpenRouterPrices(context.Background(), failing.URL+"/api/v1"); e == nil || openRouterRates.Load() != set {
		t.Fatalf("failed load replaced prices: %v %+v", e, openRouterRates.Load())
	}
}
