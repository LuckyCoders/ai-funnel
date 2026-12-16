package funnel

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Exercise the SDK's real Codex executor against a local upstream, including
// the final serialized frames and usage callbacks, without replacing it.
func TestCodexWireContinuation(t *testing.T) {
	// The embedded SDK owns a process-wide usage dispatcher. A prior service
	// shutdown stops it, so exercise this runtime in its own process.
	if os.Getenv("FUNNEL_WIRE_TEST_CHILD") != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCodexWireContinuation$", "-test.timeout=30s", "-test.v")
		cmd.Env = append(os.Environ(), "FUNNEL_WIRE_TEST_CHILD=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Codex wire check: %v\n%s", err, out)
		}
		t.Logf("%s", out)
		return
	}
	var connections atomic.Int32
	frames := make(chan map[string]any, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, e := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if e != nil {
			t.Errorf("expected WS: %v", e)
			return
		}
		defer ws.Close()
		connections.Add(1)
		for i := 1; ; i++ {
			var frame map[string]any
			if ws.ReadJSON(&frame) != nil {
				return
			}
			frames <- frame
			if i == 1 {
				if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_wire_1","status":"in_progress","output":[]}}`)) != nil {
					return
				}
				var steer, interrupt map[string]any
				if ws.ReadJSON(&steer) != nil {
					return
				}
				if steer["type"] != "response.steer" || steer["input"] != "clarify" || steer["previous_response_id"] != "resp_wire_1" || steer["event_id"] != "steer_1" {
					t.Errorf("unexpected steer: %v", steer)
					return
				}
				if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.steer.accepted","steer":{"id":"st1","previous_response_id":"resp_wire_1"}}`)) != nil {
					return
				}
				if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.incomplete","response":{"id":"resp_wire_1","status":"incomplete","incomplete_details":{"reason":"interrupted"},"output":[],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`)) != nil {
					return
				}
				if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_steered","previous_response_id":"resp_wire_1","status":"in_progress","output":[]}}`)) != nil {
					return
				}
				if ws.ReadJSON(&interrupt) != nil {
					return
				}
				if interrupt["type"] != "response.interrupt" || interrupt["response_id"] != "resp_steered" {
					t.Errorf("unexpected interrupt: %v", interrupt)
					return
				}
			}
			response := map[string]any{"id": fmt.Sprintf("resp_wire_%d", i), "object": "response", "model": frame["model"], "status": "completed", "output": []any{}, "usage": map[string]int{"input_tokens": 10, "output_tokens": 5, "total_tokens": 15}}
			if i == 1 {
				response["id"] = "resp_steered"
				response["previous_response_id"] = "resp_wire_1"
			} else if ws.WriteJSON(map[string]any{"type": "response.created", "response": map[string]any{"id": response["id"], "status": "in_progress", "output": []any{}}}) != nil {
				return
			}
			if e := ws.WriteJSON(map[string]any{"type": "response.completed", "response": response}); e != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	store, err := NewStore(t.TempDir(), "wire-admin-fixture")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err = store.Save(ctx, &core.Auth{ID: "wire-fixture", Provider: "codex", Status: core.StatusActive, Attributes: map[string]string{"base_url": upstream.URL}, Metadata: map[string]any{"type": "codex", "access_token": "fixture", "plan_type": "plus"}, LastRefreshedAt: now(), NextRefreshAfter: now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.change(func(d *diskState) error {
		d.Connections["codex"] = Connection{ID: "codex", Provider: "codex", Name: "Codex", Enabled: true}
		limit := int64(45)
		d.Keys["wire"] = Key{ID: "wire", Enabled: true, Hash: digest("fixture-client"), Grants: []Grant{{ConnectionID: "codex"}}, BudgetMode: "actual", WeeklyTokenLimit: &limit}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	app, svc, err := NewRuntime(store, "127.0.0.1", port, "", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); svc.Run(ctx) }()
	defer func() { cancel(); <-done }()
	root := fmt.Sprintf("127.0.0.1:%d", port)
	model := ""
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if res, e := http.Get("http://" + root + "/healthz"); e == nil {
			res.Body.Close()
			ids, _, e := app.providerModels(ctx, "codex", nil)
			if e == nil && len(ids) > 0 {
				model = ids[0]
				for _, id := range ids {
					if id == "gpt-6.1-sol" {
						model = id
					}
				}
				break
			}
		}
	}
	if model == "" {
		t.Fatal("no fixture models")
	}
	for _, stream := range []bool{false, true} {
		body := fmt.Sprintf(`{"model":%q,"stream":%t,"previous_response_id":"resp_missing","input":"next"}`, model, stream)
		req, err := http.NewRequest("POST", "http://"+root+"/providers/codex/codex/v1/responses", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer fixture-client")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var failure struct{ Error struct{ Code, Param string } }
		err = json.NewDecoder(res.Body).Decode(&failure)
		res.Body.Close()
		if err != nil || res.StatusCode != 400 || failure.Error.Code != "unsupported_parameter" || failure.Error.Param != "previous_response_id" || store.read().Usage[usageID("wire")] != 0 || len(store.read().KeyBudgetAdmissions) != 0 {
			t.Fatalf("HTTP continuation was not rejected before dispatch: %d %+v", res.StatusCode, failure)
		}
	}
	ws, _, err := websocket.DefaultDialer.Dial("ws://"+root+"/providers/codex/codex/backend-api/codex/responses", http.Header{"Authorization": {"Bearer fixture-client"}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	for turn := 1; turn <= 2; turn++ {
		req := map[string]any{"type": "response.create", "model": model, "prompt_cache_key": "wire-cache", "input": []any{map[string]string{"role": "user", "content": fmt.Sprintf("turn%d", turn)}}}
		if turn == 2 {
			req["previous_response_id"] = "resp_steered"
		}
		if err = ws.WriteJSON(req); err != nil {
			t.Fatal(err)
		}
		if turn == 1 {
			customWSRead(t, ws, "response.created", 0)
			customWSSend(t, ws, `{"type":"response.steer","previous_response_id":"wrong","input":"no"}`)
			customWSRead(t, ws, "error", 409)
			customWSSend(t, ws, `{"type":"response.steer","previous_response_id":"resp_wire_1","input":"clarify","event_id":"steer_1"}`)
			customWSRead(t, ws, "response.steer.accepted", 0)
			state := store.read()
			if len(state.KeyBudgetAdmissions) != 1 || state.Usage[usageID("wire")] != 1 {
				t.Fatal("control frame charged as a new turn")
			}
			for _, admission := range state.KeyBudgetAdmissions {
				if admission.Done {
					t.Fatal("steer closed the active turn")
				}
			}
			customWSRead(t, ws, "response.created", 0)
			customWSSend(t, ws, `{"type":"response.interrupt","response_id":"resp_steered"}`)
		}
		customWSRead(t, ws, "response.completed", 0)
		frame := <-frames
		input, _ := json.Marshal(frame["input"])
		t.Logf("turn %d, parent=%v, input=%s, cache=%v", turn, frame["previous_response_id"], input, frame["prompt_cache_key"])
		if frame["prompt_cache_key"] != "wire-cache" || turn == 2 && (connections.Load() != 1 || frame["previous_response_id"] != "resp_steered" || strings.Contains(string(input), "turn1") || !strings.Contains(string(input), "turn2")) {
			t.Fatal("lost continuation or replayed prior input")
		}
		for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			d := store.read()
			used, _, _ := weeklyBudgetUsage(d, "wire", now())
			if used.Tokens == int64(15*(turn+1)) && len(d.KeyBudgetReservations) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("receipt mismatch", used, len(d.KeyBudgetReservations), d.KeyBudgetAdmissions)
			}
		}
	}
	ws.WriteJSON(map[string]any{"type": "response.create", "model": model, "input": []any{}})
	customWSRead(t, ws, "error", 429)
	if len(frames) > 0 {
		t.Fatal("blocked turn reached upstream")
	}
}
