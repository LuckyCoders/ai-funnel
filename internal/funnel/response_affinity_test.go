package funnel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestResponseAffinityPinsConnectionAndAccountAcrossRestart(t *testing.T) {
	var calls atomic.Int32
	app := keyRouteFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer upstream-alpha" {
			t.Errorf("continuation moved to another upstream: %s", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"id":"resp-pinned","object":"response","model":"common","conversation":{"id":"conv-pinned"},"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
	}))
	first := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`)
	if first.Code != 200 {
		t.Fatalf("initial response: %d %s", first.Code, first.Body)
	}
	store, err := NewStore(app.store.dir, app.store.Admin)
	if err != nil {
		t.Fatal(err)
	}
	app.store, app.core = store, core.NewManager(store, nil, nil)
	// Equal load would normally rotate to beta. Affinity must also pin the
	// upstream account, even if another account is less recently used.
	if err := store.change(func(d *diskState) error {
		conn := d.Connections["alpha"]
		conn.CustomAccounts = append(conn.CustomAccounts, CustomAccount{ID: "backup", Name: "backup", Enabled: true, APIKey: "different-upstream-account"})
		d.Connections[conn.ID] = conn
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"previous_response_id":"resp-pinned"`, `"conversation":{"id":"conv-pinned"}`} {
		response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common",`+field+`}`)
		if response.Code != 200 {
			t.Fatalf("continuation: %d %s", response.Code, response.Body)
		}
	}
	if response := keyRouteCall(app, "POST", "/keys/two/v1/responses", "client-two", `{"model":"common","previous_response_id":"resp-pinned"}`); response.Code != 409 {
		t.Fatal("state affinity crossed key boundary")
	}
	if err := store.change(func(d *diskState) error {
		key := d.Keys["one"]
		key.Grants[0].AccountIDs = []string{"backup"}
		d.Keys[key.ID] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common","previous_response_id":"resp-pinned"}`); response.Code < 400 {
		t.Fatal("affinity bypassed current account restrictions")
	}
	if calls.Load() != 3 {
		t.Fatal("rejected continuation contacted upstream")
	}
}

func TestResponseAffinityRejectsReplacedCredentialsAndURL(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"resp-old","model":"common"}`))
	}))
	if keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`).Code != 200 {
		t.Fatal("initial response")
	}
	if err := app.store.change(func(d *diskState) error {
		conn := d.Connections["alpha"]
		conn.CustomAccounts[0].APIKey = "replacement"
		d.Connections[conn.ID] = conn
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common","previous_response_id":"resp-old"}`)
	if response.Code != 409 {
		t.Fatalf("replaced credentials retained affinity: %d %s", response.Code, response.Body)
	}
}

func TestResponseAffinityCollisionFailsClosed(t *testing.T) {
	var calls atomic.Int32
	app := keyRouteFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"id":"provider-local-response-id","model":"common"}`))
	}))
	for i := 0; i < 2; i++ {
		if response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`); response.Code != 200 {
			t.Fatal(response.Code)
		}
	}
	response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common","previous_response_id":"provider-local-response-id"}`)
	if response.Code != 409 || calls.Load() != 2 {
		t.Fatalf("ambiguous response ID chose an upstream: %d, %d calls", response.Code, calls.Load())
	}
}

func TestResponseAffinityCapturesSplitMultilineSSEWithoutStoringContent(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range []string{"data: {\"type\":\"response.created\",\r\n", "data: \"response\":{\"id\":\"resp-stream\"}}\r\n\r\n", "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-stream\",\"output\":[{\"text\":\"private-generated-text\"}]}}\n\n"} {
			_, _ = fmt.Fprint(w, chunk)
			w.(http.Flusher).Flush()
		}
	}))
	if response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common","stream":true,"input":"private-input-text"}`); response.Code != 200 {
		t.Fatal(response.Code)
	}
	state := app.store.read()
	if _, exists := state.ResponseAffinities[affinityKey("one", "response", "resp-stream")]; !exists {
		t.Fatal("split SSE lost response affinity")
	}
	encoded, _ := json.Marshal(state.ResponseAffinities)
	if strings.Contains(string(encoded), "private-") || strings.Contains(string(encoded), "resp-stream") {
		t.Fatal("affinity state stored response content or raw identifiers")
	}
}
