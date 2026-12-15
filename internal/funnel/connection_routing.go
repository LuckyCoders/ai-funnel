package funnel

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

type ConnectorRouting struct {
	Weight                float64 `json:"weight"`
	MaxConcurrentRequests *int    `json:"maxConcurrentRequests"`
}

func (r ConnectorRouting) weight() float64 {
	if r.Weight == 0 {
		return 1
	}
	return r.Weight
}

type routeHealthKey struct{ Connection, Account, Model string }
type routeCooldown struct {
	Until    time.Time
	Failures int
	Probing  bool
}

func (a *App) connectorRouting(c *gin.Context, id string) {
	var input struct {
		Weight                *float64        `json:"weight"`
		MaxConcurrentRequests json.RawMessage `json:"maxConcurrentRequests"`
	}
	if !decode(c, &input) {
		return
	}
	if input.Weight == nil && input.MaxConcurrentRequests == nil {
		fail(c, 400, "Supply connector routing settings.")
		return
	}
	status := 400
	var result Connection
	err := a.store.change(func(d *diskState) error {
		conn, exists := d.Connections[id]
		if !exists {
			status = 404
			return fmt.Errorf("Connection not found.")
		}
		if input.Weight != nil {
			if math.IsNaN(*input.Weight) || math.IsInf(*input.Weight, 0) || *input.Weight < .01 || *input.Weight > 1000 {
				return fmt.Errorf("Relative capacity must be between 0.01 and 1000.")
			}
			conn.ConnectorRouting.Weight = *input.Weight
		}
		if input.MaxConcurrentRequests != nil {
			var limit *int
			if json.Unmarshal(input.MaxConcurrentRequests, &limit) != nil || limit != nil && (*limit < 1 || *limit > 100000) {
				return fmt.Errorf("Concurrent request limit must be from 1 to 100000, or null for no limit.")
			}
			conn.ConnectorRouting.MaxConcurrentRequests = limit
		}
		d.Connections[id], result = conn, conn
		status = 500
		return nil
	})
	if err != nil {
		if status == 500 {
			fail(c, 500, "Could not save connector routing.")
		} else {
			fail(c, status, err.Error())
		}
		return
	}
	c.JSON(200, a.publicConnection(result))
}

func retryTime(value string, at time.Time) time.Time {
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 {
		return at.Add(time.Duration(min(seconds, 30*86400)) * time.Second)
	}
	if date, err := http.ParseTime(value); err == nil && date.After(at) {
		return date
	}
	return time.Time{}
}

func (a *App) noteRouteResult(connection, account, model string, status int, retryAfter string) {
	key := routeHealthKey{connection, account, model}
	a.routeMu.Lock()
	defer a.routeMu.Unlock()
	if status >= 200 && status < 400 {
		delete(a.routeCooldowns, key)
		return
	}
	if status != 429 && status != 502 && status != 503 && status != 504 {
		return
	}
	if a.routeCooldowns == nil {
		a.routeCooldowns = map[routeHealthKey]routeCooldown{}
	}
	previous := a.routeCooldowns[key]
	previous.Failures = min(previous.Failures+1, 6)
	at := now()
	until := at.Add(time.Duration(1<<previous.Failures) * time.Second)
	if requested := retryTime(retryAfter, at); requested.After(until) {
		until = requested
	}
	previous.Until, previous.Probing = until, false
	a.routeCooldowns[key] = previous
}

// The caller holds routeMu. A cooled account admits one probe at a time.
func (a *App) customAccountAvailable(connection, account, model string, reserve bool) bool {
	if model == "" {
		return true
	} // Discovery is permission/catalog information.
	key := routeHealthKey{connection, account, model}
	health, exists := a.routeCooldowns[key]
	if !exists {
		return true
	}
	if health.Until.After(now()) || health.Probing {
		return false
	}
	if reserve {
		health.Probing = true
		a.routeCooldowns[key] = health
	}
	return true
}

func (a *App) pickCustomRoute(conn Connection, allowed []string, model string, reserve bool) *CustomAccount {
	a.routeMu.Lock()
	defer a.routeMu.Unlock()
	var picked *CustomAccount
	for i := range conn.CustomAccounts {
		account := &conn.CustomAccounts[i]
		if !account.Enabled || allowed != nil && !contains(allowed, account.ID) || !a.customAccountAvailable(conn.ID, account.ID, model, false) {
			continue
		}
		if picked == nil || account.LastUsedAt == nil && picked.LastUsedAt != nil || account.LastUsedAt != nil && picked.LastUsedAt != nil && account.LastUsedAt.Before(*picked.LastUsedAt) {
			picked = account
		}
	}
	if picked != nil && reserve {
		a.customAccountAvailable(conn.ID, picked.ID, model, true)
	}
	return picked
}

func (a *App) claimCustomProbe(connection, account, model string) bool {
	a.routeMu.Lock()
	defer a.routeMu.Unlock()
	return a.customAccountAvailable(connection, account, model, true)
}

func (a *App) releaseRouteProbe(connection, account, model string) {
	a.routeMu.Lock()
	defer a.routeMu.Unlock()
	key := routeHealthKey{connection, account, model}
	if health, exists := a.routeCooldowns[key]; exists && health.Probing {
		health.Probing = false
		a.routeCooldowns[key] = health
	}
}

func (a *App) keyRouteRetryAt(keyID, model string) time.Time {
	key := a.store.read().Keys[keyID]
	a.routeMu.Lock()
	defer a.routeMu.Unlock()
	var earliest time.Time
	for _, grant := range key.Grants {
		if grant.Models != nil && !contains(grant.Models, model) {
			continue
		}
		for route, health := range a.routeCooldowns {
			if route.Connection == grant.ConnectionID && route.Model == model && (grant.AccountIDs == nil || contains(grant.AccountIDs, route.Account)) {
				until := health.Until
				if health.Probing && !until.After(now()) {
					until = now().Add(time.Second)
				}
				if until.After(now()) && (earliest.IsZero() || until.Before(earliest)) {
					earliest = until
				}
			}
		}
	}
	return earliest
}

func failRouteUnavailable(c *gin.Context, at time.Time, message string) {
	c.Header("Retry-After", strconv.FormatInt(max(1, int64(math.Ceil(at.Sub(now()).Seconds()))), 10))
	fail(c, 429, message)
}
