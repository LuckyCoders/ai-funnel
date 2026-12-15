package funnel

// A request without a final, classified usage report belongs only to the
// optional view. A missing price does not make reported token counts inferred.
func confirmedUsage(r RequestLog) bool {
	return r.Tokens != nil && r.Cost != nil && !r.Cost.Estimated &&
		r.Cost.Note != missingUsageNote && r.Tokens.Unclassified == 0 &&
		r.Status >= 200 && r.Status < 400 && r.ErrorCode == ""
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

// Legacy aggregates do not retain completion outcomes. Only retained records
// can establish their confirmed subset; all older history stays in the combined
// totals. Once saved, the split is never rebuilt from the bounded request log.
func (d *diskState) backfillConfirmedUsage() bool {
	series := d.usageSeries()
	confirmedSeries := make([]map[string]UsageTotals, len(series))
	for i := range confirmedSeries {
		confirmedSeries[i] = map[string]UsageTotals{}
	}
	confirmedKeys := map[string]UsageTotals{}
	confirmedAccounts := map[string]map[string]UsageTotals{}
	for _, r := range d.Requests {
		if !confirmedUsage(r) {
			continue
		}
		for i, s := range series {
			key, _ := s.bucket(r.At, r.Provider, r.KeyID, r.ConnectionID)
			if _, ok := s.m[key]; ok {
				v := confirmedSeries[i][key]
				v.add(*r.Tokens, *r.Cost)
				confirmedSeries[i][key] = v
			}
		}
		v := confirmedKeys[r.KeyID]
		v.add(*r.Tokens, *r.Cost)
		confirmedKeys[r.KeyID] = v
		if confirmedAccounts[r.ConnectionID] == nil {
			confirmedAccounts[r.ConnectionID] = map[string]UsageTotals{}
		}
		v = confirmedAccounts[r.ConnectionID][r.AccountID]
		v.add(*r.Tokens, *r.Cost)
		confirmedAccounts[r.ConnectionID][r.AccountID] = v
	}
	changed := false
	for i, s := range series {
		for key, v := range s.m {
			if v.Confirmed == nil {
				confirmed := confirmedSeries[i][key]
				v.Confirmed = &confirmed
				s.m[key] = v
				changed = true
			}
		}
	}
	for key, v := range d.KeyUsage {
		if v.Confirmed == nil {
			confirmed := confirmedKeys[key]
			v.Confirmed = &confirmed
			d.KeyUsage[key] = v
			changed = true
		}
	}
	for connection, accounts := range d.AccountUsage {
		for account, v := range accounts {
			if v.Confirmed == nil {
				confirmed := confirmedAccounts[connection][account]
				v.Confirmed = &confirmed
				accounts[account] = v
				changed = true
			}
		}
	}
	return changed
}
