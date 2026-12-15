package funnel

import "time"

// A retry is a separate potentially billable execution. Its reservation shares
// the original request's periods and never consumes another daily request slot.
func (a *App) admitBudgetAttempt(id string) error {
	return a.store.change(func(d *diskState) error {
		admission, exists := d.KeyBudgetAdmissions[id]
		if !exists {
			return nil
		}
		if key := d.Keys[admission.KeyID]; key.BudgetMode == "actual" {
			if err := actualBudgetCheck(*d, key, now()); err != nil {
				return err
			}
			admission.ExpectedAttempts++
			admission.Dispatched = true
			d.KeyBudgetAdmissions[id] = admission
			return nil
		}
		if limits := unresolvedBudgetLimits(*d, d.Keys[admission.KeyID], admission.At); len(limits) > 0 {
			return &keyBudgetUnresolved{Limits: limits}
		}
		if admission.ExpectedAttempts > 0 && (admission.AttemptTokens > 0 || admission.AttemptCostMicros > 0) {
			day, month := admission.At.UTC().Format(time.DateOnly), admission.At.UTC().Format("2006-01")
			dayReserved, monthReserved := KeyBudgetUsage{}, KeyBudgetUsage{}
			for _, pending := range d.KeyBudgetReservations {
				if pending.KeyID != admission.KeyID {
					continue
				}
				if pending.Day == day {
					dayReserved.Tokens += pending.Tokens
					dayReserved.CostMicros += pending.CostMicros
				}
				if pending.Month == month {
					monthReserved.Tokens += pending.Tokens
					monthReserved.CostMicros += pending.CostMicros
				}
			}
			blocks := budgetBlocks(d.Keys[admission.KeyID], admission.At, d.KeyBudgetUsage[budgetDayKey(admission.KeyID, day)], d.KeyBudgetUsage[budgetMonthKey(admission.KeyID, month)], dayReserved, monthReserved, KeyBudgetUsage{Tokens: admission.AttemptTokens, CostMicros: admission.AttemptCostMicros})
			blocks = append(blocks, weeklyBudgetBlocks(*d, d.Keys[admission.KeyID], admission.At, KeyBudgetUsage{Tokens: admission.AttemptTokens, CostMicros: admission.AttemptCostMicros})...)
			if len(blocks) > 0 {
				return &keyBudgetExceeded{Limits: blocks}
			}
			pending := d.KeyBudgetReservations[id]
			pending.Tokens += admission.AttemptTokens
			pending.CostMicros += admission.AttemptCostMicros
			d.KeyBudgetReservations[id] = pending
		}
		admission.ExpectedAttempts++
		admission.Dispatched = true
		d.KeyBudgetAdmissions[id] = admission
		return nil
	})
}
