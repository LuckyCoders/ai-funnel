package funnel

import (
	"cmp"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

func fail(c *gin.Context, status int, message string) {
	if status == 429 && message == dailyKeyLimitMessage {
		failDailyKeyLimit(c)
		return
	}
	typ := "invalid_request_error"
	if status == 401 {
		typ = "authentication_error"
	}
	if status == 403 {
		typ = "permission_error"
	}
	if status == 429 {
		typ = "rate_limit_error"
	}
	if status >= 500 {
		typ = "api_error"
	}
	body := gin.H{"error": gin.H{"type": typ, "code": nil, "param": nil, "message": message}}
	if strings.Contains(c.Request.URL.Path, "/claude/") || strings.Contains(c.Request.URL.Path, "/anthropic/") {
		body["type"] = "error"
	}
	c.JSON(status, body)
}
func decode(c *gin.Context, v any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10)
	if e := json.NewDecoder(c.Request.Body).Decode(v); e != nil {
		fail(c, 400, "Supply a valid JSON object.")
		return false
	}
	return true
}
func bearer(r *http.Request) string {
	if len(r.Header.Values("Authorization")) > 1 {
		return ""
	}
	b := ""
	if v := r.Header.Get("Authorization"); v != "" {
		parts := strings.Fields(v)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			return ""
		}
		b = parts[1]
	}
	keys := r.Header.Values("X-Api-Key")
	if len(keys) > 1 {
		return ""
	}
	k := r.Header.Get("X-Api-Key")
	if k != "" && b != "" && k != b {
		return ""
	}
	if b != "" {
		return b
	}
	return k
}
func session(r *http.Request) string {
	v, e := r.Cookie("funnel_session")
	if e != nil {
		return ""
	}
	return v.Value
}
func (a *App) authorized(r *http.Request) bool {
	d := a.store.read()
	return d.Sessions[digest(session(r))].After(now()) || subtle.ConstantTimeCompare([]byte(digest(bearer(r))), []byte(digest(a.store.Admin))) == 1
}
func (a *App) save(c *gin.Context, fn func(*diskState) error) bool {
	if e := a.store.change(fn); e != nil {
		fail(c, 500, "Could not save application state.")
		return false
	}
	return true
}
func (a *App) allowedOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	for _, base := range a.origins {
		base = strings.TrimSpace(base)
		if base == "" {
			if a.publicURL != "" {
				continue
			}
			base = "http://" + r.Host
		}
		u, err := url.Parse(base)
		if err == nil && origin == u.Scheme+"://"+u.Host {
			return true
		}
	}
	return false
}
func (a *App) dashboard(c *gin.Context) {
	p, m := strings.TrimPrefix(c.Request.URL.Path, "/api/"), c.Request.Method
	if m != "GET" && m != "HEAD" && !a.allowedOrigin(c.Request) {
		fail(c, 403, "Use the dashboard from its configured address.")
		return
	}
	if p == "session" && m == "GET" {
		d := a.store.read()
		c.JSON(200, gin.H{"authenticated": d.Sessions[digest(session(c.Request))].After(now())})
		return
	}
	if p == "session" && m == "POST" {
		a.gate <- struct{}{}
		defer func() { <-a.gate }()
		host, _, _ := strings.Cut(c.Request.RemoteAddr, ":")
		t := now().Unix()
		valid := []int64{}
		for _, v := range a.failures[host] {
			if v > t-60 {
				valid = append(valid, v)
			}
		}
		if len(valid) >= 8 {
			fail(c, 429, "Too many attempts. Try again in one minute.")
			return
		}
		var b struct {
			Token string `json:"token"`
		}
		if !decode(c, &b) {
			return
		}
		if subtle.ConstantTimeCompare([]byte(digest(b.Token)), []byte(digest(a.store.Admin))) != 1 {
			a.failures[host] = append(valid, t)
			fail(c, 401, "The dashboard key is incorrect.")
			return
		}
		delete(a.failures, host)
		value := token()
		if !a.save(c, func(d *diskState) error {
			for k, v := range d.Sessions {
				if v.Before(now()) {
					delete(d.Sessions, k)
				}
			}
			d.Sessions[digest(value)] = now().Add(7 * 24 * time.Hour)
			return nil
		}) {
			return
		}
		http.SetCookie(c.Writer, &http.Cookie{Name: "funnel_session", Value: value, Path: "/", HttpOnly: true, Secure: strings.HasPrefix(a.publicURL, "https:"), SameSite: http.SameSiteStrictMode, MaxAge: 604800})
		c.JSON(200, gin.H{"authenticated": true})
		return
	}
	if !a.authorized(c.Request) {
		fail(c, 401, "Unlock the dashboard to continue.")
		return
	}
	if p == "session" && m == "DELETE" {
		if !a.save(c, func(d *diskState) error { delete(d.Sessions, digest(session(c.Request))); return nil }) {
			return
		}
		http.SetCookie(c.Writer, &http.Cookie{Name: "funnel_session", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		c.JSON(200, gin.H{"authenticated": false})
		return
	}
	if p == "hub-token" && m == "POST" {
		value := "sk-hub-" + token()
		if !a.save(c, func(d *diskState) error { d.Settings.HubTokenHash = digest(value); return nil }) {
			return
		}
		c.JSON(201, gin.H{"token": value})
		return
	}
	if p == "settings" && m == "PATCH" {
		var b struct {
			AutoUseResets bool `json:"autoUseResets"`
		}
		if !decode(c, &b) {
			return
		}
		if !a.save(c, func(d *diskState) error { d.Settings.AutoUseResets = b.AutoUseResets; return nil }) {
			return
		}
		c.JSON(200, gin.H{"autoUseResets": b.AutoUseResets})
		return
	}
	if provider, ok := strings.CutPrefix(p, "routing/"); ok && m == "PUT" {
		if provider != "codex" && provider != "claude" {
			fail(c, 404, "Provider not found.")
			return
		}
		var b Routing
		if !decode(c, &b) {
			return
		}
		b, message := validRouting(provider, b, a.accountProviders())
		if auth, ok := a.core.GetByID(b.AccountID); message == "" && b.Strategy == "single_account" && (!ok || auth.Disabled) {
			message = "Select an active " + provider + " account."
		}
		if message != "" {
			fail(c, 400, message)
			return
		}
		if !a.save(c, func(d *diskState) error {
			if d.Settings.Routing == nil {
				d.Settings.Routing = map[string]Routing{}
			}
			d.Settings.Routing[provider] = b
			return nil
		}) {
			return
		}
		c.JSON(200, b)
		return
	}
	if p == "requests" && m == "GET" {
		a.requestLogs(c)
		return
	}
	if p == "quota-history" && m == "GET" {
		c.JSON(200, a.store.read().QuotaHistory)
		return
	}
	if p == "state" && m == "GET" {
		a.state(c)
		return
	}
	if p == "accounts/import" && m == "POST" {
		a.importAccount(c)
		return
	}
	if p == "oauth" && m == "POST" {
		var b struct {
			Provider string `json:"provider"`
		}
		if !decode(c, &b) {
			return
		}
		if b.Provider != "codex" && b.Provider != "claude" {
			fail(c, 400, "Select Codex or Claude.")
			return
		}
		w := a.managementCall(c.Request.Context(), "GET", "/oauth/auth-url?provider="+b.Provider+"&is_webui=true", "")
		a.managementResponse(c, w.Code, w.Body.Bytes())
		return
	}
	if p == "oauth/session" && m == "DELETE" {
		state := c.Query("state")
		if state == "" || len(state) > 256 {
			fail(c, 400, "Supply a login state.")
			return
		}
		w := a.managementCall(c.Request.Context(), "DELETE", "/oauth/session?state="+url.QueryEscape(state), "")
		a.managementResponse(c, w.Code, w.Body.Bytes())
		return
	}
	if p == "oauth/status" && m == "GET" {
		state := c.Query("state")
		if state == "" || len(state) > 256 {
			fail(c, 400, "Supply a login state.")
			return
		}
		w := a.managementCall(c.Request.Context(), "GET", "/oauth/status?state="+url.QueryEscape(state), "")
		a.managementResponse(c, w.Code, w.Body.Bytes())
		return
	}
	if p == "oauth/callback" && m == "POST" {
		var b struct {
			RedirectURL string `json:"redirect_url"`
		}
		if !decode(c, &b) {
			return
		}
		u, e := url.Parse(b.RedirectURL)
		if e != nil || u.Query().Get("state") == "" {
			fail(c, 400, "Paste the complete callback URL.")
			return
		}
		payload, _ := json.Marshal(b)
		w := a.managementCall(c.Request.Context(), "POST", "/oauth/callback", string(payload))
		a.managementResponse(c, w.Code, w.Body.Bytes())
		return
	}
	if p == "connections" && m == "POST" {
		var body struct {
			customSettings
			Provider string `json:"provider"`
			APIKey   string `json:"apiKey"`
		}
		if !decode(c, &body) {
			return
		}
		if body.Provider == "custom" {
			a.createCustomConnection(c, body.customSettings, body.APIKey)
			return
		}
		b := Connection{Provider: body.Provider}
		if body.Name != nil {
			b.Name = *body.Name
		}
		if !contains([]string{"codex", "claude"}, b.Provider) || strings.TrimSpace(b.Name) == "" || len(b.Name) > 80 {
			fail(c, 400, "Supply a provider and connection name.")
			return
		}
		b.ID = b.Provider
		b.Enabled = true
		b.CreatedAt = now()
		if existing, ok := a.store.read().Connections[b.ID]; ok {
			c.JSON(200, a.publicConnection(existing))
			return
		}
		if !a.save(c, func(d *diskState) error {
			if _, ok := d.Connections[b.ID]; ok {
				return fmt.Errorf("pool already exists")
			}
			d.Connections[b.ID] = b
			return nil
		}) {
			return
		}
		c.JSON(201, a.publicConnection(b))
		return
	}
	parts := strings.Split(p, "/")
	if len(parts) == 3 && parts[0] == "accounts" && parts[2] == "sync" && m == "POST" {
		auth, ok := a.core.GetByID(parts[1])
		var conn Connection
		if ok {
			conn, ok = a.store.read().Connections[auth.Provider]
		}
		if !ok {
			fail(c, 404, "Account not found.")
			return
		}
		a.refreshAccount(c.Request.Context(), conn, auth)
		c.JSON(200, gin.H{"ok": true})
		return
	}
	if len(parts) == 3 && parts[0] == "accounts" && parts[2] == "reset" && m == "POST" {
		a.resetAccount(c, parts[1])
		return
	}
	if len(parts) >= 2 && parts[0] == "connections" {
		d := a.store.read()
		conn, ok := d.Connections[parts[1]]
		if !ok {
			fail(c, 404, "Connection not found.")
			return
		}
		if len(parts) == 3 && parts[2] == "usage" && m == "GET" {
			a.connectionUsage(c, conn.ID)
			return
		}
		if len(parts) == 3 && parts[2] == "routing" && m == "PATCH" {
			a.connectorRouting(c, conn.ID)
			return
		}
		if conn.isCustom() && a.customRoute(c, conn, parts[2:], m) {
			return
		}
		if len(parts) == 3 && parts[2] == "models" && m == "GET" {
			models, _, err := a.providerModels(c.Request.Context(), conn.Provider, nil)
			if conn.isCustom() {
				models, err = conn.Models, nil
			}
			if err != nil {
				fail(c, 502, "Provider model catalog unavailable.")
				return
			}
			data := []gin.H{}
			for _, id := range models {
				data = append(data, gin.H{"id": id, "object": "model"})
			}
			c.JSON(200, gin.H{"data": data})
			return
		}
		if len(parts) == 3 && parts[2] == "sync" && m == "POST" {
			a.refresh(c.Request.Context(), conn)
			c.JSON(200, a.publicConnection(conn))
			return
		}
		if len(parts) == 2 && m == "PATCH" {
			var b struct {
				Enabled *bool `json:"enabled"`
			}
			if !decode(c, &b) {
				return
			}
			if b.Enabled == nil {
				fail(c, 400, "Supply the connection state.")
				return
			}
			if !a.save(c, func(d *diskState) error {
				v := d.Connections[conn.ID]
				v.Enabled = *b.Enabled
				d.Connections[conn.ID] = v
				conn = v
				return nil
			}) {
				return
			}
			c.JSON(200, a.publicConnection(conn))
			return
		}
		if len(parts) == 2 && m == "DELETE" {
			if !a.save(c, func(d *diskState) error { delete(d.Connections, conn.ID); return nil }) {
				return
			}
			c.JSON(200, gin.H{"deleted": true})
			return
		}
	}
	if len(parts) == 2 && parts[0] == "accounts" && (m == "PATCH" || m == "DELETE") {
		auth, ok := a.core.GetByID(parts[1])
		if !ok {
			fail(c, 404, "Account not found.")
			return
		}
		if m == "DELETE" {
			if e := a.store.Delete(c.Request.Context(), auth.ID); e != nil {
				fail(c, 500, "Could not remove account.")
				return
			}
			a.core.Remove(c.Request.Context(), auth.ID)
		} else {
			var b struct {
				Enabled  *bool `json:"enabled"`
				Archived *bool `json:"archived"`
				// Absent leaves billing unchanged; null clears it.
				Billing json.RawMessage `json:"billing"`
			}
			if !decode(c, &b) {
				return
			}
			if b.Enabled == nil && b.Archived == nil && b.Billing == nil {
				fail(c, 400, "Supply the account state or billing.")
				return
			}
			if b.Archived != nil && *b.Archived {
				// Archiving pauses first; restoring leaves the account paused.
				paused := false
				b.Enabled = &paused
			}
			if b.Billing != nil {
				var billing *Billing
				if json.Unmarshal(b.Billing, &billing) != nil || (billing != nil && !billing.valid()) {
					fail(c, 400, "Supply an amount, currency, monthly or yearly interval, and payment date.")
					return
				}
				if !a.save(c, func(d *diskState) error {
					if billing == nil {
						delete(d.Billing, auth.ID)
						return nil
					}
					if d.Billing == nil {
						d.Billing = map[string]Billing{}
					}
					d.Billing[auth.ID] = *billing
					return nil
				}) {
					return
				}
			}
			if b.Enabled != nil {
				auth.Disabled = !*b.Enabled
				if _, e := a.core.Update(c.Request.Context(), auth); e != nil {
					fail(c, 500, "Could not update account.")
					return
				}
			}
			if b.Archived != nil && !a.save(c, func(d *diskState) error {
				if !*b.Archived {
					delete(d.Archived, auth.ID)
					return nil
				}
				if d.Archived == nil {
					d.Archived = map[string]bool{}
				}
				d.Archived[auth.ID] = true
				return nil
			}) {
				return
			}
		}
		c.JSON(200, gin.H{"ok": true})
		return
	}
	if p == "keys" && m == "POST" {
		a.createKey(c)
		return
	}
	if len(parts) == 3 && parts[0] == "keys" && parts[2] == "hub-token" && (m == "POST" || m == "DELETE") {
		a.keyHubToken(c, parts[1], m == "POST")
		return
	}
	if len(parts) == 3 && parts[0] == "keys" && parts[2] == "usage" && m == "GET" {
		a.keyUsage(c, parts[1])
		return
	}
	if len(parts) == 3 && parts[0] == "keys" && parts[2] == "budgets" && m == "GET" {
		a.keyBudgetState(c, parts[1])
		return
	}
	if len(parts) == 5 && parts[0] == "keys" && parts[2] == "budgets" && parts[4] == "settle" && m == "POST" {
		a.settleBudget(c, parts[1], parts[3])
		return
	}
	if len(parts) == 2 && parts[0] == "keys" {
		if m == "PATCH" {
			a.updateKey(c, parts[1])
			return
		}
		d := a.store.read()
		_, ok := d.Keys[parts[1]]
		if !ok {
			fail(c, 404, "Key not found.")
			return
		}
		if m == "DELETE" {
			if !a.save(c, func(d *diskState) error {
				k := d.Keys[parts[1]]
				if k.ArchivedAt == nil {
					t := now()
					k.ArchivedAt = &t
				}
				k.Enabled = false
				k.HubHash = ""
				d.Keys[k.ID] = k
				return nil
			}) {
				return
			}
			c.JSON(200, gin.H{"archived": true})
			return
		}
	}
	fail(c, 404, "Route not found.")
}
func (a *App) managementResponse(c *gin.Context, status int, b []byte) {
	if status >= 400 {
		fail(c, status, "Account sign-in could not be completed. Try starting a new sign-in.")
		return
	}
	c.Data(status, "application/json", b)
}
func (a *App) state(c *gin.Context) {
	d := a.store.read()
	// Custom connections share a provider, so creation time keeps their order stable.
	conns := []any{}
	for _, v := range slices.SortedFunc(maps.Values(d.Connections), func(x, y Connection) int {
		return cmp.Or(cmp.Compare(x.Provider, y.Provider), x.CreatedAt.Compare(y.CreatedAt), cmp.Compare(x.ID, y.ID))
	}) {
		conns = append(conns, a.publicConnection(v))
	}
	type dashboardKey struct {
		Key
		Quotas []keyQuota `json:"quotas,omitempty"`
	}
	keys := []dashboardKey{}
	at := now().UTC()
	for _, k := range d.Keys {
		entry := dashboardKey{Key: k.public()}
		entry.RequestsToday = d.Usage[usageID(k.ID)]
		if k.hasBudget() || k.DailyLimit != nil {
			entry.Quotas = keyQuotas(d, k, at)
		}
		keys = append(keys, entry)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].CreatedAt.Before(keys[j].CreatedAt) })
	logs := d.Requests
	if len(logs) > 100 {
		logs = logs[len(logs)-100:]
	}
	reverse := make([]RequestLog, len(logs))
	for i, v := range logs {
		reverse[len(logs)-1-i] = v
	}
	c.JSON(200, gin.H{"connections": conns, "keys": keys, "requests": reverse, "publicUrl": a.publicURL, "daily": d.Daily, "hourly": d.Hourly, "keyUsage": d.KeyUsage, "accountUsage": d.AccountUsage, "trackingAt": d.TrackingAt, "pricing": gin.H{"asOf": pricingAsOf, "openai": openAIPrices, "claude": claudePrices, "openrouter": openRouterPricesURL}, "settings": gin.H{"autoUseResets": d.Settings.AutoUseResets, "hasHubKey": d.Settings.HubTokenHash != "", "routing": gin.H{"codex": d.Settings.routing("codex"), "claude": d.Settings.routing("claude")}}})
}
