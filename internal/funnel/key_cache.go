package funnel

import (
	"cmp"
	"math"
	"time"
)

type cacheRoute struct {
	Requests     int     `json:"requests"`
	Hits         int     `json:"hits"`
	LargeMisses  int     `json:"largeMisses"`
	Input        int64   `json:"input"`
	Cached       int64   `json:"cached"`
	SavedUSD     float64 `json:"savedUSD"`
	MissingPrice int     `json:"missingPrice"`
}

type cacheStats struct {
	Since  time.Time              `json:"since"`
	Until  time.Time              `json:"until"`
	Routes map[string]*cacheRoute `json:"routes"`
}

// Use the retained receipts only. Do not mix request counts with token
// fractions or extrapolate a price to requests with no comparable rate.
func keyCacheStats(rows []RequestLog, id string) *cacheStats {
	var stats *cacheStats
	for _, r := range rows {
		if r.KeyID != id || r.Status < 200 || r.Status >= 300 || r.ErrorCode != "" || r.UsageMissing || r.Tokens == nil || r.Tokens.Unclassified != 0 || r.Cost != nil && r.Cost.Estimated {
			continue
		}
		t := *r.Tokens
		input := t.Input + t.CacheRead + t.CacheWrite
		if input <= 0 {
			continue
		}
		if stats == nil {
			stats = &cacheStats{Since: r.At, Until: r.At, Routes: map[string]*cacheRoute{}}
		}
		if r.At.Before(stats.Since) {
			stats.Since = r.At
		}
		if r.At.After(stats.Until) {
			stats.Until = r.At
		}
		upstream := r.UpstreamTransport
		if upstream == "" && r.Provider == "custom" {
			if r.Transport == "WS" {
				upstream = "WS"
			} else if r.Transport == "HTTP" || r.Transport == "SSE" {
				upstream = "HTTP"
			}
		}
		name := cmp.Or(r.Transport, "Unknown") + " → " + cmp.Or(upstream, "Unknown")
		if stats.Routes[name] == nil {
			stats.Routes[name] = &cacheRoute{}
		}
		row := stats.Routes[name]
		row.Requests++
		row.Input += input
		row.Cached += t.CacheRead
		if t.CacheRead == 0 {
			if input > 10000 {
				row.LargeMisses++
			}
			continue
		}
		row.Hits++
		if r.Cost == nil || !r.Cost.Priced {
			row.MissingPrice++
			continue
		}
		// Compare just the read tokens to ordinary input at the recorded rate.
		// For fully cached inputs verify the price version before reconstructing it.
		rate := 0.0
		if t.Input > 0 {
			rate = r.Cost.Input / float64(t.Input)
		} else {
			model := cmp.Or(r.Cost.Model, r.Model)
			replacement := t
			replacement.Input, replacement.CacheRead = t.CacheRead, 0
			price := estimateCostAt(r.Provider, model, r.Cost.Tier, replacement, r.At)
			if !price.Priced || price.Version == "" || price.Version != r.Cost.Version {
				row.MissingPrice++
				continue
			}
			rate = price.Input / float64(t.CacheRead)
		}
		row.SavedUSD += math.Max(0, rate*float64(t.CacheRead)-r.Cost.CacheRead)
	}
	return stats
}
