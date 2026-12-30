package funnel

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/httptransport"
)

type Quota struct {
	Label     string     `json:"label"`
	Remaining *float64   `json:"remaining"`
	ResetsAt  *time.Time `json:"resetsAt"`
}
type Account struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Email        string        `json:"email"`
	Plan         string        `json:"plan"`
	PlanTier     string        `json:"planTier,omitempty"`
	Status       string        `json:"status"`
	Quotas       []Quota       `json:"quotas"`
	QuotaError   string        `json:"quotaError,omitempty"`
	ResetCredits *ResetCredits `json:"resetCredits,omitempty"`
	Billing      *Billing      `json:"billing,omitempty"`
}
type ResetCredits struct {
	Items      []ResetCredit `json:"items,omitempty"`
	CheckedAt  *time.Time    `json:"checkedAt,omitempty"`
	Error      string        `json:"error,omitempty"`
	Ineligible string        `json:"ineligible,omitempty"`
	Available  int           `json:"available"`
	Applicable *int          `json:"applicable"`
}
type Snapshot struct {
	Plan         string        `json:"plan,omitempty"`
	PlanTier     string        `json:"planTier,omitempty"`
	Quotas       []Quota       `json:"quotas"`
	At           time.Time     `json:"at"`
	Error        string        `json:"error"`
	ResetCredits *ResetCredits `json:"resetCredits,omitempty"`
	// Hub is the sanitized usage body served to per-key usage hubs.
	Hub json.RawMessage `json:"hub,omitempty"`
	// SignedOut records that the provider rejected the credentials on the last read.
	SignedOut bool `json:"signedOut,omitempty"`
	// Started orders overlapping refreshes. At is kept from the last success.
	Started time.Time `json:"started,omitempty"`
}

func (a *App) accountProviders() map[string]string {
	providers := map[string]string{}
	for _, auth := range a.core.List() {
		providers[auth.ID] = auth.Provider
	}
	return providers
}

// Share the SDK's account model catalog with native discovery and the key editor.
// names maps ids to the SDK's display names, for clients that label models.
func (a *App) providerModels(ctx context.Context, provider string, accountIDs []string) (models []string, names map[string]string, err error) {
	models, names = []string{}, map[string]string{}
	if a.engine == nil {
		return models, names, nil
	}
	for _, auth := range a.core.List() {
		if auth.Provider != provider || (accountIDs != nil && !contains(accountIDs, auth.ID)) {
			continue
		}
		w := a.managementCall(ctx, "GET", "/credentials/models?name="+url.QueryEscape(auth.ID), "")
		var data struct {
			Models []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"models"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil {
			return models, names, fmt.Errorf("provider model catalog unavailable")
		}
		for _, m := range data.Models {
			if m.ID != "" && !contains(models, m.ID) {
				models = append(models, m.ID)
			}
			if m.DisplayName != "" && names[m.ID] == "" {
				names[m.ID] = m.DisplayName
			}
		}
	}
	sort.Strings(models)
	return models, names, nil
}

func str(v any) string { s, _ := v.(string); return s }
func (a *App) publicConnection(conn Connection) gin.H {
	if conn.isCustom() {
		return publicCustomConnection(conn)
	}
	accounts, archived := []Account{}, []Account{}
	models, _, _ := a.providerModels(context.Background(), conn.Provider, nil)
	d := a.store.read()
	var synced *time.Time
	for _, auth := range a.core.List() {
		if auth.Provider != conn.Provider {
			continue
		}
		email := str(auth.Metadata["email"])
		name := auth.Label
		if name == "" {
			name = email
		}
		if name == "" {
			name = auth.ID
		}
		snap := d.Snapshots[auth.ID]
		plan := snap.Plan
		if plan == "" {
			plan = str(auth.Metadata["plan_type"])
		}
		if plan == "" {
			plan = str(auth.Metadata["organization_type"])
		}
		if plan == "" {
			plan = "Subscription"
		}
		tier := snap.PlanTier
		if tier == "" && snap.Plan == "" {
			tier = str(auth.Metadata["rate_limit_tier"])
		}
		status := "active"
		if snap.SignedOut || core.HasUnauthorizedAuthFailure(auth) || core.HasDisabledInvalidGrantFailure(auth) || core.HasClaudeAccountOnHoldDisabled(auth) {
			status = "signed_out"
		} else if auth.Disabled {
			status = "paused"
		} else if auth.Unavailable {
			status = "rate_limited"
		}
		quotas := snap.Quotas
		if quotas == nil {
			quotas = []Quota{}
		}
		if !snap.At.IsZero() && (synced == nil || snap.At.Before(*synced)) {
			t := snap.At
			synced = &t
		}
		if snap.ResetCredits != nil && snap.ResetCredits.CheckedAt != nil {
			for i := range snap.ResetCredits.Items {
				credit := &snap.ResetCredits.Items[i]
				attempt, ok := d.ResetAttempts[auth.ID+"|"+credit.ID]
				if ok {
					credit.Attempt = &attempt
					if terminalReset(attempt.Result) {
						if credit.ResetType == "claude_rate_limits" && attempt.Result != "no_credit" {
							n := min(credit.count(), max(0, attempt.Remaining-1))
							credit.Remaining = &n
							if n == 0 {
								credit.Status = attempt.Result
							}
						} else if resetAttemptBlocks(*credit, attempt) {
							credit.Status = attempt.Result
						}
					}
				}
			}
			snap.ResetCredits.Available = 0
			if conn.Provider == "claude" && snap.ResetCredits.Applicable != nil {
				n := 0
				snap.ResetCredits.Applicable = &n
			}
			for _, credit := range activeCredits(snap.ResetCredits.Items, now()) {
				snap.ResetCredits.Available += credit.count()
				if conn.Provider == "claude" && credit.UsableNow && snap.ResetCredits.Applicable != nil {
					*snap.ResetCredits.Applicable += credit.count()
				}
			}
		}
		var billing *Billing
		if b, ok := d.Billing[auth.ID]; ok {
			billing = &b
		}
		account := Account{ID: auth.ID, Name: name, Email: email, Plan: plan, PlanTier: tier, Status: status, Quotas: quotas, QuotaError: snap.Error, ResetCredits: snap.ResetCredits, Billing: billing}
		if d.Archived[auth.ID] {
			archived = append(archived, account)
		} else {
			accounts = append(accounts, account)
		}

	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].ID < accounts[j].ID })
	sort.Slice(archived, func(i, j int) bool { return archived[i].ID < archived[j].ID })
	sort.Strings(models)
	return gin.H{"id": conn.ID, "provider": conn.Provider, "name": conn.Name, "enabled": conn.Enabled, "createdAt": conn.CreatedAt, "accounts": accounts, "archivedAccounts": archived, "models": models, "syncedAt": synced, "error": nil, "hasApiKey": true, "hasManagementAccess": true}
}
func parseQuota(label string, window map[string]any, percentField, resetField string, used bool) Quota {
	q := Quota{Label: label}
	if n, ok := window[percentField].(float64); ok {
		if used {
			n = 100 - n
		}
		n = max(0, min(100, n))
		q.Remaining = &n
	}
	switch v := window[resetField].(type) {
	case float64:
		t := time.Unix(int64(v), 0).UTC()
		q.ResetsAt = &t
	case string:
		if t, e := time.Parse(time.RFC3339, v); e == nil {
			q.ResetsAt = &t
		}
	}
	return q
}
func object(v any) map[string]any { m, _ := v.(map[string]any); return m }
func (a *App) refresh(ctx context.Context, conn Connection) {
	archived := a.store.read().Archived
	for _, auth := range a.core.List() {
		if auth.Provider == conn.Provider && !archived[auth.ID] {
			a.refreshAccount(ctx, conn, auth)
		}
	}
}

func (a *App) refreshAccount(ctx context.Context, conn Connection, auth *core.Auth) {
	previous := a.store.read().Snapshots[auth.ID]
	canRecover := false
	started := now()
	snap := Snapshot{At: started, Started: started, Quotas: []Quota{}, Plan: previous.Plan, PlanTier: previous.PlanTier}
	target := "https://chatgpt.com/backend-api/wham/usage"
	if conn.Provider == "claude" {
		target = claudeUsageURL
	}
	requestCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	r, _ := http.NewRequestWithContext(requestCtx, "GET", target, nil)
	providerHeaders(r, auth)
	response, e := a.core.HttpRequest(requestCtx, auth, r)
	if e == nil {
		var data map[string]any
		if response.StatusCode == 200 {
			e = json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&data)
		} else if response.StatusCode == 401 {
			snap.SignedOut = true
			e = fmt.Errorf("signed out")
		} else {
			e = fmt.Errorf("quota lookup failed")
		}
		response.Body.Close()
		if e == nil {
			if conn.Provider == "codex" {
				limit := object(data["rate_limit"])
				canRecover = limit != nil && limit["allowed"] != false && limit["limit_reached"] != true
				if plan := str(data["plan_type"]); plan != "" {
					snap.Plan = plan
				}
			}
			snap.Quotas, snap.ResetCredits = parseUsage(conn.Provider, data, snap.At)
			snap.Hub = hubBody(conn.Provider, data, snap.At)
			if conn.Provider == "claude" {
				var resetErr error
				snap.ResetCredits, resetErr = parseClaudeCredits(data, snap.At)
				if resetErr != nil {
					snap.ResetCredits = claudeCreditsUnavailable(a.store.read().Snapshots[auth.ID].ResetCredits)
				}
			}
		}
	}
	cancel()
	if e != nil && ctx.Err() != nil {
		// A cancelled caller says nothing about the provider; keep what's stored.
		return
	}
	if e != nil {
		snap.Error = "Quota lookup unavailable. Retry refresh later."
		if snap.SignedOut {
			snap.Error = "Signed out. Sign in again to restore this account."
		}
		old := a.store.read().Snapshots[auth.ID]
		snap.Quotas = old.Quotas
		snap.ResetCredits = old.ResetCredits
		snap.Hub = old.Hub
		snap.At = old.At
	}
	if conn.Provider == "codex" && !auth.Disabled {
		snap.ResetCredits = a.fetchCredits(ctx, auth, snap.ResetCredits)
	}
	if conn.Provider == "claude" && !auth.Disabled {
		status, body, err := a.accountRequest(ctx, auth, "GET", "https://api.anthropic.com/api/oauth/profile", nil)
		var profile struct {
			Organization struct {
				Type string `json:"organization_type"`
				Tier string `json:"rate_limit_tier"`
			} `json:"organization"`
		}
		if err == nil && status == 200 && json.Unmarshal(body, &profile) == nil {
			if profile.Organization.Type != "" {
				snap.Plan = profile.Organization.Type
				snap.PlanTier = profile.Organization.Tier
			} else if profile.Organization.Tier != "" {
				snap.PlanTier = profile.Organization.Tier
			}
		}
	}
	// Refreshes can overlap. One that started earlier must not overwrite a
	// newer snapshot, such as the one taken right after a hub redemption.
	recovered := false
	err := a.store.change(func(d *diskState) error {
		old := d.Snapshots[auth.ID]
		if old.Started.After(snap.Started) {
			return nil
		}
		d.Snapshots[auth.ID] = snap
		if snap.Error == "" {
			recovered = canRecover && codexQuotaRecovered(old.Quotas, snap.Quotas)
			d.recordQuota(auth.ID, snap.Quotas, snap.At)
		}
		return nil
	})
	// ResetQuota persists through the same store. Run it outside the write
	// lock and leave any newer failure that arrived during the refresh alone.
	if err != nil || !recovered {
		return
	}
	current, ok := a.core.GetByID(auth.ID)
	if !ok || current.Disabled || !current.Quota.Exceeded || current.UpdatedAt.After(started) {
		return
	}
	if _, _, err := a.core.ResetQuota(ctx, auth.ID); err != nil {
		slog.Warn("Failed to clear Codex quota cooldown", "error", err)
	}
}

// Only an observed recovery of account-wide windows can release a cooldown.
// A model or code review allowance can renew independently.
func codexQuotaRecovered(previous, current []Quota) bool {
	available := make(map[string]bool)
	for _, q := range current {
		if scope, _, ok := quotaWindow(q.Label); !ok || scope != "" {
			continue
		}
		if q.Remaining == nil || *q.Remaining <= 0 {
			return false
		}
		available[q.Label] = true
	}
	recovered := false
	for _, q := range previous {
		if scope, _, ok := quotaWindow(q.Label); ok && scope == "" && q.Remaining != nil && *q.Remaining == 0 {
			if !available[q.Label] {
				return false
			}
			recovered = true
		}
	}
	return recovered
}

func allowedPath(p, path, method string) bool {
	if p == "custom" {
		return (method == "GET" && path == "/v1/models") || (method == "POST" && (path == "/v1/responses" || path == "/v1/chat/completions"))
	}
	if p != "codex" && p != "claude" {
		return false
	}
	if method == "GET" {
		return path == "/v1/models" || (p == "codex" && path == "/backend-api/codex/models")
	}
	if method != "POST" {
		return false
	}
	if p == "codex" {
		return contains([]string{"/v1/responses", "/v1/responses/compact", "/backend-api/codex/responses", "/backend-api/codex/responses/compact"}, path)
	}
	if p == "claude" {
		return path == "/v1/messages" || path == "/v1/messages/count_tokens"
	}
	return false
}
func (a *App) provider(c *gin.Context) {
	parts := strings.SplitN(strings.TrimPrefix(c.Request.URL.Path, "/providers/"), "/", 3)
	if len(parts) != 3 {
		fail(c, 404, "Provider not found.")
		return
	}
	provider, id, path := parts[0], parts[1], "/"+parts[2]
	isWS := websocket.IsWebSocketUpgrade(c.Request) && c.Request.Method == "GET" &&
		((provider == "codex" && (path == "/v1/responses" || path == "/backend-api/codex/responses")) ||
			(provider == "custom" && path == "/v1/responses"))
	if !isWS && !allowedPath(provider, path, c.Request.Method) {
		fail(c, 404, "Provider route not available.")
		return
	}
	value := bearer(c.Request)
	var body []byte
	model := ""
	if c.Request.Method == "POST" {
		var e error
		var status int
		// An unknown key is turned away before its body is read into memory.
		limit, known := a.store.providerBodyLimit(value)
		if !known {
			fail(c, 401, "Supply a valid client key.")
			return
		}
		body, status, e = readProviderBody(c, limit)
		if e != nil {
			message := "Invalid compressed request body."
			if status == 413 {
				message = requestBodyLimitMessage(limit)
			} else if status == 415 {
				message = "Supported request encodings: gzip, zstd."
			}
			fail(c, status, message)
			return
		}
		var b struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(body, &b) != nil || b.Model == "" {
			fail(c, 400, "Supply a model in the JSON request.")
			return
		}
		model = b.Model
		if provider == "custom" && !plainPolicyFields(body) {
			fail(c, 400, "Supply the model and stream fields once each, in lower case.")
			return
		}
	}
	conn, grant, keyID, status, message := a.authorizeProvider(provider, id, value, model, !isWS, nil, nil)
	if status != 200 {
		if keyID != "" {
			transport := "HTTP"
			if isWS {
				transport = "WS"
			}
			a.logRequest(RequestLog{ID: token()[:24], At: now(), ConnectionID: id, Provider: provider, KeyID: keyID, Model: model, Status: status, Transport: transport, ErrorCode: "access_denied"})
		}
		fail(c, status, message)
		return
	}
	if isWS {
		if conn.isCustom() {
			a.customWebsocket(c, conn, keyID)
		} else {
			a.websocket(c, conn, grant, keyID)
		}
		return
	}
	if conn.isCustom() {
		a.customProvider(c, conn, grant, keyID, model, path, body)
		return
	}
	if provider == "claude" {
		noteClaudeClient(c.Request.UserAgent())
	}

	started := time.Now()
	requestID := token()[:24]
	c.Set("userApiKey", a.usageIdentity(keyID, conn.ID, "HTTP", requestID))
	defer func() {
		entry := RequestLog{ID: requestID, At: now(), ConnectionID: conn.ID, KeyID: keyID, Model: model, Provider: provider, Transport: "HTTP", Status: c.Writer.Status(), DurationMs: time.Since(started).Milliseconds()}
		if c.Request.Method == "GET" && entry.Status == 200 {
			entry.Tokens, entry.Cost = modelDiscoveryUsage()
		}
		a.logRequest(entry)
	}()

	// Fresh policy travels through the Gin request to the SDK selector, including retries.
	ctx := context.WithValue(c.Request.Context(), scopeKey{}, scope{provider: provider, keyID: keyID, ids: grant.AccountIDs, subscriptionOnly: grant.SubscriptionOnly, routing: grant.Routing})
	if provider == "claude" {
		ctx = httptransport.WithDecorator(ctx, func(next http.RoundTripper) http.RoundTripper {
			return claudeCompressionTransport{next}
		})
	}
	c.Request = c.Request.WithContext(ctx)
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	c.Request.ContentLength = int64(len(body))
	if c.Request.Method == "GET" {
		ids, names, err := a.providerModels(ctx, provider, grant.AccountIDs)
		if err != nil {
			fail(c, 502, "Provider model catalog unavailable.")
			return
		}
		models := []gin.H{}
		for _, id := range ids {
			if grant.Models == nil || contains(grant.Models, id) {
				row := gin.H{"id": id, "object": "model"}
				if provider == "claude" {
					// Anthropic's shape. Claude Code's gateway discovery labels /model picker rows with display_name.
					row = gin.H{"type": "model", "id": id, "display_name": cmp.Or(names[id], id)}
				}
				models = append(models, row)
			}
		}
		if provider == "claude" {
			c.JSON(200, gin.H{"data": models, "has_more": false, "first_id": nil, "last_id": nil})
		} else if strings.HasPrefix(path, "/backend-api/") {
			nativeModels := make([]map[string]any, 0, len(models))
			for _, m := range models {
				nativeModels = append(nativeModels, map[string]any(m))
			}
			c.JSON(200, openai.CodexClientModelsResponse(nativeModels))
		} else {
			c.JSON(200, gin.H{"object": "list", "data": models})
		}
		return
	}
	c.Status(http.StatusOK)
	if provider == "claude" {
		if strings.HasSuffix(path, "/count_tokens") {
			a.claude.ClaudeCountTokens(c)
		} else {
			a.claude.ClaudeMessages(c)
		}
	} else if strings.HasSuffix(path, "/compact") {
		a.responses.Compact(c)
	} else {
		a.responses.Responses(c)
	}
}

// RefreshAll serializes background quota reads instead of bursting provider endpoints.
func (a *App) RefreshAll(ctx context.Context) {
	for _, conn := range a.store.read().Connections {
		if ctx.Err() != nil {
			return
		}
		if conn.Enabled && (conn.Provider == "codex" || conn.Provider == "claude") {
			a.refresh(ctx, conn)
		}
	}
}

// authorizeProvider checks a request against the client key's current access
// and, with reserve, counts it against the daily cap. A turn on an open
// WebSocket passes what it opened with: the grant for the SDK's providers,
// which must be unchanged, or the connection for a custom one.
func (a *App) authorizeProvider(provider, id, value, model string, reserve bool, expected *Grant, socket *Connection) (conn Connection, grant Grant, keyID string, status int, message string) {
	for _, k := range a.store.read().Keys {
		if value != "" && k.Hash == digest(value) {
			keyID = k.ID
			break
		}
	}
	if keyID == "" {
		return conn, grant, keyID, 401, "Supply a valid client key."
	}
	authProviders := a.accountProviders()
	err := a.store.change(func(d *diskState) error {
		k, ok := d.Keys[keyID]
		if !ok || k.ArchivedAt != nil || !k.Enabled || (k.ExpiresAt != nil && !k.ExpiresAt.After(now())) {
			status = 401
			message = "This client key is paused, archived, or expired."
			return fmt.Errorf("denied")
		}
		var exists bool
		conn, exists = d.Connections[id]
		if !exists || conn.Provider != provider {
			status = 404
			message = "Provider connection not found."
			return fmt.Errorf("denied")
		}
		if !conn.Enabled {
			status = 503
			message = "This connection is paused."
			return fmt.Errorf("denied")
		}
		found := false
		for _, g := range k.Grants {
			if g.ConnectionID == id {
				grant = g
				found = true
			}
		}
		if !found || (model != "" && grant.Models != nil && !contains(grant.Models, model)) {
			status = 403
			message = "This key does not allow the provider or model."
			return fmt.Errorf("denied")
		}
		if conn.isCustom() {
			if model != "" && !contains(conn.Models, model) {
				status = 403
				message = "This model is not available on this connection."
				return fmt.Errorf("denied")
			}
			allowed := grant.AccountIDs
			if socket != nil {
				// The socket stays on the upstream and the key it opened with.
				if conn.BaseURL != socket.BaseURL || conn.WireAPI != customWireResponses || !conn.SupportsStreaming || !conn.SupportsWebSockets {
					status, message = 403, "Connection settings changed. Reconnect the WebSocket."
					return fmt.Errorf("denied")
				}
				pinned := socket.CustomAccounts[0].ID
				if allowed != nil && !contains(allowed, pinned) {
					status, message = 403, "Account access changed. Reconnect the WebSocket."
					return fmt.Errorf("denied")
				}
				allowed = []string{pinned}
			}
			account := pickCustomAccount(conn, allowed)
			if account == nil {
				status = 503
				message = "Assigned account unavailable."
				return fmt.Errorf("denied")
			}
			// Listing models names no model and is answered without the upstream.
			if reserve && model != "" {
				// account points into the stored connection, so this rotates the pool.
				t := now()
				account.LastUsedAt = &t
			}
			// Hand the caller only the account this request uses.
			conn.CustomAccounts, grant.AccountIDs = []CustomAccount{*account}, []string{account.ID}
		} else {
			for _, account := range grant.AccountIDs {
				if authProviders[account] != provider {
					status = 503
					message = "Assigned account unavailable."
					return fmt.Errorf("denied")
				}
			}
		}
		if k.DailyLimit != nil && d.Usage[usageID(k.ID)] >= *k.DailyLimit {
			status = 429
			message = "Daily request limit reached. Resets at midnight UTC."
			return fmt.Errorf("denied")
		}
		if expected != nil && !reflect.DeepEqual(*expected, grant) {
			status = 403
			message = "Account access changed. Reconnect the WebSocket."
			return fmt.Errorf("denied")
		}
		if !reserve {
			return nil
		}
		d.Usage[usageID(k.ID)]++
		t := now()
		k.LastUsedAt = &t
		d.Keys[k.ID] = k
		return nil
	})
	if err != nil {
		if status == 0 {
			status = 500
			message = "Could not reserve request."
		}
		return
	}
	status = 200
	return
}
