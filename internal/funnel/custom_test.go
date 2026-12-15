package funnel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCustomConnection(t *testing.T) {
	// The upstream records the key of every request and answers Responses calls.
	var keys []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		usage := `"usage":{"input_tokens":1200,"input_tokens_details":{"cached_tokens":200},"output_tokens":300,"output_tokens_details":{"reasoning_tokens":100},"total_tokens":1500}`
		switch body, _ := io.ReadAll(r.Body); {
		case r.URL.Path == "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-6.1-sol"},{"id":"llama"}]}`))
		case r.URL.Path != "/v1/responses":
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		case strings.Contains(string(body), `"stream":true`):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6.1-sol\"," + usage + "}}\n\n"))
		default:
			_, _ = w.Write([]byte(`{"id":"resp_1","model":"gpt-6.1-sol",` + usage + `}`))
		}
	}))
	defer upstream.Close()

	store, err := NewStore(t.TempDir(), "custom-test-dashboard-key")
	if err != nil {
		t.Fatal(err)
	}
	a := &App{store: store, core: core.NewManager(store, nil, nil)}
	gin.SetMode(gin.TestMode)
	call := func(method, path, token, body string) (int, string) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
		c.Request.Header.Set("Authorization", "Bearer "+token)
		if strings.HasPrefix(path, "/api/") {
			a.dashboard(c)
		} else {
			a.provider(c)
		}
		return w.Code, w.Body.String()
	}
	var conn struct {
		ID       string
		Models   []string
		Accounts []struct{ ID string }
	}
	dashboard := func(method, path, body string, want int) {
		t.Helper()
		status, response := call(method, "/api/"+path, store.Admin, body)
		if status != want || strings.Contains(response, "sk-up") {
			t.Fatalf("%s %s = %d %s", method, path, status, response)
		}
		_ = json.Unmarshal([]byte(response), &conn)
	}

	// Creating a connection reads the upstream catalog and never returns the key.
	dashboard("POST", "connections", `{"provider":"custom","baseUrl":"`+upstream.URL+`/v1/","apiKey":"sk-up-a"}`, 201)
	if strings.Join(conn.Models, ",") != "gpt-6.1-sol,llama" || len(conn.Accounts) != 1 {
		t.Fatalf("created connection: %+v", conn)
	}
	first := conn.Accounts[0].ID
	dashboard("POST", "connections/"+conn.ID+"/accounts", `{"name":"Second","apiKey":"sk-up-b"}`, 200)
	if err := store.change(func(d *diskState) error {
		d.Keys["client"] = Key{ID: "client", Hash: digest("sk-client"), Enabled: true, Grants: []Grant{{ConnectionID: conn.ID, Models: []string{"gpt-6.1-sol"}}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Requests pass through unchanged, rotate through the keys and record usage.
	keys = nil
	base := "/providers/custom/" + conn.ID + "/v1/"
	if status, body := call("POST", base+"responses", "sk-client", `{"model":"gpt-6.1-sol","input":"hi"}`); status != 200 || !strings.Contains(body, `"resp_1"`) {
		t.Fatalf("response: %d %s", status, body)
	}
	if status, body := call("POST", base+"responses", "sk-client", `{"model":"gpt-6.1-sol","stream":true}`); status != 200 || !strings.Contains(body, "response.completed") {
		t.Fatalf("stream: %d %s", status, body)
	}
	if len(keys) != 2 || keys[0] == keys[1] {
		t.Fatalf("upstream keys did not rotate: %v", keys)
	}
	d := store.read()
	if len(d.Requests) != 2 || d.Requests[1].Transport != "SSE" || d.Requests[0].AccountName == "" || d.KeyUsage["client"].Requests != 2 {
		t.Fatalf("requests: %+v, key usage: %+v", d.Requests, d.KeyUsage["client"])
	}
	for _, r := range d.Requests {
		// Cached input and reasoning output are subsets, not extra tokens.
		if r.Tokens == nil || *r.Tokens != (Tokens{Input: 1000, CacheRead: 200, Output: 200, Reasoning: 100, Total: 1500}) || !r.Cost.Priced {
			t.Fatalf("usage: %+v %+v", r.Tokens, r.Cost)
		}
	}
	for _, id := range []string{first, conn.Accounts[1].ID} {
		usage := d.AccountUsage[conn.ID][id]
		if usage.Requests != 1 || usage.Tokens.Total != 1500 || usage.Cost.Min <= 0 || usage.Unpriced != 0 {
			t.Fatalf("upstream key %s usage: %+v", id, usage)
		}
	}
	if status, body := call("GET", "/api/state", store.Admin, ""); status != 200 || strings.Contains(body, "sk-up") {
		t.Fatalf("dashboard state: %d %s", status, body)
	} else {
		var state struct {
			AccountUsage map[string]map[string]UsageTotals `json:"accountUsage"`
		}
		if err := json.Unmarshal([]byte(body), &state); err != nil || state.AccountUsage[conn.ID][first].Requests != 1 {
			t.Fatalf("dashboard upstream usage: %+v %v", state.AccountUsage, err)
		}
	}

	// The key's grant and the connection's API limit what a client may call.
	for name, request := range map[string]struct {
		path, body string
		status     int
	}{
		"model outside the grant":   {"responses", `{"model":"llama"}`, 403},
		"model outside the catalog": {"responses", `{"model":"other"}`, 403},
		"other API":                 {"chat/completions", `{"model":"gpt-6.1-sol"}`, 404},
		// Go reads the last of these; an upstream may read the first.
		"second model field": {"responses", `{"model":"llama","Model":"gpt-6.1-sol"}`, 400},
	} {
		if status, body := call("POST", base+request.path, "sk-client", request.body); status != request.status {
			t.Fatalf("%s: %d %s", name, status, body)
		}
	}
	if status, body := call("GET", base+"models", "sk-client", ""); status != 200 || strings.Contains(body, "llama") {
		t.Fatalf("model list ignores the grant: %d %s", status, body)
	}

	// A removed key is never sent upstream again, and a paused pool serves nothing.
	keys = nil
	dashboard("DELETE", "connections/"+conn.ID+"/accounts/"+first, "", 200)
	dashboard("POST", "connections/"+conn.ID+"/sync", "", 200)
	call("POST", base+"responses", "sk-client", `{"model":"gpt-6.1-sol"}`)
	if strings.Join(keys, ",") != "sk-up-b,sk-up-b" {
		t.Fatalf("upstream keys after removal: %v", keys)
	}
	dashboard("PATCH", "connections/"+conn.ID+"/accounts/"+conn.Accounts[0].ID, `{"enabled":false}`, 200)
	if status, _ := call("POST", base+"responses", "sk-client", `{"model":"gpt-6.1-sol"}`); status != 503 {
		t.Fatalf("paused pool served a request: %d", status)
	}
	usage := store.read().AccountUsage[conn.ID]
	if usage[first].Requests != 1 || usage[conn.Accounts[0].ID].Requests != 2 {
		t.Fatalf("upstream key removal or pause lost usage: %+v", usage)
	}
	dashboard("DELETE", "connections/"+conn.ID+"/accounts/"+conn.Accounts[0].ID, "", 200)
	if len(conn.Accounts) != 0 {
		t.Fatal("the final upstream account was not removed")
	}
	if status, _ := call("POST", base+"responses", "sk-client", `{"model":"gpt-6.1-sol"}`); status != 503 {
		t.Fatalf("empty pool served a request: %d", status)
	}
}

func TestCustomConnectionStartsWithoutKeyAndReplacesAccountSecret(test *testing.T) {
	var credential atomic.Value
	app := keyRouteFixture(test, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		credential.Store(request.Header.Get("Authorization"))
		if request.URL.Path == "/v1/models" {
			_, _ = io.WriteString(writer, `{"data":[{"id":"common"}]}`)
		} else {
			_, _ = io.WriteString(writer, `{"model":"common","usage":{"total_tokens":10}}`)
		}
	}))
	response := keyRouteCall(app, "POST", "/api/connections", app.store.Admin,
		`{"provider":"custom","baseUrl":"`+app.store.read().Connections["alpha"].BaseURL+`"}`)
	var connection struct {
		ID       string
		Accounts []Account
		Models   []string
	}
	if response.Code != 201 || json.Unmarshal(response.Body.Bytes(), &connection) != nil || connection.Accounts == nil || connection.Models == nil || len(connection.Accounts) != 0 {
		test.Fatalf("create without upstream key: %d %s", response.Code, response.Body)
	}
	if err := app.store.change(func(state *diskState) error {
		key := state.Keys["one"]
		key.Grants = []Grant{{ConnectionID: connection.ID}}
		state.Keys[key.ID] = key
		return nil
	}); err != nil {
		test.Fatal(err)
	}
	if response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`); response.Code != 503 {
		test.Fatalf("empty pool: %d", response.Code)
	}
	path := "/api/connections/" + connection.ID + "/accounts"
	response = keyRouteCall(app, "POST", path, app.store.Admin, `{"name":"First account","apiKey":"sk-before"}`)
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &connection) != nil || len(connection.Accounts) != 1 || len(connection.Models) != 1 || strings.Contains(response.Body.String(), "sk-before") {
		test.Fatalf("first account: %d %s", response.Code, response.Body)
	}
	accountID := connection.Accounts[0].ID
	response = keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`)
	if response.Code != 200 || credential.Load() != "Bearer sk-before" {
		test.Fatalf("first upstream key: %d %v", response.Code, credential.Load())
	}
	response = keyRouteCall(app, "PATCH", path+"/"+accountID, app.store.Admin, `{"name":"Renamed account","apiKey":"sk-after"}`)
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &connection) != nil || connection.Accounts[0].ID != accountID || strings.Contains(response.Body.String(), "sk-after") {
		test.Fatalf("replacement: %d %s", response.Code, response.Body)
	}
	response = keyRouteCall(app, "PATCH", path+"/"+accountID, app.store.Admin, `{"apiKey":""}`)
	if response.Code != 200 {
		test.Fatal(response.Code)
	}
	response = keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`)
	if response.Code != 200 || credential.Load() != "Bearer sk-after" {
		test.Fatalf("replacement not used: %d %v", response.Code, credential.Load())
	}
	if usage := app.store.read().AccountUsage[connection.ID][accountID]; usage.Requests != 2 || usage.Tokens.Total != 20 {
		test.Fatalf("replacement lost history: %+v", usage)
	}
	response = keyRouteCall(app, "DELETE", path+"/"+accountID, app.store.Admin, "")
	if response.Code != 200 {
		test.Fatal(response.Code)
	}
	if response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`); response.Code != 503 {
		test.Fatalf("deleted account served a request: %d", response.Code)
	}
	data, err := os.ReadFile(filepath.Join(app.store.dir, "state.enc"))
	if err != nil || strings.Contains(string(data), "sk-before") || strings.Contains(string(data), "sk-after") {
		test.Fatalf("upstream credentials not encrypted: %v", err)
	}
}

func TestCustomUsageReassemblesMultilineResponsesSSE(t *testing.T) {
	body := []byte("event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\n" +
		"data: \"model\":\"gpt-6.1-sol\",\"status\":\"completed\",\n" +
		"data: \"usage\":{\"input_tokens\":12,\"output_tokens\":8,\"total_tokens\":20}}}\n\n" +
		"data: [DONE]\n\n")
	model, _, tokens := readCustomUsage(body, true)
	if model != "gpt-6.1-sol" || tokens == nil || tokens.Total != 20 {
		t.Fatalf("multiline SSE usage was not reconstructed: model=%q tokens=%+v", model, tokens)
	}
	if status := customResponseStatusFromBody(body, true); status != "completed" {
		t.Fatalf("multiline SSE completion was not detected: %q", status)
	}
}

func TestCustomUsageMarksMissingTerminalSSEIncomplete(t *testing.T) {
	body := []byte("event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n")
	if status := customResponseStatusFromBody(body, true); status != "incomplete" {
		t.Fatalf("missing terminal SSE event was not marked incomplete: %q", status)
	}
}

func TestCustomSettings(t *testing.T) {
	fresh := Connection{SupportsStreaming: true, SupportsNonStreaming: true}
	text := func(s string) *string { return &s }
	conn := fresh
	if err := (customSettings{BaseURL: text(" https://api.example.com/v1/ ")}).apply(&conn); err != nil || conn.BaseURL != "https://api.example.com/v1" || conn.Name != "api.example.com" || conn.WireAPI != customWireResponses {
		t.Fatalf("defaults: %+v %v", conn, err)
	}
	off := false
	for name, settings := range map[string]customSettings{
		"missing URL":        {},
		"credentials in URL": {BaseURL: text("https://user:pass@example.com/v1")},
		"unknown API":        {BaseURL: text("https://example.com"), WireAPI: text("soap")},
		"no request mode":    {BaseURL: text("https://example.com"), SupportsStreaming: &off, SupportsNonStreaming: &off},
		"provider ID":        {BaseURL: text("https://example.com"), ProviderID: text("has space")},
	} {
		conn := fresh
		if settings.apply(&conn) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestCustomModelsAcceptsAiFunnelCatalog(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			t.Fatalf("unexpected upstream path %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-upstream" {
			t.Fatalf("upstream authorization = %q", got)
		}
		_, _ = w.Write([]byte(`{"models":[{"slug":"gpt-6.2-sol"},{"slug":"gpt-6.2-astra"},{"slug":""}]}`))
	}))
	defer upstream.Close()

	models, err := customModels(context.Background(), Connection{
		BaseURL: upstream.URL,
		CustomAccounts: []CustomAccount{{
			ID:      "account",
			APIKey:  "sk-upstream",
			Enabled: true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(models, ",") != "gpt-6.2-astra,gpt-6.2-sol" {
		t.Fatalf("models = %v", models)
	}
}

func TestCustomStreamEnd(t *testing.T) {
	for name, test := range map[string]struct{ body, end string }{
		// One event may spread its data over several lines.
		"multiline event":  {"event: response.completed\r\ndata: {\"type\":\"response.completed\",\"response\":{\r\ndata: \"model\":\"gpt-6.1-sol\",\"usage\":{\"total_tokens\":20}}}\r\n\r\n", "completed"},
		"chat completions": {"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\ndata: [DONE]\n\n", "completed"},
		"stopped early":    {"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n", "incomplete"},
		"failed":           {"data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"}}\n\n", "failed"},
		"chat error chunk": {"data: {\"error\":{\"code\":\"server_error\"},\"choices\":[{\"delta\":{},\"finish_reason\":\"error\"}]}\n\ndata: [DONE]\n\n", "failed"},
		// A client never sees an event the stream cut off before its blank line.
		"cut before blank line": {"data: {\"type\":\"response.completed\",\"response\":{}}\n", "incomplete"},
	} {
		model, _, tokens := readCustomUsage([]byte(test.body), true)
		end := customResponseStatusFromBody([]byte(test.body), true)
		if end != test.end || name == "multiline event" && (model != "gpt-6.1-sol" || tokens == nil || tokens.Total != 20) {
			t.Errorf("%s: end %q, model %q, tokens %+v", name, end, model, tokens)
		}
	}
}
