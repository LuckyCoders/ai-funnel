package funnel

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

const customWebsocketLimit = maxProviderBodyBytes

type customWebsocketFrame struct {
	kind int
	body []byte
	err  error
}

// Limit both the compressed wire message and the decompressed JSON payload.
func customWebsocketRead(conn *websocket.Conn, done <-chan struct{}, limits ...func() int64) <-chan customWebsocketFrame {
	frames := make(chan customWebsocketFrame, 1)
	if len(limits) == 0 {
		conn.SetReadLimit(customWebsocketLimit)
	}
	go func() {
		for {
			if len(limits) > 0 {
				conn.SetReadLimit(limits[0]())
			}
			kind, reader, err := conn.NextReader()
			var body []byte
			if err == nil {
				limit := int64(customWebsocketLimit)
				if len(limits) > 0 {
					limit = limits[0]()
				}
				body, err = io.ReadAll(io.LimitReader(reader, limit+1))
				if int64(len(body)) > limit {
					err = &websocket.CloseError{Code: websocket.CloseMessageTooBig, Text: "WebSocket message exceeds the server size limit"}
				}
			}
			select {
			case frames <- customWebsocketFrame{kind: kind, body: body, err: err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return frames
}

// Inherit a missing model explicitly, so policy and upstream cannot choose
// different defaults. Other fields, including tools and previous_response_id,
// pass through unchanged. Append is the native Codex incremental-input event.
func customWebsocketRequest(body []byte, previousModel string) (string, []byte, error) {
	var fields map[string]json.RawMessage
	if !plainPolicyFields(body, "type") || json.Unmarshal(body, &fields) != nil {
		return "", nil, fmt.Errorf("Supply valid JSON with model, stream and type once each, in lower case.")
	}
	var kind, model string
	if json.Unmarshal(fields["type"], &kind) != nil || (kind != "response.create" && kind != "response.append") {
		return "", nil, fmt.Errorf("Use response.create or response.append events.")
	}
	if raw, exists := fields["model"]; exists {
		if json.Unmarshal(raw, &model) != nil || model == "" {
			return "", nil, fmt.Errorf("Supply a model in the JSON request.")
		}
	} else {
		model = previousModel
		if model == "" {
			return "", nil, fmt.Errorf("Supply a model in the first response.create request.")
		}
		fields["model"], _ = json.Marshal(model)
		body, _ = json.Marshal(fields)
	}
	if kind == "response.append" && previousModel == "" {
		return "", nil, fmt.Errorf("Send response.create before response.append.")
	}
	if raw, exists := fields["stream"]; exists {
		var stream bool
		if json.Unmarshal(raw, &stream) != nil || !stream {
			return "", nil, fmt.Errorf("WebSocket requests require streaming.")
		}
	}
	return model, body, nil
}

func customWebsocketWrite(conn *websocket.Conn, body []byte) error {
	_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return conn.WriteMessage(websocket.TextMessage, body)
}

func customWebsocketError(conn *websocket.Conn, status int, message string) error {
	if status == 429 && message == dailyKeyLimitMessage {
		at := now().UTC()
		reset := at.Truncate(24 * time.Hour).Add(24 * time.Hour)
		body, _ := json.Marshal(gin.H{"type": "error", "status": 429, "error": keyLimitError("daily_request_limit", message, reset, max(int64(1), int64(reset.Sub(at).Seconds())), nil)})
		return customWebsocketWrite(conn, body)
	}
	kind := "invalid_request_error"
	switch status {
	case 401:
		kind = "authentication_error"
	case 403:
		kind = "permission_error"
	case 429:
		kind = "rate_limit_error"
	default:
		if status >= 500 {
			kind = "api_error"
		}
	}
	body, _ := json.Marshal(gin.H{"type": "error", "status": status,
		"error": gin.H{"type": kind, "code": nil, "param": nil, "message": message}})
	return customWebsocketWrite(conn, body)
}

func (a *App) customWebsocket(c *gin.Context, conn Connection, grant Grant, keyID string) {
	if conn.WireAPI != customWireResponses || !conn.SupportsStreaming || !conn.SupportsWebSockets {
		fail(c, 404, "WebSockets are not enabled on this Responses connection.")
		return
	}
	if !a.allowedOrigin(c.Request) {
		fail(c, 403, "WebSocket origin not allowed.")
		return
	}
	account := conn.CustomAccounts[0]
	target, err := url.Parse(conn.BaseURL + "/responses")
	if err != nil {
		fail(c, 502, "Custom provider URL is invalid.")
		return
	}
	if target.Scheme == "https" {
		target.Scheme = "wss"
	} else {
		target.Scheme = "ws"
	}
	headers := http.Header{"Authorization": {"Bearer " + account.APIKey}}
	// Never forward client credentials, cookies, query parameters or account
	// selection headers. These two headers identify the native WS protocol.
	for _, name := range []string{"OpenAI-Beta", "User-Agent"} {
		if value := c.GetHeader(name); value != "" {
			headers.Set(name, value)
		}
	}
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout, dialer.EnableCompression = 15*time.Second, true
	proxyClient, proxyErr := customClient(conn, account)
	if proxyErr != nil {
		fail(c, 502, "Could not configure upstream proxy.")
		return
	}
	if transport, ok := proxyClient.Transport.(*http.Transport); ok {
		dialer.NetDialContext = transport.DialContext
		dialer.Proxy = transport.Proxy
	}
	upstream, response, err := dialer.DialContext(c.Request.Context(), target.String(), headers)
	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}
	if err != nil {
		a.logRequest(RequestLog{ID: token()[:24], At: now(), ConnectionID: conn.ID, KeyID: keyID,
			Provider: "custom", Transport: "WS", Status: 502, ErrorCode: "custom_upstream_websocket_handshake", ResponseStatus: "failed"})
		fail(c, 502, "Custom provider WebSocket handshake failed.")
		return
	}
	defer upstream.Close()
	upgrader := websocket.Upgrader{EnableCompression: true, CheckOrigin: a.allowedOrigin}
	downstream, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer downstream.Close()
	done := make(chan struct{})
	defer close(done)
	initialLimit := a.store.providerBodyLimit(bearer(c.Request))
	clientFrames := customWebsocketRead(downstream, done, func() int64 {
		a.store.mu.Lock()
		limit := a.store.state.Keys[keyID].requestBodyLimit()
		a.store.mu.Unlock()
		return max(initialLimit, limit)
	})
	upstreamFrames := customWebsocketRead(upstream, done)
	keepalive := time.NewTicker(30 * time.Second)
	defer keepalive.Stop()
	var pending *RequestLog
	var started time.Time
	previousModel := ""
	finish := func(status int, responseStatus, errorCode string) {
		if pending == nil {
			return
		}
		pending.Status, pending.ResponseStatus, pending.ErrorCode = status, responseStatus, errorCode
		if pending.Tokens == nil {
			pending.UsageMissing = true
		}
		pending.DurationMs = time.Since(started).Milliseconds()
		if pending.Tokens == nil {
			pending.Tokens, pending.Cost = &Tokens{}, &Cost{Note: "The upstream reported no token usage"}
		}
		a.logRequest(*pending)
		pending = nil
	}
	defer func() { finish(499, "incomplete", "custom_client_disconnected") }()
	deny := func(model string, status int, message string) bool {
		a.logRequest(RequestLog{ID: token()[:24], At: now(), ConnectionID: conn.ID, KeyID: keyID,
			Provider: "custom", Model: model, Transport: "WS", Status: status, ErrorCode: "access_denied"})
		return customWebsocketError(downstream, status, message) == nil
	}
	for {
		select {
		case frame := <-clientFrames:
			if frame.err != nil {
				if websocket.IsCloseError(frame.err, websocket.CloseMessageTooBig) {
					_ = downstream.WriteControl(websocket.CloseMessage,
						websocket.FormatCloseMessage(websocket.CloseMessageTooBig, requestBodyLimitMessage(a.store.providerBodyLimit(bearer(c.Request)))), time.Now().Add(time.Second))
				}
				return
			}
			limit := a.store.providerBodyLimit(bearer(c.Request))
			if int64(len(frame.body)) > limit {
				if !deny("", 413, requestBodyLimitMessage(limit)) {
					return
				}
				continue
			}
			model, body, err := customWebsocketRequest(frame.body, previousModel)
			if frame.kind != websocket.TextMessage || err != nil {
				message := "Supply a JSON text message."
				if err != nil {
					message = err.Error()
				}
				if !deny(model, 400, message) {
					return
				}
				continue
			}
			if pending != nil {
				if !deny(model, 409, "Wait for the current response to finish.") {
					return
				}
				continue
			}
			key := a.store.read().Keys[keyID]
			managedID := c.GetString("budgetWSRequestID")
			if key.strictBudget() && managedID == "" {
				if !deny(model, 409, "A usage budget was enabled. Reconnect this WebSocket to start budgeted turns.") {
					return
				}
				continue
			}
			if key.strictBudget() {
				var request struct{ Type string }
				_ = json.Unmarshal(body, &request)
				if request.Type != "response.create" {
					if !deny(model, 400, "Budgeted turns require self-contained response.create events.") {
						return
					}
					continue
				}
				if _, budgetErr := boundBudgetRequest(body, "/v1/responses"); budgetErr != nil {
					if websocketBudgetError(downstream, budgetErr) != nil {
						return
					}
					continue
				}
			}
			fresh, _, _, status, message := a.authorizeProvider("custom", conn.ID, bearer(c.Request), model, managedID == "", &grant)
			if status == 200 && (fresh.BaseURL != conn.BaseURL || fresh.WireAPI != customWireResponses ||
				!fresh.SupportsStreaming || !fresh.SupportsWebSockets || fresh.CustomAccounts[0].APIKey != account.APIKey) {
				status, message = 403, "Connection settings changed. Reconnect the WebSocket."
			}
			if status != 200 {
				if !deny(model, status, message) {
					return
				}
				continue
			}
			started = time.Now()
			pending = &RequestLog{ID: token()[:24], At: now(), ConnectionID: conn.ID, KeyID: keyID, Model: model,
				Provider: "custom", Transport: "WS", AccountID: account.ID, AccountName: fresh.CustomAccounts[0].Name, Plan: "Upstream key"}
			if managedID != "" {
				pending.ID = managedID
			} else {
				body, err = reserveTurnBudget(a.store, keyID, pending.ID, "custom", model, "/v1/responses", body, conn.ID)
			}
			if err != nil {
				releaseKeyRequestSlot(a.store, keyID)
				pending = nil
				if websocketBudgetError(downstream, err) != nil {
					return
				}
				continue
			}
			if customWebsocketWrite(upstream, body) != nil {
				finish(502, "incomplete", "custom_upstream_transport")
				_ = customWebsocketError(downstream, 502, "Custom provider WebSocket disconnected.")
				return
			}
			previousModel = model
		case frame := <-upstreamFrames:
			if frame.err != nil {
				if pending != nil {
					finish(502, "incomplete", "custom_upstream_incomplete")
					_ = customWebsocketError(downstream, 502, "Custom provider WebSocket disconnected before the response finished.")
				}
				return
			}
			if frame.kind != websocket.TextMessage {
				finish(502, "failed", "custom_upstream_invalid_frame")
				_ = customWebsocketError(downstream, 502, "Custom provider returned a non-JSON WebSocket message.")
				return
			}
			var event map[string]any
			if json.Unmarshal(frame.body, &event) != nil {
				finish(502, "failed", "custom_upstream_invalid_frame")
				_ = customWebsocketError(downstream, 502, "Custom provider returned an invalid WebSocket event.")
				return
			}
			if pending != nil {
				responseModel, tier, tokens := readCustomUsage(frame.body, false)
				if tokens != nil {
					cost := estimateCost("custom", cmp.Or(responseModel, pending.Model), tier, *tokens, pending.At)
					pending.Tokens, pending.Cost = tokens, &cost
				}
				if state := customResponseStatus(event); state != "" {
					errorCode, status := "", 200
					if state == "failed" {
						status, errorCode = 502, "custom_upstream_error"
					}
					if str(event["type"]) == "error" {
						status = 502
						if value, ok := event["status"].(float64); ok && value >= 400 && value <= 599 {
							status = int(value)
						}
					}
					finish(status, state, errorCode)
				}
			}
			if customWebsocketWrite(downstream, frame.body) != nil {
				return
			}
		case <-keepalive.C:
			deadline := time.Now().Add(10 * time.Second)
			if downstream.WriteControl(websocket.PingMessage, nil, deadline) != nil {
				return
			}
			if upstream.WriteControl(websocket.PingMessage, nil, deadline) != nil {
				finish(502, "incomplete", "custom_upstream_transport")
				return
			}
		case <-c.Request.Context().Done():
			return
		}
	}
}
