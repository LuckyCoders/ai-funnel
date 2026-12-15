package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ai-funnel/internal/funnel"

	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestHTTPUsageReachesItsKey(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`))
	}))
	defer upstream.Close()
	store, err := funnel.NewStore(t.TempDir(), "http-usage-test-admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Save(context.Background(), &core.Auth{ID: "account", Provider: "claude", Status: core.StatusActive, Attributes: map[string]string{"api_key": "fixture-claude-key", "base_url": upstream.URL}, Metadata: map[string]any{"type": "claude"}, LastRefreshedAt: time.Now(), NextRefreshAfter: time.Now().Add(24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	root := "http://" + listener.Addr().String()
	listener.Close()
	_, svc, err := funnel.NewRuntime(store, "127.0.0.1", listener.Addr().(*net.TCPAddr).Port, "", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	defer func() { cancel(); <-done }()
	client := &http.Client{Timeout: 5 * time.Second}
	call := func(method, path, token, body string) (int, string) {
		r, _ := http.NewRequest(method, root+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		response, err := client.Do(r)
		if err != nil {
			return 0, err.Error()
		}
		defer response.Body.Close()
		b, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(b)
	}
	var created struct {
		Token string
		Key   struct{ ID string }
	}
	status, body := 0, ""
	for deadline := time.Now().Add(10 * time.Second); status != 200 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if created.Token == "" {
			call("POST", "/api/connections", store.Admin, `{"provider":"claude","name":"Claude"}`)
			_, body = call("POST", "/api/keys", store.Admin, `{"name":"Device","weeklyCostLimitUSD":200,"weeklyTokenLimit":100000,"grants":[{"connectionId":"claude","accountIds":null,"models":null}]}`)
			_ = json.Unmarshal([]byte(body), &created)
			continue
		}
		status, body = call("POST", "/providers/claude/claude/v1/messages", created.Token, `{"model":"claude-haiku-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	}
	if status != 200 {
		t.Fatalf("message request: %d %s", status, body)
	}
	var log struct {
		Items []struct {
			KeyName string
			Tokens  *struct{ Total int }
			Cost    *struct{ Priced bool }
		}
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		_, body = call("GET", "/api/requests", store.Admin, "")
		_ = json.Unmarshal([]byte(body), &log)
		for _, r := range log.Items {
			if r.KeyName == "Device" && r.Tokens != nil && r.Tokens.Total == 15 && r.Cost != nil && r.Cost.Priced {
				var usage struct {
					Budgets struct {
						Week struct {
							Used, Reserved, Unknown struct{ Tokens, CostMicros int64 }
						}
					}
					Daily   map[string]struct{ Tokens struct{ Total int64 } }
					Pending []json.RawMessage
				}
				status, snapshot := call("GET", "/api/keys/"+created.Key.ID+"/usage", store.Admin, "")
				if status != 200 || json.Unmarshal([]byte(snapshot), &usage) != nil {
					continue
				}
				var tokens int64
				for _, row := range usage.Daily {
					tokens += row.Tokens.Total
				}
				week := usage.Budgets.Week
				if tokens == 15 && week.Used.Tokens == 15 && week.Used.CostMicros > 0 && week.Reserved.Tokens == 0 && week.Reserved.CostMicros == 0 && week.Unknown.Tokens == 0 && len(usage.Pending) == 0 {
					return
				}
			}
		}
	}
	t.Fatalf("the request's usage never reached its key: %s", body)
}
