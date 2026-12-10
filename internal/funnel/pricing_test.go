package funnel

import (
	"math"
	"testing"
	"time"
)

func TestGPT62Prices(t *testing.T) {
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
	} {
		got := estimateCost("custom", test.model, test.tier, tokens, test.at)
		if !got.Priced || got.Version != pricingAsOf || math.Abs(got.Min-test.want) > 1e-10 {
			t.Fatalf("%s %s at %s = %+v, want %v", test.model, test.tier, test.at, got, test.want)
		}
	}
	// GPT-6.2 has no Flex price.
	if got := estimateCost("custom", "gpt-6.2-sol", "flex", tokens, before); got.Priced {
		t.Fatalf("flex was priced: %+v", got)
	}
}
