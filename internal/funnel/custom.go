package funnel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	customProviderKind  = "custom"
	customWireResponses = "responses"
	customWireChat      = "chat_completions"
)

func customWireAPI(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == customWireChat {
		return customWireChat
	}
	return customWireResponses
}

func normalizeCustomModels(models []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(models))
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

func validateCustomBaseURL(raw string) (string, error) {
	value := strings.TrimRight(strings.TrimSpace(raw), "/")
	if value == "" || len(value) > 2048 {
		return "", fmt.Errorf("supply a custom provider base URL")
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("custom provider base URL must be an HTTP(S) URL without credentials or query parameters")
	}
	return value, nil
}

func validateCustomConnection(baseURL, apiKey, wireAPI string, models []string, contextWindow int) (string, string, []string, int, error) {
	base, err := validateCustomBaseURL(baseURL)
	if err != nil {
		return "", "", nil, 0, err
	}
	key, err := validateCustomAPIKey(apiKey)
	if err != nil {
		return "", "", nil, 0, err
	}
	models = normalizeCustomModels(models)
	if contextWindow < 0 || contextWindow > 10_000_000 {
		return "", "", nil, 0, fmt.Errorf("supply a valid model context window")
	}
	return base, key, models, contextWindow, nil
}

func validateCustomAPIKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if key == "" || len(key) > 4096 || strings.ContainsAny(key, "\r\n") {
		return "", fmt.Errorf("supply a valid custom provider API key")
	}
	return key, nil
}

func validateCustomAccountName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || len(name) > 80 {
		return "", fmt.Errorf("supply a custom account name under 80 characters")
	}
	return name, nil
}

func newCustomAccount(name, apiKey string) (CustomAccount, error) {
	key, err := validateCustomAPIKey(apiKey)
	if err != nil {
		return CustomAccount{}, err
	}
	if strings.TrimSpace(name) == "" {
		name = "API key"
	}
	name, err = validateCustomAccountName(name)
	if err != nil {
		return CustomAccount{}, err
	}
	return CustomAccount{ID: "custom-account-" + token()[:16], Name: name, APIKey: key, Enabled: true, CreatedAt: now()}, nil
}

func validateCustomName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || len(name) > 80 {
		return "", fmt.Errorf("supply a custom provider name under 80 characters")
	}
	return name, nil
}

func defaultCustomName(baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "Custom provider"
}

func validateCustomIdentifier(raw, label, fallback string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		value = fallback
	}
	if len(value) > 64 {
		return "", fmt.Errorf("%s must be 64 characters or fewer", label)
	}
	for i, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9' && i > 0) || r == '_' || r == '-' {
			continue
		}
		return "", fmt.Errorf("%s may contain only letters, numbers, hyphens and underscores", label)
	}
	return value, nil
}

func validateCustomPackage(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		value = "@ai-sdk/openai"
	}
	if len(value) > 256 || strings.ContainsAny(value, "\r\n") {
		return "", fmt.Errorf("OpenCode npm package is invalid")
	}
	return value, nil
}

func validateCustomModelMetadata(name string, contextWindow, outputLimit int) (string, int, int, error) {
	name = strings.TrimSpace(name)
	if len(name) > 120 || strings.ContainsAny(name, "\r\n") {
		return "", 0, 0, fmt.Errorf("custom model display name is invalid")
	}
	if contextWindow < 0 || contextWindow > 10_000_000 || outputLimit < 0 || outputLimit > 10_000_000 {
		return "", 0, 0, fmt.Errorf("supply valid custom model limits")
	}
	return name, contextWindow, outputLimit, nil
}

func customCapabilities(conn Connection) (streaming, nonStreaming bool) {
	streaming, nonStreaming = conn.SupportsStreaming, conn.SupportsNonStreaming
	// Connections saved before capability flags existed have both zero-valued.
	// Preserve their old behavior: both request modes were accepted.
	if !streaming && !nonStreaming {
		return true, true
	}
	return streaming, nonStreaming
}

func newCustomConnection(name, providerID, openCodeProviderID, openCodePackage, baseURL, apiKey, wireAPI string, models []string, modelName string, contextWindow, outputLimit int) (Connection, error) {
	var err error
	if strings.TrimSpace(name) == "" {
		name = defaultCustomName(baseURL)
	}
	name, err = validateCustomName(name)
	if err != nil {
		return Connection{}, err
	}
	providerID, err = validateCustomIdentifier(providerID, "provider ID", "openai")
	if err != nil {
		return Connection{}, err
	}
	openCodeProviderID, err = validateCustomIdentifier(openCodeProviderID, "OpenCode provider ID", providerID+"_compatible")
	if err != nil {
		return Connection{}, err
	}
	openCodePackage, err = validateCustomPackage(openCodePackage)
	if err != nil {
		return Connection{}, err
	}
	modelName, contextWindow, outputLimit, err = validateCustomModelMetadata(modelName, contextWindow, outputLimit)
	if err != nil {
		return Connection{}, err
	}
	base, key, normalizedModels, window, err := validateCustomConnection(baseURL, apiKey, wireAPI, models, contextWindow)
	if err != nil {
		return Connection{}, err
	}
	account, err := newCustomAccount("Primary API key", key)
	if err != nil {
		return Connection{}, err
	}
	return Connection{
		ID:                   "custom-" + token()[:16],
		Provider:             "custom",
		Kind:                 customProviderKind,
		Name:                 name,
		Enabled:              true,
		CreatedAt:            now(),
		BaseURL:              base,
		APIKey:               key,
		WireAPI:              customWireAPI(wireAPI),
		ProviderID:           providerID,
		OpenCodeProviderID:   openCodeProviderID,
		OpenCodePackage:      openCodePackage,
		Models:               normalizedModels,
		ModelName:            modelName,
		ModelContextWindow:   window,
		ModelOutputLimit:     outputLimit,
		SupportsStreaming:    true,
		SupportsNonStreaming: true,
		CustomAccounts:       []CustomAccount{account},
	}, nil
}

func customAccounts(conn Connection) []CustomAccount {
	if len(conn.CustomAccounts) > 0 {
		return append([]CustomAccount(nil), conn.CustomAccounts...)
	}
	if conn.APIKey == "" {
		return nil
	}
	// Compatibility for state created before custom accounts were introduced.
	return []CustomAccount{{ID: "custom-account-" + digest(conn.APIKey)[:16], Name: "Primary API key", APIKey: conn.APIKey, Enabled: true, CreatedAt: conn.CreatedAt}}
}

func publicCustomAccounts(conn Connection) []Account {
	accounts := customAccounts(conn)
	out := make([]Account, 0, len(accounts))
	for _, account := range accounts {
		status := "active"
		if !account.Enabled {
			status = "paused"
		}
		out = append(out, Account{ID: account.ID, Name: account.Name, Plan: "API key", Status: status, Quotas: []Quota{}})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (a *App) syncCustomConnection(ctx context.Context, conn Connection) (Connection, error) {
	models, err := a.customModels(ctx, conn)
	if err != nil {
		return conn, err
	}
	if err := a.store.change(func(d *diskState) error {
		current, ok := d.Connections[conn.ID]
		if !ok {
			return fmt.Errorf("connection not found")
		}
		current.Models = models
		d.Connections[conn.ID] = current
		conn = current
		return nil
	}); err != nil {
		return conn, err
	}
	return conn, nil
}

func customEndpoint(baseURL, suffix string) (string, error) {
	base, err := validateCustomBaseURL(baseURL)
	if err != nil {
		return "", err
	}
	suffix = "/" + strings.TrimLeft(suffix, "/")
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimRight(u.Path, "/") + suffix
	return u.String(), nil
}

func customProviderPath(path string) string {
	if strings.HasPrefix(path, "/v1/") {
		return strings.TrimPrefix(path, "/v1")
	}
	return path
}

func customPathAllowed(conn Connection, path string) bool {
	if path == "/v1/models" {
		return true
	}
	switch customWireAPI(conn.WireAPI) {
	case customWireChat:
		return path == "/v1/chat/completions"
	default:
		return path == "/v1/responses"
	}
}

type customModel struct {
	ID string `json:"id"`
}

type customModelsResponse struct {
	Data []customModel `json:"data"`
}

func (a *App) customModels(ctx context.Context, conn Connection) ([]string, error) {
	endpoint, err := customEndpoint(conn.BaseURL, "/models")
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+conn.APIKey)
	request.Header.Set("Accept", "application/json")
	response, err := customHTTPClient().Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("custom provider model discovery returned HTTP %d", response.StatusCode)
	}
	var data customModelsResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&data); err != nil {
		return nil, fmt.Errorf("custom provider model catalog is invalid")
	}
	models := make([]string, 0, len(data.Data))
	for _, model := range data.Data {
		models = append(models, model.ID)
	}
	models = normalizeCustomModels(models)
	if len(models) == 0 {
		return nil, fmt.Errorf("custom provider returned no models")
	}
	return models, nil
}

func customHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 15 * time.Minute,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type customUsage struct {
	Tokens         *Tokens
	Model          string
	ServiceTier    string
	ResponseStatus string
}

func jsonNumber(value any) int64 {
	switch v := value.(type) {
	case float64:
		return int64(v)
	case json.Number:
		n, _ := strconv.ParseInt(string(v), 10, 64)
		return n
	default:
		return 0
	}
}

func responseStatus(value map[string]any) string {
	switch strings.ToLower(strings.TrimSpace(str(value["type"]))) {
	case "response.completed":
		return "completed"
	case "response.incomplete":
		return "incomplete"
	case "response.failed", "error":
		return "failed"
	}
	if nested, ok := value["response"].(map[string]any); ok {
		if status := responseStatus(nested); status != "" {
			return status
		}
	}
	switch strings.ToLower(strings.TrimSpace(str(value["status"]))) {
	case "completed":
		return "completed"
	case "incomplete":
		return "incomplete"
	case "failed":
		return "failed"
	}
	return ""
}

func chatStreamFinished(value map[string]any) bool {
	choices, ok := value["choices"].([]any)
	if !ok {
		return false
	}
	for _, item := range choices {
		choice, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if finish, exists := choice["finish_reason"]; exists && finish != nil && str(finish) != "" {
			return true
		}
	}
	return false
}

func usageObject(value map[string]any, fallbackModel string) customUsage {
	status := responseStatus(value)
	usage, _ := value["usage"].(map[string]any)
	if usage == nil {
		if nested, ok := value["response"].(map[string]any); ok {
			result := usageObject(nested, fallbackModel)
			if result.ResponseStatus == "" {
				result.ResponseStatus = status
			}
			return result
		}
		return customUsage{Model: str(value["model"]), ResponseStatus: status}
	}
	input := jsonNumber(usage["input_tokens"])
	if input == 0 {
		input = jsonNumber(usage["prompt_tokens"])
	}
	output := jsonNumber(usage["output_tokens"])
	if output == 0 {
		output = jsonNumber(usage["completion_tokens"])
	}
	total := jsonNumber(usage["total_tokens"])
	if total == 0 {
		total = input + output
	}
	cacheRead, reasoning := int64(0), int64(0)
	for _, key := range []string{"input_tokens_details", "prompt_tokens_details"} {
		if details, ok := usage[key].(map[string]any); ok {
			cacheRead = max(cacheRead, jsonNumber(details["cached_tokens"]))
		}
	}
	for _, key := range []string{"output_tokens_details", "completion_tokens_details"} {
		if details, ok := usage[key].(map[string]any); ok {
			reasoning = max(reasoning, jsonNumber(details["reasoning_tokens"]))
		}
	}
	return customUsage{
		Tokens: &Tokens{Input: max(0, input-cacheRead), CacheRead: cacheRead, Output: max(0, output-reasoning), Reasoning: reasoning, Total: total},
		Model: func() string {
			if model := str(value["model"]); model != "" {
				return model
			}
			return fallbackModel
		}(),
		ServiceTier:    str(value["service_tier"]),
		ResponseStatus: status,
	}
}

func usageFromJSON(body []byte, fallbackModel string) customUsage {
	var value map[string]any
	if json.Unmarshal(body, &value) != nil {
		return customUsage{Model: fallbackModel}
	}
	return usageObject(value, fallbackModel)
}

// sseDataEvents reconstructs complete SSE events before JSON decoding. SSE
// permits one event's data to span multiple `data:` lines; decoding each line
// independently loses the final Responses usage event for those providers.
func sseDataEvents(body []byte) []string {
	text := strings.ReplaceAll(strings.ReplaceAll(string(body), "\r\n", "\n"), "\r", "\n")
	events := []string{}
	for _, block := range strings.Split(text, "\n\n") {
		data := []string{}
		for _, line := range strings.Split(block, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "data:") {
				data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		if len(data) > 0 {
			events = append(events, strings.Join(data, "\n"))
		}
	}
	return events
}

func usageFromSSE(body []byte, fallbackModel string) customUsage {
	var result customUsage
	for _, data := range sseDataEvents(body) {
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			result.ResponseStatus = "completed"
			continue
		}
		var value map[string]any
		if json.Unmarshal([]byte(data), &value) != nil {
			continue
		}
		if status := responseStatus(value); status != "" {
			result.ResponseStatus = status
		} else if chatStreamFinished(value) {
			result.ResponseStatus = "completed"
		}
		usage := usageObject(value, fallbackModel)
		if usage.Tokens != nil {
			status := result.ResponseStatus
			result = usage
			if result.ResponseStatus == "" {
				result.ResponseStatus = status
			}
		}
		if usage.Model != "" {
			result.Model = usage.Model
		}
		if result.ResponseStatus == "" && usage.ResponseStatus != "" {
			result.ResponseStatus = usage.ResponseStatus
		}
	}
	if result.Model == "" {
		result.Model = fallbackModel
	}
	if result.ResponseStatus == "" {
		result.ResponseStatus = "incomplete"
	}
	return result
}

func copyCustomHeaders(dst http.ResponseWriter, src http.Header) {
	for key, values := range src {
		if strings.EqualFold(key, "Content-Length") || strings.EqualFold(key, "Transfer-Encoding") || strings.EqualFold(key, "Connection") || strings.EqualFold(key, "Set-Cookie") {
			continue
		}
		for _, value := range values {
			dst.Header().Add(key, value)
		}
	}
}

func (a *App) customProvider(c *gin.Context, conn Connection, keyID, accountID, model, path string, body []byte) {
	if !customPathAllowed(conn, path) {
		fail(c, 404, "This connection does not support that API transport.")
		return
	}
	if path == "/v1/models" {
		models := append([]string(nil), conn.Models...)
		if len(models) == 0 {
			models, _ = a.customModels(c.Request.Context(), conn)
		}
		allowed := c.Request.Context().Value(customAllowedModelsKey{})
		grantModels, _ := allowed.([]string)
		data := make([]gin.H, 0, len(models))
		for _, id := range models {
			if grantModels == nil || contains(grantModels, id) {
				data = append(data, gin.H{"id": id, "object": "model"})
			}
		}
		c.JSON(200, gin.H{"object": "list", "data": data})
		return
	}
	var requestBody map[string]any
	if json.Unmarshal(body, &requestBody) != nil {
		fail(c, 400, "Custom provider request body is invalid.")
		return
	}
	stream, _ := requestBody["stream"].(bool)
	supportsStreaming, supportsNonStreaming := customCapabilities(conn)
	if stream && !supportsStreaming {
		fail(c, 400, "This custom connection does not support streaming responses.")
		return
	}
	if !stream && !supportsNonStreaming {
		fail(c, 400, "This custom connection does not support non-streaming responses.")
		return
	}
	endpoint, err := customEndpoint(conn.BaseURL, customProviderPath(path))
	if err != nil {
		fail(c, 502, "Custom provider URL is invalid.")
		return
	}
	request, err := http.NewRequestWithContext(c.Request.Context(), c.Request.Method, endpoint, bytes.NewReader(body))
	if err != nil {
		fail(c, 502, "Could not create custom provider request.")
		return
	}
	request.Header.Set("Authorization", "Bearer "+conn.APIKey)
	request.Header.Set("Content-Type", c.GetHeader("Content-Type"))
	if accept := c.GetHeader("Accept"); accept != "" {
		request.Header.Set("Accept", accept)
	}
	started := time.Now()
	requestID := token()[:24]
	response, err := customHTTPClient().Do(request)
	if err != nil {
		a.logRequest(RequestLog{ID: requestID, At: now(), ConnectionID: conn.ID, KeyID: keyID, AccountID: accountID, Model: model, Provider: conn.Provider, Transport: "HTTP", Status: 502, DurationMs: time.Since(started).Milliseconds(), ResponseStatus: "failed", ErrorCode: "custom_upstream_transport"})
		fail(c, 502, "Custom provider request failed.")
		return
	}
	defer response.Body.Close()
	copyCustomHeaders(c.Writer, response.Header)
	if stream {
		c.Status(response.StatusCode)
		var captured bytes.Buffer
		var streamReadErr error
		reader := make([]byte, 32<<10)
		for {
			n, readErr := response.Body.Read(reader)
			if n > 0 {
				chunk := reader[:n]
				_, _ = captured.Write(chunk)
				_, _ = c.Writer.Write(chunk)
				if flusher, ok := c.Writer.(http.Flusher); ok {
					flusher.Flush()
				}
			}
			if readErr != nil {
				streamReadErr = readErr
				break
			}
		}
		usage := usageFromSSE(captured.Bytes(), model)
		if streamReadErr != nil && streamReadErr != io.EOF && usage.ResponseStatus == "completed" {
			usage.ResponseStatus = "incomplete"
		}
		a.logCustomRequest(requestID, started, conn, keyID, accountID, model, response.StatusCode, "SSE", usage)
		return
	}
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 128<<20))
	if readErr != nil {
		a.logRequest(RequestLog{ID: requestID, At: now(), ConnectionID: conn.ID, KeyID: keyID, AccountID: accountID, Model: model, Provider: conn.Provider, Transport: "HTTP", Status: 502, DurationMs: time.Since(started).Milliseconds(), ResponseStatus: "incomplete", ErrorCode: "custom_upstream_read"})
		fail(c, 502, "Could not read custom provider response.")
		return
	}
	usage := usageFromJSON(responseBody, model)
	if usage.ResponseStatus == "" {
		if response.StatusCode >= 400 {
			usage.ResponseStatus = "failed"
		} else {
			usage.ResponseStatus = "completed"
		}
	}
	a.logCustomRequest(requestID, started, conn, keyID, accountID, model, response.StatusCode, "HTTP", usage)
	c.Status(response.StatusCode)
	_, _ = c.Writer.Write(responseBody)
}

type customAllowedModelsKey struct{}

func (a *App) logCustomRequest(id string, started time.Time, conn Connection, keyID, accountID, model string, status int, transport string, usage customUsage) {
	entry := RequestLog{ID: id, At: now(), ConnectionID: conn.ID, KeyID: keyID, AccountID: accountID, Model: model, Provider: conn.Provider, Transport: transport, Status: status, ResponseStatus: usage.ResponseStatus, DurationMs: time.Since(started).Milliseconds()}
	if usage.Model != "" {
		entry.Model = usage.Model
	}
	if status >= 400 {
		entry.ErrorCode = "custom_upstream_error"
	} else if usage.ResponseStatus == "incomplete" {
		entry.ErrorCode = "custom_upstream_incomplete"
	} else if usage.ResponseStatus == "failed" {
		entry.ErrorCode = "custom_upstream_failed"
	}
	if usage.Tokens != nil {
		entry.Tokens = usage.Tokens
		cost := estimateCost(conn.Provider, entry.Model, usage.ServiceTier, *usage.Tokens)
		entry.Cost = &cost
	}
	a.logRequest(entry)
}
