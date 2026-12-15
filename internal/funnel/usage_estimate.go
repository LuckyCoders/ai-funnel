package funnel

import (
	"fmt"
	"math"
	"sort"
	"time"
)

const missingUsageNote = "The upstream reported no token usage"

func missingCustomUsage(r RequestLog) bool {
	return r.Provider == "custom" && r.Cost != nil && !r.Cost.Priced &&
		r.Cost.Note == missingUsageNote && r.Tokens != nil && *r.Tokens == (Tokens{})
}

// A missing usage report can follow a cancellation or an upstream error, so
// zero remains a possible cost. The other end is the 90th percentile of up to
// 20 nearby, measured requests for the same client, upstream key and model.
// This is a rough reference range, not a billing bound or measured tokens.
func (d *diskState) estimateMissingUsage(r RequestLog) *Cost {
	if !missingCustomUsage(r) || r.KeyID == "" || r.ConnectionID == "" || r.AccountID == "" || r.Model == "" || r.At.IsZero() {
		return nil
	}
	type sample struct {
		id       string
		distance time.Duration
		upper    float64
	}
	var samples, sameTransport []sample
	for _, peer := range d.Requests {
		if peer.ID == r.ID || peer.Provider != r.Provider || peer.KeyID != r.KeyID || peer.ConnectionID != r.ConnectionID || peer.AccountID != r.AccountID || peer.Model != r.Model || !confirmedUsage(peer) || peer.Tokens.Total <= 0 || !peer.Cost.Priced {
			continue
		}
		upper := peer.Cost.Max
		if upper <= 0 || math.IsNaN(upper) || math.IsInf(upper, 0) {
			continue
		}
		distance := r.At.Sub(peer.At).Abs()
		if distance > 72*time.Hour {
			continue
		}
		v := sample{peer.ID, distance, upper}
		samples = append(samples, v)
		if peer.Transport == r.Transport {
			sameTransport = append(sameTransport, v)
		}
	}
	if len(sameTransport) >= 3 {
		samples = sameTransport
	}
	if len(samples) < 3 {
		return nil
	}
	sort.Slice(samples, func(i, j int) bool {
		if samples[i].distance == samples[j].distance {
			return samples[i].id < samples[j].id
		}
		return samples[i].distance < samples[j].distance
	})
	samples = samples[:min(len(samples), 20)]
	sort.Slice(samples, func(i, j int) bool { return samples[i].upper < samples[j].upper })
	return &Cost{
		Max: samples[(9*len(samples)+9)/10-1].upper, Priced: true, Estimated: true, Model: r.Model,
		Note: fmt.Sprintf("Rough range based on %d similar requests for this key and model. Actual token usage was not reported.", len(samples)),
	}
}

// The request and token counters already include this request. Only its cost
// and pricing classifications change, including the per-key and account views.
func (d *diskState) replaceUnpricedCost(index int, cost Cost) {
	r := d.Requests[index]
	d.Requests[index].Cost = &cost
	update := func(v *UsageTotals) {
		v.addCost(cost)
		v.Unpriced--
		if v.Confirmed != nil && confirmedUsage(r) {
			v.Confirmed.addCost(cost)
			v.Confirmed.Unpriced--
		}
	}
	for _, s := range d.usageSeries() {
		key, _ := s.bucket(r.At, r.Provider, r.KeyID, r.ConnectionID)
		if v, ok := s.m[key]; ok {
			update(&v.UsageTotals)
			s.m[key] = v
		}
	}
	if v, ok := d.KeyUsage[r.KeyID]; ok {
		update(&v)
		d.KeyUsage[r.KeyID] = v
	}
	if v, ok := d.AccountUsage[r.ConnectionID][r.AccountID]; ok {
		update(&v)
		d.AccountUsage[r.ConnectionID][r.AccountID] = v
	}
}
