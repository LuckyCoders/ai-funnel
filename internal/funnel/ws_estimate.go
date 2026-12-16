package funnel

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

func (a *KeyBudgetAdmission) nearbyRoute(d *diskState, id string) *RequestLog {
	var source *RequestLog
	before, after := false, false
	for index := range d.Requests {
		request := &d.Requests[index]
		if request.KeyID != a.KeyID {
			continue
		}
		if request.ID == id || request.ParentID == id {
			return nil
		}
		delta := request.At.Sub(a.At)
		if delta.Abs() > 5*time.Minute {
			continue
		}
		if request.ConnectionID == "" || request.Provider == "" || request.Model == "" {
			return nil
		}
		if source != nil && (source.ConnectionID != request.ConnectionID || source.Provider != request.Provider || source.Model != request.Model) {
			return nil
		}
		source = request
		before = before || delta < 0
		after = after || delta > 0
	}
	if !before || !after {
		return nil
	}
	return source
}

func (a *KeyBudgetAdmission) recoverEstimate(d *diskState, id string) {
	var source *RequestLog
	socket, _, native := strings.Cut(strings.TrimPrefix(id, "actualws-"), "-")
	native = native && strings.HasPrefix(id, "actualws-")
	sameSocket := false
	for index := range d.Requests {
		request := &d.Requests[index]
		if request.KeyID != a.KeyID || request.Model == "" || request.Provider == "" {
			continue
		}
		if request.ID == id || request.ParentID == id {
			source = request
			break
		}
		if a.AttemptTokens > 0 || !native || request.Transport != "WS" || request.Provider == "custom" || request.At.After(a.At) || !confirmedUsage(*request) {
			continue
		}
		matches := strings.HasPrefix(request.ParentID, "actualws-"+socket+"-")
		if source == nil || matches && !sameSocket || matches == sameSocket && request.At.After(source.At) {
			source, sameSocket = request, matches
		}
	}
	if source == nil && a.AttemptTokens > 0 && !a.At.IsZero() {
		source = a.nearbyRoute(d, id)
	}
	if source == nil {
		return
	}
	if a.AttemptTokens > 0 {
		if source.ConnectionID == "" {
			return
		}
		candidate := KeyBudgetAdmission{KeyID: a.KeyID}
		candidate.estimateTurn(d, source.ConnectionID, source.Provider, source.Model, nil)
		if candidate.EstimateTokens <= 0 || candidate.EstimateMicros <= 0 {
			return
		}
		a.EstimateTokens = min(candidate.EstimateTokens, a.AttemptTokens)
		a.EstimateMicros = candidate.EstimateMicros
		if a.AttemptCostMicros > 0 {
			a.EstimateMicros = min(a.EstimateMicros, a.AttemptCostMicros)
		}
		a.ConnectorEstimate = true
		return
	}
	a.estimateTurn(d, source.ConnectionID, source.Provider, source.Model, nil)
}

func historyEstimate(values []int64) int64 {
	if len(values) == 0 {
		return 0
	}
	slices.Sort(values)
	if len(values) < 5 {
		return values[(len(values)-1)/2]
	}
	return values[(9*len(values)-1)/10]
}

func (a *KeyBudgetAdmission) estimateTurn(d *diskState, connectionID, provider, model string, body []byte) {
	var totals, costs []int64
	for index := range d.Requests {
		request := &d.Requests[index]
		if request.ConnectionID != connectionID || request.Provider != provider || request.Model != model {
			continue
		}
		if connectionID == "" && request.KeyID != a.KeyID {
			continue
		}
		if !confirmedUsage(*request) || request.UsageMissing || request.Tokens.Total <= 0 {
			continue
		}
		totals = append(totals, request.Tokens.Total)
		if request.Cost.Priced && request.Cost.Max > 0 {
			costs = append(costs, usdMicrosCeil(request.Cost.Max))
		}
	}
	if len(totals) > 0 {
		a.EstimateTokens = historyEstimate(totals)
	}
	if len(costs) > 0 {
		a.EstimateMicros = historyEstimate(costs)
	}
	a.ConnectorEstimate = true
	if body == nil || a.EstimateMicros > 0 {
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
	input := min(int64(128000), (int64(len(body))+2)/3)
	t := Tokens{Input: input, Output: output, Total: input + output}
	if a.EstimateTokens == 0 {
		a.EstimateTokens = t.Total
	}
	price := estimateCost(provider, model, hints.Tier, t, a.At)
	if !price.Priced {
		price = estimateCost(provider, model, "", t, a.At)
	}
	if price.Priced {
		a.EstimateMicros = usdMicrosCeil(price.Max)
	}
}
