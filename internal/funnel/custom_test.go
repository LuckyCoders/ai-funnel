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
	"testing"

	"github.com/gin-gonic/gin"
)

func TestCustomConnectionValidation(t *testing.T) {
	conn, err := newCustomConnection(
		"OpenAI-compatible provider",
		"example",
		"tokenrouter_compatible",
		"@ai-sdk/openai",
		"https://api.example.com/v1/",
		"sk-custom-secret",
		"responses",
		[]string{"gpt-4.1", "gpt-4.1"},
		"GPT-4.1",
		128000,
		32768,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !conn.isCustom() || conn.Provider != "custom" || conn.WireAPI != customWireResponses {
		t.Fatalf("unexpected custom connection: %+v", conn)
	}
	if conn.BaseURL != "https://api.example.com/v1" || conn.ProviderID != "example" || conn.OpenCodeProviderID != "tokenrouter_compatible" || conn.ModelName != "GPT-4.1" || len(conn.Models) != 1 || len(conn.CustomAccounts) != 1 || conn.ModelContextWindow != 128000 || conn.ModelOutputLimit != 32768 {
		t.Fatalf("custom connection was not normalized: %+v", conn)
	}
	for _, test := range []struct {
		name string
		base string
		key  string
	}{
		{"missing base URL", "", "secret"},
		{"credentials in URL", "https://user:pass@example.test/v1", "secret"},
		{"missing key", "https://example.test/v1", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			models := []string{"gpt-4.1"}
			if _, err := newCustomConnection("Custom", "example", "tokenrouter_compatible", "@ai-sdk/openai", test.base, test.key, "responses", models, "", 0, 0); err == nil {
				t.Fatal("invalid custom connection was accepted")
			}
		})
	}
	if _, err := newCustomConnection("Discoverable", "example", "tokenrouter_compatible", "@ai-sdk/openai", "https://example.test/v1", "secret", "responses", nil, "", 0, 0); err != nil {
		t.Fatalf("empty model catalog should be discoverable: %v", err)
	}
	autoNamed, err := newCustomConnection("", "", "", "", "https://api.example.com/v1", "secret", "", nil, "", 0, 0)
	if err != nil || autoNamed.Name != "api.example.com" || autoNamed.ProviderID != "openai" || autoNamed.OpenCodeProviderID != "openai_compatible" || autoNamed.WireAPI != customWireResponses {
		t.Fatalf("optional custom settings were not defaulted: %+v %v", autoNamed, err)
	}
}

func TestCustomCapabilitiesDefaultAndOverrides(t *testing.T) {
	streaming, nonStreaming := customCapabilities(Connection{})
	if !streaming || !nonStreaming {
		t.Fatalf("legacy custom connection lost permissive defaults: streaming=%v nonStreaming=%v", streaming, nonStreaming)
	}
	streaming, nonStreaming = customCapabilities(Connection{SupportsStreaming: true, SupportsNonStreaming: false})
	if !streaming || nonStreaming {
		t.Fatalf("custom capability override was not preserved: streaming=%v nonStreaming=%v", streaming, nonStreaming)
	}
	streaming, nonStreaming = customCapabilities(Connection{SupportsStreaming: false, SupportsNonStreaming: true})
	if streaming || !nonStreaming {
		t.Fatalf("custom capability override was not preserved: streaming=%v nonStreaming=%v", streaming, nonStreaming)
	}
}

func TestUsageFromSSEReassemblesMultilineResponsesUsage(t *testing.T) {
	body := []byte("event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\n" +
		"data: \"model\":\"gpt-6.1-sol\",\"status\":\"completed\",\n" +
		"data: \"usage\":{\"input_tokens\":12,\"output_tokens\":8,\"total_tokens\":20}}}\n\n" +
		"data: [DONE]\n\n")
	usage := usageFromSSE(body, "fallback-model")
	if usage.ResponseStatus != "completed" || usage.Model != "gpt-6.1-sol" || usage.Tokens == nil || usage.Tokens.Total != 20 {
		t.Fatalf("multiline SSE usage was not reconstructed: %+v", usage)
	}
}

func TestUsageFromSSEMarksMissingTerminalEventIncomplete(t *testing.T) {
	body := []byte("event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n")
	usage := usageFromSSE(body, "gpt-6.1-sol")
	if usage.ResponseStatus != "incomplete" {
		t.Fatalf("missing terminal SSE event was not marked incomplete: %+v", usage)
	}
}

func TestCustomConnectionCreationDiscoversModels(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Fatalf("unexpected discovery request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer sk-upstream-secret" {
			t.Fatalf("upstream key was not forwarded: %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4.1"},{"id":"o4-mini"}]}`))
	}))
	defer server.Close()

	store, err := NewStore(t.TempDir(), "custom-create-dashboard-key")
	if err != nil {
		t.Fatal(err)
	}
	a := &App{store: store}
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/connections", strings.NewReader(`{"provider":"custom","baseUrl":"`+server.URL+`/v1","apiKey":"sk-upstream-secret"}`))
	c.Request.Header.Set("Authorization", "Bearer "+store.Admin)
	a.dashboard(c)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("unexpected create response: %d %s", recorder.Code, recorder.Body.String())
	}
	connections := store.read().Connections
	if len(connections) != 1 {
		t.Fatalf("expected one custom connection, got %d", len(connections))
	}
	for _, conn := range connections {
		if conn.Name != "127.0.0.1" || conn.ProviderID != "openai" || conn.OpenCodeProviderID != "openai_compatible" || conn.WireAPI != customWireResponses {
			t.Fatalf("custom defaults were not applied: %+v", conn)
		}
		if strings.Join(conn.Models, ",") != "gpt-4.1,o4-mini" {
			t.Fatalf("discovered model catalog was not saved: %+v", conn.Models)
		}
	}
}

func TestCustomModelsAndResponsesProxy(t *testing.T) {
	var gotAuth string
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		if r.Method != http.MethodPost {
			t.Fatalf("upstream method = %s", r.Method)
		}
		body, _ := io.ReadAll(r.Body)
		var request map[string]any
		if json.Unmarshal(body, &request) != nil || request["model"] != "gpt-4.1" {
			t.Fatalf("unexpected upstream request: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_1","model":"gpt-4.1","status":"completed","output":[],"usage":{"input_tokens":12,"output_tokens":8,"total_tokens":20}}`))
	}))
	defer server.Close()

	store, err := NewStore(t.TempDir(), "custom-test-dashboard-key")
	if err != nil {
		t.Fatal(err)
	}
	conn := Connection{ID: "custom-example", Provider: "custom", Kind: customProviderKind, Name: "Example provider", Enabled: true, BaseURL: server.URL + "/v1", APIKey: "sk-upstream-secret", WireAPI: customWireResponses, Models: []string{"gpt-4.1"}}
	if err := store.change(func(d *diskState) error {
		d.Connections[conn.ID] = conn
		d.Keys["client"] = Key{
			ID:      "client",
			Hash:    digest("sk-client"),
			Enabled: true,
			Grants:  []Grant{{ConnectionID: conn.ID, Models: []string{"gpt-4.1"}}},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	state, err := os.ReadFile(filepath.Join(store.dir, "state.enc"))
	if err != nil || strings.Contains(string(state), conn.APIKey) {
		t.Fatalf("custom API key was not encrypted: %v", err)
	}

	gin.SetMode(gin.TestMode)
	a := &App{store: store}
	if _, _, _, status, message := a.authorizeProvider("custom", conn.ID, "sk-client", "gpt-4.1", false, nil); status != http.StatusOK {
		t.Fatalf("custom grant was rejected: %d %s", status, message)
	}
	if _, _, _, status, _ := a.authorizeProvider("custom", conn.ID, "sk-client", "other", false, nil); status != http.StatusForbidden {
		t.Fatalf("connection model allowlist was bypassed: %d", status)
	}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/providers/custom/custom-example/v1/responses", strings.NewReader(`{"model":"gpt-4.1","input":"hi"}`))
	c.Request.Header.Set("Authorization", "Bearer sk-client")
	a.provider(c)

	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"resp_1"`) {
		t.Fatalf("unexpected proxy response: %d %s", recorder.Code, recorder.Body.String())
	}
	if gotAuth != "Bearer sk-upstream-secret" || gotPath != "/v1/responses" {
		t.Fatalf("upstream auth/path mismatch: %q %q", gotAuth, gotPath)
	}
	requests := store.read().Requests
	if len(requests) != 1 || requests[0].AccountID == "" || requests[0].Tokens == nil || requests[0].Tokens.Total != 20 {
		t.Fatalf("custom usage was not recorded: %+v", requests)
	}

	modelsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer sk-upstream-secret" {
			t.Fatalf("unexpected models request: %s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4.1"},{"id":"other"}]}`))
	}))
	defer modelsServer.Close()
	models, err := (&App{}).customModels(context.Background(), Connection{BaseURL: modelsServer.URL + "/v1", APIKey: "sk-upstream-secret"})
	if err != nil || strings.Join(models, ",") != "gpt-4.1,other" {
		t.Fatalf("model discovery failed: %v %v", err, models)
	}
}

func TestCustomAccountPoolSelectsAndPinsUpstreamKey(t *testing.T) {
	store, err := NewStore(t.TempDir(), "custom-accounts-dashboard-key")
	if err != nil {
		t.Fatal(err)
	}
	conn := Connection{
		ID: "custom-accounts", Provider: "custom", Kind: customProviderKind,
		Name: "Accounts", Enabled: true, BaseURL: "https://example.test/v1",
		APIKey: "key-a", WireAPI: customWireResponses, Models: []string{"gpt-4.1"},
		CustomAccounts: []CustomAccount{
			{ID: "custom-account-a", Name: "A", APIKey: "key-a", Enabled: true},
			{ID: "custom-account-b", Name: "B", APIKey: "key-b", Enabled: true},
		},
	}
	if err := store.change(func(d *diskState) error {
		d.Connections[conn.ID] = conn
		d.Keys["client"] = Key{ID: "client", Hash: digest("sk-client"), Enabled: true, Grants: []Grant{{ConnectionID: conn.ID}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{store: store}
	selected, grant, _, status, message := a.authorizeProvider("custom", conn.ID, "sk-client", "gpt-4.1", false, nil)
	if status != http.StatusOK {
		t.Fatalf("custom account pool was rejected: %d %s", status, message)
	}
	if selected.APIKey != "key-b" || len(grant.AccountIDs) != 1 || grant.AccountIDs[0] != "custom-account-b" {
		t.Fatalf("unexpected selected custom account: key=%q grant=%+v", selected.APIKey, grant)
	}
	if err := store.change(func(d *diskState) error {
		key := d.Keys["client"]
		key.Grants[0].AccountIDs = []string{"custom-account-a"}
		d.Keys["client"] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	selected, grant, _, status, message = a.authorizeProvider("custom", conn.ID, "sk-client", "gpt-4.1", false, nil)
	if status != http.StatusOK || selected.APIKey != "key-a" || len(grant.AccountIDs) != 1 || grant.AccountIDs[0] != "custom-account-a" {
		t.Fatalf("explicit custom account was not pinned: %d %s key=%q grant=%+v", status, message, selected.APIKey, grant)
	}
}
