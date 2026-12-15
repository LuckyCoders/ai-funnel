package funnel

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func TestKeyBudgetErrorsShareHTTPAndWebsocketContract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	_, toolError := boundBudgetRequest([]byte(`{"tools":[{"type":"function"},{"type":"web_search"}]}`), "/v1/responses")
	_, outputError := boundBudgetRequest([]byte(`{"max_output_tokens":0}`), "/v1/responses")
	_, historyError := boundBudgetRequest([]byte(`{"previous_response_id":"response-old"}`), "/v1/responses")
	_, jsonError := boundBudgetRequest([]byte(`null`), "/v1/responses")
	for _, fixture := range []struct {
		name   string
		err    error
		status int
		kind   string
		code   string
		param  any
	}{
		{"hosted tool", toolError, 400, "invalid_request_error", "unsupported_parameter", "tools[1].type"},
		{"output limit", outputError, 400, "invalid_request_error", "invalid_value", "max_output_tokens"},
		{"history", historyError, 400, "invalid_request_error", "unsupported_parameter", "previous_response_id"},
		{"JSON", jsonError, 400, "invalid_request_error", "invalid_json", nil},
		{"unresolved", &keyBudgetUnresolved{Limits: []string{"weekly_cost_limit"}}, 429, "usage_limit_reached", "spend_limit_reached", nil},
		{"unpriced", fmt.Errorf("%w: missing model", errKeyBudgetUnpriced), 422, "invalid_request_error", "model_price_unavailable", "model"},
		{"exceeded", &keyBudgetExceeded{Limits: []keyBudgetBlock{{Code: "weekly_cost_limit", ResetsAt: now().Add(time.Hour)}}}, 429, "usage_limit_reached", "spend_limit_reached", nil},
		{"internal", errors.New("private store error"), 500, "server_error", "internal_error", nil},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			if fixture.err == nil {
				t.Fatal("missing error fixture")
			}
			recorder := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(recorder)
			context.Request = httptest.NewRequest("POST", "/v1/responses", nil)
			failKeyBudget(context, fixture.err)
			var response struct {
				Error map[string]any `json:"error"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != fixture.status || keyBudgetErrorStatus(fixture.err) != fixture.status {
				t.Fatalf("HTTP status = %d, body = %s", recorder.Code, recorder.Body)
			}
			for field, expected := range map[string]any{"type": fixture.kind, "code": fixture.code, "param": fixture.param} {
				actual, exists := response.Error[field]
				if !exists || actual != expected {
					t.Fatalf("error.%s = %v, want %v: %s", field, actual, expected, recorder.Body)
				}
			}
			if (recorder.Header().Get("Retry-After") != "") != (fixture.name == "exceeded" || fixture.name == "unresolved") {
				t.Fatal("unexpected retry header", recorder.Header())
			}
			if fixture.name == "internal" && strings.Contains(recorder.Body.String(), "private store error") {
				t.Fatal("internal error leaked")
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				connection, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer connection.Close()
				_ = websocketBudgetError(connection, fixture.err)
			}))
			defer server.Close()
			connection, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close()
			_ = connection.SetReadDeadline(time.Now().Add(5 * time.Second))
			var event struct {
				Type   string         `json:"type"`
				Status int            `json:"status"`
				Error  map[string]any `json:"error"`
			}
			if err := connection.ReadJSON(&event); err != nil {
				t.Fatal(err)
			}
			delete(event.Error, "resets_in_seconds")
			delete(response.Error, "resets_in_seconds")
			if event.Type != "error" || event.Status != fixture.status || !reflect.DeepEqual(event.Error, response.Error) {
				t.Fatalf("WS event differs from HTTP: %+v; HTTP: %s", event, recorder.Body)
			}
		})
	}
}

func TestNewWeeklyCostBudgetBlocksFiveUnresolvedPriorRequests(t *testing.T) {
	store, err := NewStore(t.TempDir(), "weekly-unknown-admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.change(func(d *diskState) error {
		d.Keys["key"] = Key{ID: "key", Enabled: true}
		for index := 0; index < 5; index++ {
			id := fmt.Sprintf("failed-%d", index)
			admission := ensureBudgetAdmission(d, id, "key", now())
			admission.Dispatched = true
			d.KeyBudgetAdmissions[id] = admission
			finishKeyBudget(d, id)
		}
		limit := 200.0
		key := d.Keys["key"]
		key.WeeklyCostLimitUSD = &limit
		d.Keys[key.ID] = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = reserveKeyBudget(store, "key", "next-request", "codex", "gpt-6.1-sol", "/v1/responses", []byte(`{"model":"gpt-6.1-sol","input":"hello"}`))
	var unresolved *keyBudgetUnresolved
	if !errors.As(err, &unresolved) || !reflect.DeepEqual(unresolved.Limits, []string{"weekly_cost_limit"}) {
		t.Fatalf("expected unknown weekly balance, got %v", err)
	}
	if len(store.read().KeyBudgetReservations) != 5 {
		t.Fatal("a rejected generation altered previous unresolved requests")
	}
	used, _, _ := weeklyBudgetUsage(store.read(), "key", now())
	if used.CostMicros != 0 {
		t.Fatal("unknown usage was presented as confirmed spending", used)
	}
}
