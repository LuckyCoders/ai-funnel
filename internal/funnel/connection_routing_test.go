package funnel

import (
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConnectorConcurrencyIsAtomicAndSharedWithDirectURLs(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"model":"common","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
	}))
	limit := 1
	conn := app.store.read().Connections["alpha"]
	conn.ConnectorRouting.MaxConcurrentRequests = &limit
	if err := app.store.change(func(d *diskState) error { d.Connections[conn.ID] = conn; return nil }); err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	var admitted atomic.Int32
	var release func()
	for i := 0; i < 50; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if done, ok := app.beginConnection(conn); ok {
				release = done
				admitted.Add(1)
			}
		}()
	}
	wait.Wait()
	if admitted.Load() != 1 {
		t.Fatalf("concurrent admissions = %d", admitted.Load())
	}
	response := keyRouteCall(app, "POST", "/providers/custom/alpha/v1/responses", "client-one", `{"model":"common"}`)
	if response.Code != 429 || response.Header().Get("Retry-After") == "" {
		t.Fatalf("direct URL bypassed concurrency: %d %s", response.Code, response.Body)
	}
	response = keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`)
	if response.Code != 200 {
		t.Fatalf("key URL did not choose free beta: %d %s", response.Code, response.Body)
	}
	if got := app.store.read().Usage[usageID("one")]; got != 1 {
		t.Fatalf("concurrency rejection used a daily request: %d", got)
	}
	release()
	if _, ok := app.beginConnection(conn); !ok {
		t.Fatal("released concurrency slot remained busy")
	}
}

func TestConnectorWeightsUseActiveLoadAndPersistSettings(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	response := keyRouteCall(app, "PATCH", "/api/connections/alpha/routing", app.store.Admin, `{"weight":4,"maxConcurrentRequests":3}`)
	if response.Code != 200 {
		t.Fatalf("save routing: %d %s", response.Code, response.Body)
	}
	alpha, beta := app.store.read().Connections["alpha"], app.store.read().Connections["beta"]
	app.routeLoads = map[string]int{"alpha": 2, "beta": 1}
	picked, ok := app.pickKeyConnection([]keyCandidate{{connection: alpha}, {connection: beta}})
	if !ok || picked.ID != "alpha" {
		t.Fatal("weighted load did not prefer 2/4 over 1/1")
	}
	app.endConnection(picked.ID)
	restarted, err := NewStore(app.store.dir, app.store.Admin)
	if err != nil {
		t.Fatal(err)
	}
	if got := restarted.read().Connections["alpha"].ConnectorRouting; got.Weight != 4 || got.MaxConcurrentRequests == nil || *got.MaxConcurrentRequests != 3 {
		t.Fatalf("lost routing: %+v", got)
	}
	for _, body := range []string{`{"weight":0}`, `{"weight":1001}`, `{"maxConcurrentRequests":0}`, `{"maxConcurrentRequests":1.5}`} {
		if response := keyRouteCall(app, "PATCH", "/api/connections/alpha/routing", app.store.Admin, body); response.Code != 400 {
			t.Fatalf("invalid routing accepted: %s", body)
		}
	}
	if response := keyRouteCall(app, "PATCH", "/api/connections/alpha/routing", app.store.Admin, `{"maxConcurrentRequests":null}`); response.Code != 200 {
		t.Fatal("could not clear concurrent limit")
	}
	if app.store.read().Connections["alpha"].ConnectorRouting.Weight != 4 {
		t.Fatal("omitted weight was reset")
	}
}

func TestConnectorCooldownDoesNotRetrySentRequestsOrHideDiscovery(t *testing.T) {
	var calls atomic.Int32
	app := keyRouteFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer upstream-alpha" {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(429)
			_, _ = w.Write([]byte(`{"error":"busy"}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"common","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
	}))
	first := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`)
	if first.Code != 429 || calls.Load() != 1 {
		t.Fatalf("sent request was retried: %d, %d calls", first.Code, calls.Load())
	}
	second := keyRouteCall(app, "POST", "/keys/one/v1/responses", "client-one", `{"model":"common"}`)
	if second.Code != 200 || calls.Load() != 2 {
		t.Fatal("next request did not avoid cooling alpha")
	}
	direct := keyRouteCall(app, "POST", "/providers/custom/alpha/v1/responses", "client-one", `{"model":"common"}`)
	if direct.Code != 429 || direct.Header().Get("Retry-After") == "" || calls.Load() != 2 {
		t.Fatalf("direct URL ignored cooldown: %d %s", direct.Code, direct.Body)
	}
	discovery := keyRouteCall(app, "GET", "/keys/one/v1/models", "client-one", "")
	if discovery.Code != 200 || !strings.Contains(discovery.Body.String(), `"alpha"`) {
		t.Fatal("cooldown removed permitted models from discovery")
	}
	if keyRouteCall(app, "POST", "/providers/custom/alpha/v1/responses", "client-one", `{"model":"alpha"}`).Code != 429 || calls.Load() != 3 {
		t.Fatal("common-model cooldown blocked a different model before dispatch")
	}
	conn := app.store.read().Connections["alpha"]
	app.routeMu.Lock()
	health := app.routeCooldowns[routeHealthKey{"alpha", "alpha-account", "common"}]
	health.Until = now().Add(-time.Second)
	app.routeCooldowns[routeHealthKey{"alpha", "alpha-account", "common"}] = health
	app.routeMu.Unlock()
	if app.pickCustomRoute(conn, nil, "common", true) == nil {
		t.Fatal("expired cooldown did not admit a probe")
	}
	if app.pickCustomRoute(conn, nil, "common", true) != nil {
		t.Fatal("cooldown admitted parallel probes")
	}
	app.noteRouteResult("alpha", "alpha-account", "common", 200, "")
	if app.pickCustomRoute(conn, nil, "common", true) == nil {
		t.Fatal("successful probe did not restore route")
	}
}

func TestRetryAfterDatesAndClientErrors(t *testing.T) {
	at := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	if !retryTime("120", at).Equal(at.Add(2*time.Minute)) || !retryTime(at.Add(time.Hour).Format(http.TimeFormat), at).Equal(at.Add(time.Hour)) {
		t.Fatal("Retry-After parsing")
	}
	app := &App{}
	for _, status := range []int{400, 404, 422, 499} {
		app.noteRouteResult("conn", "account", "model", status, "120")
	}
	if len(app.routeCooldowns) != 0 {
		t.Fatal("client payload errors poisoned connector health")
	}
}
