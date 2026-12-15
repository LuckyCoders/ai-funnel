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

// An upstream event has this limit. A client message has its key's request
// size limit instead.
const customWebsocketLimit = 16 << 20

type customWebsocketFrame struct {
	kind int
	body []byte
	err  error
}

// Limit both the compressed wire message and the decompressed JSON payload.
// The library enforces the wire limit and closes the socket itself, with code
// 1009 and no reason. A compressed stream could otherwise go on without end
// while decoding to nothing.
func customWebsocketRead(conn *websocket.Conn, limit int64, done <-chan struct{}) <-chan customWebsocketFrame {
	frames := make(chan customWebsocketFrame, 1)
	conn.SetReadLimit(limit)
	go func() {
		for {
			kind, reader, err := conn.NextReader()
			var body []byte
			if err == nil {
				body, err = io.ReadAll(io.LimitReader(reader, limit+1))
				if int64(len(body)) > limit {
					err = &websocket.CloseError{Code: websocket.CloseMessageTooBig}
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
		"error": gin.H{"type": kind, "code": kind, "message": message}})
	return customWebsocketWrite(conn, body)
}

func (a *App) customWebsocket(c *gin.Context, conn Connection, keyID string) {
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
			Provider: "custom", Transport: "WS", Status: 502, ErrorCode: "custom_upstream_websocket_handshake"})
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
	// The key's limit when the socket opens holds for as long as it is open.
	limit, _ := a.store.providerBodyLimit(bearer(c.Request))
	clientFrames, upstreamFrames := customWebsocketRead(downstream, limit, done), customWebsocketRead(upstream, customWebsocketLimit, done)
	keepalive := time.NewTicker(30 * time.Second)
	defer keepalive.Stop()
	var pending *RequestLog
	var started time.Time
	previousModel := ""
	finish := func(status int, errorCode string) {
		if pending == nil {
			return
		}
		pending.Status, pending.ErrorCode = status, errorCode
		pending.DurationMs = time.Since(started).Milliseconds()
		a.logRequest(*pending)
		pending = nil
	}
	defer func() { finish(499, "client_closed_request") }()
	for {
		select {
		case frame := <-clientFrames:
			if frame.err != nil {
				if websocket.IsCloseError(frame.err, websocket.CloseMessageTooBig) {
					_ = downstream.WriteControl(websocket.CloseMessage,
						websocket.FormatCloseMessage(websocket.CloseMessageTooBig, requestBodyLimitMessage(limit)), time.Now().Add(time.Second))
				}
				return
			}
			// A refused message leaves the socket open for the next one.
			model, body, err := customWebsocketRequest(frame.body, previousModel)
			status, message := 400, "Supply a JSON text message."
			var fresh Connection
			switch {
			case frame.kind != websocket.TextMessage:
			case err != nil:
				message = err.Error()
			case pending != nil:
				status, message = 409, "Wait for the current response to finish."
			default:
				fresh, _, _, status, message = a.authorizeProvider("custom", conn.ID, bearer(c.Request), model, true, nil, &conn)
				if status != 200 {
					a.logRequest(RequestLog{ID: token()[:24], At: now(), ConnectionID: conn.ID, KeyID: keyID,
						Provider: "custom", Model: model, Transport: "WS", Status: status, ErrorCode: "access_denied"})
				}
			}
			if status != 200 {
				if customWebsocketError(downstream, status, message) != nil {
					return
				}
				continue
			}
			started = time.Now()
			pending = &RequestLog{ID: token()[:24], At: now(), ConnectionID: conn.ID, KeyID: keyID, Model: model,
				Provider: "custom", Transport: "WS", AccountID: account.ID, AccountName: fresh.CustomAccounts[0].Name, Plan: "Upstream key",
				// Until the response reports its usage, the turn counts as unpriced.
				Tokens: &Tokens{}, Cost: &Cost{Note: missingUsageNote}}
			if customWebsocketWrite(upstream, body) != nil {
				finish(502, "custom_upstream_transport")
				_ = customWebsocketError(downstream, 502, "Custom provider WebSocket disconnected.")
				return
			}
			previousModel = model
		case frame := <-upstreamFrames:
			if frame.err != nil {
				if pending != nil {
					finish(502, "custom_upstream_interrupted")
					_ = customWebsocketError(downstream, 502, "Custom provider WebSocket disconnected before the response finished.")
				}
				return
			}
			if frame.kind != websocket.TextMessage {
				finish(502, "custom_upstream_invalid_frame")
				_ = customWebsocketError(downstream, 502, "Custom provider returned a non-JSON WebSocket message.")
				return
			}
			var event map[string]any
			if json.Unmarshal(frame.body, &event) != nil {
				finish(502, "custom_upstream_invalid_frame")
				_ = customWebsocketError(downstream, 502, "Custom provider returned an invalid WebSocket event.")
				return
			}
			// The event that ends a response also carries its usage.
			if kind := str(event["type"]); pending != nil && contains([]string{"response.completed", "response.done", "response.incomplete", "response.failed", "error"}, kind) {
				responseModel, tier, tokens, _ := readCustomUsage(frame.body, false)
				if tokens != nil {
					cost := estimateCost("custom", cmp.Or(responseModel, pending.Model), tier, *tokens, pending.At)
					pending.Tokens, pending.Cost = tokens, &cost
				}
				status, code := 200, ""
				if kind == "response.failed" || kind == "error" {
					status, code = 502, "custom_upstream_error"
				}
				// An error event refuses the turn, as an HTTP error status does,
				// so it is not counted as usage unless it reports some.
				if kind == "error" {
					if value, ok := event["status"].(float64); ok && value >= 400 && value <= 599 {
						status = int(value)
					}
					if tokens == nil {
						pending.Tokens, pending.Cost = nil, nil
					}
				}
				finish(status, code)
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
				finish(502, "custom_upstream_transport")
				return
			}
		case <-c.Request.Context().Done():
			return
		}
	}
}
