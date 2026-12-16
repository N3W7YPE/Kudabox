package domain

import (
	"reflect"
	"testing"
)

func clsState(location string, facility *int64, last *int64, load, trip, tripNumber, tech string) AxisState {
	return AxisState{
		LocationMode:   location,
		FacilityID:     facility,
		LastFacilityID: last,
		LoadStatus:     load,
		TripStatus:     trip,
		TripNumber:     tripNumber,
		TechCondition:  tech,
	}
}

func fleetIdleState() AxisState {
	return clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "ok")
}

func TestClassifyFleetMatrix(t *testing.T) {
	idleZeroTrip := fleetIdleState()
	idleZeroTrip.TripStatus = ""

	matrix := []struct {
		name           string
		state          AxisState
		flags          Flags
		pending        bool
		onOperatorSite bool
		want           Bucket
	}{
		{
			name:    "pending review on contractor site",
			state:   fleetIdleState(),
			pending: true,
			want:    BucketOnReview,
		},
		{
			name:  "fresh imported unknown axes",
			state: AxisState{},
			want:  BucketUnavailable,
		},
		{
			name:  "active repair on contractor site",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "in_repair"),
			want:  BucketInRepair,
		},
		{
			name:  "active trip on contractor site",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "active", "T-1", "ok"),
			want:  BucketInUse,
		},
		{
			name:  "physical transit",
			state: clsState("in_transit", nil, int64Ptr(1), "empty", "none", "", "ok"),
			want:  BucketInUse,
		},
		{
			name:  "active lease on contractor site",
			state: fleetIdleState(),
			flags: Flags{HasActiveLease: true},
			want:  BucketInUse,
		},
		{
			name:           "confirmed idle on operator site",
			state:          fleetIdleState(),
			onOperatorSite: true,
			want:           BucketIdle,
		},
		{
			name:  "otherwise idle on contractor site",
			state: fleetIdleState(),
			want:  BucketUnavailable,
		},
		{
			name:  "awaiting survey",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "empty", "none", "", "awaiting_survey"),
			want:  BucketUnavailable,
		},
	}

	counts := make(map[Bucket]int)
	for _, tc := range matrix {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.state, tc.flags, tc.pending, tc.onOperatorSite)
			counts[got]++
			if got != tc.want {
				t.Errorf("Classify(%+v, %+v, %v, %v) = %q, want %q", tc.state, tc.flags, tc.pending, tc.onOperatorSite, got, tc.want)
			}
		})
	}

	sum := 0
	for _, count := range counts {
		sum += count
	}
	if sum != len(matrix) {
		t.Errorf("bucket sum = %d, want fleet size %d", sum, len(matrix))
	}
	wantCounts := map[Bucket]int{
		BucketOnReview:    1,
		BucketInRepair:    1,
		BucketInUse:       3,
		BucketIdle:        1,
		BucketUnavailable: 3,
	}
	if !reflect.DeepEqual(counts, wantCounts) {
		t.Errorf("bucket counts = %v, want %v", counts, wantCounts)
	}

	zeroTripState := clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "ok")
	if got := Classify(idleZeroTrip, Flags{}, false, true); got != BucketIdle {
		t.Errorf("empty trip status treated as idle = %q, want %q", got, BucketIdle)
	}
	if got := Classify(zeroTripState, Flags{}, false, true); got != BucketIdle {
		t.Errorf("idle state = %q, want %q", got, BucketIdle)
	}
}

func TestClassifyPriority(t *testing.T) {
	idleZeroTrip := fleetIdleState()
	idleZeroTrip.TripStatus = ""

	tests := []struct {
		name    string
		state   AxisState
		flags   Flags
		pending bool
		want    Bucket
	}{
		{
			name:    "on_review beats in_repair by pending flag",
			state:   clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "in_repair"),
			flags:   Flags{HasActiveRepair: true},
			pending: true,
			want:    BucketOnReview,
		},
		{
			name:  "on_review beats in_repair by conflict",
			state: clsState("at_facility", nil, int64Ptr(1), "full", "none", "", "in_repair"),
			flags: Flags{HasActiveRepair: true},
			want:  BucketOnReview,
		},
		{
			name:  "on_review beats in_use by conflict",
			state: clsState("at_facility", nil, int64Ptr(1), "full", "active", "T-1", "ok"),
			want:  BucketOnReview,
		},
		{
			name:    "on_review beats in_use by pending flag",
			state:   clsState("in_transit", nil, int64Ptr(1), "empty", "none", "", "ok"),
			pending: true,
			want:    BucketOnReview,
		},
		{
			name:    "on_review beats idle by pending flag",
			state:   fleetIdleState(),
			pending: true,
			want:    BucketOnReview,
		},
		{
			name:  "on_review beats idle by invalid enum",
			state: clsState("warehouse", nil, int64Ptr(1), "full", "none", "", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "in_repair beats in_use",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "active", "T-1", "in_repair"),
			want:  BucketInRepair,
		},
		{
			name:  "in_repair flag beats in_use",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "active", "T-1", "ok"),
			flags: Flags{HasActiveRepair: true, HasActiveLease: true},
			want:  BucketInRepair,
		},
		{
			name:  "in_repair beats idle by flag",
			state: fleetIdleState(),
			flags: Flags{HasActiveRepair: true},
			want:  BucketInRepair,
		},
		{
			name:  "in_use beats idle by trip",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "active", "T-1", "ok"),
			want:  BucketInUse,
		},
		{
			name:  "in_use beats idle by transit",
			state: clsState("in_transit", nil, int64Ptr(1), "full", "none", "", "ok"),
			want:  BucketInUse,
		},
		{
			name:  "in_use beats idle by lease",
			state: fleetIdleState(),
			flags: Flags{HasActiveLease: true},
			want:  BucketInUse,
		},
		{
			name:  "in_use beats unavailable by trip",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "active", "T-1", "damaged"),
			want:  BucketInUse,
		},
		{
			name:  "in_use beats unavailable by transit",
			state: clsState("in_transit", nil, int64Ptr(1), "empty", "none", "", "awaiting_survey"),
			want:  BucketInUse,
		},
		{
			name:  "in_use beats unavailable by lease",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "awaiting_survey"),
			flags: Flags{HasActiveLease: true},
			want:  BucketInUse,
		},
		{
			name:  "idle confirmed",
			state: fleetIdleState(),
			want:  BucketIdle,
		},
		{
			name:  "zero trip status means none",
			state: idleZeroTrip,
			want:  BucketIdle,
		},
		{
			name:  "unavailable awaiting survey",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "empty", "none", "", "awaiting_survey"),
			want:  BucketUnavailable,
		},
		{
			name:  "unavailable damaged without repair",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "damaged"),
			want:  BucketUnavailable,
		},
		{
			name:  "none trip with whitespace number stays idle",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "   ", "ok"),
			want:  BucketIdle,
		},
		{
			name:  "unavailable awaiting survey flag",
			state: fleetIdleState(),
			flags: Flags{AwaitingSurvey: true},
			want:  BucketUnavailable,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.state, tc.flags, tc.pending, true)
			if got != tc.want {
				t.Errorf("Classify(%+v, %+v, %v, true) = %q, want %q", tc.state, tc.flags, tc.pending, got, tc.want)
			}
		})
	}
}

func TestClassifyConflictsAndUnknownAxes(t *testing.T) {
	tests := []struct {
		name    string
		state   AxisState
		flags   Flags
		pending bool
		want    Bucket
	}{
		{
			name:    "pending review flag",
			state:   fleetIdleState(),
			pending: true,
			want:    BucketOnReview,
		},
		{
			name:  "zero axis state",
			state: AxisState{},
			want:  BucketUnavailable,
		},
		{
			name:  "location unknown",
			state: clsState("unknown", nil, int64Ptr(1), "full", "none", "", "ok"),
			want:  BucketUnavailable,
		},
		{
			name:  "location invalid enum",
			state: clsState("warehouse", nil, int64Ptr(1), "full", "none", "", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "empty location means unknown",
			state: clsState("", nil, int64Ptr(1), "full", "none", "", "ok"),
			want:  BucketUnavailable,
		},
		{
			name:  "load unknown",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "ok"),
			want:  BucketUnavailable,
		},
		{
			name:  "load invalid enum",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "half", "none", "", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "empty load means unknown",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "", "none", "", "ok"),
			want:  BucketUnavailable,
		},
		{
			name:  "tech unknown",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "unknown"),
			want:  BucketUnavailable,
		},
		{
			name:  "tech invalid enum",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "broken"),
			want:  BucketOnReview,
		},
		{
			name:  "empty tech means unknown",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", ""),
			want:  BucketUnavailable,
		},
		{
			name:  "at_facility without facility",
			state: clsState("at_facility", nil, int64Ptr(1), "full", "none", "", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "at_facility with zero facility",
			state: clsState("at_facility", int64Ptr(0), int64Ptr(1), "full", "none", "", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "unknown location with facility",
			state: clsState("unknown", int64Ptr(1), int64Ptr(1), "full", "none", "", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "in_transit with facility",
			state: clsState("in_transit", int64Ptr(1), int64Ptr(1), "empty", "none", "", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "trip status invalid enum",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "done", "", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "active trip with empty number",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "active", "", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "active trip with whitespace number",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "active", "   ", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "unknown load with active lease is in use",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "ok"),
			flags: Flags{HasActiveLease: true},
			want:  BucketInUse,
		},
		{
			name:  "invalid trip status beats active lease",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "done", "", "ok"),
			flags: Flags{HasActiveLease: true},
			want:  BucketOnReview,
		},
		{
			name:  "negative last facility",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(-1), "full", "none", "", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "zero last facility",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(0), "full", "none", "", "ok"),
			want:  BucketOnReview,
		},
		{
			name:  "none trip with non-empty trip number",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "T-stale", "ok"),
			want:  BucketOnReview,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.state, tc.flags, tc.pending, false)
			if got != tc.want {
				t.Errorf("Classify(%+v, %+v, %v, false) = %q, want %q", tc.state, tc.flags, tc.pending, got, tc.want)
			}
		})
	}
}

func TestClassifyUnknownAxesUnifiedRule(t *testing.T) {
	tests := []struct {
		name           string
		state          AxisState
		flags          Flags
		pending        bool
		onOperatorSite bool
		want           Bucket
	}{
		{
			name:  "pure unknown location",
			state: clsState("unknown", nil, nil, "full", "none", "", "ok"),
			want:  BucketUnavailable,
		},
		{
			name:  "pure unknown load",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "ok"),
			want:  BucketUnavailable,
		},
		{
			name:  "pure unknown tech",
			state: clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "unknown"),
			want:  BucketUnavailable,
		},
		{
			name:  "all unknown axes",
			state: AxisState{},
			want:  BucketUnavailable,
		},
		{
			name:  "unknown axes with active lease",
			state: AxisState{},
			flags: Flags{HasActiveLease: true},
			want:  BucketInUse,
		},
		{
			name:  "unknown axes with active trip",
			state: clsState("unknown", nil, nil, "unknown", "active", "T-1", "unknown"),
			want:  BucketInUse,
		},
		{
			name:  "unknown tech with active repair flag",
			state: clsState("unknown", nil, nil, "unknown", "none", "", "unknown"),
			flags: Flags{HasActiveRepair: true},
			want:  BucketInRepair,
		},
		{
			name:  "contradictory at_facility without facility",
			state: clsState("at_facility", nil, int64Ptr(1), "unknown", "none", "", "unknown"),
			want:  BucketOnReview,
		},
		{
			name:  "contradictory active trip without number",
			state: clsState("unknown", nil, nil, "unknown", "active", "", "unknown"),
			want:  BucketOnReview,
		},
		{
			name:    "pending review still wins over unknown axes",
			state:   AxisState{},
			pending: true,
			want:    BucketOnReview,
		},
		{
			name:           "operator idle unaffected",
			state:          fleetIdleState(),
			onOperatorSite: true,
			want:           BucketIdle,
		},
		{
			name:           "contractor idle unavailable",
			state:          fleetIdleState(),
			onOperatorSite: false,
			want:           BucketUnavailable,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.state, tc.flags, tc.pending, tc.onOperatorSite)
			if got != tc.want {
				t.Errorf("Classify(%+v, %+v, %v, %v) = %q, want %q", tc.state, tc.flags, tc.pending, tc.onOperatorSite, got, tc.want)
			}
		})
	}
}

func TestClassifyOperatorSiteKnownLoadAndPriorities(t *testing.T) {
	tests := []struct {
		name           string
		state          AxisState
		flags          Flags
		pending        bool
		onOperatorSite bool
		want           Bucket
	}{
		{
			name:           "operator site full load is idle",
			state:          fleetIdleState(),
			onOperatorSite: true,
			want:           BucketIdle,
		},
		{
			name:           "operator site empty load is idle",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "empty", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketIdle,
		},
		{
			name:           "operator site unknown load is unavailable",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "operator site empty load defaults to unknown and is unavailable",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "operator site unknown location is unavailable",
			state:          clsState("unknown", nil, int64Ptr(1), "full", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "operator site empty location defaults to unknown and is unavailable",
			state:          clsState("", nil, int64Ptr(1), "full", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "operator site unknown tech is unavailable",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "unknown"),
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "operator site empty tech defaults to unknown and is unavailable",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", ""),
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "operator site awaiting survey is unavailable",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "awaiting_survey"),
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "operator site awaiting survey flag is unavailable",
			state:          fleetIdleState(),
			flags:          Flags{AwaitingSurvey: true},
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "on_review beats in_repair and in_use on operator site",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "active", "T-1", "in_repair"),
			flags:          Flags{HasActiveRepair: true, HasActiveLease: true},
			pending:        true,
			onOperatorSite: true,
			want:           BucketOnReview,
		},
		{
			name:           "on_review beats idle by conflict on operator site",
			state:          clsState("at_facility", nil, int64Ptr(1), "full", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketOnReview,
		},
		{
			name:           "in_repair beats in_use and idle on operator site",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "active", "T-1", "in_repair"),
			flags:          Flags{HasActiveLease: true},
			onOperatorSite: true,
			want:           BucketInRepair,
		},
		{
			name:           "in_repair flag beats idle on operator site",
			state:          fleetIdleState(),
			flags:          Flags{HasActiveRepair: true},
			onOperatorSite: true,
			want:           BucketInRepair,
		},
		{
			name:           "in_use beats idle by active lease on operator site",
			state:          fleetIdleState(),
			flags:          Flags{HasActiveLease: true},
			onOperatorSite: true,
			want:           BucketInUse,
		},
		{
			name:           "in_use beats idle by active trip on operator site",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "active", "T-1", "ok"),
			onOperatorSite: true,
			want:           BucketInUse,
		},
		{
			name:           "in_use beats idle by transit on operator site",
			state:          clsState("in_transit", nil, int64Ptr(1), "full", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketInUse,
		},
		{
			name:           "in_use beats unavailable unknown load on operator site",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "ok"),
			flags:          Flags{HasActiveLease: true},
			onOperatorSite: true,
			want:           BucketInUse,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.state, tc.flags, tc.pending, tc.onOperatorSite)
			if got != tc.want {
				t.Errorf("Classify(%+v, %+v, %v, %v) = %q, want %q", tc.state, tc.flags, tc.pending, tc.onOperatorSite, got, tc.want)
			}
		})
	}
}

func TestClassifyIdleRequiresKnownLoad(t *testing.T) {
	tests := []struct {
		name           string
		state          AxisState
		flags          Flags
		pending        bool
		onOperatorSite bool
		want           Bucket
	}{
		{
			name:           "full load on operator site is idle",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketIdle,
		},
		{
			name:           "empty load on operator site is idle",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "empty", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketIdle,
		},
		{
			name:           "unknown load on operator site is unavailable",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "empty/default load on operator site is unavailable",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "unknown load with active lease remains in use",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "ok"),
			flags:          Flags{HasActiveLease: true},
			onOperatorSite: true,
			want:           BucketInUse,
		},
		{
			name:           "empty load with active trip remains in use",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "empty", "active", "T-1", "ok"),
			onOperatorSite: true,
			want:           BucketInUse,
		},
		{
			name:           "unknown load with active repair flag remains in repair",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "ok"),
			flags:          Flags{HasActiveRepair: true},
			onOperatorSite: true,
			want:           BucketInRepair,
		},
		{
			name:           "unknown load with in_repair tech remains in repair",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "in_repair"),
			onOperatorSite: true,
			want:           BucketInRepair,
		},
		{
			name:           "unknown load with awaiting survey flag is unavailable",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "ok"),
			flags:          Flags{AwaitingSurvey: true},
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "unknown load with conflict remains on review and beats repair",
			state:          clsState("at_facility", nil, int64Ptr(1), "unknown", "none", "", "in_repair"),
			flags:          Flags{HasActiveRepair: true},
			onOperatorSite: true,
			want:           BucketOnReview,
		},
		{
			name:           "unknown load with pending review remains on review",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "ok"),
			pending:        true,
			onOperatorSite: true,
			want:           BucketOnReview,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.state, tc.flags, tc.pending, tc.onOperatorSite)
			if got != tc.want {
				t.Errorf("Classify(%+v, %+v, %v, %v) = %q, want %q", tc.state, tc.flags, tc.pending, tc.onOperatorSite, got, tc.want)
			}
		})
	}
}

func TestClassifyResolvedReviewsDoNotHoldOnReview(t *testing.T) {
	// Classify has no accepted/rejected status input: only an unresolved
	// pending review is passed as hasPendingReview. Accepted and rejected
	// reviews are resolved and must not add on_review when it is false.
	tests := []struct {
		name           string
		state          AxisState
		flags          Flags
		onOperatorSite bool
		want           Bucket
	}{
		{
			name:           "resolved review on idle operator container",
			state:          fleetIdleState(),
			onOperatorSite: true,
			want:           BucketIdle,
		},
		{
			name:           "resolved review on idle contractor container",
			state:          fleetIdleState(),
			onOperatorSite: false,
			want:           BucketUnavailable,
		},
		{
			name:           "resolved review with unknown axes",
			state:          AxisState{},
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "resolved review with unknown load on operator site",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "unknown", "none", "", "ok"),
			onOperatorSite: true,
			want:           BucketUnavailable,
		},
		{
			name:           "resolved review with active repair",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "none", "", "in_repair"),
			onOperatorSite: true,
			want:           BucketInRepair,
		},
		{
			name:           "resolved review with active trip",
			state:          clsState("at_facility", int64Ptr(1), int64Ptr(1), "full", "active", "T-1", "ok"),
			onOperatorSite: true,
			want:           BucketInUse,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.state, tc.flags, false, tc.onOperatorSite)
			if got == BucketOnReview {
				t.Errorf("Classify(%+v, %+v, hasPendingReview=false, %v) = %q, resolved review must not hold on_review", tc.state, tc.flags, tc.onOperatorSite, got)
			}
			if got != tc.want {
				t.Errorf("Classify(%+v, %+v, hasPendingReview=false, %v) = %q, want %q", tc.state, tc.flags, tc.onOperatorSite, got, tc.want)
			}
		})
	}
}
