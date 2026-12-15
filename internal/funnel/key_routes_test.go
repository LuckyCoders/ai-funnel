package funnel

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func keyRouteFixture(test *testing.T, handler http.Handler) *App {
	test.Helper()
	gin.SetMode(gin.TestMode)
	upstream := httptest.NewServer(handler)
	test.Cleanup(upstream.Close)
	store, err := NewStore(test.TempDir(), "key-route-dashboard-secret")
	if err != nil {
		test.Fatal(err)
	}
	err = store.change(func(state *diskState) error {
		for _, id := range []string{"alpha", "beta"} {
			state.Connections[id] = Connection{
				ID: id, Name: id, Provider: "custom", Enabled: true, BaseURL: upstream.URL + "/v1",
				WireAPI: customWireResponses, Models: []string{id, "common"}, SupportsStreaming: true, SupportsNonStreaming: true,
				CustomAccounts: []CustomAccount{{ID: id + "-account", Name: id, APIKey: "upstream-" + id, Enabled: true}},
			}
		}
		for _, id := range []string{"one", "two"} {
			state.Keys[id] = Key{ID: id, Name: id, Enabled: true, Hash: digest("client-" + id),
				Grants: []Grant{{ConnectionID: "alpha"}, {ConnectionID: "beta"}}}
		}
		return nil
	})
	if err != nil {
		test.Fatal(err)
	}
	return &App{store: store, core: core.NewManager(store, nil, nil)}
}

func keyRouteCall(app *App, method, path, secret, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+secret)
	return keyRouteRequest(app, request)
}

func keyRouteRequest(app *App, request *http.Request) *httptest.ResponseRecorder {
	writer := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(writer)
	ctx.Request = request
	app.middleware(ctx)
	return writer
}

func TestKeyBaseURLDiscoveryAndIsolation(test *testing.T) {
	app := keyRouteFixture(test, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		test.Error("discovery contacted upstream")
	}))
	assertModels := func(want []string) {
		test.Helper()
		response := keyRouteCall(app, "GET", "/keys/one/v1/models", "client-one", "")
		var catalog struct{ Data []struct{ ID string } }
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &catalog) != nil {
			test.Fatalf("discovery: %d %s", response.Code, response.Body)
		}
		got := []string{}
		for _, model := range catalog.Data {
			got = append(got, model.ID)
		}
		if !reflect.DeepEqual(got, want) {
			test.Fatalf("models: %v, want %v", got, want)
		}
	}
	assertModels([]string{"alpha", "beta", "common"})
	for _, request := range []struct{ path, secret string }{
		{"/keys/one/v1/models", "client-two"}, {"/keys/two/v1/models", "client-one"},
		{"/keys/missing/v1/models", "client-one"}, {"/keys/one/v1/models", app.store.Admin},
		{"/keys/one/v1/models", ""},
	} {
		if response := keyRouteCall(app, "GET", request.path, request.secret, ""); response.Code != 401 {
			test.Fatalf("wrong key authorized: %d %s", response.Code, response.Body)
		}
	}
	if err := app.store.change(func(state *diskState) error {
		key := state.Keys["one"]
		limit := 1
		key.DailyLimit = &limit
		key.Grants[0].Models = []string{"alpha"}
		key.Grants[1].AccountIDs = []string{}
		state.Keys[key.ID] = key
		state.Usage[usageID(key.ID)] = 1
		return nil
	}); err != nil {
		test.Fatal(err)
	}
	assertModels([]string{"alpha"})
	if key := app.store.read().Keys["one"]; key.LastUsedAt != nil || app.store.read().Usage[usageID(key.ID)] != 1 {
		test.Fatal("discovery consumed request allowance or touched last-used time")
	}
	for _, policy := range []string{"paused", "expired", "archived"} {
		if err := app.store.change(func(state *diskState) error {
			key := state.Keys["one"]
			key.Enabled, key.ExpiresAt, key.ArchivedAt = true, nil, nil
			expiredAt := now().Add(-time.Hour)
			switch policy {
			case "paused":
				key.Enabled = false
			case "expired":
				key.ExpiresAt = &expiredAt
			case "archived":
				key.ArchivedAt = &expiredAt
			}
			state.Keys[key.ID] = key
			return nil
		}); err != nil {
			test.Fatal(err)
		}
		if response := keyRouteCall(app, "GET", "/keys/one/v1/models", "client-one", ""); response.Code != 401 {
			test.Fatalf("inactive key: %d %s", response.Code, response.Body)
		}
	}
}

func TestKeyBaseURLDispatchAndBodyPolicy(test *testing.T) {
	var calls atomic.Int32
	app := keyRouteFixture(test, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls.Add(1)
		var payload struct{ Model string }
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			test.Error(err)
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(map[string]any{"model": payload.Model, "upstream": request.Header.Get("Authorization"), "usage": map[string]int{"input_tokens": 10, "output_tokens": 5, "total_tokens": 15}})
	}))
	for _, model := range []string{"alpha", "beta"} {
		response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"`+model+`"}`)
		if response.Code != 200 || !strings.Contains(response.Body.String(), "Bearer upstream-"+model) {
			test.Fatalf("dispatch %s: %d %s", model, response.Code, response.Body)
		}
	}
	for _, request := range []struct {
		path, body string
		status     int
	}{
		{"/keys/one/v1/chat/completions", `{"model":"common"}`, 503},
		{"/keys/one/v1/responses", `{"model":"COMMON"}`, 503},
		{"/keys/one/v1/responses", `{"model":"google/common"}`, 503},
		{"/keys/one/v1/responses", `{"model":"alpha","Model":"beta"}`, 400},
		{"/keys/one/v1/responses", `{"model":"alpha","stream":false,"Stream":true}`, 400},
		{"/keys/one/v1/responses", `{"model":"alpha","previous_response_id":"previous"}`, 409},
		{"/keys/one/v1/responses", `{"model":"alpha","previous_response_id":"previous","previous_response_id":null}`, 400},
		{"/keys/one/v1/responses", `{"model":"alpha","conversation":"conversation"}`, 409},
		{"/keys/one/v1/responses", `{"model":123}`, 400},
		{"/keys/one/v1/unknown", `{"model":"alpha"}`, 404},
	} {
		response := keyRouteCall(app, "POST", request.path, "client-one", request.body)
		if response.Code != request.status {
			test.Fatalf("%s: %d %s", request.body, response.Code, response.Body)
		}
	}
	if calls.Load() != 2 {
		test.Fatal("rejected request contacted upstream")
	}
	var compressed bytes.Buffer
	compressor := gzip.NewWriter(&compressed)
	_, _ = compressor.Write([]byte(`{"model":"alpha"}`))
	_ = compressor.Close()
	request := httptest.NewRequest("POST", "/keys/one/v1/responses", &compressed)
	request.Header.Set("Authorization", "Bearer client-one")
	request.Header.Set("Content-Encoding", "gzip")
	if response := keyRouteRequest(app, request); response.Code != 200 {
		test.Fatalf("gzip: %d %s", response.Code, response.Body)
	}
	if err := app.store.change(func(state *diskState) error {
		key := state.Keys["one"]
		limit := 1
		key.MaxRequestBodyMiB = &limit
		state.Keys[key.ID] = key
		return nil
	}); err != nil {
		test.Fatal(err)
	}
	response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"alpha","input":"`+strings.Repeat("x", 1<<20)+`"}`)
	if response.Code != 413 || calls.Load() != 3 {
		test.Fatalf("body limit: %d calls=%d", response.Code, calls.Load())
	}
	if app.store.read().Usage[usageID("one")] != 3 {
		test.Fatal("rejected requests consumed the daily cap")
	}
	for _, id := range []string{"alpha", "beta"} {
		var total int64
		for _, bucket := range app.store.read().ConnectionDaily {
			if bucket.ConnectionID == id {
				total += bucket.Tokens.Total
			}
		}
		want := int64(15)
		if id == "alpha" {
			want = 30
		}
		if total != want {
			test.Fatalf("connector %s tokens %d, want %d", id, total, want)
		}
	}
}

func TestKeyBaseURLConcurrentSharedLimit(test *testing.T) {
	var upstreamCalls atomic.Int32
	app := keyRouteFixture(test, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		upstreamCalls.Add(1)
		_, _ = io.WriteString(writer, `{"model":"common","usage":{"total_tokens":1}}`)
	}))
	if err := app.store.change(func(state *diskState) error {
		key := state.Keys["one"]
		limit := 7
		key.DailyLimit = &limit
		state.Keys[key.ID] = key
		return nil
	}); err != nil {
		test.Fatal(err)
	}
	var group sync.WaitGroup
	var successes atomic.Int32
	for index := 0; index < 20; index++ {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			path := "/keys/one/v1/responses"
			if index%2 == 0 {
				path = "/providers/custom/alpha/v1/responses"
			}
			response := keyRouteCall(app, "POST", path, "client-one", `{"model":"common"}`)
			if response.Code == 200 {
				successes.Add(1)
			} else if response.Code != 429 {
				test.Errorf("concurrent status %d: %s", response.Code, response.Body)
			}
		}(index)
	}
	group.Wait()
	if successes.Load() != 7 || upstreamCalls.Load() != 7 || app.store.read().Usage[usageID("one")] != 7 {
		test.Fatalf("shared cap: successes=%d upstream=%d", successes.Load(), upstreamCalls.Load())
	}
	if len(app.routeLoads) != 0 {
		test.Fatalf("leaked in-flight requests: %v", app.routeLoads)
	}
	if response := keyRouteCall(app, "GET", "/keys/one/v1/models", "client-one", ""); response.Code != 200 {
		test.Fatalf("capped discovery: %d", response.Code)
	}
}

func TestKeyBaseURLSharesDirectConnectionLoad(test *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	app := keyRouteFixture(test, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") == "Bearer upstream-alpha" {
			close(started)
			select {
			case <-release:
			case <-request.Context().Done():
			}
		}
		_, _ = io.WriteString(writer, `{"upstream":"`+request.Header.Get("Authorization")+`"}`)
	}))
	defer close(release)
	directDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		directDone <- keyRouteCall(app, "POST", "/providers/custom/alpha/v1/responses", "client-two", `{"model":"common"}`)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		test.Fatal("direct request did not start")
	}
	response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`)
	if response.Code != 200 || !strings.Contains(response.Body.String(), "upstream-beta") {
		test.Fatalf("load selection: %d %s", response.Code, response.Body)
	}
	release <- struct{}{}
	select {
	case response = <-directDone:
		if response.Code != 200 {
			test.Fatal(response.Code)
		}
	case <-time.After(5 * time.Second):
		test.Fatal("direct request did not finish")
	}
	if len(app.routeLoads) != 0 {
		test.Fatalf("load was not released: %v", app.routeLoads)
	}
}

func TestKeyBaseURLSurvivesRestart(test *testing.T) {
	app := keyRouteFixture(test, http.NotFoundHandler())
	want := app.store.read().Keys["one"].public().BaseURL
	if want != "/keys/one/v1" {
		test.Fatal(want)
	}
	store, err := NewStore(app.store.dir, app.store.Admin)
	if err != nil {
		test.Fatal(err)
	}
	app.store = store
	if got := store.read().Keys["one"].public().BaseURL; got != want {
		test.Fatalf("base URL changed: %s", got)
	}
	if response := keyRouteCall(app, "GET", want+"/models", "client-one", ""); response.Code != 200 {
		test.Fatalf("restart: %d %s", response.Code, response.Body)
	}
}

func TestKeyBaseURLImmediatelyReflectsConnectionAndGrantChanges(test *testing.T) {
	app := keyRouteFixture(test, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = io.WriteString(writer, `{"credential":"`+request.Header.Get("Authorization")+`"}`)
	}))
	if response := keyRouteCall(app, "POST", "/providers/custom/missing/v1/responses", "client-one", `{"model":"common"}`); response.Code != 404 || len(app.routeLast) != 0 {
		test.Fatal("unauthorized route polluted load tracking")
	}
	for _, available := range []string{"beta", "alpha"} {
		if err := app.store.change(func(state *diskState) error {
			for _, id := range []string{"alpha", "beta"} {
				connection := state.Connections[id]
				connection.Enabled = id == available
				state.Connections[id] = connection
			}
			return nil
		}); err != nil {
			test.Fatal(err)
		}
		response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`)
		if response.Code != 200 || !strings.Contains(response.Body.String(), "upstream-"+available) {
			test.Fatalf("connection change: %d %s", response.Code, response.Body)
		}
	}
	if err := app.store.change(func(state *diskState) error {
		key := state.Keys["one"]
		key.Grants = []Grant{{ConnectionID: "beta"}}
		state.Keys[key.ID] = key
		return nil
	}); err != nil {
		test.Fatal(err)
	}
	if response := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`); response.Code != 503 {
		test.Fatalf("revoked connector still used: %d %s", response.Code, response.Body)
	}
}
