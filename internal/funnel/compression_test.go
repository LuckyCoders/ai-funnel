package funnel

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClaudeUpstreamCompressionKeepsTransportAndReplay(t *testing.T) {
	body := `{"model":"claude-sonnet-5-5","messages":[{"role":"user","content":"` + strings.Repeat("context ", 1024) + `"}]}`
	r, _ := http.NewRequest("POST", "https://api.anthropic.com/v1/messages", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer fixture")
	response := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("stream"))}
	called := 0
	transport := claudeCompressionTransport{next: roundTripFunc(func(wire *http.Request) (*http.Response, error) {
		called++
		if wire.Header.Get("Content-Encoding") != "gzip" || wire.Header.Get("Authorization") != "Bearer fixture" || wire.ContentLength >= r.ContentLength {
			t.Fatal("upstream headers or compression were lost")
		}
		for i := range 2 {
			reader := wire.Body
			if i > 0 {
				reader, _ = wire.GetBody()
			}
			decoder, err := gzip.NewReader(reader)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := io.ReadAll(decoder)
			_ = decoder.Close()
			if err != nil || string(decoded) != body {
				t.Fatal("compressed request or retry changed", err)
			}
		}
		return response, nil
	})}
	got, err := transport.RoundTrip(r)
	if err != nil || got != response || called != 1 || r.Header.Get("Content-Encoding") != "" {
		t.Fatal("selected transport or original request changed", err)
	}
}

func TestCompressedInputRejectsInvalidBodies(t *testing.T) {
	for _, test := range []struct {
		encoding string
		body     []byte
		want     int
	}{
		{"gzip", []byte("not gzip"), 400},
		{"zstd", []byte("not zstd"), 400},
		{"br", []byte("unknown encoding"), 415},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", bytes.NewReader(test.body))
		c.Request.Header.Set("Content-Encoding", test.encoding)
		_, status, err := readProviderBody(c, maxProviderBodyBytes)
		if status != test.want || err == nil {
			t.Fatalf("%s: %d, %v", test.encoding, status, err)
		}
	}
}

// The limit holds for the wire bytes and for the decoded body. A single
// segment zstd frame declares its size, and the decoder refuses one over the
// limit before decoding it.
func TestProviderBodyLimit(t *testing.T) {
	const limit = 9 << 20
	zstdEncoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithSingleSegment(true))
	if err != nil {
		t.Fatal(err)
	}
	defer zstdEncoder.Close()
	for _, encoding := range []string{"identity", "gzip", "zstd"} {
		for _, size := range []int{limit, limit + 1} {
			wire := bytes.Repeat([]byte{'x'}, size)
			switch encoding {
			case "gzip":
				var compressed bytes.Buffer
				encoder := gzip.NewWriter(&compressed)
				_, _ = encoder.Write(wire)
				_ = encoder.Close()
				wire = compressed.Bytes()
			case "zstd":
				wire = zstdEncoder.EncodeAll(wire, nil)
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/", bytes.NewReader(wire))
			c.Request.Header.Set("Content-Encoding", encoding)
			body, status, err := readProviderBody(c, limit)
			if size > limit && (status != 413 || err == nil) {
				t.Fatalf("%s body over the limit: %d, %v", encoding, status, err)
			}
			if size == limit && (err != nil || len(body) != size) {
				t.Fatalf("%s body at the limit: %d, %v", encoding, status, err)
			}
		}
	}
}

// unreadBody fails the test if the server reads a request it should refuse first.
type unreadBody struct{ t *testing.T }

func (b unreadBody) Read([]byte) (int, error) {
	b.t.Error("read the body of a request with an unknown key")
	return 0, io.EOF
}

func TestKeyRequestSizeLimit(t *testing.T) {
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(`{"model":"fixture-model"}`))
	}))
	defer upstream.Close()
	store, err := NewStore(t.TempDir(), "size-limit-test-dashboard-key")
	if err != nil {
		t.Fatal(err)
	}
	codex := Connection{ID: "codex", Provider: "codex", Enabled: true}
	if err := store.change(func(d *diskState) error {
		d.Connections["custom"] = Connection{ID: "custom", Provider: "custom", Enabled: true, BaseURL: upstream.URL, WireAPI: customWireResponses, Models: []string{"fixture-model"}, SupportsNonStreaming: true, CustomAccounts: []CustomAccount{{ID: "upstream", Enabled: true, APIKey: "upstream-test-key"}}}
		d.Connections["codex"] = codex
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{store: store, core: core.NewManager(store, nil, nil)}
	gin.SetMode(gin.TestMode)
	call := func(method, path, token string, body io.Reader) (int, string) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(method, path, body)
		c.Request.Header.Set("Authorization", "Bearer "+token)
		if strings.HasPrefix(path, "/api/") {
			a.dashboard(c)
		} else {
			a.provider(c)
		}
		return w.Code, w.Body.String()
	}
	status, response := call("POST", "/api/keys", store.Admin, strings.NewReader(`{"name":"Limited","dailyLimit":10,"maxRequestBodyMiB":1,"grants":[{"connectionId":"custom"},{"connectionId":"codex"}]}`))
	var created struct {
		Key   Key
		Token string
	}
	if status != 201 || json.Unmarshal([]byte(response), &created) != nil {
		t.Fatalf("create key: %d %s", status, response)
	}
	edit := func(patch string, want int) {
		t.Helper()
		if status, response := call("PATCH", "/api/keys/"+created.Key.ID, store.Admin, strings.NewReader(patch)); status != want {
			t.Fatalf("PATCH %s = %d %s", patch, status, response)
		}
	}
	// A turn on an open Codex WebSocket is sized against the key as it is now.
	access := &websocketAccess{app: a}
	ctx := context.WithValue(context.Background(), websocketPolicyKey{}, websocketPolicy{connection: codex, grant: Grant{ConnectionID: "codex"}})
	turn := func() int {
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"model":"fixture-model"}`+strings.Repeat(" ", 1<<20)))
		r.Header.Set("Authorization", "Bearer "+created.Token)
		if _, denied := access.Authenticate(ctx, r); denied != nil {
			return denied.StatusCode
		}
		return 200
	}
	oversized := `{"model":"fixture-model","input":"` + strings.Repeat("x", 1<<20) + `"}`
	used := func() int { return store.read().Usage[usageID(created.Key.ID)] }

	for _, invalid := range []string{"0", "1025", "1.5"} {
		edit(`{"maxRequestBodyMiB":`+invalid+`}`, 400)
	}
	// Leaving the field out of an edit keeps the limit.
	edit(`{"name":"Renamed"}`, 200)
	// Over the limit: refused before the upstream or the daily cap sees it.
	status, response = call("POST", "/providers/custom/custom/v1/responses", created.Token, strings.NewReader(oversized))
	if status != 413 || !strings.Contains(response, "1 MiB") || turn() != 413 || upstreamCalls != 0 || used() != 0 {
		t.Fatalf("oversized request: %d %s, %d upstream calls, %d of the daily cap used", status, response, upstreamCalls, used())
	}
	if status, _ := call("POST", "/providers/custom/custom/v1/responses", "unknown-test-key", unreadBody{t}); status != 401 {
		t.Fatalf("unknown key: %d", status)
	}
	// Null goes back to the default, which fits the same request.
	edit(`{"maxRequestBodyMiB":null}`, 200)
	status, response = call("POST", "/providers/custom/custom/v1/responses", created.Token, strings.NewReader(oversized))
	if status != 200 || turn() != 200 || upstreamCalls != 1 || used() != 2 {
		t.Fatalf("request under the default limit: %d %s, %d upstream calls, %d of the daily cap used", status, response, upstreamCalls, used())
	}
}
