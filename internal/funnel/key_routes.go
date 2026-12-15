package funnel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type keyCandidate struct {
	connection Connection
	models     []string
	names      map[string]string
}

func (app *App) beginConnection(conn Connection) (func(), bool) {
	app.routeMu.Lock()
	if limit := conn.ConnectorRouting.MaxConcurrentRequests; limit != nil && app.routeLoads[conn.ID] >= *limit {
		app.routeMu.Unlock()
		return nil, false
	}
	app.reserveConnection(conn.ID)
	app.routeMu.Unlock()
	return func() { app.endConnection(conn.ID) }, true
}

func (app *App) reserveConnection(id string) {
	if app.routeLoads == nil {
		app.routeLoads = map[string]int{}
	}
	if app.routeLast == nil {
		app.routeLast = map[string]uint64{}
	}
	app.routeClock++
	app.routeLoads[id]++
	app.routeLast[id] = app.routeClock
}

func (app *App) endConnection(id string) {
	app.routeMu.Lock()
	app.routeLoads[id]--
	if app.routeLoads[id] == 0 {
		delete(app.routeLoads, id)
	}
	app.routeMu.Unlock()
}

func (app *App) pickKeyConnection(candidates []keyCandidate) (Connection, bool) {
	app.routeMu.Lock()
	defer app.routeMu.Unlock()
	var picked Connection
	for _, candidate := range candidates {
		id := candidate.connection.ID
		if limit := candidate.connection.ConnectorRouting.MaxConcurrentRequests; limit != nil && app.routeLoads[id] >= *limit {
			continue
		}
		load := float64(app.routeLoads[id]) / candidate.connection.ConnectorRouting.weight()
		pickedLoad := float64(app.routeLoads[picked.ID]) / picked.ConnectorRouting.weight()
		if picked.ID == "" || load < pickedLoad ||
			(load == pickedLoad && app.routeLast[id] < app.routeLast[picked.ID]) {
			picked = candidate.connection
		}
	}
	if picked.ID == "" {
		return Connection{}, false
	}
	app.reserveConnection(picked.ID)
	return picked, true
}

func (app *App) keyCandidates(request *gin.Context, key Key, path, model string, isWS bool, stream bool) ([]keyCandidate, error) {
	state := app.store.read()
	candidates := []keyCandidate{}
	for _, grant := range key.Grants {
		conn, exists := state.Connections[grant.ConnectionID]
		if !exists || !conn.Enabled || (model != "" && grant.Models != nil && !contains(grant.Models, model)) {
			continue
		}
		if isWS {
			customWS := conn.isCustom() && conn.WireAPI == customWireResponses && conn.SupportsStreaming && conn.SupportsWebSockets && path == "/v1/responses"
			if conn.Provider != "codex" && !customWS {
				continue
			}
		} else if !allowedPath(conn.Provider, path, request.Request.Method) {
			continue
		}
		if conn.isCustom() && request.Request.Method == "POST" {
			if (path == "/v1/responses") != (conn.WireAPI == customWireResponses) ||
				(stream && !conn.SupportsStreaming) || (!stream && !conn.SupportsNonStreaming) {
				continue
			}
		}
		_, currentGrant, _, status, _ := app.authorizeProvider(conn.Provider, conn.ID, bearer(request.Request), model, false, nil)
		if status != http.StatusOK {
			continue
		}
		models, names := conn.Models, map[string]string{}
		if !conn.isCustom() {
			ids := []string{}
			routing, _ := app.store.routingInputs(conn.Provider, nil)
			if currentGrant.Routing != nil {
				routing = *currentGrant.Routing
			}
			for _, account := range app.core.List() {
				if model != "" {
					if account.Unavailable && account.NextRetryAfter.After(now()) {
						continue
					}
					if status := account.ModelStates[model]; status != nil && status.Unavailable && status.NextRetryAfter.After(now()) {
						continue
					}
					if currentGrant.SubscriptionOnly && quotaFor(conn.Provider, model, state.Snapshots[account.ID], account, now()).exhausted {
						continue
					}
				}
				if account.Provider == conn.Provider && !account.Disabled && account.Status != core.StatusDisabled &&
					!state.Archived[account.ID] && !state.Snapshots[account.ID].SignedOut &&
					!core.HasUnauthorizedAuthFailure(account) && !core.HasDisabledInvalidGrantFailure(account) && !core.HasClaudeAccountOnHoldDisabled(account) &&
					(routing.Strategy != "single_account" || routing.AccountID == account.ID) &&
					(currentGrant.AccountIDs == nil || contains(currentGrant.AccountIDs, account.ID)) {
					ids = append(ids, account.ID)
				}
			}
			if len(ids) == 0 {
				continue
			}
			var err error
			models, names, err = app.providerModels(request.Request.Context(), conn.Provider, ids)
			if err != nil {
				return nil, fmt.Errorf("Provider model catalog unavailable.")
			}
		}
		allowed := []string{}
		for _, id := range models {
			if currentGrant.Models == nil || contains(currentGrant.Models, id) {
				allowed = append(allowed, id)
			}
		}
		if model == "" || contains(allowed, model) {
			candidates = append(candidates, keyCandidate{connection: conn, models: allowed, names: names})
		}
	}
	sort.Slice(candidates, func(first, second int) bool {
		return candidates[first].connection.ID < candidates[second].connection.ID
	})
	return candidates, nil
}

func (app *App) keyProvider(request *gin.Context) {
	parts := strings.SplitN(strings.TrimPrefix(request.Request.URL.Path, "/keys/"), "/", 2)
	if len(parts) != 2 || parts[0] == "" {
		fail(request, 404, "Key route not found.")
		return
	}
	key, exists := app.store.read().Keys[parts[0]]
	value := bearer(request.Request)
	if !exists || value == "" || key.Hash != digest(value) || !key.Enabled || key.ArchivedAt != nil ||
		(key.ExpiresAt != nil && !key.ExpiresAt.After(now())) {
		fail(request, 401, "Supply the active client key belonging to this URL.")
		return
	}
	path := "/" + parts[1]
	if isKeyQuotaPath(path, request.Request.Method) {
		app.keyQuotaResponse(request, key)
		return
	}
	writeKeyQuotaHeaders(request, keyQuotas(app.store.read(), key, now()))
	isWS := websocket.IsWebSocketUpgrade(request.Request) && request.Request.Method == "GET" &&
		(path == "/v1/responses" || path == "/backend-api/codex/responses")
	if !isWS && !allowedPath("custom", path, request.Request.Method) && !allowedPath("codex", path, request.Request.Method) && !allowedPath("claude", path, request.Request.Method) {
		fail(request, 404, "Key route not available.")
		return
	}
	var body []byte
	var payload struct {
		Model              string          `json:"model"`
		Stream             bool            `json:"stream"`
		PreviousResponseID json.RawMessage `json:"previous_response_id"`
		Conversation       json.RawMessage `json:"conversation"`
	}
	if request.Request.Method == "POST" {
		var status int
		var err error
		limit := app.store.providerBodyLimit(value)
		body, status, err = readProviderBody(request, limit)
		if err != nil {
			message := "Invalid compressed request body."
			if status == 413 {
				message = requestBodyLimitMessage(limit)
			} else if status == 415 {
				message = "Supported request encodings: gzip, zstd."
			}
			fail(request, status, message)
			return
		}
		if json.Unmarshal(body, &payload) != nil || payload.Model == "" || !plainPolicyFields(body, "previous_response_id", "conversation") {
			fail(request, 400, "Supply a model and use model and stream fields once each, in lower case.")
			return
		}
	}
	var pinned *ResponseAffinity
	if request.Request.Method == "POST" {
		var affinityErr error
		pinned, affinityErr = findResponseAffinity(app.store.read(), key.ID, payload.PreviousResponseID, payload.Conversation)
		if affinityErr != nil {
			fail(request, 409, affinityErr.Error())
			return
		}
	}
	candidates, err := app.keyCandidates(request, key, path, payload.Model, isWS, payload.Stream)
	if err != nil {
		fail(request, 502, err.Error())
		return
	}
	if request.Request.Method == "GET" && !isWS {
		byID := map[string]string{}
		for _, candidate := range candidates {
			for _, id := range candidate.models {
				if _, exists := byID[id]; !exists {
					byID[id] = candidate.names[id]
				}
			}
		}
		ids := make([]string, 0, len(byID))
		for id := range byID {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		models := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			name := byID[id]
			if name == "" {
				name = id
			}
			models = append(models, map[string]any{"id": id, "object": "model", "type": "model", "display_name": name})
		}
		if path == "/backend-api/codex/models" {
			request.JSON(200, openai.CodexClientModelsResponse(models))
		} else {
			var firstID, lastID any
			if len(ids) > 0 {
				firstID, lastID = ids[0], ids[len(ids)-1]
			}
			request.JSON(200, gin.H{"object": "list", "data": models, "has_more": false, "first_id": firstID, "last_id": lastID})
		}
		return
	}
	if pinned != nil {
		kept := candidates[:0]
		for _, candidate := range candidates {
			if candidate.connection.ID == pinned.ConnectionID {
				kept = append(kept, candidate)
			}
		}
		candidates = kept
		if len(candidates) == 0 {
			fail(request, 409, "The upstream for this state reference is unavailable or no longer permitted.")
			return
		}
	}
	if len(candidates) == 0 {
		if retry := app.keyRouteRetryAt(key.ID, payload.Model); !retry.IsZero() {
			failRouteUnavailable(request, retry, "All permitted upstream accounts are cooling down.")
			return
		}
		fail(request, 503, "No permitted connection currently serves this model and API.")
		return
	}
	if isWS && len(candidates) != 1 {
		app.keyWebsocket(request, key, path)
		return
	}
	requestID := token()[:24]
	for len(candidates) > 0 {
		conn, ok := app.pickKeyConnection(candidates)
		if !ok {
			failRouteUnavailable(request, now().Add(time.Second), "All permitted connectors are at their concurrent request limit.")
			return
		}
		selected, grant, keyID, status, message := app.authorizeProvider(conn.Provider, conn.ID, value, payload.Model, !isWS && request.Request.Method == "POST", nil, pinned)
		if status == 200 {
			defer app.endConnection(conn.ID)
			app.serveAuthorizedProvider(request, selected, grant, keyID, path, body, payload.Model, isWS, true, requestID)
			return
		}
		app.endConnection(conn.ID)
		if status == 401 || status == 429 {
			fail(request, status, message)
			return
		}
		// No request was sent and no request slot was committed. Only these
		// pre-dispatch failures can try another explicitly granted connector.
		app.logRequest(RequestLog{ID: token()[:24], ParentID: requestID, At: now(), KeyID: key.ID, ConnectionID: conn.ID, Provider: conn.Provider, Model: payload.Model, Status: status, ErrorCode: "route_unavailable_before_dispatch"})
		remaining := candidates[:0]
		for _, candidate := range candidates {
			if candidate.connection.ID != conn.ID {
				remaining = append(remaining, candidate)
			}
		}
		candidates = remaining
	}
	if retry := app.keyRouteRetryAt(key.ID, payload.Model); !retry.IsZero() {
		failRouteUnavailable(request, retry, "All permitted upstream accounts are cooling down.")
		return
	}
	fail(request, 503, "No permitted connection remains available before dispatch.")
}
