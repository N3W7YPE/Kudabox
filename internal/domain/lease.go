package domain

import (
	"errors"
	"fmt"
	"time"
)

// DayRule задает правило подсчета календарных дней аренды (ADR-0004).
type DayRule string

const (
	// DayRuleReturnDayFree - день выдачи входит, день возврата не оплачивается (правило демо по умолчанию).
	DayRuleReturnDayFree DayRule = "return_day_free"
	// DayRuleBothEdgeDays - оплачиваются оба граничных дня: выдачи и возврата.
	DayRuleBothEdgeDays DayRule = "both_edge_days"
)

// TaxMode задает режим расчета НДС для арендного начисления (ADR-0004).
type TaxMode string

const (
	// TaxModeVATOnTop - НДС начисляется сверху на базовую сумму.
	TaxModeVATOnTop TaxMode = "vat_on_top"
	// TaxModeVATIncluded - НДС уже включен в ставку и выделяется расчетной ставкой.
	TaxModeVATIncluded TaxMode = "vat_included"
)

const (
	// RoundingTotal - округление НДС выполняется по итогу документа.
	RoundingTotal = "total"
	// RoundingPerDay - округление НДС выполняется подневно с умножением на число платных дней.
	RoundingPerDay = "per_day"

	// DefaultOperatorTimezone - часовой пояс оператора по умолчанию для календарных дней.
	DefaultOperatorTimezone = "Europe/Kaliningrad"

	bpsDenominator int64 = 10000
)

// ErrBadPeriod сообщает, что дата возврата раньше даты выдачи.
var ErrBadPeriod = errors.New("return date precedes issue date")

// ErrInvalidTerms сообщает о некорректном снапшоте условий аренды.
var ErrInvalidTerms = errors.New("invalid lease terms")

// Terms фиксирует снапшот условий аренды на момент выдачи контейнера.
type Terms struct {
	DayRule    DayRule
	Timezone   string
	TaxMode    TaxMode
	VatRateBps int
	Rounding   string // total | per_day
	RateMinor  int64
	FreeDays   int
	Version    string
}

// RentResult содержит детерминированный итог расчета аренды в копейках.
type RentResult struct {
	PeriodDays  int
	FreeApplied int
	PaidDays    int
	BaseMinor   int64
	VatMinor    int64
	TotalMinor  int64
}

// CalcRent рассчитывает дни аренды и суммы в копейках по зафиксированному снапшоту условий.
func CalcRent(issued, returned time.Time, t Terms, loc *time.Location) (RentResult, error) {
	if err := validateTerms(t); err != nil {
		return RentResult{}, err
	}

	resolvedLoc, err := resolveLocation(loc, t.Timezone)
	if err != nil {
		return RentResult{}, err
	}

	dIssued := calendarDateUTC(issued.In(resolvedLoc))
	dReturned := calendarDateUTC(returned.In(resolvedLoc))
	if dReturned.Before(dIssued) || returned.Before(issued) {
		return RentResult{}, ErrBadPeriod
	}

	elapsed := int(dReturned.Sub(dIssued) / (24 * time.Hour))
	periodDays := elapsed
	if t.DayRule == DayRuleBothEdgeDays {
		periodDays = elapsed + 1
	}

	freeApplied := min(t.FreeDays, periodDays)
	paidDays := periodDays - freeApplied

	rounding := t.Rounding
	if rounding == "" {
		rounding = RoundingTotal
	}

	var baseMinor, vatMinor, totalMinor int64
	switch t.TaxMode {
	case TaxModeVATOnTop:
		baseMinor = int64(paidDays) * t.RateMinor
		if rounding == RoundingPerDay {
			vatPerDay := roundDivHalfUp(t.RateMinor*int64(t.VatRateBps), bpsDenominator)
			vatMinor = vatPerDay * int64(paidDays)
		} else {
			vatMinor = roundDivHalfUp(baseMinor*int64(t.VatRateBps), bpsDenominator)
		}
		totalMinor = baseMinor + vatMinor
	case TaxModeVATIncluded:
		totalMinor = int64(paidDays) * t.RateMinor
		den := bpsDenominator + int64(t.VatRateBps)
		if rounding == RoundingPerDay {
			vatPerDay := roundDivHalfUp(t.RateMinor*int64(t.VatRateBps), den)
			vatMinor = vatPerDay * int64(paidDays)
		} else {
			vatMinor = roundDivHalfUp(totalMinor*int64(t.VatRateBps), den)
		}
		baseMinor = totalMinor - vatMinor
	}

	return RentResult{
		PeriodDays:  periodDays,
		FreeApplied: freeApplied,
		PaidDays:    paidDays,
		BaseMinor:   baseMinor,
		VatMinor:    vatMinor,
		TotalMinor:  totalMinor,
	}, nil
}

// IntervalsOverlap проверяет пересечение двух интервалов аренды с учетом правила дней.
//
// Для return_day_free интервалы трактуются как полуинтервалы [start, end), поэтому
// смежный возврат и новая выдача в один день не пересекаются.
// Для both_edge_days включены обе границы, поэтому совпадение даты возврата и новой выдачи
// считается пересечением. Нулевое значение end обозначает незакрытую активную аренду.
func IntervalsOverlap(aStart, aEndExclusive, bStart, bEndExclusive time.Time, rule DayRule) bool {
	if rule == DayRuleBothEdgeDays {
		aBeforeB := !aEndExclusive.IsZero() && aEndExclusive.Before(bStart)
		bBeforeA := !bEndExclusive.IsZero() && bEndExclusive.Before(aStart)
		return !aBeforeB && !bBeforeA
	}

	aBeforeB := !aEndExclusive.IsZero() && !aEndExclusive.After(bStart)
	bBeforeA := !bEndExclusive.IsZero() && !bEndExclusive.After(aStart)
	return !aBeforeB && !bBeforeA
}

func validateTerms(t Terms) error {
	switch t.DayRule {
	case DayRuleReturnDayFree, DayRuleBothEdgeDays:
	default:
		return fmt.Errorf("%w: unsupported day rule %q", ErrInvalidTerms, t.DayRule)
	}

	switch t.TaxMode {
	case TaxModeVATOnTop, TaxModeVATIncluded:
	default:
		return fmt.Errorf("%w: unsupported tax mode %q", ErrInvalidTerms, t.TaxMode)
	}

	switch t.Rounding {
	case "", RoundingTotal, RoundingPerDay:
	default:
		return fmt.Errorf("%w: unsupported rounding %q", ErrInvalidTerms, t.Rounding)
	}

	if t.RateMinor < 0 {
		return fmt.Errorf("%w: negative rate %d", ErrInvalidTerms, t.RateMinor)
	}
	if t.FreeDays < 0 {
		return fmt.Errorf("%w: negative free days %d", ErrInvalidTerms, t.FreeDays)
	}
	if t.VatRateBps < 0 {
		return fmt.Errorf("%w: negative vat rate bps %d", ErrInvalidTerms, t.VatRateBps)
	}
	return nil
}

func resolveLocation(loc *time.Location, tz string) (*time.Location, error) {
	if loc != nil {
		return loc, nil
	}
	if tz == "" {
		tz = DefaultOperatorTimezone
	}
	loaded, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("%w: load timezone %q: %v", ErrInvalidTerms, tz, err)
	}
	return loaded, nil
}

func calendarDateUTC(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func roundDivHalfUp(num, den int64) int64 {
	q := num / den
	r := num % den
	if r*2 >= den {
		q++
	}
	return q
}
