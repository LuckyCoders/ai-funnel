package funnel

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func websocketBudgetError(conn *websocket.Conn, err error) error {
	status, detail := keyBudgetAPIError(err)
	body, _ := json.Marshal(gin.H{"type": "error", "status": status, "error": detail})
	return customWebsocketWrite(conn, body)
}

func (a *App) budgetWebsocket(c *gin.Context, conn Connection, grant Grant, keyID, path string) {
	if !a.allowedOrigin(c.Request) {
		fail(c, 403, "WebSocket origin not allowed.")
		return
	}
	upgrader := websocket.Upgrader{EnableCompression: true, CheckOrigin: a.allowedOrigin}
	downstream, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer downstream.Close()
	done := make(chan struct{})
	defer close(done)
	clients := customWebsocketRead(downstream, done, func() int64 { return a.store.providerBodyLimit(bearer(c.Request)) })
	previousModel := ""
	pinned := conn.ID != ""
	for {
		var frame customWebsocketFrame
		select {
		case frame = <-clients:
		case <-c.Request.Context().Done():
			return
		}
		if frame.err != nil {
			return
		}
		model, body, err := customWebsocketRequest(frame.body, previousModel)
		if frame.kind != websocket.TextMessage || err != nil {
			if customWebsocketError(downstream, 400, "Supply a valid response.create text frame.") != nil {
				return
			}
			continue
		}
		var kind struct{ Type string }
		_ = json.Unmarshal(body, &kind)
		if kind.Type != "response.create" {
			_ = customWebsocketError(downstream, 400, "Budgeted turns require self-contained response.create events.")
			continue
		}
		if a.store.read().Keys[keyID].strictBudget() {
			_, err = boundBudgetRequest(body, path)
		}
		if err != nil {
			if websocketBudgetError(downstream, err) != nil {
				return
			}
			continue
		}
		if !pinned {
			key := a.store.read().Keys[keyID]
			candidates, candidateErr := a.keyCandidates(c, key, path, model, true, true)
			if candidateErr != nil || len(candidates) == 0 {
				_ = customWebsocketError(downstream, 503, "No permitted Codex connection serves this model.")
				continue
			}
			var ok bool
			conn, ok = a.pickKeyConnection(candidates)
			if !ok {
				_ = customWebsocketError(downstream, 429, "Connector concurrent request limit reached.")
				continue
			}
			defer a.endConnection(conn.ID)
			pinned = true
		}
		fresh, currentGrant, _, status, message := a.authorizeProvider(conn.Provider, conn.ID, bearer(c.Request), model, true, nil)
		if status != 200 {
			if customWebsocketError(downstream, status, message) != nil {
				return
			}
			continue
		}
		grant = currentGrant
		id := token()[:24]
		body, err = reserveKeyBudget(a.store, keyID, id, conn.Provider, model, path, body)
		if err != nil {
			releaseKeyRequestSlot(a.store, keyID)
			if websocketBudgetError(downstream, err) != nil {
				return
			}
			continue
		}
		if !a.budgetWebsocketTurn(c, downstream, clients, fresh, grant, keyID, id, model, body) {
			return
		}
		previousModel = model
	}
}

func (a *App) budgetWebsocketTurn(c *gin.Context, downstream *websocket.Conn, clients <-chan customWebsocketFrame, conn Connection, grant Grant, keyID, id, model string, body []byte) bool {
	started := time.Now()
	status := 502
	defer func() {
		a.logRequest(RequestLog{ID: id, At: started.UTC(), ConnectionID: conn.ID, KeyID: keyID, Model: model, Provider: conn.Provider, Transport: "WS", Status: status, DurationMs: time.Since(started).Milliseconds()})
	}()
	capability := token()
	original := c.Request.Clone(c.Request.Context())
	turnContext, cancel := context.WithCancel(original.Context())
	defer cancel()
	handlerDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sdk" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Funnel-Budget-Bridge")), []byte(capability)) != 1 {
			http.NotFound(w, r)
			return
		}
		defer close(handlerDone)
		r.Header.Del("X-Funnel-Budget-Bridge")
		r.Host, r.URL.Path, r.URL.RawQuery = original.Host, original.URL.Path, ""
		inner, _ := gin.CreateTestContext(w)
		inner.Request = r.WithContext(turnContext)
		inner.Set("budgetWSRequestID", id)
		if conn.isCustom() {
			a.customWebsocket(inner, conn, grant, keyID)
		} else {
			a.websocket(inner, conn, grant, keyID)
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
	headers.Set("X-Funnel-Budget-Bridge", capability)
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second, EnableCompression: true}
	upstream, _, err := dialer.DialContext(c.Request.Context(), "ws"+strings.TrimPrefix(server.URL, "http")+"/sdk", headers)
	if err != nil {
		cancelKeyBudget(a.store, id)
		_ = customWebsocketError(downstream, 502, "Could not start budgeted WebSocket turn.")
		return false
	}
	defer func() {
		cancel()
		_ = upstream.Close()
		<-handlerDone
	}()
	if customWebsocketWrite(upstream, body) != nil {
		return false
	}
	turnDone := make(chan struct{})
	defer close(turnDone)
	frames := customWebsocketRead(upstream, turnDone)
	for {
		select {
		case frame := <-clients:
			if frame.err != nil {
				return false
			}
			if customWebsocketError(downstream, 409, "Wait for the current response to finish.") != nil {
				return false
			}
		case frame := <-frames:
			if frame.err != nil {
				_ = customWebsocketError(downstream, 502, "WebSocket disconnected before final usage.")
				return false
			}
			if customWebsocketWrite(downstream, frame.body) != nil {
				return false
			}
			var event map[string]any
			if json.Unmarshal(frame.body, &event) == nil && customResponseStatus(event) != "" {
				status = 200
				if str(event["type"]) == "error" {
					status = 502
				}
				return true
			}
		case <-c.Request.Context().Done():
			return false
		}
	}
}
