package funnel

import (
	"math"
	"time"
)

const budgetReceiptGrace = 15 * time.Minute

func (d *diskState) estimateDue(id string, pending KeyBudgetReservation, at time.Time) bool {
	admission := d.KeyBudgetAdmissions[id]
	if !pending.Unknown || pending.UnboundedTokens || pending.UnboundedCost || !admission.Done || admission.Settled || !admission.Dispatched || !admission.ConnectorEstimate || d.Keys[pending.KeyID].BudgetMode != "actual" {
		return false
	}
	if pending.Tokens < 0 || pending.CostMicros < 0 || (pending.Tokens == 0 && pending.CostMicros == 0) || (pending.TrackTokens && pending.Tokens == 0) || (pending.TrackCost && pending.CostMicros == 0) {
		return false
	}
	finished := admission.At
	if admission.FinishedUnix != 0 {
		finished = time.Unix(admission.FinishedUnix, 0)
	}
	return !finished.IsZero() && !at.Before(finished.Add(budgetReceiptGrace))
}

func (d *diskState) closeEstimates(at time.Time) bool {
	changed := false
	for id, pending := range d.KeyBudgetReservations {
		if !d.estimateDue(id, pending, at) {
			continue
		}
		if _, exists := d.KeyBudgetSettlements[id]; exists {
			continue
		}
		if !d.applyBudgetAmount(pending, pending.Tokens, pending.CostMicros) {
			continue
		}
		if d.KeyBudgetSettlements == nil {
			d.KeyBudgetSettlements = map[string]KeyBudgetSettlement{}
		}
		d.KeyBudgetSettlements[id] = KeyBudgetSettlement{
			ID: "estimate-" + id, RequestID: id, KeyID: pending.KeyID, At: at,
			Reason:    "Estimated usage: no final report after 15 minutes. A late report replaces this estimate.",
			Estimated: true, Tokens: pending.Tokens, CostMicros: pending.CostMicros, Reservation: pending,
		}
		delete(d.KeyBudgetReservations, id)
		changed = true
	}
	return changed
}

func (d *diskState) applyBudgetAmount(pending KeyBudgetReservation, tokens, cost int64) bool {
	periods := []string{budgetDayKey(pending.KeyID, pending.Day), budgetMonthKey(pending.KeyID, pending.Month)}
	for _, period := range periods {
		used := d.KeyBudgetUsage[period]
		if tokens > math.MaxInt64-used.Tokens || cost > math.MaxInt64-used.CostMicros || tokens < -used.Tokens || cost < -used.CostMicros {
			return false
		}
	}
	if d.KeyBudgetUsage == nil {
		d.KeyBudgetUsage = map[string]KeyBudgetUsage{}
	}
	for _, period := range periods {
		used := d.KeyBudgetUsage[period]
		used.Tokens += tokens
		used.CostMicros += cost
		d.KeyBudgetUsage[period] = used
	}
	return true
}

func (s *Store) CloseDueBudgetEstimates(at time.Time) error {
	s.mu.Lock()
	due := false
	for id, pending := range s.state.KeyBudgetReservations {
		if s.state.estimateDue(id, pending, at) {
			due = true
			break
		}
	}
	s.mu.Unlock()
	if !due {
		return nil
	}
	return s.change(func(d *diskState) error {
		d.closeEstimates(at)
		return nil
	})
}

func (d *diskState) estimatedBudgetUsage(keyID string, at time.Time) (day, week, month KeyBudgetUsage) {
	date, period := at.UTC().Format(time.DateOnly), at.UTC().Format("2006-01")
	for _, entry := range d.KeyBudgetSettlements {
		if !entry.Estimated || entry.KeyID != keyID {
			continue
		}
		amount := KeyBudgetUsage{Tokens: entry.Tokens, CostMicros: entry.CostMicros}
		if entry.Reservation.Day == date {
			day = addWeeklyBudgetUsage(day, amount)
		}
		if inBudgetWeek(entry.Reservation.Day, at) {
			week = addWeeklyBudgetUsage(week, amount)
		}
		if entry.Reservation.Month == period {
			month = addWeeklyBudgetUsage(month, amount)
		}
	}
	return
}
