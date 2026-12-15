package funnel

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

// The SDK needs a connection before its upgrade handler runs. A private
// loopback bridge lets the key router read the first model frame first, then
// gives the unchanged frames to that same native SDK handler for the socket.
// The listener serves one handler behind a random per-socket capability.
func (app *App) keyWebsocket(c *gin.Context, key Key, path string) {
	if key.strictBudget() {
		app.budgetWebsocket(c, Connection{}, Grant{}, key.ID, path)
		return
	}
	if !app.allowedOrigin(c.Request) {
		fail(c, 403, "WebSocket origin not allowed.")
		return
	}
	upgrader := websocket.Upgrader{EnableCompression: true, CheckOrigin: app.allowedOrigin}
	c.Status(http.StatusSwitchingProtocols)
	downstream, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer downstream.Close()
	downstream.SetReadLimit(app.store.providerBodyLimit(bearer(c.Request)))
	_ = downstream.SetReadDeadline(time.Now().Add(30 * time.Second))
	messageType, first, err := downstream.ReadMessage()
	if err != nil {
		return
	}
	_ = downstream.SetReadDeadline(time.Time{})
	deny := func(status int, message string) {
		_ = customWebsocketError(downstream, status, message)
	}
	var payload struct {
		Type  string `json:"type"`
		Model string `json:"model"`
	}
	if messageType != websocket.TextMessage || json.Unmarshal(first, &payload) != nil || payload.Model == "" || payload.Type != "response.create" || !plainPolicyFields(first) {
		deny(400, "Start this WebSocket with a response.create frame containing a model.")
		return
	}
	current, exists := app.store.read().Keys[key.ID]
	if !exists || !current.Enabled || current.ArchivedAt != nil || current.ExpiresAt != nil && !current.ExpiresAt.After(now()) || current.Hash != key.Hash {
		deny(401, "This client key is paused, archived, or expired.")
		return
	}
	if current.strictBudget() {
		deny(409, "Usage budgets for native WebSocket turns are not available yet. Use HTTP or SSE for this key.")
		return
	}
	candidates, err := app.keyCandidates(c, current, path, payload.Model, true, true)
	if err != nil || len(candidates) == 0 {
		deny(503, "No permitted Codex connection currently serves this WebSocket model.")
		return
	}
	conn, ok := app.pickKeyConnection(candidates)
	if !ok {
		deny(429, "All permitted connectors are at their concurrent request limit.")
		return
	}
	defer app.endConnection(conn.ID)
	conn, grant, keyID, status, message := app.authorizeProvider(conn.Provider, conn.ID, bearer(c.Request), payload.Model, false, nil)
	if status != 200 {
		deny(status, message)
		return
	}
	capability := token()
	original := c.Request.Clone(c.Request.Context())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sdk" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Funnel-Bridge")), []byte(capability)) != 1 {
			http.NotFound(w, r)
			return
		}
		r.Header.Del("X-Funnel-Bridge")
		r.Host, r.URL.Path, r.URL.RawQuery = original.Host, original.URL.Path, original.URL.RawQuery
		inner, _ := gin.CreateTestContext(w)
		inner.Request = r.WithContext(original.Context())
		if conn.isCustom() {
			app.customWebsocket(inner, conn, grant, keyID)
		} else {
			app.websocket(inner, conn, grant, keyID)
		}
	}))
	defer server.Close()
	headers := original.Header.Clone()
	for name := range headers {
		lower := strings.ToLower(name)
		if lower == "connection" || lower == "upgrade" || strings.HasPrefix(lower, "sec-websocket-") {
			headers.Del(name)
		}
	}
	headers.Set("X-Funnel-Bridge", capability)
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second, EnableCompression: true}
	upstream, _, err := dialer.DialContext(original.Context(), "ws"+strings.TrimPrefix(server.URL, "http")+"/sdk", headers)
	if err != nil {
		deny(502, "Could not start the pinned native WebSocket handler.")
		return
	}
	defer upstream.Close()
	if err := upstream.WriteMessage(messageType, first); err != nil {
		deny(502, "Could not send the first WebSocket frame.")
		return
	}
	done := make(chan struct{}, 2)
	forward := func(destination, source *websocket.Conn) {
		defer func() { done <- struct{}{} }()
		for {
			kind, body, err := source.ReadMessage()
			if err != nil {
				return
			}
			if err := destination.WriteMessage(kind, body); err != nil {
				return
			}
		}
	}
	go forward(upstream, downstream)
	go forward(downstream, upstream)
	<-done
	_ = upstream.Close()
	_ = downstream.Close()
	<-done
}
