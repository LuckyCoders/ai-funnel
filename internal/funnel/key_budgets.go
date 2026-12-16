package funnel

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

var errKeyBudgetExceeded = errors.New("API key budget exceeded")
var errKeyBudgetUnpriced = errors.New("model price unavailable for cost-limited API key")

type keyBudgetBlock struct {
	Code      string    `json:"code"`
	Used      int64     `json:"used"`
	Reserved  int64     `json:"reserved"`
	Requested int64     `json:"requested"`
	Limit     int64     `json:"limit"`
	Unit      string    `json:"unit"`
	ResetsAt  time.Time `json:"resetsAt"`
}

type keyBudgetExceeded struct{ Limits []keyBudgetBlock }

type keyBudgetUnresolved struct{ Limits []string }

func (e *keyBudgetUnresolved) Error() string {
	return "This key has prior requests with unknown usage, so its budget balance cannot be determined. Ask the administrator to settle unresolved usage before retrying. This does not mean the configured limit has been spent; raising it will not resolve missing usage."
}
func (e *keyBudgetUnresolved) StatusCode() int { return 429 }

func (e *keyBudgetExceeded) Error() string   { return errKeyBudgetExceeded.Error() }
func (e *keyBudgetExceeded) Unwrap() error   { return errKeyBudgetExceeded }
func (e *keyBudgetExceeded) StatusCode() int { return 429 }

func failKeyBudget(c *gin.Context, err error) {
	status, detail := keyBudgetAPIError(err)
	if seconds, ok := detail["resets_in_seconds"].(int64); ok {
		c.Header("Retry-After", strconv.FormatInt(seconds, 10))
	}
	c.JSON(status, gin.H{"error": detail})
}

func keyBudgetAPIError(err error) (int, gin.H) {
	var unresolved *keyBudgetUnresolved
	if errors.As(err, &unresolved) {
		at := now().UTC()
		var reset time.Time
		for _, limit := range unresolved.Limits {
			var candidate time.Time
			switch {
			case strings.HasPrefix(limit, "daily_"):
				candidate = at.Truncate(24 * time.Hour).Add(24 * time.Hour)
			case strings.HasPrefix(limit, "weekly_"):
				candidate = budgetWeekStart(at).AddDate(0, 0, 7)
			case strings.HasPrefix(limit, "monthly_"):
				candidate = time.Date(at.Year(), at.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			}
			if candidate.After(reset) {
				reset = candidate
			}
		}
		if reset.IsZero() {
			return 429, gin.H{"type": "usage_limit_reached", "code": "spend_limit_reached", "param": nil, "reason": "key_budget_unresolved", "message": err.Error(), "limits": unresolved.Limits}
		}
		return 429, keyLimitError("key_budget_unresolved", err.Error(), reset, max(int64(1), int64(math.Ceil(reset.Sub(at).Seconds()))), unresolved.Limits)
	}
	var invalid *keyBudgetRequestError
	if errors.As(err, &invalid) {
		var param any
		if invalid.Param != "" {
			param = invalid.Param
		}
		return 400, gin.H{"type": "invalid_request_error", "code": invalid.Code, "param": param, "message": invalid.Message}
	}
	if errors.Is(err, errKeyBudgetUnpriced) {
		return 422, gin.H{"type": "invalid_request_error", "code": "model_price_unavailable", "param": "model", "message": "A verified model price is required for a cost-limited API key. Ask the administrator to configure pricing or select a priced model."}
	}
	var exceeded *keyBudgetExceeded
	if !errors.As(err, &exceeded) {
		if errors.Is(err, errKeyBudgetExceeded) {
			return 429, gin.H{"type": "usage_limit_reached", "code": "spend_limit_reached", "param": nil, "message": err.Error(), "reason": "key_budget_exceeded"}
		}
		return 500, gin.H{"type": "server_error", "code": "internal_error", "param": nil, "message": "Could not check the API key budget. Please retry later."}
	}
	var resetsAt time.Time
	for _, limit := range exceeded.Limits {
		if limit.ResetsAt.After(resetsAt) {
			resetsAt = limit.ResetsAt
		}
	}
	seconds := max(int64(1), int64(math.Ceil(resetsAt.Sub(now()).Seconds())))
	return 429, keyLimitError("key_budget_exceeded", "This API key has reached its configured usage budget. Wait until "+resetsAt.UTC().Format(time.RFC3339)+" or ask the administrator to raise the key's limit.", resetsAt, seconds, exceeded.Limits)
}

// Codex recognizes this gateway quota response as a terminal usage limit,
// rather than a transient rate limit to retry against upstream accounts.
func keyLimitError(reason, message string, resetsAt time.Time, seconds int64, limits any) gin.H {
	return gin.H{"type": "usage_limit_reached", "code": "spend_limit_reached", "param": nil, "reason": reason,
		"message": message, "resets_at": resetsAt.Unix(), "resets_in_seconds": seconds,
		"resetsAt": resetsAt, "limits": limits}
}

const dailyKeyLimitMessage = "Daily request limit reached. Resets at midnight UTC."

func failDailyKeyLimit(c *gin.Context) {
	at := now().UTC()
	reset := time.Date(at.Year(), at.Month(), at.Day()+1, 0, 0, 0, 0, time.UTC)
	seconds := max(int64(1), int64(math.Ceil(reset.Sub(at).Seconds())))
	c.Header("Retry-After", strconv.FormatInt(seconds, 10))
	c.JSON(429, gin.H{"error": keyLimitError("daily_request_limit", dailyKeyLimitMessage, reset, seconds, nil)})
}

func (k Key) hasBudget() bool {
	return k.DailyTokenLimit != nil || k.WeeklyTokenLimit != nil || k.MonthlyTokenLimit != nil || k.DailyCostLimitUSD != nil || k.WeeklyCostLimitUSD != nil || k.MonthlyCostLimitUSD != nil
}

func (k Key) strictBudget() bool { return k.hasBudget() && k.BudgetMode != "actual" }

// Actual mode admits against recorded spending and any retained finite holds
// from strict mode. New work has no estimate or output cap, so in-flight work
// can overshoot the configured limit.
func actualBudgetCheck(d diskState, key Key, at time.Time) error {
	if limits := unresolvedBudgetLimits(d, key, at); len(limits) > 0 {
		return &keyBudgetUnresolved{Limits: limits}
	}
	var blocks []keyBudgetBlock
	for _, quota := range keyQuotas(d, key, at) {
		if quota.Unit != "requests" && (quota.Used >= quota.Limit || quota.Reserved >= quota.Limit-quota.Used) {
			blocks = append(blocks, keyBudgetBlock{Code: quota.ID, Unit: quota.Unit, Used: quota.Used, Reserved: quota.Reserved, Limit: quota.Limit, ResetsAt: time.Unix(quota.ResetsAt, 0).UTC()})
		}
	}
	if len(blocks) > 0 {
		return &keyBudgetExceeded{Limits: blocks}
	}
	return nil
}

func budgetDayKey(keyID, day string) string     { return "day|" + day + "|" + keyID }
func budgetMonthKey(keyID, month string) string { return "month|" + month + "|" + keyID }

func usdMicrosCeil(value float64) int64 {
	return int64(math.Ceil(value*1_000_000 - 1e-9))
}

func usdMicrosFloor(value float64) int64 {
	return int64(math.Floor(value * 1_000_000))
}

func releaseKeyRequestSlot(store *Store, keyID string) {
	_ = store.change(func(d *diskState) error {
		id := usageID(keyID)
		if d.Usage[id] > 0 {
			d.Usage[id]--
		}
		return nil
	})
}

// Only use before any attempt to send upstream. A transport error after Do
// begins can have an unknown outcome and must keep its reservation.
func cancelKeyBudget(store *Store, reservationID string) {
	_ = store.change(func(d *diskState) error {
		if admission, exists := d.KeyBudgetAdmissions[reservationID]; exists {
			admission.Done, admission.Settled = true, true
			d.KeyBudgetAdmissions[reservationID] = admission
		}
		reservation, ok := d.KeyBudgetReservations[reservationID]
		if !ok {
			return nil
		}
		delete(d.KeyBudgetReservations, reservationID)
		requestSlot := reservation.Day + ":" + reservation.KeyID
		if d.Usage[requestSlot] > 0 {
			d.Usage[requestSlot]--
		}
		return nil
	})
}

func keyBudgetErrorStatus(err error) int {
	status, _ := keyBudgetAPIError(err)
	return status
}

func reserveKeyBudget(store *Store, keyID, reservationID, provider, model, path string, body []byte) ([]byte, error) {
	return reserveTurnBudget(store, keyID, reservationID, provider, model, path, body, provider)
}

func reserveTurnBudget(store *Store, keyID, reservationID, provider, model, path string, body []byte, connectionID string) ([]byte, error) {
	state := store.read()
	key, ok := state.Keys[keyID]
	if !ok {
		return nil, errKeyBudgetExceeded
	}
	if !key.hasBudget() || key.BudgetMode == "actual" {
		if key.hasBudget() && (key.DailyCostLimitUSD != nil || key.WeeklyCostLimitUSD != nil || key.MonthlyCostLimitUSD != nil) && !estimateCost(provider, model, "", Tokens{}, now()).Priced {
			return nil, errKeyBudgetUnpriced
		}
		err := store.change(func(d *diskState) error {
			current, exists := d.Keys[keyID]
			if !exists || !current.Enabled || current.ArchivedAt != nil {
				return errKeyBudgetExceeded
			}
			if current.hasBudget() {
				if current.BudgetMode != "actual" {
					return fmt.Errorf("Budget policy changed; retry this request.")
				}
				if err := actualBudgetCheck(*d, current, now()); err != nil {
					return err
				}
			}
			admission := ensureBudgetAdmission(d, reservationID, keyID, now())
			if current.BudgetMode == "actual" {
				admission.estimateTurn(d, connectionID, provider, model, body)
			}
			// Persist uncertainty before dispatch without an extra full-state
			// write. Known pre-dispatch failures explicitly cancel it.
			admission.Dispatched = true
			d.KeyBudgetAdmissions[reservationID] = admission
			return nil
		})
		if err != nil {
			return nil, err
		}
		return body, nil
	}
	request, err := boundBudgetRequest(body, path)
	if err != nil {
		return nil, err
	}
	totalBound := request.inputTokenBound + request.outputTokenBound
	tokens := Tokens{Input: request.inputTokenBound, Output: request.outputTokenBound, Total: totalBound}
	cost := estimateCost(provider, model, request.serviceTier, tokens, now())
	// Cache writes can cost more than ordinary input. Reserve the highest
	// applicable input category; actual disjoint usage is reconciled later.
	for _, input := range []Tokens{{CacheRead: request.inputTokenBound, Output: request.outputTokenBound, Total: totalBound}, {CacheWrite: request.inputTokenBound, Output: request.outputTokenBound, Total: totalBound}} {
		candidate := estimateCost(provider, model, request.serviceTier, input, now())
		if candidate.Priced && candidate.Max > cost.Max {
			cost = candidate
		}
	}
	if (key.DailyCostLimitUSD != nil || key.WeeklyCostLimitUSD != nil || key.MonthlyCostLimitUSD != nil) && !cost.Priced {
		return nil, fmt.Errorf("%w: %s", errKeyBudgetUnpriced, cost.Note)
	}
	costMicros := int64(0)
	if cost.Priced {
		costMicros = usdMicrosCeil(cost.Max)
	}
	at := now().UTC()
	reservation := KeyBudgetReservation{
		KeyID: keyID, Day: at.Format(time.DateOnly), Month: at.Format("2006-01"),
		Tokens: totalBound, CostMicros: costMicros, At: at,
		TrackTokens:   true,
		TrackCost:     true,
		UnboundedCost: !cost.Priced,
	}
	err = store.change(func(d *diskState) error {
		if d.KeyBudgetUsage == nil {
			d.KeyBudgetUsage = map[string]KeyBudgetUsage{}
		}
		if d.KeyBudgetReservations == nil {
			d.KeyBudgetReservations = map[string]KeyBudgetReservation{}
		}
		current, exists := d.Keys[keyID]
		if !exists || !current.Enabled || current.ArchivedAt != nil {
			return errKeyBudgetExceeded
		}
		if limits := unresolvedBudgetLimits(*d, current, at); len(limits) > 0 {
			return &keyBudgetUnresolved{Limits: limits}
		}
		if (current.DailyCostLimitUSD != nil || current.WeeklyCostLimitUSD != nil || current.MonthlyCostLimitUSD != nil) && !cost.Priced {
			return fmt.Errorf("%w: %s", errKeyBudgetUnpriced, cost.Note)
		}
		if _, exists := d.KeyBudgetReservations[reservationID]; exists {
			return nil
		}
		var dayUsage, monthUsage KeyBudgetUsage
		dayUsage = d.KeyBudgetUsage[budgetDayKey(keyID, reservation.Day)]
		monthUsage = d.KeyBudgetUsage[budgetMonthKey(keyID, reservation.Month)]
		dayReservedTokens, monthReservedTokens := int64(0), int64(0)
		dayReservedCost, monthReservedCost := int64(0), int64(0)
		for _, pending := range d.KeyBudgetReservations {
			if pending.KeyID != keyID {
				continue
			}
			if pending.Day == reservation.Day {
				dayReservedTokens += pending.Tokens
				dayReservedCost += pending.CostMicros
			}
			if pending.Month == reservation.Month {
				monthReservedTokens += pending.Tokens
				monthReservedCost += pending.CostMicros
			}
		}
		blocks := budgetBlocks(current, at, dayUsage, monthUsage,
			KeyBudgetUsage{Tokens: dayReservedTokens, CostMicros: dayReservedCost},
			KeyBudgetUsage{Tokens: monthReservedTokens, CostMicros: monthReservedCost},
			KeyBudgetUsage{Tokens: reservation.Tokens, CostMicros: reservation.CostMicros})
		blocks = append(blocks, weeklyBudgetBlocks(*d, current, at, KeyBudgetUsage{Tokens: reservation.Tokens, CostMicros: reservation.CostMicros})...)
		if len(blocks) > 0 {
			return &keyBudgetExceeded{Limits: blocks}
		}
		d.KeyBudgetReservations[reservationID] = reservation
		admission := ensureBudgetAdmission(d, reservationID, keyID, at)
		admission.AttemptTokens, admission.AttemptCostMicros = totalBound, costMicros
		admission.Dispatched = true
		d.KeyBudgetAdmissions[reservationID] = admission
		return nil
	})
	if err != nil {
		return nil, err
	}
	return request.body, nil
}

func budgetBlocks(key Key, at time.Time, day, month, dayReserved, monthReserved, requested KeyBudgetUsage) []keyBudgetBlock {
	dayReset := at.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	monthReset := time.Date(at.UTC().Year(), at.UTC().Month()+1, 1, 0, 0, 0, 0, time.UTC)
	var blocks []keyBudgetBlock
	check := func(code, unit string, limit *int64, used, reserved, wanted int64, reset time.Time) {
		// Subtraction avoids wrapping when an administrator sets MaxInt64.
		if limit != nil && (used > *limit || reserved > *limit-used || wanted > *limit-used-reserved) {
			blocks = append(blocks, keyBudgetBlock{code, used, reserved, wanted, *limit, unit, reset})
		}
	}
	check("daily_token_limit", "tokens", key.DailyTokenLimit, day.Tokens, dayReserved.Tokens, requested.Tokens, dayReset)
	check("monthly_token_limit", "tokens", key.MonthlyTokenLimit, month.Tokens, monthReserved.Tokens, requested.Tokens, monthReset)
	if key.DailyCostLimitUSD != nil {
		limit := usdMicrosFloor(*key.DailyCostLimitUSD)
		check("daily_cost_limit", "usd_micros", &limit, day.CostMicros, dayReserved.CostMicros, requested.CostMicros, dayReset)
	}
	if key.MonthlyCostLimitUSD != nil {
		limit := usdMicrosFloor(*key.MonthlyCostLimitUSD)
		check("monthly_cost_limit", "usd_micros", &limit, month.CostMicros, monthReserved.CostMicros, requested.CostMicros, monthReset)
	}
	return blocks
}

// Budget accounting is independent of configured limits and the Activity log.
// This lets a newly enabled limit include usage already incurred this period.
func recordKeyBudget(d *diskState, r RequestLog) {
	if r.KeyID == "" {
		return
	}
	if d.KeyBudgetRecorded == nil {
		d.KeyBudgetRecorded = map[string]KeyBudgetRecord{}
	}
	id := r.ParentID
	if id == "" {
		id = r.ID
	}
	at := r.At
	if pending, ok := d.KeyBudgetReservations[id]; ok {
		at = pending.At
		if at.IsZero() {
			at, _ = time.Parse(time.DateOnly, pending.Day)
		}
	}
	admission := ensureBudgetAdmission(d, id, r.KeyID, at)
	admission.Dispatched = true
	d.KeyBudgetAdmissions[id] = admission
	previous, recorded := d.KeyBudgetRecorded[r.ID]
	if recorded && !previous.Tracked {
		return
	} // Legacy receipt is already charged.
	if admission.Settled {
		return
	} // Explicit audited settlement is final.
	tokensKnown := r.Tokens != nil && !r.UsageMissing && (r.Cost == nil || !r.Cost.Estimated) && !missingCustomUsage(r)
	costKnown := r.Cost != nil && r.Cost.Priced && !r.Cost.Estimated && !r.UsageMissing
	if estimate, ok := d.KeyBudgetSettlements[id]; ok && estimate.Estimated {
		if recorded && !(tokensKnown && !previous.TokensKnown || costKnown && !previous.CostKnown) {
			return
		}
		if !d.applyBudgetAmount(estimate.Reservation, -estimate.Tokens, -estimate.CostMicros) {
			return
		}
		delete(d.KeyBudgetSettlements, id)
		if d.KeyBudgetReservations == nil {
			d.KeyBudgetReservations = map[string]KeyBudgetReservation{}
		}
		d.KeyBudgetReservations[id] = estimate.Reservation
	}
	tokens, cost := int64(0), int64(0)
	if tokensKnown && !previous.TokensKnown {
		tokens = r.Tokens.Total
	}
	if costKnown && !previous.CostKnown {
		cost = usdMicrosCeil(r.Cost.Max)
	}
	receipt := previous
	receipt.At, receipt.ParentID, receipt.Tracked = admission.At, id, true
	receipt.TokensKnown = previous.TokensKnown || tokensKnown
	receipt.CostKnown = previous.CostKnown || costKnown
	if costKnown && !previous.CostKnown {
		receipt.PriceVersion = r.Cost.Version
	}
	d.KeyBudgetRecorded[r.ID] = receipt
	if d.KeyBudgetUsage == nil {
		d.KeyBudgetUsage = map[string]KeyBudgetUsage{}
	}
	for _, key := range []string{budgetDayKey(r.KeyID, admission.At.UTC().Format(time.DateOnly)), budgetMonthKey(r.KeyID, admission.At.UTC().Format("2006-01"))} {
		usage := d.KeyBudgetUsage[key]
		usage.Tokens += tokens
		usage.CostMicros += cost
		d.KeyBudgetUsage[key] = usage
	}
	if pending, ok := d.KeyBudgetReservations[id]; ok {
		pending.Tokens = max(0, pending.Tokens-tokens)
		pending.CostMicros = max(0, pending.CostMicros-cost)
		if !receipt.TokensKnown || !receipt.CostKnown {
			pending.Unknown = true
		}
		d.KeyBudgetReservations[id] = pending
		reconcileBudgetReservation(d, id)
	} else if !receipt.TokensKnown || !receipt.CostKnown {
		if d.KeyBudgetReservations == nil {
			d.KeyBudgetReservations = map[string]KeyBudgetReservation{}
		}
		d.KeyBudgetReservations[id] = KeyBudgetReservation{KeyID: r.KeyID, At: admission.At, Day: admission.At.Format(time.DateOnly), Month: admission.At.Format("2006-01"), TrackTokens: !receipt.TokensKnown, TrackCost: !receipt.CostKnown, Unknown: true, UnboundedTokens: !receipt.TokensKnown, UnboundedCost: !receipt.CostKnown}
		if admission.Done && admission.EstimateTokens > 0 {
			reconcileBudgetReservation(d, id)
		}
	}
}

func ensureBudgetAdmission(d *diskState, id, keyID string, at time.Time) KeyBudgetAdmission {
	if d.KeyBudgetAdmissions == nil {
		d.KeyBudgetAdmissions = map[string]KeyBudgetAdmission{}
	}
	if old, ok := d.KeyBudgetAdmissions[id]; ok {
		return old
	}
	admission := KeyBudgetAdmission{KeyID: keyID, At: at.UTC()}
	d.KeyBudgetAdmissions[id] = admission
	if d.KeyBudgetCoverage == nil {
		d.KeyBudgetCoverage = map[string]KeyBudgetCoverage{}
	}
	coverage := d.KeyBudgetCoverage[keyID]
	if coverage.Since.IsZero() || at.Before(coverage.Since) {
		coverage.Since = at.UTC()
	}
	d.KeyBudgetCoverage[keyID] = coverage
	return admission
}

func reconcileBudgetReservation(d *diskState, id string) {
	admission := d.KeyBudgetAdmissions[id]
	pending, exists := d.KeyBudgetReservations[id]
	if !exists {
		return
	}
	callbacks, unknownTokens, unknownCost := 0, false, false
	tokenGaps, costGaps := 0, 0
	for _, record := range d.KeyBudgetRecorded {
		if record.ParentID == id {
			callbacks++
			if !record.TokensKnown {
				tokenGaps++
			}
			if !record.CostKnown {
				costGaps++
			}
			unknownTokens = unknownTokens || !record.TokensKnown
			unknownCost = unknownCost || !record.CostKnown
		}
	}
	missing := callbacks < max(1, admission.ExpectedAttempts)
	pending.UnboundedTokens = pending.UnboundedTokens && unknownTokens || admission.AttemptTokens == 0 && missing
	pending.UnboundedCost = pending.UnboundedCost && unknownCost || admission.AttemptTokens == 0 && missing
	if admission.Done && callbacks > 0 && callbacks >= admission.ExpectedAttempts {
		if !unknownTokens {
			pending.Tokens, pending.TrackTokens = 0, false
		}
		if !unknownCost {
			pending.CostMicros, pending.TrackCost = 0, false
		}
		if !unknownTokens && !unknownCost {
			delete(d.KeyBudgetReservations, id)
			return
		}
	}
	pending.Unknown = admission.Done || unknownTokens || unknownCost
	if admission.Done && !admission.Settled {
		if !admission.ConnectorEstimate && admission.Dispatched && d.Keys[admission.KeyID].BudgetMode == "actual" && (admission.AttemptTokens > 0 || admission.EstimateTokens > 0 || pending.UnboundedTokens || pending.UnboundedCost) {
			admission.recoverEstimate(d, id)
			d.KeyBudgetAdmissions[id] = admission
		}
		if admission.EstimateTokens > 0 {
			absent := max(0, max(1, admission.ExpectedAttempts)-callbacks)
			pending.Tokens = int64(tokenGaps+absent) * admission.EstimateTokens
			pending.TrackTokens, pending.UnboundedTokens = pending.Tokens > 0, false
			if admission.EstimateMicros > 0 {
				pending.CostMicros = int64(costGaps+absent) * admission.EstimateMicros
				pending.TrackCost, pending.UnboundedCost = pending.CostMicros > 0, false
			}
		}
	}
	d.KeyBudgetReservations[id] = pending
}

func finishKeyBudget(d *diskState, id string) {
	if d.KeyBudgetSettlements[id].Estimated {
		return
	}
	if admission, ok := d.KeyBudgetAdmissions[id]; ok {
		if !admission.Done {
			admission.FinishedUnix = now().Unix()
		}
		admission.Done = true
		d.KeyBudgetAdmissions[id] = admission
		if _, reserved := d.KeyBudgetReservations[id]; !reserved && admission.Dispatched && !admission.Settled {
			callbacks := 0
			for _, record := range d.KeyBudgetRecorded {
				if record.ParentID == id {
					callbacks++
				}
			}
			if callbacks < max(1, admission.ExpectedAttempts) {
				if d.KeyBudgetReservations == nil {
					d.KeyBudgetReservations = map[string]KeyBudgetReservation{}
				}
				d.KeyBudgetReservations[id] = KeyBudgetReservation{KeyID: admission.KeyID, At: admission.At, Day: admission.At.Format(time.DateOnly), Month: admission.At.Format("2006-01"), TrackTokens: true, TrackCost: true, Unknown: true, UnboundedTokens: true, UnboundedCost: true}
			}
		}
		reconcileBudgetReservation(d, id)
	}
}

func settleKeyBudget(d *diskState, parentID string, tokens *Tokens, cost *Cost) {
	reservation, ok := d.KeyBudgetReservations[parentID]
	if !ok {
		return
	}
	dayKey := budgetDayKey(reservation.KeyID, reservation.Day)
	monthKey := budgetMonthKey(reservation.KeyID, reservation.Month)
	if reservation.TrackTokens && tokens != nil {
		day, month := d.KeyBudgetUsage[dayKey], d.KeyBudgetUsage[monthKey]
		day.Tokens += tokens.Total
		month.Tokens += tokens.Total
		d.KeyBudgetUsage[dayKey], d.KeyBudgetUsage[monthKey] = day, month
		reservation.Tokens = 0
		reservation.TrackTokens = false
	}
	if reservation.TrackCost && cost != nil && cost.Priced {
		spent := usdMicrosCeil(cost.Max)
		day, month := d.KeyBudgetUsage[dayKey], d.KeyBudgetUsage[monthKey]
		day.CostMicros += spent
		month.CostMicros += spent
		d.KeyBudgetUsage[dayKey], d.KeyBudgetUsage[monthKey] = day, month
		reservation.CostMicros = 0
		reservation.TrackCost = false
	}
	if !reservation.TrackTokens && !reservation.TrackCost {
		delete(d.KeyBudgetReservations, parentID)
	} else {
		reservation.Unknown = true
		d.KeyBudgetReservations[parentID] = reservation
	}
}

func keyBudgetSnapshot(d diskState, keyID string, at time.Time) map[string]any {
	day, month := at.UTC().Format(time.DateOnly), at.UTC().Format("2006-01")
	dayUsed := d.KeyBudgetUsage[budgetDayKey(keyID, day)]
	monthUsed := d.KeyBudgetUsage[budgetMonthKey(keyID, month)]
	dayReserved, monthReserved := KeyBudgetUsage{}, KeyBudgetUsage{}
	dayUnknown, monthUnknown := KeyBudgetUsage{}, KeyBudgetUsage{}
	for _, reservation := range d.KeyBudgetReservations {
		if reservation.KeyID != keyID {
			continue
		}
		if reservation.Day == day {
			dayReserved.Tokens += reservation.Tokens
			dayReserved.CostMicros += reservation.CostMicros
			if reservation.Unknown {
				dayUnknown.Tokens += reservation.Tokens
				dayUnknown.CostMicros += reservation.CostMicros
			}
		}
		if reservation.Month == month {
			monthReserved.Tokens += reservation.Tokens
			monthReserved.CostMicros += reservation.CostMicros
			if reservation.Unknown {
				monthUnknown.Tokens += reservation.Tokens
				monthUnknown.CostMicros += reservation.CostMicros
			}
		}
	}
	weekUsed, weekReserved, weekUnknown := weeklyBudgetUsage(d, keyID, at)
	dayEstimated, weekEstimated, monthEstimated := d.estimatedBudgetUsage(keyID, at)
	return map[string]any{
		"week":             map[string]KeyBudgetUsage{"used": weekUsed, "reserved": weekReserved, "unknown": weekUnknown, "estimated": weekEstimated},
		"weekResetsAt":     budgetWeekStart(at).AddDate(0, 0, 7),
		"day":              map[string]KeyBudgetUsage{"used": dayUsed, "reserved": dayReserved, "unknown": dayUnknown, "estimated": dayEstimated},
		"month":            map[string]KeyBudgetUsage{"used": monthUsed, "reserved": monthReserved, "unknown": monthUnknown, "estimated": monthEstimated},
		"dayResetsAt":      at.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour),
		"monthResetsAt":    time.Date(at.UTC().Year(), at.UTC().Month()+1, 1, 0, 0, 0, 0, time.UTC),
		"coverage":         d.KeyBudgetCoverage[keyID],
		"unresolvedLimits": unresolvedBudgetLimits(d, d.Keys[keyID], at),
	}
}

func unresolvedBudgetLimits(d diskState, key Key, at time.Time) []string {
	day, month := at.UTC().Format(time.DateOnly), at.UTC().Format("2006-01")
	flags := map[string]bool{}
	for id, pending := range d.KeyBudgetReservations {
		if pending.KeyID != key.ID {
			continue
		}
		// An active actual-mode request has no bounded reservation. Wait for
		// its final receipt before classifying it as unresolved.
		if key.BudgetMode == "actual" {
			if admission, ok := d.KeyBudgetAdmissions[id]; ok && !admission.Done {
				continue
			}
		}
		if pending.Day == day {
			if pending.UnboundedTokens && key.DailyTokenLimit != nil {
				flags["daily_token_limit"] = true
			}
			if pending.UnboundedCost && key.DailyCostLimitUSD != nil {
				flags["daily_cost_limit"] = true
			}
		}
		if inBudgetWeek(pending.Day, at) {
			if pending.UnboundedTokens && key.WeeklyTokenLimit != nil {
				flags["weekly_token_limit"] = true
			}
			if pending.UnboundedCost && key.WeeklyCostLimitUSD != nil {
				flags["weekly_cost_limit"] = true
			}
		}
		if pending.Month == month {
			if pending.UnboundedTokens && key.MonthlyTokenLimit != nil {
				flags["monthly_token_limit"] = true
			}
			if pending.UnboundedCost && key.MonthlyCostLimitUSD != nil {
				flags["monthly_cost_limit"] = true
			}
		}
	}
	result := []string{}
	for _, name := range []string{"daily_token_limit", "weekly_token_limit", "monthly_token_limit", "daily_cost_limit", "weekly_cost_limit", "monthly_cost_limit"} {
		if flags[name] {
			result = append(result, name)
		}
	}
	return result
}

func budgetWeekStart(at time.Time) time.Time {
	day := at.UTC().Truncate(24 * time.Hour)
	return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
}

func weeklyBudgetBlocks(d diskState, key Key, at time.Time, requested KeyBudgetUsage) []keyBudgetBlock {
	used, reserved, _ := weeklyBudgetUsage(d, key.ID, at)
	blocks := budgetBlocks(Key{DailyTokenLimit: key.WeeklyTokenLimit, DailyCostLimitUSD: key.WeeklyCostLimitUSD}, at, used, KeyBudgetUsage{}, reserved, KeyBudgetUsage{}, requested)
	for index := range blocks {
		if blocks[index].Code == "daily_token_limit" {
			blocks[index].Code = "weekly_token_limit"
		} else {
			blocks[index].Code = "weekly_cost_limit"
		}
		blocks[index].ResetsAt = budgetWeekStart(at).AddDate(0, 0, 7)
	}
	return blocks
}

func inBudgetWeek(day string, at time.Time) bool {
	start := budgetWeekStart(at)
	return day >= start.Format(time.DateOnly) && day < start.AddDate(0, 0, 7).Format(time.DateOnly)
}

// Derive weeks from persistent daily totals, including weeks crossing a month
// or year boundary. Settlements keep charging their original admission day.
func weeklyBudgetUsage(d diskState, keyID string, at time.Time) (used, reserved, unknown KeyBudgetUsage) {
	start := budgetWeekStart(at)
	for offset := 0; offset < 7; offset++ {
		day := d.KeyBudgetUsage[budgetDayKey(keyID, start.AddDate(0, 0, offset).Format(time.DateOnly))]
		used = addWeeklyBudgetUsage(used, day)
	}
	for _, pending := range d.KeyBudgetReservations {
		if pending.KeyID != keyID || !inBudgetWeek(pending.Day, at) {
			continue
		}
		reserved = addWeeklyBudgetUsage(reserved, KeyBudgetUsage{Tokens: pending.Tokens, CostMicros: pending.CostMicros})
		if pending.Unknown {
			unknown = addWeeklyBudgetUsage(unknown, KeyBudgetUsage{Tokens: pending.Tokens, CostMicros: pending.CostMicros})
		}
	}
	return
}

func addWeeklyBudgetUsage(a, b KeyBudgetUsage) KeyBudgetUsage {
	return KeyBudgetUsage{Tokens: a.Tokens + min(b.Tokens, math.MaxInt64-a.Tokens), CostMicros: a.CostMicros + min(b.CostMicros, math.MaxInt64-a.CostMicros)}
}
