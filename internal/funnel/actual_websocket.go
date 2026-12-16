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

// Keep one SDK/upstream session so previous_response_id retains its meaning.
// The outer socket admits sequential turns; SDK usage receipts charge every
// execution (including retries) to its durable admission interval.
func (a *App) actualWebsocket(c *gin.Context, conn Connection, grant Grant, keyID, path string) {
	if !a.allowedOrigin(c.Request) {
		fail(c, 403, "WebSocket origin not allowed.")
		return
	}
	downstream, err := (&websocket.Upgrader{EnableCompression: true, CheckOrigin: a.allowedOrigin}).Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer downstream.Close()
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	socketID := "actualws-" + token()[:24]
	capability := token()
	handlerDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sdk" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Funnel-Bridge")), []byte(capability)) != 1 {
			http.NotFound(w, r)
			return
		}
		defer close(handlerDone)
		r.Header.Del("X-Funnel-Bridge")
		r.Host, r.URL.Path, r.URL.RawQuery = c.Request.Host, c.Request.URL.Path, ""
		inner, _ := gin.CreateTestContext(w)
		inner.Request = r.WithContext(ctx)
		inner.Set("budgetWSRequestID", socketID)
		a.websocket(inner, conn, grant, keyID)
	}))
	defer server.Close()
	headers := c.Request.Header.Clone()
	for name := range headers {
		lower := strings.ToLower(name)
		if lower == "connection" || lower == "upgrade" || strings.HasPrefix(lower, "sec-websocket-") {
			headers.Del(name)
		}
	}
	headers.Set("X-Funnel-Bridge", capability)
	upstream, _, err := (&websocket.Dialer{HandshakeTimeout: 15 * time.Second, EnableCompression: true}).DialContext(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/sdk", headers)
	if err != nil {
		_ = customWebsocketError(downstream, 502, "Could not start Codex WebSocket.")
		return
	}
	defer func() { cancel(); _ = upstream.Close(); <-handlerDone }()
	done := make(chan struct{})
	defer close(done)
	clients := customWebsocketRead(downstream, done, func() int64 { return a.store.providerBodyLimit(bearer(c.Request)) })
	frames := customWebsocketRead(upstream, done)
	model, pending, responseID := "", "", ""
	awaitingSuccessor := false
	finish := func() {
		awaitingSuccessor = false
		if pending != "" {
			_ = a.store.change(func(d *diskState) error { finishKeyBudget(d, pending); return nil })
			pending, responseID = "", ""
		}
	}
	defer finish()
	for {
		select {
		case frame := <-clients:
			if frame.err != nil {
				return
			}
			if frame.kind != websocket.TextMessage {
				_ = customWebsocketError(downstream, 400, "Supply a JSON text message.")
				continue
			}
			var control struct {
				Type       string `json:"type"`
				ResponseID string `json:"response_id"`
				PreviousID string `json:"previous_response_id"`
				Model      string `json:"model"`
			}
			if json.Unmarshal(frame.body, &control) == nil && (control.Type == "response.interrupt" || control.Type == "response.steer") {
				if !plainPolicyFields(frame.body, "type", "response_id", "previous_response_id") || (control.Model != "" && control.Model != model) {
					_ = customWebsocketError(downstream, 400, "Control events cannot change the active model or repeat routing fields.")
					continue
				}
				target := control.ResponseID
				if control.Type == "response.steer" {
					target = control.PreviousID
				}
				if pending == "" || responseID == "" || target != responseID {
					_ = customWebsocketError(downstream, 409, "This event must target the active response on this WebSocket.")
					continue
				}
				if control.Type == "response.steer" {
					key := a.store.read().Keys[keyID]
					if key.BudgetMode != "actual" {
						_ = customWebsocketError(downstream, 409, "Budget mode changed. Reconnect this WebSocket.")
						return
					}
				}
				if customWebsocketWrite(upstream, frame.body) != nil {
					return
				}
				continue
			}
			nextModel, body, requestErr := customWebsocketRequest(frame.body, model)
			if requestErr != nil {
				_ = customWebsocketError(downstream, 400, requestErr.Error())
				continue
			}
			if pending != "" {
				_ = customWebsocketError(downstream, 409, "Wait for the current response to finish.")
				continue
			}
			key := a.store.read().Keys[keyID]
			if key.BudgetMode != "actual" {
				_ = customWebsocketError(downstream, 409, "Budget mode changed. Reconnect this WebSocket.")
				return
			}
			_, _, _, status, message := a.authorizeProvider(conn.Provider, conn.ID, bearer(c.Request), nextModel, true, &grant)
			if status != 200 {
				_ = customWebsocketError(downstream, status, message)
				continue
			}
			id := socketID + "-" + token()[:24]
			body, err = reserveTurnBudget(a.store, keyID, id, conn.Provider, nextModel, path, body, conn.ID)
			if err != nil {
				releaseKeyRequestSlot(a.store, keyID)
				_ = websocketBudgetError(downstream, err)
				continue
			}
			pending, model = id, nextModel
			if customWebsocketWrite(upstream, body) != nil {
				return
			}
		case frame := <-frames:
			if frame.err != nil {
				return
			}
			var event map[string]any
			if json.Unmarshal(frame.body, &event) == nil {
				kind := str(event["type"])
				response, _ := event["response"].(map[string]any)
				switch kind {
				case "response.steer.accepted":
					awaitingSuccessor = true
				case "response.steer.pending", "response.steer.failed":
					awaitingSuccessor = false
					if responseID == "" {
						finish()
					}
				case "response.created", "response.in_progress":
					if id := str(response["id"]); id != "" && id != responseID {
						responseID, awaitingSuccessor = id, false
					}
				default:
					if !strings.HasPrefix(kind, "response.steer.") && customResponseStatus(event) != "" {
						if awaitingSuccessor && (kind == "response.completed" || kind == "response.incomplete") {
							responseID = ""
						} else {
							finish()
						}
					}
				}
			}
			if customWebsocketWrite(downstream, frame.body) != nil {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}
