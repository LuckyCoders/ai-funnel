package funnel

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestCustomWebsocketBudgetsSettleEachTurn(t *testing.T) {
	f := newCustomWSFixture(t, nil)
	f.edit(t, func(d *diskState) {
		k := d.Keys["client"]
		limit := int64(2000)
		k.WeeklyTokenLimit = &limit
		d.Keys[k.ID] = k
	})
	ws := f.dial(t)
	for turn := 0; turn < 2; turn++ {
		customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":"hi","max_output_tokens":1}`)
		customWSRead(t, ws, "response.completed", 0)
		body := <-f.bodies
		var request map[string]any
		_ = json.Unmarshal(body, &request)
		if request["max_output_tokens"] != float64(1) {
			t.Fatal("output cap missing")
		}
	}
	state := f.store.read()
	if f.upgrades.Load() != 2 {
		t.Fatal("budgeted turns reused an upstream socket", f.upgrades.Load())
	}
	used, _, _ := weeklyBudgetUsage(state, "client", now())
	if used.Tokens != 30 || len(state.KeyBudgetReservations) != 0 || len(state.KeyBudgetAdmissions) != 2 {
		t.Fatal("turn accounting", used, len(state.KeyBudgetReservations), len(state.KeyBudgetAdmissions))
	}
	f.edit(t, func(d *diskState) {
		k := d.Keys["client"]
		limit := int64(0)
		k.WeeklyTokenLimit = &limit
		d.Keys[k.ID] = k
	})
	customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":"hi"}`)
	response := customWSRead(t, ws, "error", 429)
	if !strings.Contains(string(response), "spend_limit_reached") || !strings.Contains(string(response), "weekly_token_limit") || f.requests.Load() != 2 {
		t.Fatal(string(response), f.requests.Load())
	}
	if got := f.store.read().Usage[usageID("client")]; got != 2 {
		t.Fatal("denied budget consumed daily request", got)
	}
}

func TestCustomWebsocketBudgetLateUsageCannotSettleNextTurn(t *testing.T) {
	f := newCustomWSFixture(t, func(ws *websocket.Conn, _ []byte) {
		_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"current","status":"completed","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`))
		_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"late","status":"completed","usage":{"total_tokens":999}}}`))
	})
	f.edit(t, func(d *diskState) {
		key := d.Keys["client"]
		limit := int64(2000)
		key.DailyTokenLimit = &limit
		d.Keys[key.ID] = key
	})
	ws := f.dial(t)
	for turn := 0; turn < 2; turn++ {
		customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":"hi","max_output_tokens":1}`)
		customWSRead(t, ws, "response.completed", 0)
	}
	state := f.store.read()
	used, _, _ := weeklyBudgetUsage(state, "client", now())
	if used.Tokens != 30 || len(state.KeyBudgetReservations) != 0 || f.upgrades.Load() != 2 {
		t.Fatal("late usage crossed turn boundary", used, len(state.KeyBudgetReservations), f.upgrades.Load())
	}
}

func TestCustomWebsocketBudgetDisconnectPreservesReserve(t *testing.T) {
	started := make(chan struct{})
	f := newCustomWSFixture(t, func(ws *websocket.Conn, _ []byte) { close(started); _, _, _ = ws.ReadMessage() })
	f.edit(t, func(d *diskState) {
		k := d.Keys["client"]
		limit := int64(2000)
		k.DailyTokenLimit = &limit
		d.Keys[k.ID] = k
	})
	ws := f.dial(t)
	customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":"hi","max_output_tokens":1}`)
	<-started
	_ = ws.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d := f.store.read()
		for _, pending := range d.KeyBudgetReservations {
			if pending.Unknown && pending.Tokens > 0 {
				return
			}
		}
		time.Sleep(time.Millisecond * 5)
	}
	t.Fatal("disconnect silently released uncertain usage")
}
