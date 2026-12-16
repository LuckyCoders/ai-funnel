package funnel

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

func (d *diskState) migrateBudgetAdmissions() bool {
	changed := false
	if d.KeyBudgetAdmissions == nil {
		d.KeyBudgetAdmissions = map[string]KeyBudgetAdmission{}
		changed = true
	}
	if d.KeyBudgetSettlements == nil {
		d.KeyBudgetSettlements = map[string]KeyBudgetSettlement{}
		changed = true
	}
	if d.KeyBudgetCoverage == nil {
		d.KeyBudgetCoverage = map[string]KeyBudgetCoverage{}
		for id := range d.Keys {
			d.KeyBudgetCoverage[id] = KeyBudgetCoverage{Since: now(), Partial: true}
		}
		for _, bucket := range d.KeyDaily {
			at, err := time.Parse(time.DateOnly, bucket.Day)
			if err != nil || bucket.KeyID == "" {
				continue
			}
			coverage := d.KeyBudgetCoverage[bucket.KeyID]
			if coverage.Since.IsZero() || at.Before(coverage.Since) {
				coverage.Since = at
			}
			coverage.Partial = true
			d.KeyBudgetCoverage[bucket.KeyID] = coverage
		}
		changed = true
	}
	for id, reservation := range d.KeyBudgetReservations {
		at := reservation.At
		if at.IsZero() {
			at, _ = time.Parse(time.DateOnly, reservation.Day)
		}
		admission := ensureBudgetAdmission(d, id, reservation.KeyID, at)
		if !admission.Done {
			admission.Done = true
			d.KeyBudgetAdmissions[id] = admission
			changed = true
		}
		finishKeyBudget(d, id)
		if after, exists := d.KeyBudgetReservations[id]; !exists || after != reservation || d.KeyBudgetAdmissions[id] != admission {
			changed = true
		}
	}
	for id, admission := range d.KeyBudgetAdmissions {
		if !admission.Done && !admission.Settled {
			admission.Dispatched = true
			d.KeyBudgetAdmissions[id] = admission
			finishKeyBudget(d, id)
			changed = true
		}
	}
	return changed
}

func (a *App) settleBudget(c *gin.Context, keyID, requestID string) {
	var input struct {
		ID         string `json:"id"`
		Tokens     *int64 `json:"tokens"`
		CostMicros *int64 `json:"costMicros"`
		Reason     string `json:"reason"`
	}
	if !decode(c, &input) {
		return
	}
	input.ID, input.Reason = strings.TrimSpace(input.ID), strings.TrimSpace(input.Reason)
	if input.ID == "" || len(input.ID) > 120 || input.Reason == "" || len(input.Reason) > 1000 || input.Tokens == nil || input.CostMicros == nil || *input.Tokens < 0 || *input.CostMicros < 0 {
		fail(c, 400, "Supply an operation ID, a reason, and nonnegative whole token and USD-micro amounts for the unresolved portion.")
		return
	}
	var result KeyBudgetSettlement
	status := 500
	err := a.store.change(func(d *diskState) error {
		if _, ok := d.Keys[keyID]; !ok {
			status = 404
			return fmt.Errorf("Key not found.")
		}
		if previous, ok := d.KeyBudgetSettlements[requestID]; ok {
			if previous.KeyID != keyID {
				status = 404
				return fmt.Errorf("Reservation not found.")
			}
			if previous.ID != input.ID || previous.Tokens != *input.Tokens || previous.CostMicros != *input.CostMicros || previous.Reason != input.Reason {
				status = 409
				return fmt.Errorf("This reservation already has a different final settlement.")
			}
			result = previous
			return nil
		}
		for _, previous := range d.KeyBudgetSettlements {
			if previous.ID == input.ID {
				status = 409
				return fmt.Errorf("Operation ID already used for another settlement.")
			}
		}
		pending, ok := d.KeyBudgetReservations[requestID]
		if !ok || pending.KeyID != keyID {
			status = 404
			return fmt.Errorf("Reservation not found.")
		}
		if !pending.Unknown || !d.KeyBudgetAdmissions[requestID].Done {
			status = 409
			return fmt.Errorf("Only completed or interrupted requests can be settled.")
		}
		for _, period := range []string{budgetDayKey(keyID, pending.Day), budgetMonthKey(keyID, pending.Month)} {
			used := d.KeyBudgetUsage[period]
			if *input.Tokens > math.MaxInt64-used.Tokens || *input.CostMicros > math.MaxInt64-used.CostMicros {
				status = 400
				return fmt.Errorf("Settlement amount exceeds the supported range.")
			}
			used.Tokens += *input.Tokens
			used.CostMicros += *input.CostMicros
			d.KeyBudgetUsage[period] = used
		}
		if d.KeyBudgetSettlements == nil {
			d.KeyBudgetSettlements = map[string]KeyBudgetSettlement{}
		}
		result = KeyBudgetSettlement{ID: input.ID, RequestID: requestID, KeyID: keyID, At: now(), Reason: input.Reason, Tokens: *input.Tokens, CostMicros: *input.CostMicros, Reservation: pending}
		d.KeyBudgetSettlements[requestID] = result
		admission := d.KeyBudgetAdmissions[requestID]
		admission.Settled = true
		d.KeyBudgetAdmissions[requestID] = admission
		delete(d.KeyBudgetReservations, requestID)
		return nil
	})
	if err != nil {
		if status == 500 {
			fail(c, status, "Could not save budget settlement.")
		} else {
			fail(c, status, err.Error())
		}
		return
	}
	c.JSON(200, result)
}

func budgetPending(d diskState, keyID string) []map[string]any {
	result := []map[string]any{}
	for id, pending := range d.KeyBudgetReservations {
		if pending.KeyID == keyID && pending.Unknown && d.KeyBudgetAdmissions[id].Done {
			result = append(result, map[string]any{"id": id, "at": pending.At, "day": pending.Day, "month": pending.Month, "tokens": pending.Tokens, "costMicros": pending.CostMicros, "unboundedTokens": pending.UnboundedTokens, "unboundedCost": pending.UnboundedCost})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i]["id"].(string) < result[j]["id"].(string) })
	return result
}

func budgetSettlements(d diskState, keyID string) []KeyBudgetSettlement {
	result := []KeyBudgetSettlement{}
	for _, entry := range d.KeyBudgetSettlements {
		if entry.KeyID == keyID {
			result = append(result, entry)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].At.After(result[j].At) })
	return result
}
