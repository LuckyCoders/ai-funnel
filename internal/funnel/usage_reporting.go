package funnel

import "math"

// A request without a final, classified usage report belongs only to the
// optional view. A missing price does not make reported token counts inferred.
func confirmedUsage(r RequestLog) bool {
	return r.Tokens != nil && r.Cost != nil && !r.Cost.Estimated &&
		r.Cost.Note != missingUsageNote && r.Tokens.Unclassified == 0 &&
		r.Status < 400 && r.ErrorCode == ""
}

func (v *UsageTotals) addRequest(r RequestLog) {
	if v.Confirmed == nil {
		v.Confirmed = &UsageTotals{}
	}
	v.add(*r.Tokens, *r.Cost)
	if confirmedUsage(r) {
		v.Confirmed.add(*r.Tokens, *r.Cost)
	}
}

func subtractUsage(all, excluded UsageTotals) UsageTotals {
	all.Confirmed = nil
	all.Requests = max(0, all.Requests-excluded.Requests)
	all.Unpriced = max(0, all.Unpriced-excluded.Unpriced)
	all.EstimatedRequests = max(0, all.EstimatedRequests-excluded.EstimatedRequests)
	all.Tokens = Tokens{
		Input: max(0, all.Tokens.Input-excluded.Tokens.Input), CacheRead: max(0, all.Tokens.CacheRead-excluded.Tokens.CacheRead),
		CacheWrite: max(0, all.Tokens.CacheWrite-excluded.Tokens.CacheWrite), Output: max(0, all.Tokens.Output-excluded.Tokens.Output),
		Reasoning: max(0, all.Tokens.Reasoning-excluded.Tokens.Reasoning), Unclassified: max(0, all.Tokens.Unclassified-excluded.Tokens.Unclassified),
		Total: max(0, all.Tokens.Total-excluded.Tokens.Total),
	}
	all.Cost.Min = math.Max(0, all.Cost.Min-excluded.Cost.Min)
	all.Cost.Max = math.Max(0, all.Cost.Max-excluded.Cost.Max)
	all.Cost.Input = math.Max(0, all.Cost.Input-excluded.Cost.Input)
	all.Cost.CacheRead = math.Max(0, all.Cost.CacheRead-excluded.Cost.CacheRead)
	all.Cost.CacheWrite = math.Max(0, all.Cost.CacheWrite-excluded.Cost.CacheWrite)
	all.Cost.Output = math.Max(0, all.Cost.Output-excluded.Cost.Output)
	all.Cost.Reasoning = math.Max(0, all.Cost.Reasoning-excluded.Cost.Reasoning)
	all.Cost.Estimated = false
	return all
}

func legacyConfirmed(all, excluded UsageTotals) *UsageTotals {
	value := subtractUsage(all, excluded)
	// Older rough estimates might already be evicted. They added no tokens or
	// cost components, only requests and an upper range; remove that residue.
	if value.EstimatedRequests > 0 {
		value.Requests = max(0, value.Requests-value.EstimatedRequests)
		value.Cost.Max = value.Cost.Min
		// Retention was not recorded either. Keep a conservative published
		// short/long cache-write range without the unrelated rough estimates.
		spread := 0.0
		for _, p := range prices {
			if p.writeMin > 0 {
				spread = max(spread, p.writeMax/p.writeMin-1)
			}
		}
		value.Cost.Max += value.Cost.CacheWrite * spread
	}
	value.EstimatedRequests = 0
	return &value
}

// Legacy totals survive log eviction. Preserve their measured history and
// remove identifiable incomplete requests; future confirmed totals are saved
// separately and never rebuilt from the bounded log.
func (d *diskState) backfillConfirmedUsage() bool {
	series := d.usageSeries()
	excludedSeries := make([]map[string]UsageTotals, len(series))
	for i := range excludedSeries {
		excludedSeries[i] = map[string]UsageTotals{}
	}
	excludedKeys := map[string]UsageTotals{}
	excludedAccounts := map[string]map[string]UsageTotals{}
	for _, r := range d.Requests {
		if r.Tokens == nil || r.Cost == nil || confirmedUsage(r) {
			continue
		}
		for i, s := range series {
			key, _ := s.bucket(r.At, r.Provider, r.KeyID)
			if _, ok := s.m[key]; ok {
				v := excludedSeries[i][key]
				v.add(*r.Tokens, *r.Cost)
				excludedSeries[i][key] = v
			}
		}
		v := excludedKeys[r.KeyID]
		v.add(*r.Tokens, *r.Cost)
		excludedKeys[r.KeyID] = v
		if excludedAccounts[r.ConnectionID] == nil {
			excludedAccounts[r.ConnectionID] = map[string]UsageTotals{}
		}
		v = excludedAccounts[r.ConnectionID][r.AccountID]
		v.add(*r.Tokens, *r.Cost)
		excludedAccounts[r.ConnectionID][r.AccountID] = v
	}
	changed := false
	for i, s := range series {
		for key, v := range s.m {
			if v.Confirmed == nil {
				v.Confirmed = legacyConfirmed(v.UsageTotals, excludedSeries[i][key])
				s.m[key] = v
				changed = true
			}
		}
	}
	for key, v := range d.KeyUsage {
		if v.Confirmed == nil {
			v.Confirmed = legacyConfirmed(v, excludedKeys[key])
			d.KeyUsage[key] = v
			changed = true
		}
	}
	for connection, accounts := range d.AccountUsage {
		for account, v := range accounts {
			if v.Confirmed == nil {
				v.Confirmed = legacyConfirmed(v, excludedAccounts[connection][account])
				accounts[account] = v
				changed = true
			}
		}
	}
	return changed
}
