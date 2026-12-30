package funnel

import (
	"context"
	"testing"
	"time"

	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexQuotaRecovery(t *testing.T) {
	ctx := context.Background()
	store, err := NewStore(t.TempDir(), "test-dashboard-key")
	if err != nil {
		t.Fatal(err)
	}
	m := core.NewManager(store, nil, nil)
	auth, err := m.Register(ctx, &core.Auth{ID: "quota-recovery", Provider: "codex", Metadata: map[string]any{"account_id": "test"}})
	if err != nil {
		t.Fatal(err)
	}
	x := &captureExecutor{creditUsage: map[string]string{}}
	m.RegisterExecutor(x)
	app := &App{store: store, core: m}
	conn := Connection{ID: "codex", Provider: "codex", Enabled: true}
	refresh := func(body string) {
		x.creditUsage[auth.ID] = body
		current, _ := m.GetByID(auth.ID)
		app.refreshAccount(ctx, conn, current)
	}
	const exhausted = `{"rate_limit":{"primary_window":{"limit_window_seconds":604800,"used_percent":100}}}`
	const restored = `{"rate_limit":{"primary_window":{"limit_window_seconds":604800,"used_percent":0}}}`
	const model = "gpt-6.3-astra"
	limit := func() {
		wait := 6 * 24 * time.Hour
		m.MarkResult(ctx, core.Result{AuthID: auth.ID, Provider: "codex", Model: model, CredentialScope: true, RetryAfter: &wait, Error: &core.Error{HTTPStatus: 429, Message: "usage_limit_reached"}})
	}
	check := func(want bool) {
		t.Helper()
		current, _ := m.GetByID(auth.ID)
		state := current.ModelStates[model]
		if current.Unavailable != want || current.Quota.Exceeded != want || (state != nil && state.Unavailable) != want {
			t.Fatalf("expected cooldown %v, got unavailable=%v quota=%v model=%v", want, current.Unavailable, current.Quota.Exceeded, state)
		}
	}
	refresh(exhausted)
	limit()
	check(true)
	refresh(exhausted)
	check(true)
	refresh("invalid JSON")
	check(true)
	refresh(restored)
	check(false)
	// Another 429 must survive a repeated positive usage response.
	limit()
	refresh(restored)
	check(true)
}

func TestCodexQuotaRecoveryWindows(t *testing.T) {
	empty := window("7d", 0, time.Hour)
	full := window("7d", 100, time.Hour)
	other := window("5h", 0, time.Hour)
	for _, tc := range []struct {
		name          string
		before, after []Quota
		want          bool
	}{
		{"partial recovery", []Quota{empty}, []Quota{window("7d", 20, time.Hour)}, true},
		{"no baseline", nil, []Quota{full}, false},
		{"still exhausted", []Quota{empty}, []Quota{full, other}, false},
		{"missing exhausted window", []Quota{empty, other}, []Quota{full}, false},
		{"unrelated reset", []Quota{window("Code review 7d", 0, time.Hour)}, []Quota{window("Code review 7d", 100, time.Hour), full}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if codexQuotaRecovered(tc.before, tc.after) != tc.want {
				t.Fatalf("expected recovery %v", tc.want)
			}
		})
	}
}
