package funnel

import (
	"math"
	"testing"
	"time"
)

func TestGPT6xPrices(t *testing.T) {
	promotionEnd := time.Date(2027, time.March, 1, 8, 0, 0, 0, time.UTC) // Midnight Pacific.
	before := promotionEnd.Add(-time.Second)
	tokens := Tokens{Input: 1000, CacheRead: 500, Output: 100, Reasoning: 50, Total: 1650}
	for _, test := range []struct {
		model, tier string
		at          time.Time
		want        float64
	}{
		{"openai/gpt-6.2-sol", "default", before, .00355},
		{"gpt-6.2-astra-20261208", "default", before, .0142},
		{"gpt-6.2-sol", "ultrafast", before, .00355 * 3},
		{"gpt-6.2-sol", "ultrafast", promotionEnd, .00355 * 6},
		{"gpt-6.3-astra", "default", before, .0142},
		{"gpt-6.3-astra", "fast", before, .0142 * 2},
	} {
		got := estimateCost("custom", test.model, test.tier, tokens, test.at)
		if !got.Priced || got.Version != pricingAsOf || math.Abs(got.Min-test.want) > 1e-10 {
			t.Fatalf("%s %s at %s = %+v, want %v", test.model, test.tier, test.at, got, test.want)
		}
	}
	// GPT-6.2 and GPT-6.3 have no Flex price, and GPT-6.3 has no Ultrafast price.
	for _, m := range []struct{ model, tier string }{{"gpt-6.2-sol", "flex"}, {"gpt-6.3-astra", "flex"}, {"gpt-6.3-astra", "ultrafast"}} {
		if got := estimateCost("custom", m.model, m.tier, tokens, before); got.Priced {
			t.Fatalf("%s %s was priced: %+v", m.model, m.tier, got)
		}
	}
}

func TestGPT62Prices(t *testing.T) {
	at := time.Date(2026, time.December, 10, 0, 0, 0, 0, time.UTC)
	tokens := Tokens{Input: 1000, CacheRead: 500, Output: 100, Reasoning: 50, Total: 1650}
	for _, test := range []struct {
		provider, model, tier string
		want                  float64
	}{
		{"codex", "gpt-6.2-sol", "default", .00355},
		{"custom", "gpt-6.2-sol", "default", .00355},
		{"custom", "openai/gpt-6.2-sol", "standard", .00355},
		{"custom", "gpt-6.2-sol-20261208", "", .00355},
		{"custom", "gpt-6.2-sol-latest", "", .00355},
		{"custom", "gpt-6.2-sol", "priority", .0071},
		{"custom", "gpt-6.2-sol", "batch", .001775},
		{"custom", "gpt-6.2-sol", "ultrafast", .01065},
		{"codex", "gpt-6.2-astra", "default", .0142},
		{"custom", "gpt-6.2-astra", "default", .0142},
		{"custom", "openai/gpt-6.2-astra", "fast", .0284},
		{"custom", "gpt-6.2-astra", "batch", .0071},
		{"custom", "gpt-6.2-astra", "ultrafast", .0426},
	} {
		t.Run(test.provider+"/"+test.model+"/"+test.tier, func(t *testing.T) {
			got := estimateCostAt(test.provider, test.model, test.tier, tokens, at)
			if !got.Priced || got.Model != test.model || got.Version != pricingAsOf || math.Abs(got.Min-test.want) > 1e-10 || got.Min != got.Max {
				t.Fatalf("cost = %+v, want %v", got, test.want)
			}
		})
	}
	for _, model := range []string{"gpt-6.2-unknown", "gpt-image-2.6"} {
		if got := estimateCostAt("custom", model, "default", tokens, at); got.Priced {
			t.Fatalf("unsupported model received a GPT-6.2 price: %+v", got)
		}
	}
	if got := estimateCostAt("custom", "gpt-6.2-sol", "flex", tokens, at); got.Priced {
		t.Fatalf("an unverified GPT-6.2 tier was priced: %+v", got)
	}
}

func TestGPT62LongContextAndCacheWrites(t *testing.T) {
	for model, want := range map[string]float64{"gpt-6.2-sol": 1.104004, "gpt-6.2-astra": 4.416016} {
		got := estimateCost("custom", model, "default", Tokens{Input: 272001, CacheRead: 5000, Output: 1000, Total: 278001})
		if !got.Priced || math.Abs(got.Min-want) > 1e-9 {
			t.Fatalf("%s long-context cost = %+v, want %v", model, got, want)
		}
	}
	got := estimateCost("custom", "gpt-6.2-sol", "default", Tokens{Input: 1000, CacheWrite: 100, Total: 1100})
	if !got.Priced || math.Abs(got.Min-.00225) > 1e-10 || math.Abs(got.Max-.0025) > 1e-10 {
		t.Fatalf("cache-write range = %+v", got)
	}
}

func TestGPT62UltrafastPromotion(t *testing.T) {
	end := time.Date(2027, time.March, 1, 8, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		model string
		at    time.Time
		want  float64
	}{
		{"gpt-6.2-sol", end.Add(-time.Nanosecond), .006},
		{"gpt-6.2-sol", end, .012},
		{"gpt-6.2-astra", end.Add(-time.Nanosecond), .024},
		{"gpt-6.2-astra", end, .048},
		{"gpt-6-astra", end.Add(-time.Nanosecond), .06},
	} {
		got := estimateCostAt("custom", test.model, "ultrafast", Tokens{Input: 1000, Total: 1000}, test.at)
		if !got.Priced || math.Abs(got.Min-test.want) > 1e-10 {
			t.Fatalf("%s at %s = %+v, want %v", test.model, test.at, got, test.want)
		}
	}
}

func TestGPT62HistoryRepricesUpstreamTotalsOnce(t *testing.T) {
	dir := t.TempDir()
	const admin = "gpt62-reprice-test-admin"
	store, err := NewStore(dir, admin)
	if err != nil {
		t.Fatal(err)
	}
	at := now().Add(-time.Minute)
	app := &App{store: store}
	for _, model := range []string{"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-sol"} {
		cost := Cost{Model: model, Tier: "default", Version: "2026-11-11"}
		if model == "gpt-6.1-sol" {
			cost.Min, cost.Max, cost.Input, cost.Priced = .5, .5, .5, true
		}
		app.logRequest(RequestLog{ID: model, At: at, ConnectionID: "upstream", AccountID: "account", KeyID: "client", Provider: "custom", Tokens: &Tokens{Input: 1000, Output: 100, Total: 1100}, Cost: &cost})
	}
	for range 2 {
		store, err = NewStore(dir, admin)
		if err != nil {
			t.Fatal(err)
		}
		state := store.read()
		for _, request := range state.Requests {
			if !request.Cost.Priced {
				t.Fatalf("GPT-6.2 request remains unpriced: %+v", request.Cost)
			}
			if request.Cost.Model == "gpt-6.1-sol" && (request.Cost.Min != .5 || request.Cost.Version != "2026-11-11") {
				t.Fatalf("an existing priced request changed: %+v", request.Cost)
			}
		}
		for name, usage := range map[string]UsageTotals{
			"upstream account": state.AccountUsage["upstream"]["account"],
			"client key":       state.KeyUsage["client"],
			"daily":            state.Daily[at.Format("2006-01-02")+"|custom"].UsageTotals,
			"hourly":           state.Hourly[at.Truncate(time.Hour).Format(time.RFC3339)+"|custom"].UsageTotals,
			"key daily":        state.KeyDaily[at.Format("2006-01-02")+"|custom|client"].UsageTotals,
			"key hourly":       state.KeyHourly[at.Truncate(time.Hour).Format(time.RFC3339)+"|custom|client"].UsageTotals,
		} {
			if usage.Requests != 3 || usage.Unpriced != 0 || usage.Tokens.Total != 3300 || math.Abs(usage.Cost.Min-.515) > 1e-9 {
				t.Fatalf("%s totals changed or counted twice: %+v", name, usage)
			}
		}
	}
}

func TestGemini38FlashPrices(t *testing.T) {
	previous := openRouterRates.Load()
	openRouterRates.Store(&priceSet{asOf: "2026-12-13", models: map[string]map[string]rate{"google/gemini-3.8-flash": {
		"standard": {.75, 3.75, .075, 0, 0},
		"batch":    {.375, 1.875, .0375, 0, 0},
		"flex":     {.375, 1.875, .0375, 0, 0},
		"priority": {1.35, 6.75, .135, 0, 0},
	}}})
	t.Cleanup(func() { openRouterRates.Store(previous) })
	tokens := Tokens{Input: 1000, CacheRead: 500, Output: 100, Reasoning: 50, Total: 1650}
	for _, test := range []struct {
		model, tier string
		want        float64
	}{
		{"gemini-3.8-flash", "", .00135},
		{"google/gemini-3.8-flash", "standard", .00135},
		{"gemini/gemini-3.8-flash", "standard", .00135},
		{"models/gemini-3.8-flash", "standard", .00135},
		{"publishers/google/models/gemini-3.8-flash", "standard", .00135},
		{"openrouter/google/gemini-3.8-flash", "standard", .00135},
		{"custom-provider/gemini-3.8-flash", "standard", .00135},
		{" GOOGLE/GEMINI-3.8-FLASH ", "standard", .00135},
		{"google/gemini-3.8-flash-latest (high)", "standard", .00135},
		{"gemini-3.8-flash", "flex", .000675},
		{"gemini-3.8-flash", "batch", .000675},
		{"google/gemini-3.8-flash:batch", "", .000675},
		{"gemini-3.8-flash:batch", "batch", .000675},
		{"gemini-3.8-flash", "priority", .00243},
	} {
		got := estimateCost("custom", test.model, test.tier, tokens, now())
		if !got.Priced || got.Model != test.model || got.Version != "2026-12-13" || math.Abs(got.Min-test.want) > 1e-10 {
			t.Fatalf("%s %s = %+v, want %v", test.model, test.tier, got, test.want)
		}
	}
	for _, m := range []struct{ model, tier string }{
		{"gemini-3.8-flash", "fast"},
		{"gemini-2.5-pro", ""},
		{"google/gemini-3.8-flash:free", ""},
		{"google/gemini-3.8-flash:batch", "priority"},
		{"google/gemini-3.8-flash-lite", ""},
		{"gemini-3.8-flash-custom", ""},
	} {
		if got := estimateCost("custom", m.model, m.tier, tokens, now()); got.Priced {
			t.Fatalf("%s %s was priced: %+v", m.model, m.tier, got)
		}
	}
	if got := estimateCost("custom", "gemini-3.8-flash", "", Tokens{Input: 100, Unclassified: 1, Total: 100}, now()); got.Priced {
		t.Fatalf("unclassified Gemini tokens were priced: %+v", got)
	}
	openRouterRates.Store(nil)
	if got := estimateCost("custom", "gemini-3.8-flash", "", tokens, now()); got.Priced || got.Note != "OpenRouter prices not loaded" {
		t.Fatalf("priced without loaded prices: %+v", got)
	}
}
