package funnel

import (
	"crypto/subtle"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

func (a *App) keyWidgetToken(c *gin.Context, id string, issue bool) {
	value := "sw-" + token()
	status := http.StatusBadRequest
	err := a.store.change(func(d *diskState) error {
		key, ok := d.Keys[id]
		if !ok {
			status = http.StatusNotFound
			return fmt.Errorf("Key not found.")
		}
		if issue && (key.ArchivedAt != nil || key.ExpiresAt != nil && !key.ExpiresAt.After(now())) {
			return fmt.Errorf("Restore or extend this key before creating a widget link.")
		}
		key.WidgetHash = ""
		if issue {
			key.WidgetHash = digest(value)
		}
		d.Keys[id] = key
		status = http.StatusInternalServerError
		return nil
	})
	if err != nil {
		if status == http.StatusInternalServerError {
			fail(c, status, "Could not save widget settings.")
		} else {
			fail(c, status, err.Error())
		}
		return
	}
	if issue {
		c.JSON(http.StatusCreated, gin.H{"path": "/widget/" + id + "#" + value})
	} else {
		c.JSON(http.StatusOK, gin.H{"revoked": true})
	}
}

type widgetTotals struct {
	Tokens   int64   `json:"tokens"`
	CostUSD  float64 `json:"costUSD"`
	Requests int     `json:"requests"`
}

type widgetRecent struct {
	At     time.Time `json:"at"`
	Model  string    `json:"model"`
	Tokens *int64    `json:"tokens"`
	Status int       `json:"status"`
}

type widgetPoint struct {
	At              time.Time `json:"at"`
	TokensPerSecond float64   `json:"tokensPerSecond"`
}

type widgetSnapshot struct {
	Name                  string         `json:"name"`
	Enabled               bool           `json:"enabled"`
	GeneratedAt           time.Time      `json:"generatedAt"`
	Quotas                []keyQuota     `json:"quotas"`
	Totals                widgetTotals   `json:"totals"`
	TokensPerSecond       float64        `json:"tokensPerSecond"`
	TokensPerSecond10m    float64        `json:"tokensPerSecond10m"`
	CostPerSecond10m      float64        `json:"costPerSecond10m"`
	RequestsPerSecond10m  float64        `json:"requestsPerSecond10m"`
	OutputTokensPerSecond *float64       `json:"outputTokensPerSecond"`
	Series                []widgetPoint  `json:"series"`
	Recent                []widgetRecent `json:"recent"`
	Daily                 []DailyUsage   `json:"daily"`
	Hourly                []DailyUsage   `json:"hourly"`
}

func widgetHistory(source map[string]DailyUsage, id string) []DailyUsage {
	result := []DailyUsage{}
	for _, row := range source {
		if row.KeyID != id {
			continue
		}
		totals := row.UsageTotals
		if totals.Confirmed != nil {
			totals = *totals.Confirmed
		} else if totals.Cost.Estimated || totals.EstimatedRequests > 0 {
			totals = UsageTotals{}
		}
		result = append(result, DailyUsage{Day: row.Day, Hour: row.Hour, Provider: row.Provider, UsageTotals: UsageTotals{
			Tokens: totals.Tokens, Requests: totals.Requests, Unpriced: totals.Unpriced,
			Cost: Cost{Min: totals.Cost.Min, Max: totals.Cost.Max, Input: totals.Cost.Input, CacheRead: totals.Cost.CacheRead, CacheWrite: totals.Cost.CacheWrite, Output: totals.Cost.Output, Reasoning: totals.Cost.Reasoning, Priced: totals.Cost.Priced},
		}})
	}
	sort.Slice(result, func(first, second int) bool {
		if result[first].Day != result[second].Day {
			return result[first].Day < result[second].Day
		}
		if result[first].Hour != result[second].Hour {
			return result[first].Hour < result[second].Hour
		}
		return result[first].Provider < result[second].Provider
	})
	return result
}

func widgetUsage(d diskState, key Key, at time.Time) widgetSnapshot {
	result := widgetSnapshot{Name: key.Name, Enabled: key.Enabled, GeneratedAt: at, Quotas: keyQuotas(d, key, at), Series: []widgetPoint{}, Recent: []widgetRecent{}}
	result.Daily = widgetHistory(d.KeyDaily, key.ID)
	result.Hourly = widgetHistory(d.KeyHourly, key.ID)
	totals := d.KeyUsage[key.ID]
	if totals.Confirmed != nil {
		totals = *totals.Confirmed
	} else if totals.Cost.Estimated || totals.EstimatedRequests > 0 {
		totals = UsageTotals{}
	}
	result.Totals = widgetTotals{Tokens: totals.Tokens.Total, CostUSD: totals.Cost.Max, Requests: totals.Requests}
	start := at.Add(-5 * time.Minute)
	for index := 0; index < 10; index++ {
		result.Series = append(result.Series, widgetPoint{At: start.Add(time.Duration(index+1) * 30 * time.Second)})
	}
	rows := []RequestLog{}
	for _, request := range d.Requests {
		if request.KeyID == key.ID && !request.At.After(at) {
			rows = append(rows, request)
		}
	}
	sort.Slice(rows, func(first, second int) bool { return rows[first].At.After(rows[second].At) })
	var output int64
	var seconds float64
	for _, request := range rows {
		measured := request.Tokens != nil && !request.UsageMissing && request.Tokens.Unclassified == 0 && (request.Cost == nil || !request.Cost.Estimated)
		if len(result.Recent) < 8 {
			item := widgetRecent{At: request.At, Model: request.Model, Status: request.Status}
			if measured {
				value := request.Tokens.Total
				item.Tokens = &value
			}
			result.Recent = append(result.Recent, item)
		}
		completed := request.At.Add(time.Duration(request.DurationMs) * time.Millisecond)
		if completed.After(at) || completed.Before(at.Add(-10*time.Minute)) || request.Status < 200 || request.Status >= 400 || request.ErrorCode != "" {
			continue
		}
		result.RequestsPerSecond10m += 1.0 / 600
		if !measured {
			continue
		}
		result.TokensPerSecond10m += float64(request.Tokens.Total) / 600
		if request.Cost != nil && request.Cost.Priced {
			result.CostPerSecond10m += request.Cost.Max / 600
		}
		if completed.Before(at.Add(-5 * time.Minute)) {
			continue
		}
		result.TokensPerSecond += float64(request.Tokens.Total) / 300
		index := int(completed.Sub(start) / (30 * time.Second))
		if index == len(result.Series) && completed.Equal(at) {
			index--
		}
		if index >= 0 && index < len(result.Series) {
			result.Series[index].TokensPerSecond += float64(request.Tokens.Total) / 30
		}
		elapsed := request.DurationMs - request.TTFTMs
		if request.TTFTMs > 0 && elapsed > 0 && request.Tokens.Output > 0 {
			output += request.Tokens.Output
			seconds += float64(elapsed) / 1000
		}
	}
	if seconds > 0 {
		value := math.Round(float64(output)/seconds*10) / 10
		result.OutputTokensPerSecond = &value
	}
	return result
}

func (a *App) widgetData(c *gin.Context, id string) {
	c.Header("Vary", "Authorization")
	if c.Request.Method != http.MethodGet {
		c.Header("Allow", http.MethodGet)
		fail(c, http.StatusMethodNotAllowed, "Widget data is read-only.")
		return
	}
	value := bearer(c.Request)
	d := a.store.read()
	key, ok := d.Keys[id]
	if !ok || len(value) != 67 || !strings.HasPrefix(value, "sw-") || key.WidgetHash == "" || subtle.ConstantTimeCompare([]byte(key.WidgetHash), []byte(digest(value))) != 1 || key.ArchivedAt != nil || key.ExpiresAt != nil && !key.ExpiresAt.After(now()) {
		fail(c, http.StatusUnauthorized, "This widget link is invalid, expired, or revoked.")
		return
	}
	c.JSON(http.StatusOK, widgetUsage(d, key, now()))
}
