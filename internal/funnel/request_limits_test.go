package funnel

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestKeyRequestBodyLimitSettingsPersistAndReset(t *testing.T) {
	store, err := NewStore(t.TempDir(), "key-body-limit-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	a := &App{store: store, core: core.NewManager(store, nil, nil)}
	if err := store.change(func(d *diskState) error {
		d.Connections["fixture"] = Connection{ID: "fixture", Provider: "custom"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string, want int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
		c.Request.Header.Set("Authorization", "Bearer "+store.Admin)
		a.dashboard(c)
		if w.Code != want {
			t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, want)
		}
		return w.Body.Bytes()
	}
	var created struct {
		Key   Key    `json:"key"`
		Token string `json:"token"`
	}
	body := call("POST", "/api/keys", `{"name":"Limited","maxRequestBodyMiB":2,"grants":[{"connectionId":"fixture"}]}`, 201)
	if err := json.Unmarshal(body, &created); err != nil || created.Key.MaxRequestBodyMiB == nil || *created.Key.MaxRequestBodyMiB != 2 {
		t.Fatal("request size limit was not created", err)
	}
	path := "/api/keys/" + created.Key.ID
	for _, value := range []string{"0", "1025", "-1", "1.5", `"2"`, "true"} {
		call("PATCH", path, `{"maxRequestBodyMiB":`+value+`}`, 400)
		if store.providerBodyLimit(created.Token) != 2<<20 {
			t.Fatal("invalid update changed the saved limit")
		}
	}
	call("PATCH", path, `{"name":"Renamed"}`, 200)
	if store.providerBodyLimit(created.Token) != 2<<20 {
		t.Fatal("unrelated key edit dropped the size limit")
	}
	reopened, err := NewStore(store.dir, store.Admin)
	if err != nil {
		t.Fatal(err)
	}
	a.store, store = reopened, reopened
	if store.providerBodyLimit(created.Token) != 2<<20 {
		t.Fatal("request size limit did not survive restart")
	}
	call("PATCH", path, `{"maxRequestBodyMiB":128}`, 200)
	if store.providerBodyLimit(created.Token) != 128<<20 {
		t.Fatal("a key could not override the default above 95 MiB")
	}
	call("PATCH", path, `{"maxRequestBodyMiB":null}`, 200)
	if store.providerBodyLimit(created.Token) != defaultProviderBodyBytes || store.read().Keys[created.Key.ID].MaxRequestBodyMiB != nil {
		t.Fatal("null did not restore the inherited server limit")
	}
	if store.providerBodyLimit("") != defaultProviderBodyBytes || store.providerBodyLimit("unknown-test-key") != defaultProviderBodyBytes {
		t.Fatal("unrecognized credentials changed the server bound")
	}
}

func TestProviderKeyBodyLimitStopsDispatchAndQuotaReservation(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(`{"model":"fixture-model","output":[],"usage":{"input_tokens":10,"output_tokens":1,"total_tokens":11}}`))
	}))
	defer upstream.Close()
	store, err := NewStore(t.TempDir(), "provider-body-limit-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	limit := 1
	if err := store.change(func(d *diskState) error {
		d.Connections["fixture"] = Connection{ID: "fixture", Provider: "custom", Enabled: true, BaseURL: upstream.URL + "/v1", WireAPI: "responses", Models: []string{"fixture-model"}, SupportsNonStreaming: true, CustomAccounts: []CustomAccount{{ID: "upstream", Enabled: true, APIKey: "upstream-test-key"}}}
		for _, id := range []string{"limited", "inherited"} {
			k := Key{ID: id, Name: id, Enabled: true, Hash: digest(id + "-test-key"), Grants: []Grant{{ConnectionID: "fixture"}}}
			if id == "limited" {
				k.MaxRequestBodyMiB = &limit
			}
			d.Keys[id] = k
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{store: store, core: core.NewManager(store, nil, nil)}
	for _, encoding := range []string{"identity", "gzip", "zstd"} {
		for _, over := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/over=%v", encoding, over), func(t *testing.T) {
				size := 1 << 20
				if over {
					size++
				}
				prefix, suffix := `{"model":"fixture-model","input":"`, `"}`
				body := []byte(prefix + strings.Repeat("x", size-len(prefix)-len(suffix)) + suffix)
				if encoding != "identity" {
					var compressed bytes.Buffer
					var encoder io.WriteCloser
					if encoding == "gzip" {
						encoder = gzip.NewWriter(&compressed)
					} else {
						encoder, err = zstd.NewWriter(&compressed, zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(8<<20))
						if err != nil {
							t.Fatal(err)
						}
					}
					if _, err := encoder.Write(body); err != nil {
						t.Fatal(err)
					}
					if err := encoder.Close(); err != nil {
						t.Fatal(err)
					}
					body = compressed.Bytes()
				}
				for _, key := range []string{"limited", "inherited"} {
					beforeCalls, beforeQuota := calls.Load(), store.read().Usage[usageID(key)]
					w := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(w)
					c.Request = httptest.NewRequest("POST", "/providers/custom/fixture/v1/responses", bytes.NewReader(body))
					c.Request.Header.Set("Authorization", "Bearer "+key+"-test-key")
					c.Request.Header.Set("Content-Encoding", encoding)
					a.provider(c)
					if key == "limited" && over {
						if w.Code != 413 || !strings.Contains(w.Body.String(), "1 MiB") || calls.Load() != beforeCalls || store.read().Usage[usageID(key)] != beforeQuota {
							t.Fatalf("oversized request reached dispatch or consumed quota: %d", w.Code)
						}
					} else if w.Code != 200 || calls.Load() != beforeCalls+1 {
						t.Fatalf("valid request was rejected: %d", w.Code)
					}
				}
			})
		}
	}
}

func TestWebsocketKeyBodyLimitChangesOnNextTurn(t *testing.T) {
	store, err := NewStore(t.TempDir(), "websocket-key-limit-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	grant := Grant{ConnectionID: "codex"}
	conn := Connection{ID: "codex", Provider: "codex", Enabled: true}
	if err := store.change(func(d *diskState) error {
		d.Connections[conn.ID] = conn
		d.Keys["client"] = Key{ID: "client", Hash: digest("websocket-test-key"), Enabled: true, Grants: []Grant{grant}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	access := &websocketAccess{app: &App{store: store, core: core.NewManager(store, nil, nil)}}
	ctx := context.WithValue(context.Background(), websocketPolicyKey{}, websocketPolicy{connection: conn, grant: grant, principal: "fixture"})
	for _, limit := range []int{0, 1, 2} {
		if limit != 0 {
			if err := store.change(func(d *diskState) error {
				k := d.Keys["client"]
				k.MaxRequestBodyMiB = &limit
				d.Keys[k.ID] = k
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		beforeQuota := store.read().Usage[usageID("client")]
		// Trailing padding must count even if model access can be parsed early.
		body := `{"model":"fixture-model"}` + strings.Repeat(" ", 1<<20)
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer websocket-test-key")
		_, authError := access.Authenticate(ctx, r)
		if limit == 1 {
			if authError == nil || authError.StatusCode != 413 || store.read().Usage[usageID("client")] != beforeQuota {
				t.Fatalf("updated size limit was not enforced before reservation: %v", authError)
			}
		} else if authError != nil {
			t.Fatalf("valid WebSocket turn was rejected: %v", authError)
		}
	}
}
