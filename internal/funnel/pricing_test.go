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
