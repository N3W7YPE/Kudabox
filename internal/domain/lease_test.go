package domain

import (
	"errors"
	"testing"
	"time"
)

func mustKaliningrad(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Kaliningrad")
	if err != nil {
		t.Fatalf("load Europe/Kaliningrad: %v", err)
	}
	return loc
}

func TestCalcRent(t *testing.T) {
	loc := mustKaliningrad(t)
	dec3 := time.Date(2026, 12, 3, 10, 0, 0, 0, loc)
	dec10 := time.Date(2026, 12, 10, 14, 0, 0, 0, loc)

	tests := []struct {
		name     string
		issued   time.Time
		returned time.Time
		terms    Terms
		loc      *time.Location
		want     RentResult
		wantErr  error
	}{
		{
			name:     "return_day_free reference 3-10 Dec 2026 vat_on_top 22%",
			issued:   dec3,
			returned: dec10,
			terms: Terms{
				DayRule:    DayRuleReturnDayFree,
				Timezone:   "Europe/Kaliningrad",
				TaxMode:    TaxModeVATOnTop,
				VatRateBps: 2200,
				Rounding:   RoundingTotal,
				RateMinor:  120000,
				FreeDays:   2,
				Version:    "v1",
			},
			loc: loc,
			want: RentResult{
				PeriodDays:  7,
				FreeApplied: 2,
				PaidDays:    5,
				BaseMinor:   600000,
				VatMinor:    132000,
				TotalMinor:  732000,
			},
		},
		{
			name:     "both_edge_days 3-10 Dec 2026 vat_on_top 22%",
			issued:   dec3,
			returned: dec10,
			terms: Terms{
				DayRule:    DayRuleBothEdgeDays,
				Timezone:   "Europe/Kaliningrad",
				TaxMode:    TaxModeVATOnTop,
				VatRateBps: 2200,
				Rounding:   RoundingTotal,
				RateMinor:  120000,
				FreeDays:   2,
				Version:    "v1",
			},
			loc: loc,
			want: RentResult{
				PeriodDays:  8,
				FreeApplied: 2,
				PaidDays:    6,
				BaseMinor:   720000,
				VatMinor:    158400,
				TotalMinor:  878400,
			},
		},
		{
			name:     "same-day return_day_free gives zero days and zero amount",
			issued:   time.Date(2026, 12, 3, 9, 0, 0, 0, loc),
			returned: time.Date(2026, 12, 3, 18, 0, 0, 0, loc),
			terms: Terms{
				DayRule:    DayRuleReturnDayFree,
				Timezone:   "Europe/Kaliningrad",
				TaxMode:    TaxModeVATOnTop,
				VatRateBps: 2200,
				Rounding:   RoundingTotal,
				RateMinor:  120000,
				FreeDays:   0,
				Version:    "v1",
			},
			loc: loc,
			want: RentResult{
				PeriodDays:  0,
				FreeApplied: 0,
				PaidDays:    0,
				BaseMinor:   0,
				VatMinor:    0,
				TotalMinor:  0,
			},
		},
		{
			name:     "same-day both_edge_days gives 1 day",
			issued:   time.Date(2026, 12, 3, 9, 0, 0, 0, loc),
			returned: time.Date(2026, 12, 3, 18, 0, 0, 0, loc),
			terms: Terms{
				DayRule:    DayRuleBothEdgeDays,
				Timezone:   "Europe/Kaliningrad",
				TaxMode:    TaxModeVATOnTop,
				VatRateBps: 2200,
				Rounding:   RoundingTotal,
				RateMinor:  120000,
				FreeDays:   0,
				Version:    "v1",
			},
			loc: loc,
			want: RentResult{
				PeriodDays:  1,
				FreeApplied: 0,
				PaidDays:    1,
				BaseMinor:   120000,
				VatMinor:    26400,
				TotalMinor:  146400,
			},
		},
		{
			name:     "vat_included 22/122 total rounding",
			issued:   dec3,
			returned: dec10,
			terms: Terms{
				DayRule:    DayRuleReturnDayFree,
				Timezone:   "Europe/Kaliningrad",
				TaxMode:    TaxModeVATIncluded,
				VatRateBps: 2200,
				Rounding:   RoundingTotal,
				RateMinor:  120000,
				FreeDays:   2,
				Version:    "v1",
			},
			loc: loc,
			want: RentResult{
				PeriodDays:  7,
				FreeApplied: 2,
				PaidDays:    5,
				BaseMinor:   491803,
				VatMinor:    108197,
				TotalMinor:  600000,
			},
		},
		{
			name:     "vat_included 22/122 per_day rounding",
			issued:   dec3,
			returned: dec10,
			terms: Terms{
				DayRule:    DayRuleReturnDayFree,
				Timezone:   "Europe/Kaliningrad",
				TaxMode:    TaxModeVATIncluded,
				VatRateBps: 2200,
				Rounding:   RoundingPerDay,
				RateMinor:  120000,
				FreeDays:   2,
				Version:    "v1",
			},
			loc: loc,
			want: RentResult{
				PeriodDays:  7,
				FreeApplied: 2,
				PaidDays:    5,
				BaseMinor:   491805,
				VatMinor:    108195,
				TotalMinor:  600000,
			},
		},
		{
			name:     "free days exceed period days gives zero accrual",
			issued:   time.Date(2026, 12, 3, 10, 0, 0, 0, loc),
			returned: time.Date(2026, 12, 5, 10, 0, 0, 0, loc),
			terms: Terms{
				DayRule:    DayRuleReturnDayFree,
				Timezone:   "Europe/Kaliningrad",
				TaxMode:    TaxModeVATOnTop,
				VatRateBps: 2200,
				Rounding:   RoundingTotal,
				RateMinor:  120000,
				FreeDays:   5,
				Version:    "v1",
			},
			loc: loc,
			want: RentResult{
				PeriodDays:  2,
				FreeApplied: 2,
				PaidDays:    0,
				BaseMinor:   0,
				VatMinor:    0,
				TotalMinor:  0,
			},
		},
		{
			name:     "returned earlier than issued returns ErrBadPeriod",
			issued:   dec10,
			returned: dec3,
			terms: Terms{
				DayRule:    DayRuleReturnDayFree,
				Timezone:   "Europe/Kaliningrad",
				TaxMode:    TaxModeVATOnTop,
				VatRateBps: 2200,
				Rounding:   RoundingTotal,
				RateMinor:  120000,
				FreeDays:   2,
				Version:    "v1",
			},
			loc:     loc,
			wantErr: ErrBadPeriod,
		},
		{
			name:     "calendar days use operator timezone when loc is nil",
			issued:   time.Date(2026, 12, 3, 22, 30, 0, 0, time.UTC), // 2026-12-04 00:30 in Kaliningrad
			returned: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),  // 2026-12-04 12:00 in Kaliningrad
			terms: Terms{
				DayRule:    DayRuleReturnDayFree,
				Timezone:   "Europe/Kaliningrad",
				TaxMode:    TaxModeVATOnTop,
				VatRateBps: 2200,
				Rounding:   RoundingTotal,
				RateMinor:  120000,
				FreeDays:   0,
				Version:    "v1",
			},
			loc: nil,
			want: RentResult{
				PeriodDays:  0,
				FreeApplied: 0,
				PaidDays:    0,
				BaseMinor:   0,
				VatMinor:    0,
				TotalMinor:  0,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CalcRent(tc.issued, tc.returned, tc.terms, tc.loc)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("CalcRent() error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("CalcRent() unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("CalcRent() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCalcRentTermsSnapshotIsolation(t *testing.T) {
	loc := mustKaliningrad(t)
	issued := time.Date(2026, 12, 3, 10, 0, 0, 0, loc)
	returned := time.Date(2026, 12, 10, 10, 0, 0, 0, loc)

	// Simulate operator config changing after lease terms snapshot was captured.
	configTerms := Terms{
		DayRule:    DayRuleReturnDayFree,
		Timezone:   "Europe/Kaliningrad",
		TaxMode:    TaxModeVATOnTop,
		VatRateBps: 2200,
		Rounding:   RoundingTotal,
		RateMinor:  120000,
		FreeDays:   2,
		Version:    "2026-v1",
	}
	leaseSnapshot := configTerms

	// Mutate global config after issue.
	configTerms.DayRule = DayRuleBothEdgeDays
	configTerms.RateMinor = 250000
	configTerms.VatRateBps = 2500
	configTerms.FreeDays = 0
	configTerms.Version = "2027-v2"

	got, err := CalcRent(issued, returned, leaseSnapshot, loc)
	if err != nil {
		t.Fatalf("CalcRent() unexpected error: %v", err)
	}
	want := RentResult{
		PeriodDays:  7,
		FreeApplied: 2,
		PaidDays:    5,
		BaseMinor:   600000,
		VatMinor:    132000,
		TotalMinor:  732000,
	}
	if got != want {
		t.Fatalf("CalcRent(snapshot) = %+v, want %+v", got, want)
	}
}

func TestIntervalsOverlap(t *testing.T) {
	loc := mustKaliningrad(t)
	day := func(d int) time.Time {
		return time.Date(2026, 12, d, 0, 0, 0, 0, loc)
	}

	tests := []struct {
		name string
		aS   time.Time
		aE   time.Time
		bS   time.Time
		bE   time.Time
		rule DayRule
		want bool
	}{
		{
			name: "return_day_free adjacent intervals do not overlap",
			aS:   day(3), aE: day(10),
			bS: day(10), bE: day(15),
			rule: DayRuleReturnDayFree,
			want: false,
		},
		{
			name: "both_edge_days touching on return date overlap",
			aS:   day(3), aE: day(10),
			bS: day(10), bE: day(15),
			rule: DayRuleBothEdgeDays,
			want: true,
		},
		{
			name: "both_edge_days separated by one day do not overlap",
			aS:   day(3), aE: day(10),
			bS: day(11), bE: day(15),
			rule: DayRuleBothEdgeDays,
			want: false,
		},
		{
			name: "backdated overlap inside closed lease is rejected",
			aS:   day(3), aE: day(10),
			bS: day(5), bE: day(8),
			rule: DayRuleReturnDayFree,
			want: true,
		},
		{
			name: "backdated partial overlap before closed lease is rejected",
			aS:   day(3), aE: day(10),
			bS: day(1), bE: day(5),
			rule: DayRuleReturnDayFree,
			want: true,
		},
		{
			name: "open-ended active lease overlaps future start",
			aS:   day(3), aE: time.Time{},
			bS: day(10), bE: day(15),
			rule: DayRuleReturnDayFree,
			want: true,
		},
		{
			name: "closed lease ending on active start is adjacent under return_day_free",
			aS:   day(3), aE: day(10),
			bS: day(10), bE: time.Time{},
			rule: DayRuleReturnDayFree,
			want: false,
		},
		{
			name: "closed lease ending on active start overlaps under both_edge_days",
			aS:   day(3), aE: day(10),
			bS: day(10), bE: time.Time{},
			rule: DayRuleBothEdgeDays,
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IntervalsOverlap(tc.aS, tc.aE, tc.bS, tc.bE, tc.rule); got != tc.want {
				t.Fatalf("IntervalsOverlap(%v..%v, %v..%v, %s) = %v, want %v",
					tc.aS.Format("2006-01-02"), tc.aE.Format("2006-01-02"),
					tc.bS.Format("2006-01-02"), tc.bE.Format("2006-01-02"),
					tc.rule, got, tc.want)
			}
		})
	}
}

func TestCalcRentInvalidTerms(t *testing.T) {
	loc := mustKaliningrad(t)
	issued := time.Date(2026, 12, 3, 10, 0, 0, 0, loc)
	returned := time.Date(2026, 12, 10, 10, 0, 0, 0, loc)

	cases := []struct {
		name  string
		terms Terms
	}{
		{
			name: "unsupported day rule",
			terms: Terms{
				DayRule:   DayRule("unknown"),
				TaxMode:   TaxModeVATOnTop,
				RateMinor: 120000,
			},
		},
		{
			name: "unsupported tax mode",
			terms: Terms{
				DayRule:   DayRuleReturnDayFree,
				TaxMode:   TaxMode("unknown"),
				RateMinor: 120000,
			},
		},
		{
			name: "negative rate",
			terms: Terms{
				DayRule:   DayRuleReturnDayFree,
				TaxMode:   TaxModeVATOnTop,
				RateMinor: -1,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := CalcRent(issued, returned, tc.terms, loc); !errors.Is(err, ErrInvalidTerms) {
				t.Fatalf("CalcRent() error = %v, want %v", err, ErrInvalidTerms)
			}
		})
	}
}
