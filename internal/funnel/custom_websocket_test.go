package funnel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type customWSFixture struct {
	store    *Store
	url      string
	upgrades atomic.Int32
	requests atomic.Int32
	headers  chan http.Header
	bodies   chan []byte
}

func newCustomWSFixture(t *testing.T, handle func(*websocket.Conn, []byte)) *customWSFixture {
	t.Helper()
	f := &customWSFixture{headers: make(chan http.Header, 8), bodies: make(chan []byte, 16)}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/responses" || r.URL.RawQuery != "" {
			t.Errorf("upstream path: %s", r.URL)
		}
		upgrader := websocket.Upgrader{EnableCompression: true}
		ws, err := upgrader.Upgrade(w, r, http.Header{"Set-Cookie": {"upstream-secret=private"}})
		if err != nil {
			return
		}
		defer ws.Close()
		f.upgrades.Add(1)
		f.headers <- r.Header.Clone()
		for {
			_, body, err := ws.ReadMessage()
			if err != nil {
				return
			}
			f.requests.Add(1)
			f.bodies <- body
			if handle != nil {
				handle(ws, body)
			} else {
				var request struct{ Model string }
				_ = json.Unmarshal(body, &request)
				_ = ws.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_fixture","model":%q,"status":"completed","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`, request.Model)))
			}
		}
	}))
	t.Cleanup(upstream.Close)
	store, err := NewStore(t.TempDir(), "custom-websocket-test-dashboard")
	if err != nil {
		t.Fatal(err)
	}
	f.store = store
	if err := store.change(func(d *diskState) error {
		d.Connections["custom-test"] = Connection{ID: "custom-test", Provider: "custom", Enabled: true,
			BaseURL: upstream.URL + "/api", WireAPI: customWireResponses, SupportsStreaming: true,
			SupportsNonStreaming: true, SupportsWebSockets: true, Models: []string{"gpt-6.1-sol", "gpt-6.2-astra"},
			CustomAccounts: []CustomAccount{{ID: "up-a", Name: "First", APIKey: "sk-upstream-a", Enabled: true},
				{ID: "up-b", Name: "Second", APIKey: "sk-upstream-b", Enabled: true}}}
		d.Keys["client"] = Key{ID: "client", Name: "Client", Hash: digest("sk-client"), Enabled: true,
			Grants: []Grant{{ConnectionID: "custom-test"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	a := &App{store: store, core: core.NewManager(store, nil, nil)}
	router := gin.New()
	var active sync.WaitGroup
	router.Any("/providers/*path", func(c *gin.Context) {
		active.Add(1)
		defer active.Done()
		a.provider(c)
	})
	server := httptest.NewServer(router)
	t.Cleanup(func() {
		server.Close()
		active.Wait()
	})
	f.url = strings.Replace(server.URL, "http://", "ws://", 1) + "/providers/custom/custom-test/v1/responses"
	return f
}

func (f *customWSFixture) edit(t *testing.T, edit func(*diskState)) {
	t.Helper()
	if err := f.store.change(func(d *diskState) error { edit(d); return nil }); err != nil {
		t.Fatal(err)
	}
}

func (f *customWSFixture) dial(t *testing.T) *websocket.Conn {
	t.Helper()
	dialer := *websocket.DefaultDialer
	dialer.EnableCompression = true
	ws, response, err := dialer.Dial(f.url+"?client-query=private", http.Header{
		"Authorization": {"Bearer sk-client"}, "Cookie": {"client-secret=private"},
		"X-Api-Key": {"sk-client"}, "OpenAI-Beta": {"responses_websockets=2026-02-06"},
	})
	if err != nil {
		t.Fatalf("dial: %v, response: %+v", err, response)
	}
	t.Cleanup(func() { _ = ws.Close() })
	if response.Header.Get("Set-Cookie") != "" || !strings.Contains(response.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") {
		t.Fatalf("unexpected downstream handshake headers: %v", response.Header)
	}
	return ws
}

func customWSSend(t *testing.T, ws *websocket.Conn, body string) {
	t.Helper()
	if err := ws.WriteMessage(websocket.TextMessage, []byte(body)); err != nil {
		t.Fatal(err)
	}
}

func customWSRead(t *testing.T, ws *websocket.Conn, event string, status int) []byte {
	t.Helper()
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, body, err := ws.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		var value struct {
			Type   string
			Status int
		}
		if err := json.Unmarshal(body, &value); err != nil {
			t.Fatal(err)
		}
		if value.Type == event {
			if status != 0 && value.Status != status {
				t.Fatalf("want status %d: %s", status, body)
			}
			return body
		}
	}
}

func TestCustomWebsocketTurnsAndAccounting(t *testing.T) {
	f := newCustomWSFixture(t, nil)
	ws := f.dial(t)
	if f.store.read().Usage[usageID("client")] != 0 {
		t.Fatal("handshake reserved a request")
	}
	first := `{"type":"response.create","model":"gpt-6.1-sol","input":[{"role":"user","content":"hello"}],"reasoning":{"effort":"max"}}`
	customWSSend(t, ws, first)
	customWSRead(t, ws, "response.completed", 0)
	if body := <-f.bodies; string(body) != first {
		t.Fatalf("request changed: %s", body)
	}
	customWSSend(t, ws, `{"type":"response.append","input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`)
	customWSRead(t, ws, "response.completed", 0)
	if body := <-f.bodies; !strings.Contains(string(body), `"model":"gpt-6.1-sol"`) || !strings.Contains(string(body), `"function_call_output"`) {
		t.Fatalf("incremental input or inherited model lost: %s", body)
	}
	customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.2-astra","previous_response_id":"resp_fixture","input":[]}`)
	customWSRead(t, ws, "response.completed", 0)
	if f.upgrades.Load() != 1 || f.requests.Load() != 3 {
		t.Fatalf("connection not reused: upgrades=%d requests=%d", f.upgrades.Load(), f.requests.Load())
	}
	headers := <-f.headers
	if headers.Get("Authorization") != "Bearer sk-upstream-a" || headers.Get("Cookie") != "" || headers.Get("X-Api-Key") != "" || headers.Get("OpenAI-Beta") == "" {
		t.Fatalf("incorrect upstream headers: %v", headers)
	}
	d := f.store.read()
	if d.Usage[usageID("client")] != 3 || d.KeyUsage["client"].Requests != 3 || len(d.Requests) != 3 {
		t.Fatalf("per-turn accounting: daily=%d usage=%+v requests=%+v", d.Usage[usageID("client")], d.KeyUsage["client"], d.Requests)
	}
	for _, entry := range d.Requests {
		if entry.Transport != "WS" || entry.Status != 200 || entry.ResponseStatus != "completed" || entry.AccountID != "up-a" || entry.Tokens == nil || entry.Tokens.Total != 15 || entry.Cost == nil {
			t.Fatalf("turn telemetry: %+v", entry)
		}
	}
}

func TestCustomWebsocketHandshakePolicy(t *testing.T) {
	for name, test := range map[string]struct {
		edit    func(*diskState)
		headers http.Header
		status  int
	}{
		"no key":         {headers: http.Header{}, status: 401},
		"wrong key":      {headers: http.Header{"Authorization": {"Bearer other"}}, status: 401},
		"foreign origin": {headers: http.Header{"Authorization": {"Bearer sk-client"}, "Origin": {"https://other.invalid"}}, status: 403},
		"disabled feature": {edit: func(d *diskState) {
			c := d.Connections["custom-test"]
			c.SupportsWebSockets = false
			d.Connections[c.ID] = c
		}, status: 404},
		"chat API": {edit: func(d *diskState) {
			c := d.Connections["custom-test"]
			c.WireAPI = customWireChat
			d.Connections[c.ID] = c
		}, status: 404},
		"no streaming": {edit: func(d *diskState) {
			c := d.Connections["custom-test"]
			c.SupportsStreaming = false
			d.Connections[c.ID] = c
		}, status: 404},
		"other connection": {edit: func(d *diskState) { k := d.Keys["client"]; k.Grants[0].ConnectionID = "other"; d.Keys[k.ID] = k }, status: 403},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCustomWSFixture(t, nil)
			if test.edit != nil {
				f.edit(t, test.edit)
			}
			headers := test.headers
			if headers == nil {
				headers = http.Header{"Authorization": {"Bearer sk-client"}}
			}
			ws, response, err := websocket.DefaultDialer.Dial(f.url, headers)
			if ws != nil {
				_ = ws.Close()
			}
			if response != nil && response.Body != nil {
				defer response.Body.Close()
			}
			if err == nil || response == nil || response.StatusCode != test.status || f.upgrades.Load() != 0 {
				t.Fatalf("handshake: err=%v response=%+v upstream=%d", err, response, f.upgrades.Load())
			}
		})
	}
}

func TestCustomWebsocketFreshPolicy(t *testing.T) {
	for name, test := range map[string]struct {
		edit   func(*diskState)
		status int
	}{
		"key paused":   {func(d *diskState) { k := d.Keys["client"]; k.Enabled = false; d.Keys[k.ID] = k }, 401},
		"key archived": {func(d *diskState) { k := d.Keys["client"]; at := now(); k.ArchivedAt = &at; d.Keys[k.ID] = k }, 401},
		"key expired": {func(d *diskState) {
			k := d.Keys["client"]
			at := now().Add(-time.Second)
			k.ExpiresAt = &at
			d.Keys[k.ID] = k
		}, 401},
		"daily cap": {func(d *diskState) { k := d.Keys["client"]; limit := 1; k.DailyLimit = &limit; d.Keys[k.ID] = k }, 429},
		"model grant": {func(d *diskState) {
			k := d.Keys["client"]
			k.Grants[0].Models = []string{"gpt-6.2-astra"}
			d.Keys[k.ID] = k
		}, 403},
		"pinned account grant": {func(d *diskState) { k := d.Keys["client"]; k.Grants[0].AccountIDs = []string{"up-b"}; d.Keys[k.ID] = k }, 403},
		"connection paused":    {func(d *diskState) { c := d.Connections["custom-test"]; c.Enabled = false; d.Connections[c.ID] = c }, 503},
		"account paused": {func(d *diskState) {
			c := d.Connections["custom-test"]
			c.CustomAccounts[0].Enabled = false
			d.Connections[c.ID] = c
		}, 503},
		"account removed": {func(d *diskState) {
			c := d.Connections["custom-test"]
			c.CustomAccounts = c.CustomAccounts[1:]
			d.Connections[c.ID] = c
		}, 503},
		"model removed": {func(d *diskState) {
			c := d.Connections["custom-test"]
			c.Models = []string{"gpt-6.2-astra"}
			d.Connections[c.ID] = c
		}, 403},
		"URL changed": {func(d *diskState) {
			c := d.Connections["custom-test"]
			c.BaseURL += "/changed"
			d.Connections[c.ID] = c
		}, 403},
		"upstream key rotated": {func(d *diskState) {
			c := d.Connections["custom-test"]
			c.CustomAccounts[0].APIKey = "rotated"
			d.Connections[c.ID] = c
		}, 403},
		"WS disabled": {func(d *diskState) {
			c := d.Connections["custom-test"]
			c.SupportsWebSockets = false
			d.Connections[c.ID] = c
		}, 403},
		"streaming disabled": {func(d *diskState) {
			c := d.Connections["custom-test"]
			c.SupportsStreaming = false
			d.Connections[c.ID] = c
		}, 403},
		"wire API changed": {func(d *diskState) {
			c := d.Connections["custom-test"]
			c.WireAPI = customWireChat
			d.Connections[c.ID] = c
		}, 403},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCustomWSFixture(t, nil)
			ws := f.dial(t)
			payload := `{"type":"response.create","model":"gpt-6.1-sol","input":[]}`
			customWSSend(t, ws, payload)
			customWSRead(t, ws, "response.completed", 0)
			f.edit(t, test.edit)
			customWSSend(t, ws, payload)
			customWSRead(t, ws, "error", test.status)
			if f.requests.Load() != 1 || f.upgrades.Load() != 1 {
				t.Fatalf("policy bypassed: requests=%d upgrades=%d", f.requests.Load(), f.upgrades.Load())
			}
		})
	}
}

func TestCustomWebsocketRejectsAmbiguousRequests(t *testing.T) {
	f := newCustomWSFixture(t, nil)
	ws := f.dial(t)
	for _, payload := range []string{
		`{"type":"response.create","model":"gpt-6.1-sol","Model":"gpt-6.2-astra"}`,
		`{"type":"response.create","model":"gpt-6.1-sol","model":"gpt-6.2-astra"}`,
		`{"type":"response.create","Type":"session.update","model":"gpt-6.1-sol"}`,
		`{"type":"session.update","model":"gpt-6.1-sol"}`,
		`{"type":"response.create","model":"gpt-6.1-sol","stream":true,"Stream":false}`,
		`{"type":"response.create","model":"gpt-6.1-sol","stream":false}`,
		`{"type":"response.create","model":null}`,
		`{"type":"response.create"}`,
		`{"type":"response.append","model":"gpt-6.1-sol"}`,
		`{"type":"response.create","model":"gpt-6.1-sol"} {}`,
	} {
		customWSSend(t, ws, payload)
		customWSRead(t, ws, "error", 400)
	}
	customWSSend(t, ws, `{"type":"response.create","model":"outside-grant"}`)
	customWSRead(t, ws, "error", 403)
	if f.requests.Load() != 0 || f.store.read().Usage[usageID("client")] != 0 {
		t.Fatal("invalid frames reached the upstream or consumed the cap")
	}
	customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":[]}`)
	customWSRead(t, ws, "response.completed", 0)
}

func TestCustomWebsocketDoesNotOverlapTurns(t *testing.T) {
	release := make(chan struct{})
	f := newCustomWSFixture(t, func(ws *websocket.Conn, _ []byte) {
		_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"status":"in_progress"}}`))
		<-release
		_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"status":"completed"}}`))
	})
	ws := f.dial(t)
	payload := `{"type":"response.create","model":"gpt-6.1-sol","input":[]}`
	customWSSend(t, ws, payload)
	customWSRead(t, ws, "response.created", 0)
	customWSSend(t, ws, payload)
	customWSRead(t, ws, "error", 409)
	close(release)
	customWSRead(t, ws, "response.completed", 0)
	if f.requests.Load() != 1 || f.store.read().Usage[usageID("client")] != 1 {
		t.Fatal("overlapping turn reached the upstream")
	}
}

func TestActualWSDisconnectReservesAndAllowsReconnect(t *testing.T) {
	f := newCustomWSFixture(t, func(ws *websocket.Conn, _ []byte) { _ = ws.Close() })
	f.edit(t, func(d *diskState) {
		k := d.Keys["client"]
		limit := 100.0
		k.BudgetMode = "actual"
		k.WeeklyCostLimitUSD = &limit
		d.Keys[k.ID] = k
	})
	for i := 1; i <= 2; i++ {
		ws := f.dial(t)
		customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":[]}`)
		customWSRead(t, ws, "error", 502)
		_ = ws.Close()
		d := f.store.read()
		q := keyQuotas(d, d.Keys["client"], now())
		if len(d.KeyBudgetReservations) != i || len(q) != 1 || q[0].Unresolved || q[0].Reserved <= 0 || q[0].Used != 0 || q[0].Reached {
			t.Fatalf("turn %d: %+v", i, q)
		}
	}
}

func TestCustomWebsocketReportsUpstreamDisconnect(t *testing.T) {
	f := newCustomWSFixture(t, func(ws *websocket.Conn, _ []byte) { _ = ws.Close() })
	ws := f.dial(t)
	customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":[]}`)
	customWSRead(t, ws, "error", 502)
	d := f.store.read()
	if len(d.Requests) != 1 || d.Requests[0].ResponseStatus != "incomplete" || d.Requests[0].ErrorCode != "custom_upstream_incomplete" || f.upgrades.Load() != 1 {
		t.Fatalf("incomplete turn lost or retried: %+v", d.Requests)
	}
}

func TestCustomWebsocketDoesNotFollowRedirects(t *testing.T) {
	f := newCustomWSFixture(t, nil)
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Add(1) }))
	defer other.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, 302) }))
	defer redirect.Close()
	f.edit(t, func(d *diskState) {
		c := d.Connections["custom-test"]
		c.BaseURL = redirect.URL
		d.Connections[c.ID] = c
	})
	ws, response, err := websocket.DefaultDialer.Dial(f.url, http.Header{"Authorization": {"Bearer sk-client"}})
	if ws != nil {
		_ = ws.Close()
	}
	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}
	if err == nil || response == nil || response.StatusCode != 502 || leaked.Load() != 0 {
		t.Fatalf("redirect followed: response=%+v leaked=%d err=%v", response, leaked.Load(), err)
	}
}

func TestCustomWebsocketConcurrentDailyCap(t *testing.T) {
	f := newCustomWSFixture(t, nil)
	first, second := f.dial(t), f.dial(t)
	f.edit(t, func(d *diskState) { k := d.Keys["client"]; limit := 1; k.DailyLimit = &limit; d.Keys[k.ID] = k })
	payload := `{"type":"response.create","model":"gpt-6.1-sol","input":[]}`
	customWSSend(t, first, payload)
	customWSSend(t, second, payload)
	var statuses []string
	for _, ws := range []*websocket.Conn{first, second} {
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, body, err := ws.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		var event struct {
			Type   string
			Status int
		}
		_ = json.Unmarshal(body, &event)
		statuses = append(statuses, event.Type)
		if event.Type != "response.completed" && (event.Type != "error" || event.Status != 429) {
			t.Fatalf("unexpected result: %s", body)
		}
	}
	if statuses[0] == statuses[1] || f.requests.Load() != 1 || f.store.read().Usage[usageID("client")] != 1 {
		t.Fatalf("concurrent cap bypassed: events=%v requests=%d", statuses, f.requests.Load())
	}
}

func TestCustomWebsocketClientDisconnectClosesUpstream(t *testing.T) {
	closed := make(chan struct{})
	f := newCustomWSFixture(t, func(ws *websocket.Conn, _ []byte) {
		_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created"}`))
		_, _, _ = ws.ReadMessage()
		close(closed)
	})
	ws := f.dial(t)
	customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":[]}`)
	customWSRead(t, ws, "response.created", 0)
	_ = ws.Close()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream socket leaked after client disconnect")
	}
	d := f.store.read()
	if len(d.Requests) != 1 || d.Requests[0].Status != 499 || d.Requests[0].ResponseStatus != "incomplete" {
		t.Fatalf("client disconnect accounting: %+v", d.Requests)
	}
}

func TestCustomWebsocketForwardsUpstreamError(t *testing.T) {
	errorBody := `{"type":"error","status":429,"error":{"type":"rate_limit_error","message":"Upstream quota exhausted"}}`
	f := newCustomWSFixture(t, func(ws *websocket.Conn, _ []byte) { _ = ws.WriteMessage(websocket.TextMessage, []byte(errorBody)) })
	ws := f.dial(t)
	customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":[]}`)
	if body := customWSRead(t, ws, "error", 429); string(body) != errorBody {
		t.Fatalf("upstream error changed: %s", body)
	}
	d := f.store.read()
	if len(d.Requests) != 1 || d.Requests[0].Status != 429 || d.Requests[0].ResponseStatus != "failed" || f.requests.Load() != 1 {
		t.Fatalf("upstream error lost or retried: %+v", d.Requests)
	}
}

func TestCustomWebsocketBoundsDecompressedRequests(t *testing.T) {
	f := newCustomWSFixture(t, nil)
	ws := f.dial(t)
	ws.EnableWriteCompression(true)
	payload := `{"type":"response.create","model":"gpt-6.1-sol","input":"` + strings.Repeat("x", defaultProviderBodyBytes) + `"}`
	customWSSend(t, ws, payload)
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _, err := ws.ReadMessage()
	if !websocket.IsCloseError(err, websocket.CloseMessageTooBig) || f.requests.Load() != 0 || f.store.read().Usage[usageID("client")] != 0 {
		t.Fatalf("oversized compressed request accepted: err=%v requests=%d", err, f.requests.Load())
	}
}

func TestCustomWebsocketTerminalEventsRetainUsage(t *testing.T) {
	for _, eventType := range []string{"response.completed", "response.incomplete", "response.failed"} {
		t.Run(eventType, func(t *testing.T) {
			body := fmt.Sprintf(`{"type":%q,"response":{"model":"gpt-6.1-sol","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`, eventType)
			f := newCustomWSFixture(t, func(ws *websocket.Conn, _ []byte) {
				_ = ws.WriteMessage(websocket.TextMessage, []byte(body))
			})
			ws := f.dial(t)
			customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":[]}`)
			customWSRead(t, ws, eventType, 0)
			d := f.store.read()
			if len(d.Requests) != 1 || d.Requests[0].Tokens == nil || d.Requests[0].Tokens.Total != 15 {
				t.Fatalf("terminal event lost token usage: %+v", d.Requests)
			}
			wantStatus, wantError := 200, ""
			if eventType == "response.failed" {
				wantStatus, wantError = 502, "custom_upstream_error"
			}
			if d.Requests[0].Status != wantStatus || d.Requests[0].ErrorCode != wantError {
				t.Fatalf("incorrect terminal accounting: %+v", d.Requests[0])
			}
		})
	}
}

// The limit holds for a message sent plain and for one that is small on the
// wire because it is compressed. The proxy refuses the compressed one itself,
// so its close reason names the limit.
func TestCustomWebsocketMessageLimit(t *testing.T) {
	for _, compress := range []bool{false, true} {
		f := newCustomWSFixture(t, nil)
		f.edit(t, func(d *diskState) { k := d.Keys["client"]; limit := 1; k.MaxRequestBodyMiB = &limit; d.Keys[k.ID] = k })
		ws := f.dial(t)
		ws.EnableWriteCompression(compress)
		customWSSend(t, ws, `{"type":"response.create","model":"gpt-6.1-sol","input":"`+strings.Repeat("x", 1<<20)+`"}`)
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _, err := ws.ReadMessage()
		if !websocket.IsCloseError(err, websocket.CloseMessageTooBig) || compress && !strings.Contains(err.Error(), "1 MiB") || f.requests.Load() != 0 || f.store.read().Usage[usageID("client")] != 0 {
			t.Fatalf("oversized message, compressed=%v: err=%v requests=%d", compress, err, f.requests.Load())
		}
	}
}
