package funnel

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

func (a *KeyBudgetAdmission) recoverEstimate(d *diskState, id string) {
	if strings.HasPrefix(id, "actualws-") {
		a.estimateTurn(d, "", "", nil, true)
		return
	}
	for index := len(d.Requests) - 1; index >= 0; index-- {
		request := d.Requests[index]
		if request.KeyID != a.KeyID || (request.ID != id && request.ParentID != id) {
			continue
		}
		if (request.Transport == "HTTP" || request.Transport == "SSE") && request.Provider != "" && request.Model != "" {
			a.estimateTurn(d, request.Provider, request.Model, nil, false)
		}
		return
	}
}

func (a *KeyBudgetAdmission) estimateTurn(d *diskState, provider, model string, body []byte, ws bool) {
	var totals, costs []int64
	for i := len(d.Requests) - 1; i >= 0 && len(totals) < 20; i-- {
		r := d.Requests[i]
		if ws && r.Transport != "WS" || !ws && r.Transport != "HTTP" && r.Transport != "SSE" {
			continue
		}
		if r.KeyID != a.KeyID || r.At.After(a.At) || a.At.Sub(r.At) > 72*time.Hour || !confirmedUsage(r) || r.UsageMissing || r.Tokens.Total <= 0 {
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
	a.EstimateTokens, a.EstimateMicros = p90(totals), p90(costs)
	if body == nil {
		return
	}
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
	a.EstimateTokens = max(a.EstimateTokens, t.Total)
	price := estimateCost(provider, model, hints.Tier, t, a.At)
	if !price.Priced {
		price = estimateCost(provider, model, "", t, a.At)
	}
	if price.Priced {
		a.EstimateMicros = max(a.EstimateMicros, usdMicrosCeil(price.Max))
	}
}
