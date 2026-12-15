package funnel

import (
	"math"
	"testing"
)

func TestKeyCacheStats(t *testing.T) {
	at := now()
	receipt := func(input, read int64) RequestLog {
		tokens := Tokens{Input: input, CacheRead: read, Total: input + read}
		cost := estimateCost("codex", "gpt-5.6-luna", "", tokens, at)
		return RequestLog{KeyID: "one", Provider: "codex", Transport: "SSE", UpstreamTransport: "HTTP", At: at, Status: 200, Tokens: &tokens, Cost: &cost}
	}
	other, failed, missing, unpriced := receipt(1, 99), receipt(1, 99), receipt(1, 99), receipt(100, 100)
	other.KeyID = "two"
	failed.Status = 502
	missing.UsageMissing = true
	unpriced.Cost.Priced = false
	socket := receipt(0, 300000)
	socket.Transport, socket.UpstreamTransport = "WS", "WS"
	stats := keyCacheStats([]RequestLog{other, failed, missing, unpriced, socket, receipt(11000, 0), receipt(100, 900)}, "one")
	s := stats.Routes["SSE → HTTP"]
	if s.Requests != 3 || s.Hits != 2 || s.LargeMisses != 1 || s.Input != 12200 || s.Cached != 1000 || s.MissingPrice != 1 || math.Abs(s.SavedUSD-0.000162) > 1e-10 {
		t.Fatal(s)
	}
	if ws := stats.Routes["WS → WS"]; ws.Requests != 1 || math.Abs(ws.SavedUSD-0.108) > 1e-10 {
		t.Fatal(ws)
	}
}
