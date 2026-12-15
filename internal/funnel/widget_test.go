package funnel

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWidgetCapabilityLifecycle(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("widget contacted upstream") }))
	endpoint := "/api/keys/one/widget-token"
	issue := func() string {
		t.Helper()
		response := keyRouteCall(app, "POST", endpoint, app.store.Admin, "")
		var value struct {
			Path string `json:"path"`
		}
		if response.Code != 201 || json.Unmarshal(response.Body.Bytes(), &value) != nil {
			t.Fatalf("issue: %d %s", response.Code, response.Body)
		}
		if !strings.HasPrefix(value.Path, "/widget/one#sw-") {
			t.Fatal(value.Path)
		}
		return strings.Split(value.Path, "#")[1]
	}
	for _, secret := range []string{"", "client-one"} {
		if response := keyRouteCall(app, "POST", endpoint, secret, ""); response.Code != 401 {
			t.Fatalf("unauthorized issue: %d", response.Code)
		}
	}
	request := httptest.NewRequest("POST", endpoint, nil)
	request.Header.Set("Authorization", "Bearer "+app.store.Admin)
	request.Header.Set("Origin", "https://attacker.example")
	if response := keyRouteRequest(app, request); response.Code != 403 {
		t.Fatalf("cross-origin issue: %d %s", response.Code, response.Body)
	}
	secret := issue()
	snapshot := app.store.read()
	key := snapshot.Keys["one"]
	if key.WidgetHash != digest(secret) || key.public().WidgetHash != "" || !key.public().HasWidget {
		t.Fatal("capability was not hashed or redacted")
	}
	reopened, err := NewStore(app.store.dir, app.store.Admin)
	if err != nil || reopened.read().Keys["one"].WidgetHash != digest(secret) {
		t.Fatal("capability lost on restart", err)
	}
	for _, credential := range []string{"", "client-one", app.store.Admin, "sw-" + strings.Repeat("0", 64)} {
		if response := keyRouteCall(app, "GET", "/widget/one/data", credential, ""); response.Code != 401 {
			t.Fatalf("wrong credential: %d", response.Code)
		}
	}
	response := keyRouteCall(app, "GET", "/widget/one/data", secret, "")
	if response.Code != 200 || response.Header().Get("Referrer-Policy") != "no-referrer" || !strings.Contains(response.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("read: %d %s %v", response.Code, response.Body, response.Header())
	}
	for _, sensitive := range []string{secret, key.Hash, key.WidgetHash, "upstream-", "accountIds", "connectionId"} {
		if strings.Contains(response.Body.String(), sensitive) {
			t.Fatalf("leaked %q", sensitive)
		}
	}
	if !reflect.DeepEqual(snapshot, app.store.read()) {
		t.Fatal("widget read mutated state")
	}
	for _, path := range []string{"/widget/two/data", "/keys/one/v1/models", "/keys/one/hub/v1/usage", endpoint} {
		method := "GET"
		if path == endpoint {
			method = "POST"
		}
		if response := keyRouteCall(app, method, path, secret, ""); response.Code != 401 {
			t.Fatalf("capability escaped scope: %s %d", path, response.Code)
		}
	}
	if response := keyRouteCall(app, "POST", "/widget/one/data", secret, ""); response.Code != 405 || response.Header().Get("Allow") != "GET" {
		t.Fatal("data endpoint not read-only", response.Code)
	}
	replacement := issue()
	if response := keyRouteCall(app, "GET", "/widget/one/data", secret, ""); response.Code != 401 {
		t.Fatal("old capability still works")
	}
	if response := keyRouteCall(app, "GET", "/widget/one/data", replacement, ""); response.Code != 200 {
		t.Fatal("replacement failed", response.Code)
	}
	if response := keyRouteCall(app, "DELETE", endpoint, app.store.Admin, ""); response.Code != 200 {
		t.Fatal("revoke failed")
	}
	if response := keyRouteCall(app, "GET", "/widget/one/data", replacement, ""); response.Code != 401 {
		t.Fatal("revoked capability still works")
	}
}

func TestWidgetKeyStateAndQuotaIsolation(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("widget contacted upstream") }))
	secret := "sw-" + strings.Repeat("a", 64)
	at := now()
	limit := int64(1000)
	if err := app.store.change(func(d *diskState) error {
		key := d.Keys["one"]
		key.Enabled = false
		key.WidgetHash = digest(secret)
		key.WeeklyTokenLimit = &limit
		d.Keys[key.ID] = key
		d.Requests = []RequestLog{{At: at.Add(-time.Minute), KeyID: "two", Model: "private-model", Status: 200}, {At: at.Add(-30 * time.Second), KeyID: "one", Model: "visible-model", Status: 200, DurationMs: 1000, TTFTMs: 200, Tokens: &Tokens{Total: 100, Output: 40}}, {At: at.Add(-20 * time.Second), KeyID: "one", Model: "unknown", Status: 200, UsageMissing: true, Tokens: &Tokens{Total: 9999}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	response := keyRouteCall(app, "GET", "/widget/one/data", secret, "")
	if response.Code != 200 {
		t.Fatal("paused key widget inaccessible", response.Code)
	}
	var data widgetSnapshot
	if err := json.Unmarshal(response.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if data.Enabled || len(data.Recent) != 2 || strings.Contains(response.Body.String(), "private-model") || data.Recent[0].Tokens != nil || data.OutputTokensPerSecond == nil || *data.OutputTokensPerSecond != 50 {
		t.Fatal(response.Body.String())
	}
	if len(data.Quotas) != 1 || data.Quotas[0].ID != "weekly_token_limit" || data.TokensPerSecond10m != 100.0/600 {
		t.Fatal(response.Body.String())
	}
	for _, archived := range []bool{false, true} {
		if err := app.store.change(func(d *diskState) error {
			key := d.Keys["one"]
			past := at.Add(-time.Hour)
			if archived {
				key.ExpiresAt = nil
				key.ArchivedAt = &past
			} else {
				key.ExpiresAt = &past
			}
			d.Keys[key.ID] = key
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if response := keyRouteCall(app, "GET", "/widget/one/data", secret, ""); response.Code != 401 {
			t.Fatal("expired/archived widget accessible")
		}
		if response := keyRouteCall(app, "POST", "/api/keys/one/widget-token", app.store.Admin, ""); response.Code != 400 {
			t.Fatal("issued expired/archived widget", response.Code)
		}
	}
}

func TestWidgetArchiveClearsCapability(t *testing.T) {
	app := keyRouteFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("widget contacted upstream") }))
	secret := "sw-" + strings.Repeat("b", 64)
	if err := app.store.change(func(d *diskState) error {
		key := d.Keys["one"]
		key.WidgetHash = digest(secret)
		d.Keys[key.ID] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"archived":true}`, `{"archived":false}`} {
		response := keyRouteCall(app, "PATCH", "/api/keys/one", app.store.Admin, body)
		if response.Code != 200 {
			t.Fatal(response.Code, response.Body.String())
		}
		if app.store.read().Keys["one"].WidgetHash != "" {
			t.Fatal("archived capability survived")
		}
		if response := keyRouteCall(app, "GET", "/widget/one/data", secret, ""); response.Code != 401 {
			t.Fatal("archived capability resurrected")
		}
	}
}

func TestWidgetRatesAndUnknownBudget(t *testing.T) {
	at := time.Date(2026, 12, 15, 1, 0, 17, 0, time.UTC)
	limit := int64(1000)
	key := Key{ID: "one", Enabled: true, WeeklyTokenLimit: &limit}
	d := diskState{Requests: []RequestLog{
		{At: at.Add(-299 * time.Second), KeyID: key.ID, Status: 200, Tokens: &Tokens{Total: 60, Output: 20}, DurationMs: 1000},
		{At: at.Add(-time.Second), KeyID: key.ID, Status: 200, Tokens: &Tokens{Total: 90, Output: 30}, DurationMs: 1000},
		{At: at.Add(-10 * time.Second), KeyID: key.ID, Status: 500, Tokens: &Tokens{Total: 9999}},
		{At: at.Add(-10 * time.Second), KeyID: key.ID, Status: 200, UsageMissing: true, Tokens: &Tokens{Total: 9999}},
	}}
	data := widgetUsage(d, key, at)
	if data.OutputTokensPerSecond != nil {
		t.Fatal("invented output timing")
	}
	if data.TokensPerSecond != 0.5 || data.Series[0].TokensPerSecond != 2 || data.Series[9].TokensPerSecond != 3 {
		t.Fatalf("lost chart boundary samples: %+v", data)
	}
	var sum float64
	for _, point := range data.Series {
		sum += point.TokensPerSecond * 30
	}
	if math.Abs(sum-data.TokensPerSecond*300) > 0.0001 {
		t.Fatal("chart does not match rate", sum)
	}
	d.KeyBudgetReservations = map[string]KeyBudgetReservation{"unknown": {KeyID: key.ID, Day: at.Format(time.DateOnly), Month: at.Format("2006-01"), At: at, UnboundedTokens: true, Unknown: true, TrackTokens: true}}
	data = widgetUsage(d, key, at)
	if len(data.Quotas) != 1 || !data.Quotas[0].Unresolved || data.Quotas[0].Remaining != nil || data.Quotas[0].Reached {
		t.Fatalf("unknown usage became a balance: %+v", data.Quotas)
	}
}

func TestWidgetHistoryExcludesOtherKeysAndPrivateMetadata(t *testing.T) {
	d := diskState{KeyDaily: map[string]DailyUsage{
		"private-map-key": {Day: "2026-12-15", KeyID: "one", ConnectionID: "private-connection", Provider: "custom", UsageTotals: UsageTotals{Tokens: Tokens{Total: 10000}, Cost: Cost{Max: 99, Estimated: true, Note: "private-note"}, Confirmed: &UsageTotals{Tokens: Tokens{Total: 25}, Cost: Cost{Max: 0.5, Priced: true, Note: "private-note", Model: "private-model"}, Requests: 1}}},
		"other":           {Day: "2026-12-15", KeyID: "two", Provider: "custom", UsageTotals: UsageTotals{Tokens: Tokens{Total: 9999}}},
	}}
	data := widgetUsage(d, Key{ID: "one"}, now())
	if len(data.Daily) != 1 || data.Daily[0].Tokens.Total != 25 || data.Daily[0].Cost.Max != 0.5 || data.Daily[0].KeyID != "" || data.Daily[0].ConnectionID != "" || len(data.Hourly) != 0 {
		t.Fatalf("wrong widget history: %+v", data)
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private-", "connectionId", "keyId", "9999"} {
		if strings.Contains(string(encoded), private) {
			t.Fatal("history leaked metadata", string(encoded))
		}
	}
}
