package funnel

import (
	"encoding/json"
	"slices"
	"time"
)

// Store only the numeric fallback. It consumes no quota until a WS turn
// finishes without a complete receipt. History also covers incremental frames
// where the wire size excludes previous_response_id context.
func (a *KeyBudgetAdmission) estimateWS(d *diskState, provider, model string, body []byte) {
	var totals, costs []int64
	for i := len(d.Requests) - 1; i >= 0 && len(totals) < 20; i-- {
		r := d.Requests[i]
		if r.KeyID != a.KeyID || r.Transport != "WS" || r.At.After(a.At) || a.At.Sub(r.At) > 72*time.Hour || !confirmedUsage(r) || r.UsageMissing || r.Tokens.Total <= 0 {
			continue
		}
		if body == nil && model == "" {
			provider, model = r.Provider, r.Model
		}
		if r.Model != model || r.Provider != provider {
			continue
		}
		totals = append(totals, r.Tokens.Total)
		if r.Cost.Priced && r.Cost.Max > 0 {
			costs = append(costs, usdMicrosCeil(r.Cost.Max))
		}
	}
	p90 := func(v []int64) int64 {
		if len(v) == 0 {
			return 0
		}
		slices.Sort(v)
		return v[(9*len(v)-1)/10]
	}
	a.WSEstimateTokens, a.WSEstimateMicros = p90(totals), p90(costs)
	if body == nil {
		return
	} // Legacy turns have no stored frame.
	var hints struct {
		Tier      string `json:"service_tier"`
		MaxOutput int64  `json:"max_output_tokens"`
	}
	_ = json.Unmarshal(body, &hints)
	output := int64(1024)
	if hints.MaxOutput > 0 {
		output = min(output, hints.MaxOutput)
	}
	input := (int64(len(body)) + 2) / 3
	t := Tokens{Input: input, Output: output, Total: input + output}
	a.WSEstimateTokens = max(a.WSEstimateTokens, t.Total)
	price := estimateCost(provider, model, hints.Tier, t, a.At)
	if !price.Priced {
		price = estimateCost(provider, model, "", t, a.At)
	}
	if price.Priced {
		a.WSEstimateMicros = max(a.WSEstimateMicros, usdMicrosCeil(price.Max))
	}
}
