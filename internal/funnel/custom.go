package funnel

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// A custom connection forwards OpenAI-compatible requests to its own base URL
// with one of its upstream keys. It bypasses the SDK: nothing is translated or
// retried, and there are no quotas to read.

const (
	customWireResponses = "responses"
	customWireChat      = "chat_completions"
)

// Redirects are not followed, so an upstream cannot send its key elsewhere.
var customHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

var customIdentifier = regexp.MustCompile(`^([A-Za-z_-][A-Za-z0-9_-]{0,63})?$`)

// customSettings is what the dashboard may set on a custom connection.
// Absent fields keep their value.
type customSettings struct {
	ProxyURL             *string   `json:"proxyUrl"`
	ClearProxy           bool      `json:"clearProxy"`
	Enabled              *bool     `json:"enabled"`
	Name                 *string   `json:"name"`
	BaseURL              *string   `json:"baseUrl"`
	WireAPI              *string   `json:"wireApi"`
	Models               *[]string `json:"models"`
	SupportsStreaming    *bool     `json:"supportsStreaming"`
	SupportsNonStreaming *bool     `json:"supportsNonStreaming"`
	SupportsWebSockets   *bool     `json:"supportsWebSockets"`
	ProviderID           *string   `json:"providerId"`
	OpenCodeProviderID   *string   `json:"openCodeProviderId"`
	OpenCodePackage      *string   `json:"openCodePackage"`
	ModelName            *string   `json:"modelName"`
	ModelContextWindow   *int      `json:"modelContextWindow"`
	ModelOutputLimit     *int      `json:"modelOutputLimit"`
}

func setIfGiven[T any](dst, src *T) {
	if src != nil {
		*dst = *src
	}
}

// apply sets the supplied fields and validates the result. Its errors are
// shown in the dashboard.
func (s customSettings) apply(conn *Connection) error {
	if err := applyProxy(&conn.ProxyURL, s.ProxyURL, s.ClearProxy); err != nil {
		return err
	}
	setIfGiven(&conn.Enabled, s.Enabled)
	setIfGiven(&conn.Name, s.Name)
	setIfGiven(&conn.BaseURL, s.BaseURL)
	setIfGiven(&conn.WireAPI, s.WireAPI)
	setIfGiven(&conn.SupportsStreaming, s.SupportsStreaming)
	setIfGiven(&conn.SupportsNonStreaming, s.SupportsNonStreaming)
	setIfGiven(&conn.SupportsWebSockets, s.SupportsWebSockets)
	setIfGiven(&conn.ProviderID, s.ProviderID)
	setIfGiven(&conn.OpenCodeProviderID, s.OpenCodeProviderID)
	setIfGiven(&conn.OpenCodePackage, s.OpenCodePackage)
	setIfGiven(&conn.ModelName, s.ModelName)
	setIfGiven(&conn.ModelContextWindow, s.ModelContextWindow)
	setIfGiven(&conn.ModelOutputLimit, s.ModelOutputLimit)
	for _, text := range []*string{&conn.Name, &conn.BaseURL, &conn.WireAPI, &conn.ProviderID, &conn.OpenCodeProviderID, &conn.OpenCodePackage, &conn.ModelName} {
		*text = strings.TrimSpace(*text)
	}
	if s.Models != nil {
		conn.Models = normalizeCustomModels(*s.Models)
	}
	conn.BaseURL = strings.TrimRight(conn.BaseURL, "/")
	u, err := url.Parse(conn.BaseURL)
	if err != nil || len(conn.BaseURL) > 2048 || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("Supply an HTTP(S) base URL without credentials or query parameters.")
	}
	if conn.Name == "" {
		conn.Name = u.Hostname()
	}
	if conn.WireAPI == "" {
		conn.WireAPI = customWireResponses
	}
	limit := func(n int) bool { return n >= 0 && n <= 10_000_000 }
	switch {
	case len(conn.Name) > 80:
		return fmt.Errorf("Use a connection name of 80 characters or fewer.")
	case conn.WireAPI != customWireResponses && conn.WireAPI != customWireChat:
		return fmt.Errorf("Choose the Responses or Chat Completions API.")
	case !conn.SupportsStreaming && !conn.SupportsNonStreaming:
		return fmt.Errorf("Enable streaming or non-streaming responses.")
	case conn.SupportsWebSockets && (conn.WireAPI != customWireResponses || !conn.SupportsStreaming):
		return fmt.Errorf("WebSockets require a Responses connection with streaming enabled.")
	case !customIdentifier.MatchString(conn.ProviderID) || !customIdentifier.MatchString(conn.OpenCodeProviderID):
		return fmt.Errorf("Provider IDs may contain only letters, numbers, hyphens and underscores.")
	case len(conn.OpenCodePackage) > 214 || strings.ContainsAny(conn.OpenCodePackage, " \t\r\n"):
		return fmt.Errorf("Supply a valid OpenCode npm package.")
	case len(conn.ModelName) > 120 || strings.ContainsAny(conn.ModelName, "\r\n"):
		return fmt.Errorf("Use a model display name of 120 characters or fewer.")
	case !limit(conn.ModelContextWindow) || !limit(conn.ModelOutputLimit):
		return fmt.Errorf("Supply valid model limits.")
	}
	return nil
}

// Accepts one ID per entry or several separated by commas or newlines.
func normalizeCustomModels(models []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range models {
		for _, value := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
			value = strings.TrimSpace(value)
			if value == "" || len(value) > 256 || seen[value] {
				continue
			}
			seen[value] = true
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}

func newCustomAccount(name, apiKey string) (CustomAccount, error) {
	name, apiKey = strings.TrimSpace(name), strings.TrimSpace(apiKey)
	if name == "" || len(name) > 80 {
		return CustomAccount{}, fmt.Errorf("Supply an account name of 80 characters or fewer.")
	}
	if apiKey == "" || len(apiKey) > 4096 || strings.ContainsAny(apiKey, "\r\n") {
		return CustomAccount{}, fmt.Errorf("Supply the upstream key.")
	}
	return CustomAccount{ID: "custom-account-" + token()[:16], Name: name, APIKey: apiKey, Enabled: true, CreatedAt: now()}, nil
}

// pickCustomAccount returns the least recently used enabled account among the
// allowed IDs, so requests rotate through the pool. Nil allows every account.
func pickCustomAccount(conn Connection, allowed []string) *CustomAccount {
	used := func(a *CustomAccount) time.Time {
		if a.LastUsedAt == nil {
			return time.Time{}
		}
		return *a.LastUsedAt
	}
	var picked *CustomAccount
	for i := range conn.CustomAccounts {
		account := &conn.CustomAccounts[i]
		if !account.Enabled || (allowed != nil && !contains(allowed, account.ID)) {
			continue
		}
		if picked == nil || used(account).Before(used(picked)) {
			picked = account
		}
	}
	return picked
}

// customModels reads the upstream model catalog.
func customModels(ctx context.Context, conn Connection) ([]string, error) {
	account := pickCustomAccount(conn, nil)
	if account == nil {
		return nil, fmt.Errorf("no enabled account")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, "GET", conn.BaseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+account.APIKey)
	request.Header.Set("Accept", "application/json")
	client, err := customClient(conn, *account)
	if err != nil {
		return nil, err
	}
	if client != customHTTP {
		defer client.CloseIdleConnections()
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	var data struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		// Codex's own catalog, such as another Funnel's backend-api/codex URL.
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
	}
	if response.StatusCode != 200 || json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&data) != nil {
		return nil, fmt.Errorf("model catalog unavailable")
	}
	var ids []string
	for _, model := range data.Data {
		ids = append(ids, model.ID)
	}
	for _, model := range data.Models {
		ids = append(ids, model.Slug)
	}
	if ids = normalizeCustomModels(ids); len(ids) == 0 {
		return nil, fmt.Errorf("model catalog is empty")
	}
	return ids, nil
}

func publicCustomConnection(conn Connection) gin.H {
	accounts := make([]Account, len(conn.CustomAccounts))
	for i, account := range conn.CustomAccounts {
		status := "active"
		if !account.Enabled {
			status = "paused"
		}
		accounts[i] = Account{ID: account.ID, Name: account.Name, Plan: "Upstream key", Status: status, Quotas: []Quota{}, ProxyAddress: publicProxy(account.ProxyURL)}
	}
	return gin.H{"id": conn.ID, "provider": conn.Provider, "name": conn.Name, "enabled": conn.Enabled, "createdAt": conn.CreatedAt, "accounts": accounts, "archivedAccounts": []Account{}, "models": conn.Models, "syncedAt": nil, "error": nil, "hasApiKey": true, "hasManagementAccess": true,
		"baseUrl": conn.BaseURL, "proxyAddress": publicProxy(conn.ProxyURL), "wireApi": conn.WireAPI, "supportsStreaming": conn.SupportsStreaming, "supportsNonStreaming": conn.SupportsNonStreaming, "supportsWebSockets": conn.SupportsWebSockets,
		"providerId": conn.ProviderID, "openCodeProviderId": conn.OpenCodeProviderID, "openCodePackage": conn.OpenCodePackage, "modelName": conn.ModelName, "modelContextWindow": conn.ModelContextWindow, "modelOutputLimit": conn.ModelOutputLimit}
}

func (a *App) createCustomConnection(c *gin.Context, settings customSettings, apiKey string) {
	conn := Connection{ID: "custom-" + token()[:16], Provider: "custom", Enabled: true, CreatedAt: now(), SupportsStreaming: true, SupportsNonStreaming: true}
	account, err := newCustomAccount("Primary upstream key", apiKey)
	if err == nil {
		err = settings.apply(&conn)
	}
	if err != nil {
		fail(c, 400, err.Error())
		return
	}
	conn.CustomAccounts = []CustomAccount{account}
	if len(conn.Models) == 0 {
		if conn.Models, err = customModels(c.Request.Context(), conn); err != nil {
			fail(c, 502, "Could not read the upstream model list. Check the base URL and upstream key, or enter the models under Advanced settings.")
			return
		}
	}
	public := publicCustomConnection(conn)
	if a.save(c, func(d *diskState) error { d.Connections[conn.ID] = conn; return nil }) {
		c.JSON(201, public)
	}
}

// changeCustomConnection edits the stored connection, so a concurrent edit or
// request cannot be overwritten by a stale copy.
func (a *App) changeCustomConnection(c *gin.Context, id string, fn func(*Connection) error) {
	var public gin.H
	status := 400
	err := a.store.change(func(d *diskState) error {
		conn, ok := d.Connections[id]
		if !ok {
			status = 404
			return fmt.Errorf("Connection not found.")
		}
		if err := fn(&conn); err != nil {
			return err
		}
		d.Connections[id] = conn
		// Built here: once the store unlocks, requests change the stored accounts.
		public = publicCustomConnection(conn)
		status = 500
		return nil
	})
	if err != nil {
		if status == 500 {
			fail(c, 500, "Could not save application state.")
		} else {
			fail(c, status, err.Error())
		}
		return
	}
	c.JSON(200, public)
}

// customRoute serves the dashboard routes below /connections/<id> that differ
// for a custom connection. It reports whether it handled the request.
func (a *App) customRoute(c *gin.Context, conn Connection, parts []string, m string) bool {
	discover := func() ([]string, bool) {
		models, err := customModels(c.Request.Context(), conn)
		if err != nil {
			fail(c, 502, "Could not read the upstream model list.")
		}
		return models, err == nil
	}
	switch {
	case len(parts) == 0 && m == "PATCH":
		var settings customSettings
		if !decode(c, &settings) {
			return true
		}
		// Check against a copy first: discovery cannot run inside the store.
		if err := settings.apply(&conn); err != nil {
			fail(c, 400, err.Error())
			return true
		}
		if len(conn.Models) == 0 {
			models, ok := discover()
			if !ok {
				return true
			}
			settings.Models = &models
		}
		a.changeCustomConnection(c, conn.ID, settings.apply)
	case len(parts) == 1 && parts[0] == "sync" && m == "POST":
		if models, ok := discover(); ok {
			a.changeCustomConnection(c, conn.ID, func(conn *Connection) error { conn.Models = models; return nil })
		}
	case len(parts) == 1 && parts[0] == "accounts" && m == "POST":
		var b struct {
			Name     string  `json:"name"`
			APIKey   string  `json:"apiKey"`
			ProxyURL *string `json:"proxyUrl"`
		}
		if !decode(c, &b) {
			return true
		}
		account, err := newCustomAccount(b.Name, b.APIKey)
		if err == nil {
			err = applyProxy(&account.ProxyURL, b.ProxyURL, false)
		}
		if err != nil {
			fail(c, 400, err.Error())
			return true
		}
		a.changeCustomConnection(c, conn.ID, func(conn *Connection) error {
			conn.CustomAccounts = append(conn.CustomAccounts, account)
			return nil
		})
	case len(parts) == 2 && parts[0] == "accounts" && (m == "PATCH" || m == "DELETE"):
		var b struct {
			Enabled    *bool   `json:"enabled"`
			Name       *string `json:"name"`
			APIKey     *string `json:"apiKey"`
			ProxyURL   *string `json:"proxyUrl"`
			ClearProxy bool    `json:"clearProxy"`
		}
		if m == "PATCH" {
			if !decode(c, &b) {
				return true
			}
			if b.Enabled == nil && b.Name == nil && b.APIKey == nil && b.ProxyURL == nil && !b.ClearProxy {
				fail(c, 400, "Supply account settings.")
				return true
			}
		}
		a.changeCustomConnection(c, conn.ID, func(conn *Connection) error {
			for i, account := range conn.CustomAccounts {
				if account.ID != parts[1] {
					continue
				}
				if m == "PATCH" {
					setIfGiven(&account.Enabled, b.Enabled)
					setIfGiven(&account.Name, b.Name)
					if err := applyProxy(&account.ProxyURL, b.ProxyURL, b.ClearProxy); err != nil {
						return err
					}
					if b.APIKey != nil && strings.TrimSpace(*b.APIKey) != "" {
						account.APIKey = *b.APIKey
					}
					validated, err := newCustomAccount(account.Name, account.APIKey)
					if err != nil {
						return err
					}
					account.Name, account.APIKey = validated.Name, validated.APIKey
					conn.CustomAccounts[i] = account
				} else if len(conn.CustomAccounts) == 1 {
					return fmt.Errorf("Keep at least one upstream key on this connection.")
				} else {
					conn.CustomAccounts = slices.Delete(conn.CustomAccounts, i, i+1)
				}
				return nil
			}
			return fmt.Errorf("Account not found.")
		})
	default:
		return false
	}
	return true
}

// customUsage is what a Responses or Chat Completions body reports about
// itself. The two APIs name the same counts differently.
type customUsage struct {
	// A Responses stream event's type. The last one says how it ended.
	Type        string `json:"type"`
	Model       string `json:"model"`
	ServiceTier string `json:"service_tier"`
	Usage       *struct {
		Input             int64              `json:"input_tokens"`
		Prompt            int64              `json:"prompt_tokens"`
		Output            int64              `json:"output_tokens"`
		Completion        int64              `json:"completion_tokens"`
		Total             int64              `json:"total_tokens"`
		InputDetails      customTokenDetails `json:"input_tokens_details"`
		PromptDetails     customTokenDetails `json:"prompt_tokens_details"`
		OutputDetails     customTokenDetails `json:"output_tokens_details"`
		CompletionDetails customTokenDetails `json:"completion_tokens_details"`
	} `json:"usage"`
	// Responses stream events wrap the response object.
	Response *customUsage `json:"response"`
	// A Chat Completions stream ends each choice with a finish reason.
	Choices []struct {
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	// Services such as OpenRouter report a mid-stream Chat Completions
	// failure as a chunk with an error object.
	Error any `json:"error"`
}

type customTokenDetails struct {
	Cached    int64 `json:"cached_tokens"`
	Reasoning int64 `json:"reasoning_tokens"`
}

// readCustomUsage returns the model, service tier and tokens a response
// reported, and how it ended: "done", "failed", or empty when a stream stopped
// before saying. A stream reports these in its data events, the last two last.
func readCustomUsage(body []byte, stream bool) (model, tier string, tokens *Tokens, end string) {
	read := func(data []byte) {
		var v customUsage
		_ = json.Unmarshal(data, &v)
		// An incomplete response stopped at its output limit or a content
		// filter, as a Chat Completions finish reason of length does. It ended.
		ended := string(bytes.TrimSpace(data)) == "[DONE]" || v.Type == "response.completed" || v.Type == "response.incomplete"
		for _, choice := range v.Choices {
			ended = ended || choice.FinishReason != ""
		}
		if v.Type == "response.failed" || v.Type == "error" || v.Error != nil {
			end = "failed"
		} else if ended {
			end = cmp.Or(end, "done")
		}
		if v.Response != nil {
			v = *v.Response
		}
		if v.Model != "" {
			model = v.Model
		}
		if v.ServiceTier != "" {
			tier = v.ServiceTier
		}
		if u := v.Usage; u != nil {
			input, output := max(u.Input, u.Prompt), max(u.Output, u.Completion)
			cached, reasoning := max(u.InputDetails.Cached, u.PromptDetails.Cached), max(u.OutputDetails.Reasoning, u.CompletionDetails.Reasoning)
			// OpenAI counts cached input inside input and reasoning inside output.
			tokens = &Tokens{Input: max(0, input-cached), CacheRead: cached, Output: max(0, output-reasoning), Reasoning: reasoning, Unclassified: max(0, u.Total-input-output), Total: max(u.Total, input+output)}
		}
	}
	if !stream {
		read(body)
		return model, tier, tokens, "done"
	}
	// An event ends at a blank line and may spread its data over several
	// lines. Clients drop an event cut off before its blank line, and so does
	// this. The text after the last newline is not a whole line.
	lines := bytes.Split(body, []byte("\n"))
	var event []byte
	for _, line := range lines[:len(lines)-1] {
		line = bytes.TrimSpace(line)
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			event = append(append(event, data...), '\n')
		} else if len(line) == 0 {
			read(event)
			event = nil
		}
	}
	return
}

// plainPolicyFields reports whether a request body names its model and stream
// mode exactly once each at most, in lower case. Go matches JSON keys without
// regard to case and keeps the last duplicate; an upstream may read another
// one, which would let a request pass the key's model limit and use a
// different model.
func plainPolicyFields(body []byte, extraFields ...string) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if start, _ := decoder.Token(); start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for decoder.More() {
		key, _ := decoder.Token()
		name, _ := key.(string)
		for _, field := range append([]string{"model", "stream"}, extraFields...) {
			if strings.EqualFold(name, field) {
				if name != field || seen[field] {
					return false
				}
				seen[field] = true
			}
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return false
		}
	}
	return true
}

// customProvider serves an authorized client request. authorizeProvider has
// already narrowed conn.CustomAccounts to the account it picked.
func (a *App) customProvider(c *gin.Context, conn Connection, grant Grant, keyID, model, path string, body []byte) {
	account := conn.CustomAccounts[0]
	started := time.Now()
	entry := RequestLog{ID: token()[:24], At: now(), ConnectionID: conn.ID, KeyID: keyID, Model: model, Provider: conn.Provider, Transport: "HTTP"}
	defer func() {
		entry.Status, entry.DurationMs = cmp.Or(entry.Status, c.Writer.Status()), time.Since(started).Milliseconds()
		a.logRequest(entry)
	}()
	if path == "/v1/models" {
		data := []gin.H{}
		for _, id := range conn.Models {
			if grant.Models == nil || contains(grant.Models, id) {
				data = append(data, gin.H{"id": id, "object": "model"})
			}
		}
		c.JSON(200, gin.H{"object": "list", "data": data})
		entry.Tokens, entry.Cost = modelDiscoveryUsage()
		return
	}
	if (path == "/v1/responses") != (conn.WireAPI == customWireResponses) {
		fail(c, 404, "This connection does not serve that API.")
		return
	}
	var b struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(body, &b)
	if b.Stream && !conn.SupportsStreaming {
		fail(c, 400, "This connection does not support streaming responses.")
		return
	}
	if !b.Stream && !conn.SupportsNonStreaming {
		fail(c, 400, "This connection does not support non-streaming responses.")
		return
	}
	// No overall timeout: a long stream ends when the client or upstream does.
	request, err := http.NewRequestWithContext(c.Request.Context(), "POST", conn.BaseURL+strings.TrimPrefix(path, "/v1"), bytes.NewReader(body))
	if err != nil {
		fail(c, 502, "Custom provider URL is invalid.")
		return
	}
	request.Header.Set("Authorization", "Bearer "+account.APIKey)
	request.Header.Set("Content-Type", "application/json")
	if accept := c.GetHeader("Accept"); accept != "" {
		request.Header.Set("Accept", accept)
	}
	// Only a request sent upstream is attributed to a key, even if sending fails.
	entry.AccountID, entry.AccountName, entry.Plan = account.ID, account.Name, "Upstream key"
	client, err := customClient(conn, account)
	if err != nil {
		entry.ErrorCode = "custom_proxy_transport"
		fail(c, 502, "Could not configure the upstream proxy.")
		return
	}
	if client != customHTTP {
		defer client.CloseIdleConnections()
	}
	response, err := client.Do(request)
	if err != nil {
		entry.ErrorCode = "custom_upstream_transport"
		fail(c, 502, "Custom provider request failed.")
		return
	}
	defer response.Body.Close()
	for key, values := range response.Header {
		switch key {
		case "Content-Length", "Transfer-Encoding", "Connection", "Set-Cookie":
		default:
			c.Writer.Header()[key] = values
		}
	}
	c.Status(response.StatusCode)
	if b.Stream {
		entry.Transport = "SSE"
	}
	// Forward as it arrives, keeping a copy to read the usage from.
	var captured bytes.Buffer
	var readErr error
	chunk := make([]byte, 32<<10)
	for readErr == nil {
		var n int
		n, readErr = response.Body.Read(chunk)
		if n > 0 {
			captured.Write(chunk[:n])
			_, _ = c.Writer.Write(chunk[:n])
			c.Writer.Flush()
		}
	}
	responseModel, tier, tokens, end := readCustomUsage(captured.Bytes(), b.Stream)
	// The client already has its 200 when a response fails after it, but the
	// log records the failure, as it does for the SDK's providers.
	switch {
	case response.StatusCode >= 400:
		entry.ErrorCode = "custom_upstream_error"
	case end == "failed":
		entry.Status, entry.ErrorCode = 502, "custom_upstream_error"
	// A stream has ended once its last event arrives, and a client may hang up
	// before the upstream closes it. A JSON body has ended only at EOF.
	case end != "done" || !b.Stream && readErr != io.EOF:
		entry.Status, entry.ErrorCode = 502, "custom_upstream_interrupted"
		if c.Request.Context().Err() != nil {
			// The client left before the response ended.
			entry.Status, entry.ErrorCode = 499, "client_closed_request"
		}
	}
	if tokens != nil {
		cost := estimateCost(conn.Provider, cmp.Or(responseModel, model), tier, *tokens, entry.At)
		entry.Tokens, entry.Cost = tokens, &cost
	} else if response.StatusCode < 300 {
		// Chat Completions streams report usage only when the client asks for
		// it. Count the request as unpriced rather than leave it out of the
		// totals. No model is set, so a restart cannot price it at zero.
		entry.Tokens, entry.Cost = &Tokens{}, &Cost{Note: missingUsageNote}
	}
}
