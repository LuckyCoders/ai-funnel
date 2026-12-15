package funnel

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type keyQuota struct {
	ID          string   `json:"id"`
	Unit        string   `json:"unit"`
	Limit       int64    `json:"limit"`
	Used        int64    `json:"used"`
	Reserved    int64    `json:"reserved"`
	Remaining   *int64   `json:"remaining"`
	UsedPercent *float64 `json:"usedPercent"`
	Reached     bool     `json:"reached"`
	Unresolved  bool     `json:"unresolved"`
	ResetsAt    int64    `json:"resetsAt"`
}

func keyQuotas(d diskState, key Key, at time.Time) []keyQuota {
	snapshot := keyBudgetSnapshot(d, key.ID, at)
	unresolved := unresolvedBudgetLimits(d, key, at)
	result := []keyQuota{}
	add := func(id, unit string, limit *int64, used, reserved int64, reset time.Time) {
		if limit == nil {
			return
		}
		q := keyQuota{ID: id, Unit: unit, Limit: *limit, Used: used, Reserved: reserved, ResetsAt: reset.Unix(), Unresolved: slices.Contains(unresolved, id)}
		// Subtraction avoids overflowing large configured token caps.
		remaining := max(int64(0), *limit-used)
		q.Reached = used >= *limit || reserved >= remaining
		remaining = max(int64(0), remaining-reserved)
		if !q.Unresolved {
			q.Remaining = &remaining
			percent := 100.0
			if *limit > 0 {
				percent = math.Min(100, (float64(used)+float64(reserved))/float64(*limit)*100)
			}
			q.UsedPercent = &percent
		}
		result = append(result, q)
	}
	for _, period := range []string{"day", "week", "month"} {
		prefix := "daily"
		tokens, cost := key.DailyTokenLimit, key.DailyCostLimitUSD
		if period == "month" {
			prefix = "monthly"
			tokens, cost = key.MonthlyTokenLimit, key.MonthlyCostLimitUSD
		}
		if period == "week" {
			prefix = "weekly"
			tokens, cost = key.WeeklyTokenLimit, key.WeeklyCostLimitUSD
		}
		values := snapshot[period].(map[string]KeyBudgetUsage)
		reset := snapshot[period+"ResetsAt"].(time.Time)
		add(prefix+"_token_limit", "tokens", tokens, values["used"].Tokens, values["reserved"].Tokens, reset)
		if cost != nil {
			limit := usdMicrosFloor(*cost)
			add(prefix+"_cost_limit", "usd_micros", &limit, values["used"].CostMicros, values["reserved"].CostMicros, reset)
		}
	}
	if key.DailyLimit != nil {
		limit := int64(*key.DailyLimit)
		add("daily_request_limit", "requests", &limit, int64(d.Usage[usageID(key.ID)]), 0, snapshot["dayResetsAt"].(time.Time))
	}
	return result
}

func writeKeyQuotaHeaders(c *gin.Context, quotas []keyQuota) {
	for _, q := range quotas {
		prefix := "X-Funnel-Key-" + strings.ReplaceAll(q.ID, "_", "-")
		c.Header(prefix+"-Limit", strconv.FormatInt(q.Limit, 10))
		c.Header(prefix+"-Used", strconv.FormatInt(q.Used, 10))
		c.Header(prefix+"-Reserved", strconv.FormatInt(q.Reserved, 10))
		c.Header(prefix+"-Reset-At", strconv.FormatInt(q.ResetsAt, 10))
		if q.Remaining != nil {
			c.Header(prefix+"-Remaining", strconv.FormatInt(*q.Remaining, 10))
		}
		if q.UsedPercent != nil {
			codex := "X-Funnel-Key-" + strings.ReplaceAll(q.ID, "_", "-")
			c.Header(codex+"-Limit-Name", "API key "+strings.ReplaceAll(q.ID, "_", " "))
			c.Header(codex+"-Primary-Used-Percent", strconv.FormatFloat(*q.UsedPercent, 'f', 2, 64))
			minutes := int64(1440)
			if strings.HasPrefix(q.ID, "weekly_") {
				minutes = 7 * 1440
			}
			if strings.HasPrefix(q.ID, "monthly_") {
				reset := time.Unix(q.ResetsAt, 0).UTC()
				minutes = int64(reset.Sub(reset.AddDate(0, -1, 0)).Minutes())
			}
			c.Header(codex+"-Primary-Window-Minutes", strconv.FormatInt(minutes, 10))
			c.Header(codex+"-Primary-Reset-At", strconv.FormatInt(q.ResetsAt, 10))
		}
	}
}

func (a *App) keyQuotaResponse(c *gin.Context, key Key) {
	at := now().UTC()
	d := a.store.read()
	quotas := keyQuotas(d, key, at)
	writeKeyQuotaHeaders(c, quotas)
	start := time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)
	// Codex's provider usage contract accepts exactly one monthly USD period.
	var limit any
	used := int64(0)
	reached := false
	for _, q := range quotas {
		reached = reached || q.Reached || q.Unresolved
		if q.ID == "monthly_cost_limit" {
			limit = gin.H{"amount": quotaUSD(q.Limit), "unit": "usd"}
		}
	}
	month := keyBudgetSnapshot(d, key.ID, at)["month"].(map[string]KeyBudgetUsage)
	used = month["used"].CostMicros
	c.JSON(200, gin.H{"reached": reached, "quotas": quotas, "usage_periods": []any{gin.H{
		"period": "month", "period_start": start.Unix(), "period_end": start.AddDate(0, 1, 0).Unix(),
		"current_usage_amount": gin.H{"amount": quotaUSD(used), "unit": "usd"}, "effective_usage_limit": limit,
	}}})
}

func quotaUSD(micros int64) string { return fmt.Sprintf("%d.%06d", micros/1_000_000, micros%1_000_000) }

func isKeyQuotaPath(path, method string) bool {
	return method == "GET" && (path == "/v1/usage/me" || path == "/backend-api/codex/usage/me")
}
