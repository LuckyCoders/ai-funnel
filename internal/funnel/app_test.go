package funnel

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/klauspost/compress/zstd"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdkusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

type loginTokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
}

func (*loginTokens) SaveTokenToFile(string) error {
	return fmt.Errorf("plaintext token storage must not be used")
}

func TestOAuthStorageSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	s, e := NewStore(dir, "storage-test-dashboard-key")
	if e != nil {
		t.Fatal(e)
	}
	auth := &core.Auth{ID: "new-login", Provider: "codex", Metadata: map[string]any{"email": "person@example.com"}, Storage: &loginTokens{"initial-access-token", "initial-refresh-token"}}
	if _, e = s.Save(context.Background(), auth); e != nil {
		t.Fatal(e)
	}
	// A successful first request needs the same tokens as a later process restart.
	if auth.Metadata["refresh_token"] != "initial-refresh-token" {
		t.Fatal("new login did not receive refresh credentials")
	}
	s, e = NewStore(dir, s.Admin)
	if e != nil {
		t.Fatal(e)
	}
	auths, e := s.List(context.Background())
	if e != nil || len(auths) != 1 || auths[0].Metadata["access_token"] != "initial-access-token" || auths[0].Metadata["refresh_token"] != "initial-refresh-token" {
		t.Fatal("OAuth token storage was lost on restart", e)
	}
	data, e := os.ReadFile(filepath.Join(dir, "state.enc"))
	if e != nil || strings.Contains(string(data), "initial-refresh-token") {
		t.Fatal("credentials were not encrypted", e)
	}
}

type PublicConnectionFixture struct {
	Accounts []Account `json:"accounts"`
}

func TestReloginKeepsAccountIdentity(t *testing.T) {
	s, e := NewStore(t.TempDir(), "identity-test-dashboard-key")
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	login := func(id, plan string) *core.Auth {
		return &core.Auth{ID: id, Provider: "codex", Metadata: map[string]any{"email": "person@example.com", "account_id": "chatgpt-account", "plan_type": plan}}
	}
	first := login("codex-1a2b3c4d-person@example.com-plus.json", "plus")
	first.Disabled = true
	if _, e = s.Save(ctx, first); e != nil {
		t.Fatal(e)
	}
	// Codex OAuth names credentials by plan, so an upgrade arrives under a new ID.
	again := login("codex-1a2b3c4d-person@example.com-pro.json", "pro")
	path, e := s.Save(ctx, again)
	auths := s.read().Auths
	if e != nil || path != "encrypted:"+first.ID || again.ID != first.ID || len(auths) != 1 || !again.Disabled {
		t.Fatal("re-login created a new account or unpaused it", path, again.ID, len(auths))
	}
	if str(auths[first.ID].Metadata["plan_type"]) != "pro" {
		t.Fatal("re-login did not replace the credentials")
	}
	other := login("codex-other.json", "plus")
	other.Metadata["account_id"] = "different-account"
	if _, e = s.Save(ctx, other); e != nil || other.ID != "codex-other.json" || len(s.read().Auths) != 2 {
		t.Fatal("a different account was merged")
	}
	// An account Anthropic put on hold is not a manual pause, so signing in again resumes it.
	held := &core.Auth{ID: "claude-held.json", Provider: "claude", Disabled: true, Status: core.StatusDisabled, Metadata: map[string]any{"email": "held@example.com", "account_uuid": "held-account", "disabled_reason": core.ClaudeAccountOnHoldErrorCode}}
	if _, e = s.Save(ctx, held); e != nil {
		t.Fatal(e)
	}
	back := &core.Auth{ID: "claude-held-again.json", Provider: "claude", Metadata: map[string]any{"email": "held@example.com", "account_uuid": "held-account"}}
	if _, e = s.Save(ctx, back); e != nil || back.ID != held.ID || back.Disabled {
		t.Fatal("re-login kept the account hold as a pause", back.ID, back.Disabled)
	}
}

type captureExecutor struct {
	provider    string
	mu          sync.Mutex
	ids         []string
	creditUsage map[string]string
	signedOut   string
}

func (x *captureExecutor) Identifier() string {
	if x.provider != "" {
		return x.provider
	}
	return "codex"
}
func (x *captureExecutor) Execute(_ context.Context, a *core.Auth, r executor.Request, _ executor.Options) (executor.Response, error) {
	x.mu.Lock()
	x.ids = append(x.ids, a.ID)
	x.mu.Unlock()
	if a.Provider == "claude" {
		return executor.Response{Payload: []byte(`{"id":"msg_fixture","type":"message","role":"assistant","content":[],"stop_reason":"end_turn"}`)}, nil
	}
	return executor.Response{Payload: []byte(`{"id":"resp_fixture","object":"response","status":"completed","output":[]}`)}, nil
}
func (x *captureExecutor) ExecuteStream(ctx context.Context, a *core.Auth, r executor.Request, o executor.Options) (*executor.StreamResult, error) {
	_, _ = x.Execute(ctx, a, r, o)
	ch := make(chan executor.StreamChunk, 1)
	ch <- executor.StreamChunk{Payload: []byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_fixture\",\"status\":\"completed\",\"output\":[]}}\n\n")}
	close(ch)
	return &executor.StreamResult{Chunks: ch}, nil
}
func (*captureExecutor) Refresh(_ context.Context, a *core.Auth) (*core.Auth, error) { return a, nil }
func (*captureExecutor) CountTokens(context.Context, *core.Auth, executor.Request, executor.Options) (executor.Response, error) {
	return executor.Response{}, fmt.Errorf("not used")
}
func (x *captureExecutor) HttpRequest(_ context.Context, auth *core.Auth, _ *http.Request) (*http.Response, error) {
	x.mu.Lock()
	body, ok := x.creditUsage[auth.ID]
	signedOut := x.signedOut == auth.ID
	x.mu.Unlock()
	if signedOut {
		return &http.Response{StatusCode: 401, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	}
	if ok {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"rate_limit":{"primary_window":{"used_percent":100,"reset_at":1900000000,"limit_window_seconds":18000},"secondary_window":{"used_percent":20,"reset_at":1900000000,"limit_window_seconds":604800}}}`))}, nil
}
func TestEmbeddedService(t *testing.T) {
	dir := t.TempDir()
	store, e := NewStore(dir, "embedded-test-dashboard-key")
	if e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{"account-a", "account-b@example.com.json"} {
		_, e = store.Save(context.Background(), &core.Auth{ID: id, Provider: "codex", Status: core.StatusActive, Metadata: map[string]any{"type": "codex", "email": id + "@example.com", "access_token": "fixture-private-access-token", "plan_type": "plus"}, LastRefreshedAt: now(), NextRefreshAfter: now().Add(24 * time.Hour)})
		if e != nil {
			t.Fatal(e)
		}
	}
	_, e = store.Save(context.Background(), &core.Auth{ID: "account-c", Provider: "claude", Status: core.StatusActive, Metadata: map[string]any{"type": "claude", "email": "c@example.com", "access_token": "fixture-claude-token"}, LastRefreshedAt: now(), NextRefreshAfter: now().Add(24 * time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	app, svc, e := NewRuntime(store, "127.0.0.1", port, "", t.TempDir(), "https://alternate.example")
	if e != nil {
		t.Fatal(e)
	}
	capture := &captureExecutor{}
	claudeCapture := &captureExecutor{provider: "claude"}
	app.executorOverride = func(provider string, _ core.ProviderExecutor) core.ProviderExecutor {
		switch provider {
		case "codex":
			return capture
		case "claude":
			return claudeCapture
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("shutdown timed out")
		}
	}()
	root := fmt.Sprintf("http://127.0.0.1:%d", port)
	// Importing an account reads several management endpoints authenticated by
	// bcrypt. Race instrumentation can push those checks past five seconds.
	client := &http.Client{Timeout: 30 * time.Second}
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, e := client.Get(root + "/healthz")
		if e == nil {
			r.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not start", e)
		}
		time.Sleep(20 * time.Millisecond)
	}
	request := func(method, path, token, body string) (int, []byte) {
		t.Helper()
		r, _ := http.NewRequest(method, root+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		response, e := client.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		b, e := io.ReadAll(response.Body)
		if e != nil {
			t.Fatal(e)
		}
		return response.StatusCode, b
	}
	admin := store.Admin
	t.Run("dashboard auth and raw routes", func(t *testing.T) {
		for _, provider := range []string{"zen", "go"} {
			status, _ := request("POST", "/api/connections", admin, fmt.Sprintf(`{"provider":%q,"name":"Removed provider"}`, provider))
			if status != 400 {
				t.Fatalf("removed provider %s accepted: %d", provider, status)
			}
			for _, route := range []struct{ method, path string }{{"GET", "/v1/models"}, {"POST", "/anthropic/v1/messages"}} {
				status, _ = request(route.method, "/providers/"+provider+"/fixture"+route.path, admin, `{"model":"fixture"}`)
				if status != 404 {
					t.Fatalf("removed provider route %s%s returned %d", provider, route.path, status)
				}
			}
		}
		for _, p := range []string{"/v8/management/credentials", "/v8/management/server/server-id", "/v1/models", "/v0/management/config", "/v1/tunnel"} {
			status, _ := request("GET", p, admin, "")
			if status != 404 {
				t.Fatalf("raw route %s status %d", p, status)
			}
		}
		if status, _ := request("POST", "/v1/decisions", admin, `{}`); status != 404 {
			t.Fatalf("raw route /v1/decisions status %d", status)
		}
		if status, _ := request("DELETE", "/v8/management/routing/session-affinity?session_id=test", admin, ""); status != 404 {
			t.Fatalf("raw route /v8/management/routing/session-affinity status %d", status)
		}
		// SDK routes outside the blocked prefixes must not reach their handlers.
		if status, _ := request("POST", "/muse-code/search", admin, `{}`); status != 405 {
			t.Fatalf("raw SDK route /muse-code/search status %d", status)
		}
		status, _ := request("GET", "/api/state", "", "")
		if status != 401 {
			t.Fatal(status)
		}
		r, _ := http.NewRequest("POST", root+"/api/connections", strings.NewReader(`{"provider":"codex","name":"Codex"}`))
		r.Header.Set("Authorization", "Bearer "+admin)
		r.Header.Set("Origin", "https://foreign.example")
		response, e := client.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		response.Body.Close()
		if response.StatusCode != 403 {
			t.Fatal(response.StatusCode)
		}
		for _, origin := range []string{root, "https://alternate.example"} {
			r, _ := http.NewRequest("POST", root+"/api/session", strings.NewReader(fmt.Sprintf(`{"token":%q}`, admin)))
			r.Header.Set("Origin", origin)
			response, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != 200 {
				t.Fatalf("configured dashboard origin %s rejected: %d", origin, response.StatusCode)
			}
		}
	})
	t.Run("T3 usage hub is scoped and has no credential export", func(t *testing.T) {
		status, b := request("POST", "/api/hub-token", admin, "")
		if status != 201 {
			t.Fatal(status)
		}
		var key struct {
			Token string `json:"token"`
		}
		_ = json.Unmarshal(b, &key)
		status, b = request("GET", "/v0/management/auth-files", key.Token, "")
		if status != 200 || !strings.Contains(string(b), "auth_index") || strings.Contains(string(b), "fixture-private-access-token") || strings.Contains(string(b), "access_token") {
			t.Fatalf("unsafe hub inventory %d", status)
		}
		status, _ = request("POST", "/v0/management/api-call", key.Token, `{"auth_index":"account-a","method":"GET","url":"http://127.0.0.1/private"}`)
		if status != 403 {
			t.Fatal("arbitrary upstream accepted", status)
		}
		status, b = request("POST", "/v0/management/api-call", key.Token, `{"auth_index":"account-a","method":"GET","url":"https://chatgpt.com/backend-api/wham/usage"}`)
		if status != 200 || !strings.Contains(string(b), "status_code") {
			t.Fatal("T3 contract mismatch", status)
		}
		status, _ = request("GET", "/api/state", key.Token, "")
		if status != 401 {
			t.Fatal("hub key became dashboard admin")
		}
	})

	status, b := request("POST", "/api/connections", admin, `{"provider":"codex","name":"Codex"}`)
	if status != 201 {
		t.Fatalf("pool %d %s", status, b)
	}
	var state struct {
		Connections []struct {
			Models []string `json:"models"`
		} `json:"connections"`
	}
	// The SDK registers provider models asynchronously after the connection
	// appears, so wait for them instead of assuming a fixed delay.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		status, b = request("GET", "/api/state", admin, "")
		if status != 200 || strings.Contains(string(b), "fixture-private-access-token") {
			t.Fatalf("state leaked credentials: %d", status)
		}
		_ = json.Unmarshal(b, &state)
		if len(state.Connections) == 1 && len(state.Connections[0].Models) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("SDK models not registered: %s", b)
		}
	}
	model := state.Connections[0].Models[0]
	for _, m := range state.Connections[0].Models {
		if m == "gpt-5.4" {
			model = m
		}
	}
	t.Run("per-key usage hub serves cached, scoped data", func(t *testing.T) {
		status, b := request("POST", "/api/keys", admin, `{"name":"Hub scoped","grants":[{"connectionId":"codex","accountIds":["account-a"],"models":null}]}`)
		if status != 201 {
			t.Fatalf("key %d %s", status, b)
		}
		var created struct {
			Key Key `json:"key"`
		}
		_ = json.Unmarshal(b, &created)
		keyPath := "/api/keys/" + created.Key.ID
		issue := func() string {
			t.Helper()
			status, b := request("POST", keyPath+"/hub-token", admin, "")
			if status != 201 {
				t.Fatalf("hub token %d %s", status, b)
			}
			var hub struct {
				Token string `json:"token"`
			}
			_ = json.Unmarshal(b, &hub)
			return hub.Token
		}
		token := issue()
		type file struct {
			ID      string         `json:"id"`
			Email   string         `json:"email"`
			IDToken map[string]any `json:"id_token"`
		}
		files := func() []file {
			t.Helper()
			status, b := request("GET", "/v0/management/auth-files", token, "")
			if status != 200 || strings.Contains(string(b), "account-") || strings.Contains(string(b), "chatgpt_account_id") {
				t.Fatalf("hub inventory leaked identity %d %s", status, b)
			}
			var out struct {
				Files []file `json:"files"`
			}
			_ = json.Unmarshal(b, &out)
			return out.Files
		}
		list := files()
		if len(list) != 1 || !strings.HasPrefix(list[0].ID, "acct-") || !strings.HasPrefix(list[0].Email, "Codex account ") {
			t.Fatalf("hub inventory not scoped: %+v", list)
		}
		index := list[0].ID
		call := func(index, method, url, data string) (int, int, string) {
			t.Helper()
			payload, _ := json.Marshal(map[string]string{"auth_index": index, "method": method, "url": url, "data": data})
			status, b := request("POST", "/v0/management/api-call", token, string(payload))
			var out struct {
				StatusCode int    `json:"status_code"`
				Body       string `json:"body"`
			}
			_ = json.Unmarshal(b, &out)
			return status, out.StatusCode, out.Body
		}
		const usage = "https://chatgpt.com/backend-api/wham/usage"
		const credits = "https://chatgpt.com/backend-api/wham/rate-limit-reset-credits"
		if status, upstream, _ := call(index, "GET", usage, ""); status != 200 || upstream != 503 {
			t.Fatalf("uncached usage %d/%d", status, upstream)
		}
		var raw map[string]any
		_ = json.Unmarshal([]byte(`{"user_id":"user-secret","email":"a@example.com","plan_type":"plus","rate_limit":{"primary_window":{"used_percent":40,"reset_after_seconds":60,"limit_window_seconds":18000}}}`), &raw)
		expiry := now().Add(time.Hour)
		if err := store.change(func(d *diskState) error {
			snap := d.Snapshots["account-a"]
			snap.Hub, snap.At, snap.Error = hubBody("codex", raw, now()), now(), ""
			snap.ResetCredits = &ResetCredits{CheckedAt: &expiry, Items: []ResetCredit{{ID: "hub-test-credit", Status: "available", ResetType: "codex_rate_limits", ExpiresAt: &expiry}}}
			d.Snapshots["account-a"] = snap
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		status, upstream, body := call(index, "GET", usage, "")
		if status != 200 || upstream != 200 || !strings.Contains(body, `"used_percent":40`) || !strings.Contains(body, "reset_at") || strings.Contains(body, "user-secret") || strings.Contains(body, "example.com") {
			t.Fatalf("cached usage %d/%d %s", status, upstream, body)
		}
		for _, other := range []string{"account-a", "account-b@example.com.json"} {
			if status, _, _ := call(other, "GET", usage, ""); status != 404 {
				t.Fatalf("hub resolved raw account %s: %d", other, status)
			}
		}
		consume := `{"credit_id":"hub-test-credit","redeem_request_id":"r"}`
		if _, upstream, _ := call(index, "GET", credits, ""); upstream != 403 {
			t.Fatal("credits listed without redeem permission", upstream)
		}
		if status, _, _ := call(index, "POST", credits+"/consume", consume); status != 403 {
			t.Fatal("hub redeemed without permission", status)
		}
		if status, _ = request("PATCH", keyPath, admin, `{"hubResets":true}`); status != 200 {
			t.Fatal(status)
		}
		if _, upstream, body := call(index, "GET", credits, ""); upstream != 200 || !strings.Contains(body, "hub-test-credit") {
			t.Fatal("credits hidden with redeem permission", upstream, body)
		}
		capture.mu.Lock()
		capture.creditUsage = map[string]string{"account-a": `{"code":"already_redeemed"}`}
		capture.mu.Unlock()
		status, upstream, body = call(index, "POST", credits+"/consume", consume)
		capture.mu.Lock()
		capture.creditUsage = nil
		capture.mu.Unlock()
		if status != 200 || upstream != 200 || body != `{"code":"already_redeemed"}` {
			t.Fatalf("hub redeem %d/%d %s", status, upstream, body)
		}
		if status, _ = request("POST", "/v0/management/reset-quota", token, fmt.Sprintf(`{"auth_index":%q}`, index)); status != 200 {
			t.Fatal("reset-quota acknowledgement", status)
		}
		if err := store.change(func(d *diskState) error {
			snap := d.Snapshots["account-a"]
			snap.Error, snap.At = "Quota lookup unavailable. Retry refresh later.", now().Add(-hubMaxAge-time.Minute)
			d.Snapshots["account-a"] = snap
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, upstream, _ := call(index, "GET", usage, ""); upstream != 503 {
			t.Fatal("stalled refresh served as fresh usage", upstream)
		}
		// A refresh that started before the stored snapshot must not replace it.
		before := store.read().Snapshots["account-a"]
		_ = store.change(func(d *diskState) error {
			snap := d.Snapshots["account-a"]
			snap.Started, snap.Hub = now().Add(time.Hour), json.RawMessage(`{"marker":true}`)
			d.Snapshots["account-a"] = snap
			return nil
		})
		latest, _ := app.core.GetByID("account-a")
		app.refreshAccount(context.Background(), store.read().Connections["codex"], latest)
		if snap := store.read().Snapshots["account-a"]; string(snap.Hub) != `{"marker":true}` {
			t.Fatalf("older refresh overwrote a newer snapshot: %s", snap.Hub)
		}
		_ = store.change(func(d *diskState) error { d.Snapshots["account-a"] = before; return nil })
		_ = store.change(func(d *diskState) error {
			snap := d.Snapshots["account-a"]
			snap.Error, snap.At = "", now()
			d.Snapshots["account-a"] = snap
			return nil
		})
		if status, _ = request("PATCH", keyPath, admin, `{"enabled":false}`); status != 200 {
			t.Fatal(status)
		}
		if _, upstream, _ := call(index, "GET", usage, ""); upstream != 200 {
			t.Fatal("paused key lost usage", upstream)
		}
		if _, upstream, _ := call(index, "GET", credits, ""); upstream != 403 {
			t.Fatal("paused key listed credits", upstream)
		}
		if status, _, _ := call(index, "POST", credits+"/consume", consume); status != 403 {
			t.Fatal("paused key redeemed", status)
		}
		if status, _ = request("PATCH", keyPath, admin, `{"hubEmails":true}`); status != 200 {
			t.Fatal(status)
		}
		if status, b := request("GET", "/v0/management/auth-files", token, ""); status != 200 || !strings.Contains(string(b), "account-a@example.com") || strings.Contains(string(b), "account-b") {
			t.Fatalf("hub emails %d %s", status, b)
		}
		status, b = request("GET", "/api/state", admin, "")
		if status != 200 || strings.Contains(string(b), "hubHash") || !strings.Contains(string(b), `"hasHubKey":true`) {
			t.Fatalf("state exposed hub digest or missed flag: %d", status)
		}
		if status, _ = request("GET", "/api/state", token, ""); status != 401 {
			t.Fatal("per-key hub key became dashboard admin")
		}
		if status, _ = request("DELETE", keyPath+"/hub-token", admin, ""); status != 200 {
			t.Fatal(status)
		}
		if status, _ = request("GET", "/v0/management/auth-files", token, ""); status != 401 {
			t.Fatal("revoked hub key still works", status)
		}
		token = issue()
		request("DELETE", keyPath, admin, "")
		request("PATCH", keyPath, admin, `{"archived":false}`)
		if status, _ = request("GET", "/v0/management/auth-files", token, ""); status != 401 {
			t.Fatal("restoring a key revived its hub key", status)
		}
		request("DELETE", keyPath, admin, "")
	})
	makeKey := func(limit string) string {
		t.Helper()
		payload := fmt.Sprintf(`{"name":"Devices","dailyLimit":%s,"grants":[{"connectionId":"codex","accountIds":["account-b@example.com.json"],"models":[%q]}]}`, limit, model)
		status, b := request("POST", "/api/keys", admin, payload)
		if status != 201 {
			t.Fatalf("key %d %s", status, b)
		}
		var result struct {
			Token string `json:"token"`
		}
		_ = json.Unmarshal(b, &result)
		return result.Token
	}
	key := makeKey("null")
	path := "/providers/codex/codex/v1/responses"
	payload := fmt.Sprintf(`{"model":%q,"input":"test"}`, model)
	t.Run("key base URL preserves native HTTP catalogs and WebSocket policies", func(test *testing.T) {
		if status, body := request("POST", "/api/connections", admin, `{"provider":"claude","name":"Claude"}`); status != 201 {
			test.Fatalf("Claude setup: %d %s", status, body)
		}
		defer request("DELETE", "/api/connections/claude", admin, "")
		clientKey := makeKey("null")
		var keyID string
		for id, candidate := range store.read().Keys {
			if candidate.Hash == digest(clientKey) {
				keyID = id
			}
		}
		rootPath := "/keys/" + keyID
		patch := fmt.Sprintf(`{"grants":[{"connectionId":"codex","accountIds":["account-b@example.com.json"],"models":[%q]},{"connectionId":"claude","accountIds":["account-c"],"models":null}]}`, model)
		if status, body := request("PATCH", "/api/keys/"+keyID, admin, patch); status != 200 {
			test.Fatalf("grant update: %d %s", status, body)
		}
		status, body := request("GET", rootPath+"/v1/models", clientKey, "")
		if status != 200 || !strings.Contains(string(body), model) || !strings.Contains(string(body), `"display_name":"Claude Haiku 5.5"`) {
			test.Fatalf("merged native discovery: %d %s", status, body)
		}
		var catalog struct{ Data []struct{ ID string } }
		_ = json.Unmarshal(body, &catalog)
		claudeModel := ""
		for _, entry := range catalog.Data {
			if strings.HasPrefix(entry.ID, "claude-") {
				claudeModel = entry.ID
				break
			}
		}
		status, body = request("GET", rootPath+"/backend-api/codex/models", clientKey, "")
		if status != 200 || !strings.Contains(string(body), model) || strings.Contains(string(body), "claude-") {
			test.Fatalf("Codex discovery: %d %s", status, body)
		}
		for _, endpoint := range []string{"/v1/responses", "/v1/responses/compact", "/backend-api/codex/responses"} {
			if status, body = request("POST", rootPath+endpoint, clientKey, payload); status != 200 {
				test.Fatalf("native %s: %d %s", endpoint, status, body)
			}
		}
		if status, body = request("POST", rootPath+"/v1/messages", clientKey, fmt.Sprintf(`{"model":%q,"max_tokens":10,"messages":[]}`, claudeModel)); status != 200 {
			test.Fatalf("native Claude: %d %s", status, body)
		}
		socket, _, err := websocket.DefaultDialer.Dial(strings.Replace(root, "http://", "ws://", 1)+rootPath+"/backend-api/codex/responses", http.Header{"Authorization": {"Bearer " + clientKey}})
		if err != nil {
			test.Fatal(err)
		}
		defer socket.Close()
		turn := func(want string) {
			test.Helper()
			if err := socket.WriteJSON(map[string]any{"type": "response.create", "model": model, "input": []any{}}); err != nil {
				test.Fatal(err)
			}
			_ = socket.SetReadDeadline(time.Now().Add(5 * time.Second))
			for {
				_, message, err := socket.ReadMessage()
				if err != nil {
					test.Fatal(err)
				}
				if strings.Contains(string(message), want) {
					return
				}
			}
		}
		turn("response.completed")
		if status, body = request("PATCH", "/api/keys/"+keyID, admin, `{"enabled":false}`); status != 200 {
			test.Fatalf("pause: %d %s", status, body)
		}
		turn("paused, archived, or expired")
		capture.mu.Lock()
		capture.ids = nil
		capture.mu.Unlock()
	})
	t.Run("key WebSocket selects by first frame and keeps its connector", func(t *testing.T) {
		if err := store.change(func(d *diskState) error {
			alternate := d.Connections["codex"]
			alternate.ID = "codex-alternate"
			alternate.Name = "Alternate Codex"
			d.Connections[alternate.ID] = alternate
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		defer store.change(func(d *diskState) error { delete(d.Connections, "codex-alternate"); return nil })
		body := fmt.Sprintf(`{"name":"WebSocket multi-connector","grants":[{"connectionId":"codex","accountIds":["account-b@example.com.json"],"models":[%q]},{"connectionId":"codex-alternate","accountIds":["account-b@example.com.json"],"models":[%q]}]}`, model, model)
		status, encoded := request("POST", "/api/keys", admin, body)
		if status != 201 {
			t.Fatalf("create key: %d %s", status, encoded)
		}
		var created struct {
			Key   Key    `json:"key"`
			Token string `json:"token"`
		}
		_ = json.Unmarshal(encoded, &created)
		defer request("DELETE", "/api/keys/"+created.Key.ID, admin, "")
		// Keep the canonical connector busy so first-frame selection picks the
		// otherwise equally compatible alternate connector.
		release, ok := app.beginConnection(store.read().Connections["codex"])
		if !ok {
			t.Fatal("hold canonical connector")
		}
		defer release()
		socket, _, err := websocket.DefaultDialer.Dial(strings.Replace(root, "http://", "ws://", 1)+"/keys/"+created.Key.ID+"/backend-api/codex/responses", http.Header{"Authorization": {"Bearer " + created.Token}})
		if err != nil {
			t.Fatal(err)
		}
		defer socket.Close()
		turn := func(want string) {
			t.Helper()
			if err := socket.WriteJSON(map[string]any{"type": "response.create", "model": model, "input": []any{}}); err != nil {
				t.Fatal(err)
			}
			_ = socket.SetReadDeadline(time.Now().Add(8 * time.Second))
			for {
				_, frame, err := socket.ReadMessage()
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(frame), want) {
					return
				}
			}
		}
		turn("response.completed")
		app.routeMu.Lock()
		alternateLoad := app.routeLoads["codex-alternate"]
		app.routeMu.Unlock()
		if alternateLoad != 1 {
			t.Fatal("first frame did not occupy the unloaded connector")
		}
		if status, encoded := request("PATCH", "/api/connections/codex-alternate", admin, `{"enabled":false}`); status != 200 {
			t.Fatalf("pause connector: %d %s", status, encoded)
		}
		turn("connection is paused")
	})
	t.Run("actual native WebSocket preserves continuations and blocks at recorded cap", func(t *testing.T) {
		clientKey := makeKey("10")
		id := ""
		for keyID, k := range store.read().Keys {
			if k.Hash == digest(clientKey) {
				id = keyID
			}
		}
		if status, b := request("PATCH", "/api/keys/"+id, admin, `{"budgetMode":"actual","weeklyTokenLimit":30}`); status != 200 {
			t.Fatal(status, string(b))
		}
		ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(root, "http://", "ws://", 1)+"/providers/codex/codex/backend-api/codex/responses", http.Header{"Authorization": {"Bearer " + clientKey}})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		seen := map[string]bool{}
		for turn := 0; turn < 2; turn++ {
			payload := map[string]any{"type": "response.create", "model": model, "input": []any{}, "max_output_tokens": 32000}
			if turn > 0 {
				payload["previous_response_id"] = "resp_fixture"
			}
			if err := ws.WriteJSON(payload); err != nil {
				t.Fatal(err)
			}
			customWSRead(t, ws, "response.completed", 0)
			// The fixture executor emits events without SDK usage. Supply the
			// authoritative receipt asynchronously, as the real SDK does.
			found := ""
			var admission KeyBudgetAdmission
			for pendingID, v := range store.read().KeyBudgetAdmissions {
				if v.KeyID == id && !seen[pendingID] {
					found, admission = pendingID, v
					break
				}
			}
			if found == "" {
				t.Fatal("missing actual turn admission")
			}
			seen[found] = true
			socketID := strings.Join(strings.Split(found, "-")[:2], "-")
			app.HandleUsage(context.Background(), sdkusage.Record{APIKey: app.usageIdentity(id, "codex", "WS", socketID), RequestID: "actual-receipt-" + found, Provider: "codex", Model: "gpt-6.1-sol", RequestedAt: admission.At.Add(time.Millisecond), Detail: sdkusage.Detail{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}})
		}
		customWSSend(t, ws, `{"type":"response.create","model":"`+model+`","input":[]}`)
		body := customWSRead(t, ws, "error", 429)
		if !strings.Contains(string(body), "spend_limit_reached") || store.read().Usage[usageID(id)] != 2 {
			t.Fatal(string(body))
		}
	})
	t.Run("native WebSocket budgets reserve each turn and report quota", func(t *testing.T) {
		clientKey := makeKey("10")
		id := ""
		for keyID, k := range store.read().Keys {
			if k.Hash == digest(clientKey) {
				id = keyID
			}
		}
		endpoint := "/api/keys/" + id
		if status, b := request("PATCH", endpoint, admin, `{"weeklyTokenLimit":100000}`); status != 200 {
			t.Fatal(status, b)
		}
		ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(root, "http://", "ws://", 1)+"/providers/codex/codex/backend-api/codex/responses", http.Header{"Authorization": {"Bearer " + clientKey}})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		for turn := 0; turn < 2; turn++ {
			if err := ws.WriteJSON(map[string]any{"type": "response.create", "model": model, "input": []any{}, "max_output_tokens": 16}); err != nil {
				t.Fatal(err)
			}
			_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
			for {
				_, body, err := ws.ReadMessage()
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(body), `"type":"error"`) {
					t.Fatal(string(body))
				}
				if strings.Contains(string(body), "response.completed") {
					break
				}
			}
		}
		deadline := time.Now().Add(2 * time.Second)
		pending := map[string]KeyBudgetReservation{}
		for time.Now().Before(deadline) {
			state := store.read()
			for requestID, reservation := range state.KeyBudgetReservations {
				if reservation.KeyID == id && reservation.Unknown && state.KeyBudgetAdmissions[requestID].Done {
					pending[requestID] = reservation
				}
			}
			if len(pending) == 2 {
				break
			}
			time.Sleep(time.Millisecond * 5)
		}
		if len(pending) != 2 {
			t.Fatal("native turns did not retain distinct unknown reservations", pending)
		}
		settled := 0
		for requestID, reservation := range pending {
			record := sdkusage.Record{APIKey: app.usageIdentity(id, "codex", "WS", requestID), RequestID: "callback-" + requestID, Provider: "codex", Model: "gpt-6.1-sol", RequestedAt: reservation.At, Detail: sdkusage.Detail{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}}
			app.HandleUsage(context.Background(), record)
			app.HandleUsage(context.Background(), record)
			settled++
			state := store.read()
			used, _, _ := weeklyBudgetUsage(state, id, now())
			if used.Tokens != int64(settled*15) {
				t.Fatal("late native usage was charged twice or to the wrong turn", used)
			}
			remaining := 0
			for _, reservation := range state.KeyBudgetReservations {
				if reservation.KeyID == id {
					remaining++
				}
			}
			if remaining != 2-settled {
				t.Fatal("callback changed a different turn's reservation", remaining)
			}
		}
		if status, b := request("PATCH", endpoint, admin, `{"weeklyTokenLimit":0}`); status != 200 {
			t.Fatal(status, b)
		}
		_ = ws.WriteJSON(map[string]any{"type": "response.create", "model": model, "input": []any{}})
		for {
			_, body, err := ws.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(body), "spend_limit_reached") {
				break
			}
		}
		if got := store.read().Usage[usageID(id)]; got != 2 {
			t.Fatal("native turns consumed wrong number of daily slots", got)
		}
	})
	t.Run("WebSocket per-turn caps and fresh grants", func(t *testing.T) {
		clientKey := makeKey("1")
		headers := http.Header{"Authorization": []string{"Bearer " + clientKey}}
		dialer := *websocket.DefaultDialer
		dialer.EnableCompression = true
		ws, response, err := dialer.Dial(strings.Replace(root, "http://", "ws://", 1)+"/providers/codex/codex/backend-api/codex/responses", headers)
		if err != nil {
			if response != nil {
				t.Fatal(response.StatusCode, err)
			}
			t.Fatal(err)
		}
		defer ws.Close()
		if !strings.Contains(response.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") {
			t.Fatal("WebSocket compression was not negotiated")
		}
		read := func(want string) {
			t.Helper()
			_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
			for {
				_, b, err := ws.ReadMessage()
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(b), want) {
					return
				}
			}
		}
		send := func() {
			t.Helper()
			if err := ws.WriteJSON(map[string]any{"type": "response.create", "model": model, "input": []any{}}); err != nil {
				t.Fatal(err)
			}
		}
		send()
		read("response.completed")
		send()
		read("Daily request limit")
		endpoint := ""
		for id, k := range store.read().Keys {
			if k.Hash == digest(clientKey) {
				endpoint = "/api/keys/" + id
				status, b := request("PATCH", endpoint, admin, `{"dailyLimit":null,"grants":[{"connectionId":"codex","accountIds":["account-a"],"models":null}]}`)
				if status != 200 {
					t.Fatalf("edit WebSocket access: %d %s", status, b)
				}
			}
		}
		send()
		read("Account access changed")
		status, _ := request("DELETE", endpoint, admin, "")
		if status != 200 {
			t.Fatal("archive failed", status)
		}
		send()
		read("archived")
		capture.mu.Lock()
		capture.ids = nil
		capture.mu.Unlock()
	})

	t.Run("native execution and scoped selection", func(t *testing.T) {
		status, b := request("POST", path, key, payload)
		if status != 200 || !strings.Contains(string(b), "resp_fixture") {
			t.Fatalf("inference %d %s", status, b)
		}
		capture.mu.Lock()
		defer capture.mu.Unlock()
		if len(capture.ids) != 1 || capture.ids[0] != "account-b@example.com.json" {
			t.Fatal(capture.ids)
		}
	})
	t.Run("routing settings validate, persist, and apply without restart", func(t *testing.T) {
		reset := func() {
			capture.mu.Lock()
			capture.ids = nil
			capture.mu.Unlock()
		}
		reset()
		defer reset()
		status, b := request("GET", "/api/state", admin, "")
		if status != 200 || !strings.Contains(string(b), `"codex":{"strategy":"capacity_weighted","stickySessions":true,"preferEarlierReset":true,"resetWindow":"secondary","power":2,"topK":5}`) {
			t.Fatalf("default routing: %d %s", status, b)
		}
		route := func(provider, strategy, account string, power float64) (int, []byte) {
			return request("PUT", "/api/routing/"+provider, admin, fmt.Sprintf(`{"strategy":%q,"stickySessions":true,"preferEarlierReset":true,"resetWindow":"secondary","power":%g,"topK":5,"accountId":%q}`, strategy, power, account))
		}
		for _, invalid := range []struct {
			provider, strategy, account string
			power                       float64
		}{{"codex", "random", "", 2}, {"codex", "relative_availability", "", 0}, {"codex", "single_account", "account-c", 2}, {"codex", "single_account", "missing", 2}, {"claude", "single_account", "account-a", 2}} {
			if status, b := route(invalid.provider, invalid.strategy, invalid.account, invalid.power); status != 400 {
				t.Fatalf("accepted %+v: %d %s", invalid, status, b)
			}
		}
		if status, _ := route("zen", "round_robin", "", 2); status != 404 {
			t.Fatal("unsupported provider accepted", status)
		}
		if status, b := route("codex", "single_account", "account-a", 2); status != 200 {
			t.Fatalf("single account: %d %s", status, b)
		}
		if got := store.read().Settings.Routing["codex"]; got.Strategy != "single_account" || got.AccountID != "account-a" {
			t.Fatalf("routing not persisted: %+v", got)
		}
		if status, b := request("POST", path, key, payload); status != 503 || !strings.Contains(string(b), "single routing account") {
			t.Fatalf("key scoped to another account was rerouted: %d %s", status, b)
		}
		status, b = request("POST", "/api/keys", admin, `{"name":"All accounts","dailyLimit":null,"grants":[{"connectionId":"codex","accountIds":null,"models":null}]}`)
		var all struct {
			Token string `json:"token"`
		}
		if status != 201 || json.Unmarshal(b, &all) != nil {
			t.Fatalf("key %d %s", status, b)
		}
		for range 3 {
			if status, b := request("POST", path, all.Token, payload); status != 200 {
				t.Fatalf("single account request: %d %s", status, b)
			}
		}
		if status, b := route("codex", "round_robin", "ignored", 2); status != 200 || strings.Contains(string(b), "ignored") {
			t.Fatalf("round robin: %d %s", status, b)
		}
		if status, b := request("POST", path, key, payload); status != 200 {
			t.Fatalf("hot-applied routing: %d %s", status, b)
		}
		capture.mu.Lock()
		selected := append([]string(nil), capture.ids...)
		capture.mu.Unlock()
		if !reflect.DeepEqual(selected, []string{"account-a", "account-a", "account-a", "account-b@example.com.json"}) {
			t.Fatalf("routing selections: %v", selected)
		}
		if status, b := route("codex", "capacity_weighted", "", 2); status != 200 {
			t.Fatalf("restore default: %d %s", status, b)
		}
	})
	t.Run("open WebSockets honor single-account routing changes", func(t *testing.T) {
		defer func() {
			_ = store.change(func(d *diskState) error { d.Settings.Routing["codex"] = defaultRouting(); return nil })
			capture.mu.Lock()
			capture.ids = nil
			capture.mu.Unlock()
		}()
		capture.mu.Lock()
		capture.ids = nil
		capture.mu.Unlock()
		ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(root, "http://", "ws://", 1)+"/providers/codex/codex/backend-api/codex/responses", http.Header{"Authorization": {"Bearer " + key}})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		turn := func(want string) {
			t.Helper()
			if err := ws.WriteJSON(map[string]any{"type": "response.create", "model": model, "input": []any{}}); err != nil {
				t.Fatal(err)
			}
			_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
			for {
				_, b, err := ws.ReadMessage()
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(b), want) {
					return
				}
			}
		}
		turn("response.completed")
		route := defaultRouting()
		route.Strategy, route.AccountID = "single_account", "account-a"
		body, _ := json.Marshal(route)
		if status, b := request("PUT", "/api/routing/codex", admin, string(body)); status != 200 {
			t.Fatalf("routing change: %d %s", status, b)
		}
		turn("Account routing changed")
		capture.mu.Lock()
		defer capture.mu.Unlock()
		if !reflect.DeepEqual(capture.ids, []string{"account-b@example.com.json"}) {
			t.Fatalf("pinned socket bypassed routing change: %v", capture.ids)
		}
	})
	t.Run("subscription-only keys use funded accounts until subscription exhaustion on HTTP and WebSocket turns", func(t *testing.T) {
		const available = `{"credits":{"has_credits":true,"balance":"123"},"rate_limit":{"primary_window":{"used_percent":99},"secondary_window":{"used_percent":50}}}`
		const exhausted = `{"credits":{"has_credits":true,"balance":"123"},"rate_limit":{"allowed":true,"primary_window":{"used_percent":100},"secondary_window":{"used_percent":50}}}`
		setUsage := func(a, b string) {
			capture.mu.Lock()
			capture.creditUsage = map[string]string{"account-a": a, "account-b@example.com.json": b}
			capture.ids = nil
			capture.mu.Unlock()
		}
		defer func() {
			capture.mu.Lock()
			capture.creditUsage = nil
			capture.ids = nil
			capture.mu.Unlock()
		}()
		clientKey := makeKey("null")
		endpoint := ""
		for id, k := range store.read().Keys {
			if k.Hash == digest(clientKey) {
				endpoint = "/api/keys/" + id
			}
		}
		setUsage(exhausted, exhausted)
		// Existing keys retain their previous access unless explicitly restricted.
		if status, b := request("POST", path, clientKey, payload); status != 200 {
			t.Fatalf("unrestricted key: %d %s", status, b)
		}
		policy := `{"grants":[{"connectionId":"codex","accountIds":null,"models":null,"subscriptionOnly":true}]}`
		if status, b := request("PATCH", endpoint, admin, policy); status != 200 {
			t.Fatalf("save credit policy: %d %s", status, b)
		}
		setUsage(exhausted, available)
		if status, b := request("POST", path, clientKey, payload); status != 200 {
			t.Fatalf("subscription request: %d %s", status, b)
		}
		capture.mu.Lock()
		selected := append([]string(nil), capture.ids...)
		capture.mu.Unlock()
		if !reflect.DeepEqual(selected, []string{"account-b@example.com.json"}) {
			t.Fatalf("did not select funded account with subscription allowance: %v", selected)
		}
		for _, usage := range []string{exhausted, `{}`} {
			setUsage(usage, exhausted)
			if status, b := request("POST", path, clientKey, payload); status != 429 || !strings.Contains(string(b), "subscription allowance remaining") {
				t.Fatalf("credit policy should block: %d %s", status, b)
			}
			capture.mu.Lock()
			n := len(capture.ids)
			capture.mu.Unlock()
			if n != 0 {
				t.Fatal("blocked request reached inference")
			}
		}
		setUsage(exhausted, available)
		ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(root, "http://", "ws://", 1)+path, http.Header{"Authorization": {"Bearer " + clientKey}})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		turn := func(want string) {
			t.Helper()
			if err := ws.WriteJSON(map[string]any{"type": "response.create", "model": model, "input": []any{}}); err != nil {
				t.Fatal(err)
			}
			_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
			for {
				_, b, err := ws.ReadMessage()
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(b), want) {
					return
				}
			}
		}
		turn("response.completed")
		setUsage(exhausted, exhausted)
		turn("subscription allowance remaining")
		capture.mu.Lock()
		n := len(capture.ids)
		capture.mu.Unlock()
		if n != 0 {
			t.Fatal("pinned WebSocket bypassed credit policy")
		}
		if status, b := request("PATCH", endpoint, admin, strings.ReplaceAll(policy, "true", "false")); status != 200 {
			t.Fatalf("clear credit policy: %d %s", status, b)
		}
		turn("Account access changed")
	})

	t.Run("streaming and model restriction", func(t *testing.T) {
		stream := strings.TrimSuffix(payload, "}") + `,"stream":true}`
		status, b := request("POST", path, key, stream)
		if status != 200 || !strings.Contains(string(b), "response.completed") {
			t.Fatalf("stream %d %s", status, b)
		}
		status, _ = request("POST", path, key, `{"model":"forbidden","input":"test"}`)
		if status != 403 {
			t.Fatal(status)
		}
		status, _ = request("GET", "/api/state", key, "")
		if status != 401 {
			t.Fatal(status)
		}
	})
	t.Run("compressed request and streaming response preserve access checks", func(t *testing.T) {
		for _, encoding := range []string{"gzip", "zstd"} {
			for _, forbidden := range []bool{false, true} {
				input := strings.TrimSuffix(payload, "}") + `,"stream":true}`
				if forbidden {
					input = `{"model":"forbidden","input":"test","stream":true}`
				}
				var wire bytes.Buffer
				if encoding == "gzip" {
					encoder := gzip.NewWriter(&wire)
					_, _ = io.WriteString(encoder, input)
					_ = encoder.Close()
				} else {
					encoder, _ := zstd.NewWriter(&wire)
					_, _ = io.WriteString(encoder, input)
					_ = encoder.Close()
				}
				// A real client can send headers before its upload is complete.
				// Committing a response status early makes the SDK close that body.
				reader, writer := io.Pipe()
				go func() {
					_, _ = writer.Write(wire.Bytes()[:8])
					time.Sleep(20 * time.Millisecond)
					_, _ = writer.Write(wire.Bytes()[8:])
					_ = writer.Close()
				}()
				r, _ := http.NewRequest("POST", root+path, reader)
				r.Header.Set("Authorization", "Bearer "+key)
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Content-Encoding", encoding)
				r.Header.Set("Accept-Encoding", encoding)
				response, err := client.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				want := 200
				if forbidden {
					want = 403
				}
				if response.StatusCode != want {
					t.Fatalf("%s status %d, want %d", encoding, response.StatusCode, want)
				}
				if !forbidden {
					if response.Header.Get("Content-Encoding") != encoding {
						t.Fatal("response compression was bypassed")
					}
					var decoded io.Reader
					if encoding == "gzip" {
						decoder, err := gzip.NewReader(response.Body)
						if err != nil {
							t.Fatal(err)
						}
						defer decoder.Close()
						decoded = decoder
					} else {
						decoder, err := zstd.NewReader(response.Body)
						if err != nil {
							t.Fatal(err)
						}
						defer decoder.Close()
						decoded = decoder
					}
					body, err := io.ReadAll(decoded)
					if err != nil || !strings.Contains(string(body), "response.completed") {
						t.Fatal("compressed stream did not complete", err)
					}
				}
				_ = response.Body.Close()
			}
		}
	})
	t.Run("parallel requests cannot exceed daily cap", func(t *testing.T) {
		limited := makeKey("1")
		var wg sync.WaitGroup
		statuses := make(chan int, 6)
		for range 6 {
			wg.Add(1)
			go func() { defer wg.Done(); s, _ := request("POST", path, limited, payload); statuses <- s }()
		}
		wg.Wait()
		close(statuses)
		success, limitedCount := 0, 0
		for s := range statuses {
			if s == 200 {
				success++
			} else if s == 429 {
				limitedCount++
			} else {
				t.Error(s)
			}
		}
		if success != 1 || limitedCount != 5 {
			t.Fatal(success, limitedCount)
		}
	})
	t.Run("Claude uses native messages and cannot borrow Codex accounts", func(t *testing.T) {
		status, b := request("POST", "/api/connections", admin, `{"provider":"claude","name":"Claude"}`)
		if status != 201 {
			t.Fatalf("pool %d %s", status, b)
		}
		var pool struct {
			Models []string `json:"models"`
		}
		_ = json.Unmarshal(b, &pool)
		if len(pool.Models) == 0 {
			t.Fatal("Claude models missing")
		}
		claudeModel := pool.Models[0]
		payload := fmt.Sprintf(`{"name":"Claude device","grants":[{"connectionId":"claude","accountIds":["account-c"],"models":null}]}`)
		status, b = request("POST", "/api/keys", admin, payload)
		if status != 201 {
			t.Fatalf("key %d %s", status, b)
		}
		var key struct {
			Token string `json:"token"`
		}
		_ = json.Unmarshal(b, &key)
		status, b = request("POST", "/providers/claude/claude/v1/messages", key.Token, fmt.Sprintf(`{"model":%q,"max_tokens":10,"messages":[{"role":"user","content":"Hello"}]}`, claudeModel))
		if status != 200 || !strings.Contains(string(b), "msg_fixture") {
			t.Fatalf("Claude %d %s", status, b)
		}
		status, _ = request("POST", "/providers/claude/claude/v1/messages", key.Token, fmt.Sprintf(`{"model":%q,"max_tokens":10,"messages":[]}`, model))
		if status < 400 {
			t.Fatal("cross-provider routing was allowed")
		}
	})
	t.Run("key edits preserve credentials and immediately change access", func(t *testing.T) {
		clientKey := makeKey("null")
		var before Key
		for _, k := range store.read().Keys {
			if k.Hash == digest(clientKey) {
				before = k
			}
		}
		endpoint := "/api/keys/" + before.ID
		status, _ := request("GET", "/api/connections/codex/models", "", "")
		if status != 401 {
			t.Fatal("catalog bypassed dashboard authentication", status)
		}
		status, b := request("GET", "/api/connections/codex/models", admin, "")
		if status != 200 || !strings.Contains(string(b), model) {
			t.Fatalf("provider catalog missing: %d %s", status, b)
		}
		status, _ = request("PATCH", endpoint, clientKey, `{"name":"Not authorized"}`)
		if status != 401 {
			t.Fatal("client key edited itself", status)
		}
		patch := `{"name":"Updated devices","dailyLimit":100,"expiresAt":"2099-01-01T00:00:00Z","grants":[{"connectionId":"codex","accountIds":["account-b@example.com.json"],"models":["unselected-model"]},{"connectionId":"claude","accountIds":["account-c"],"models":null}]}`
		status, b = request("PATCH", endpoint, admin, patch)
		if status != 200 || strings.Contains(string(b), before.Hash) || strings.Contains(string(b), clientKey) {
			t.Fatalf("edit failed or leaked key: %d", status)
		}
		status, _ = request("POST", path, clientKey, payload)
		if status != 403 {
			t.Fatal("old model access survived edit", status)
		}
		status, b = request("GET", "/providers/claude/claude/v1/models", clientKey, "")
		if status != 200 || !strings.Contains(string(b), "claude-") {
			t.Fatal("new provider access not applied", status)
		}
		// Claude Code's gateway model discovery labels /model picker rows with display_name.
		if !strings.Contains(string(b), `"display_name":"Claude Haiku 5.5"`) {
			t.Fatalf("Claude models lost display names: %s", b)
		}
		// Model discovery counts as a request that was free.
		if logged := store.read().Requests; logged[len(logged)-1].Cost == nil || !logged[len(logged)-1].Cost.Priced || logged[len(logged)-1].Cost.Max != 0 || logged[len(logged)-1].Tokens.Total != 0 {
			t.Fatalf("model discovery was not logged as free: %+v", logged[len(logged)-1])
		}
		for _, invalid := range []string{
			`{"grants":[{"connectionId":"codex","accountIds":["account-c"],"models":null}]}`,
			`{"grants":[{"connectionId":"codex","accountIds":null,"models":[]}]}`,
			`{"dailyLimit":0}`,
		} {
			status, _ = request("PATCH", endpoint, admin, invalid)
			if status != 400 {
				t.Fatal("invalid edit accepted", status)
			}
		}
		if len(store.read().Keys[before.ID].Grants) != 2 {
			t.Fatal("invalid edit changed existing grants")
		}
		status, _ = request("PATCH", endpoint, admin, `{"enabled":false}`)
		if status != 200 {
			t.Fatal(status)
		}
		status, _ = request("PATCH", endpoint, admin, `{"dailyLimit":null,"expiresAt":null,"grants":[{"connectionId":"codex","accountIds":null,"models":null}]}`)
		if status != 200 {
			t.Fatal(status)
		}
		status, _ = request("GET", "/providers/claude/claude/v1/models", clientKey, "")
		if status != 401 {
			t.Fatal("editing re-enabled a paused key", status)
		}
		status, _ = request("PATCH", endpoint, admin, `{"enabled":true}`)
		if status != 200 {
			t.Fatal(status)
		}
		status, _ = request("POST", path, clientKey, payload)
		if status != 200 {
			t.Fatal("original credential stopped working", status)
		}
		status, _ = request("GET", "/providers/claude/claude/v1/models", clientKey, "")
		if status != 403 {
			t.Fatal("removed provider access survived", status)
		}
		persisted, err := NewStore(store.dir, admin)
		if err != nil {
			t.Fatal(err)
		}
		after := persisted.read().Keys[before.ID]
		if after.Hash != before.Hash || after.Prefix != before.Prefix || after.CreatedAt != before.CreatedAt || after.DailyLimit != nil || after.ExpiresAt != nil || after.LastUsedAt == nil {
			t.Fatal("edit changed key identity or lost persisted settings")
		}
	})
	t.Run("archiving retains identity and history and restores paused", func(t *testing.T) {
		clientKey := makeKey("null")
		var before Key
		for _, k := range store.read().Keys {
			if k.Hash == digest(clientKey) {
				before = k
			}
		}
		endpoint := "/api/keys/" + before.ID
		totals := UsageTotals{Tokens: Tokens{Total: 100}, Requests: 1, Cost: Cost{Min: 1, Max: 1}}
		if err := store.change(func(d *diskState) error {
			d.KeyUsage[before.ID] = totals
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		status, _ := request("DELETE", endpoint, clientKey, "")
		if status != 401 {
			t.Fatal("client key archived itself", status)
		}
		status, _ = request("DELETE", endpoint, admin, "")
		if status != 200 {
			t.Fatal("archive failed", status)
		}
		archived := store.read().Keys[before.ID]
		want := before
		want.Enabled = false
		want.ArchivedAt = archived.ArchivedAt
		if archived.ArchivedAt == nil || !reflect.DeepEqual(archived, want) {
			t.Fatal("archive lost key identity or settings")
		}
		status, _ = request("DELETE", endpoint, admin, "")
		if status != 200 || !store.read().Keys[before.ID].ArchivedAt.Equal(*archived.ArchivedAt) {
			t.Fatal("repeat archive changed the record", status)
		}
		status, _ = request("PATCH", endpoint, admin, `{"enabled":true}`)
		if status != 400 {
			t.Fatal("archived key could be enabled without restoring", status)
		}
		status, _ = request("POST", path, clientKey, payload)
		if status != 401 {
			t.Fatal("archived credential accepted", status)
		}
		persisted, err := NewStore(store.dir, admin)
		if err != nil {
			t.Fatal(err)
		}
		savedUsage := persisted.read().KeyUsage[before.ID]
		confirmed := savedUsage.Confirmed
		savedUsage.Confirmed = nil
		if !reflect.DeepEqual(persisted.read().Keys[before.ID], archived) || !reflect.DeepEqual(savedUsage, totals) || confirmed == nil || *confirmed != (UsageTotals{}) {
			t.Fatal("archive or lifetime usage lost on restart")
		}
		status, _ = request("POST", "/api/keys", admin, fmt.Sprintf(`{"name":"Duplicate","existingKey":%q,"grants":[{"connectionId":"codex","accountIds":null,"models":null}]}`, clientKey))
		if status < 400 {
			t.Fatal("archived credential was registered as a new key")
		}
		status, b := request("PATCH", endpoint, admin, `{"archived":false}`)
		if status != 200 || strings.Contains(string(b), before.Hash) {
			t.Fatal("restore failed or leaked key", status)
		}
		restored := store.read().Keys[before.ID]
		want.ArchivedAt = nil
		if !reflect.DeepEqual(restored, want) {
			t.Fatal("restore changed identity, permissions, or enabled the key")
		}
		status, _ = request("GET", "/providers/codex/codex/v1/models", clientKey, "")
		if status != 401 {
			t.Fatal("restored key was not paused", status)
		}
		status, _ = request("PATCH", endpoint, admin, `{"enabled":true}`)
		if status != 200 {
			t.Fatal(status)
		}
		status, _ = request("GET", "/providers/codex/codex/v1/models", clientKey, "")
		if status != 200 {
			t.Fatal("original credential did not work after restore and enable", status)
		}
	})
	t.Run("archived accounts leave the pool and restore paused", func(t *testing.T) {
		const endpoint = "/api/accounts/account-b%40example.com.json"
		lists := func() (active, archived []Account) {
			_, b := request("GET", "/api/state", admin, "")
			var state struct {
				Connections []struct {
					Accounts         []Account `json:"accounts"`
					ArchivedAccounts []Account `json:"archivedAccounts"`
				}
			}
			_ = json.Unmarshal(b, &state)
			for _, c := range state.Connections {
				active = append(active, c.Accounts...)
				archived = append(archived, c.ArchivedAccounts...)
			}
			return
		}
		find := func(accounts []Account) *Account {
			for i := range accounts {
				if accounts[i].ID == "account-b@example.com.json" {
					return &accounts[i]
				}
			}
			return nil
		}
		if status, b := request("PATCH", endpoint, admin, `{"archived":true}`); status != 200 {
			t.Fatalf("archive %d %s", status, b)
		}
		if active, archived := lists(); find(active) != nil || find(archived) == nil {
			t.Fatal("archived account still listed as active")
		}
		if status, _ := request("POST", path, key, payload); status < 400 {
			t.Fatal("archived account still routed", status)
		}
		if status, _ := request("PATCH", endpoint, admin, `{"archived":false}`); status != 200 {
			t.Fatal(status)
		}
		active, _ := lists()
		if a := find(active); a == nil || a.Status != "paused" {
			t.Fatal("restored account missing or not paused")
		}
		if status, _ := request("PATCH", endpoint, admin, `{"enabled":true}`); status != 200 {
			t.Fatal(status)
		}
	})
	t.Run("paused and deleted assignments fail closed", func(t *testing.T) {
		status, b := request("PATCH", "/api/accounts/account-b%40example.com.json", admin, `{"enabled":false}`)
		if status != 200 {
			t.Fatalf("pause %d %s", status, b)
		}
		status, _ = request("POST", path, key, payload)
		if status < 400 {
			t.Fatal(status)
		}
		status, _ = request("DELETE", "/api/accounts/account-b%40example.com.json", admin, "")
		if status != 200 {
			t.Fatal(status)
		}
		status, _ = request("POST", path, key, payload)
		if status != 503 {
			t.Fatal(status)
		}
	})
	t.Run("quota refresh preserves exhausted allowance", func(t *testing.T) {
		status, b := request("POST", "/api/connections/codex/sync", admin, "")
		if status != 200 || !strings.Contains(string(b), `"remaining":0`) {
			t.Fatalf("quota %d %s", status, b)
		}
	})
	t.Run("account refetch reports sign-out until credentials work again", func(t *testing.T) {
		accountStatus := func() string {
			_, b := request("GET", "/api/state", admin, "")
			var state struct{ Connections []PublicConnectionFixture }
			_ = json.Unmarshal(b, &state)
			for _, c := range state.Connections {
				for _, a := range c.Accounts {
					if a.ID == "account-a" {
						return a.Status
					}
				}
			}
			return ""
		}
		capture.mu.Lock()
		capture.signedOut = "account-a"
		capture.mu.Unlock()
		if status, _ := request("POST", "/api/accounts/account-a/sync", admin, ""); status != 200 || accountStatus() != "signed_out" {
			t.Fatal("rejected credentials were not reported as signed out", status)
		}
		capture.mu.Lock()
		capture.signedOut = ""
		capture.mu.Unlock()
		if request("POST", "/api/accounts/account-a/sync", admin, ""); accountStatus() == "signed_out" {
			t.Fatal("working credentials stayed signed out")
		}
		if status, _ := request("POST", "/api/accounts/missing/sync", admin, ""); status != 404 {
			t.Fatal("unknown account refetch", status)
		}
	})
	t.Run("encrypted credentials survive restart", func(t *testing.T) {
		raw, e := os.ReadFile(filepath.Join(dir, "state.enc"))
		if e != nil {
			t.Fatal(e)
		}
		if strings.Contains(string(raw), "fixture-private-access-token") || strings.Contains(string(raw), key) {
			t.Fatal("plaintext secret persisted")
		}
		reopened, e := NewStore(dir, admin)
		if e != nil {
			t.Fatal(e)
		}
		auths, e := reopened.List(ctx)
		if e != nil || len(auths) != 2 {
			t.Fatal("credential round trip failed", e)
		}
		if len(reopened.read().Keys) < 2 {
			t.Fatal("key policy not persisted")
		}
	})
	t.Run("credential import activates models and preserves account assignments", func(t *testing.T) {
		input := `{"provider":"codex","auth":{"tokens":{"access_token":"import-fixture-access-token","refresh_token":"import-fixture-refresh-token","account_id":"import-fixture-account"},"expired":"2099-01-01T00:00:00Z","email":"import@example.com","plan_type":"plus","proxy_url":"https://forbidden.example"}}`
		status, _ := request("POST", "/api/accounts/import", "", input)
		if status != 401 {
			t.Fatal("import bypassed dashboard auth", status)
		}
		status, data := request("POST", "/api/accounts/import", admin, input)
		if status != 201 || strings.Contains(string(data), "import-fixture-access-token") || strings.Contains(string(data), "import-fixture-refresh-token") {
			t.Fatal("credential import failed or leaked tokens", status)
		}
		id := ""
		for _, auth := range app.core.List() {
			if str(auth.Metadata["email"]) == "import@example.com" {
				id = auth.ID
				if auth.ProxyURL != "" || str(auth.Metadata["proxy_url"]) != "" {
					t.Fatal("import changed upstream routing")
				}
			}
		}
		if id == "" {
			t.Fatal("imported account missing")
		}
		// SDK activation installs its provider executor. Restore the controlled one
		// before inference so this test cannot send fixture credentials upstream.
		app.core.RegisterExecutor(capture)
		status, data = request("POST", "/api/keys", admin, fmt.Sprintf(`{"name":"Imported account","grants":[{"connectionId":"codex","accountIds":[%q],"models":null}]}`, id))
		if status != 201 {
			t.Fatal("could not assign imported account", status)
		}
		var created struct{ Token string }
		_ = json.Unmarshal(data, &created)
		status, data = request("POST", path, created.Token, payload)
		if status != 200 || !strings.Contains(string(data), "resp_fixture") {
			t.Fatal("imported account was not available for inference", status)
		}
		_, _ = request("PATCH", "/api/accounts/"+id, admin, `{"enabled":false}`)
		billing := `{"billing":{"amount":20,"currency":"USD","interval":"month","anchor":"2026-01-31"}}`
		if status, _ = request("PATCH", "/api/accounts/"+id, admin, billing); status != 200 {
			t.Fatal("billing not saved", status)
		}
		count := len(app.core.List())
		status, _ = request("POST", "/api/accounts/import", admin, input)
		auth, ok := app.core.GetByID(id)
		if status != 201 || !ok || !auth.Disabled || len(app.core.List()) != count {
			t.Fatal("re-import duplicated or unpaused the account", status)
		}
		if b := app.store.read().Billing[id]; b.Amount != 20 {
			t.Fatal("re-import dropped billing")
		}
		_, _ = request("PATCH", "/api/accounts/"+id, admin, `{"billing":null}`)
		if _, ok := app.store.read().Billing[id]; ok {
			t.Fatal("null billing did not clear the payment cycle")
		}
		reopened, e := NewStore(dir, admin)
		if e != nil || str(reopened.read().Auths[id].Metadata["refresh_token"]) != "import-fixture-refresh-token" {
			t.Fatal("imported refresh token did not persist", e)
		}
		status, _ = request("POST", "/api/accounts/import", admin, `{"provider":"claude","token":"sk-ant-oat01-fixture-setup-token"}`)
		if status != 201 {
			t.Fatal("Claude setup token import failed", status)
		}
		status, _ = request("POST", "/api/accounts/import", admin, `{"provider":"codex","auth":{"type":"claude","access_token":"fixture-claude-access-token"}}`)
		if status != 400 {
			t.Fatal("wrong-provider credentials accepted", status)
		}
	})
}
