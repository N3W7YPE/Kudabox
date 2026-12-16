package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func int64Ptr(v int64) *int64 {
	return &v
}

func marshalPayload(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal payload: %v", err)
	}
	return raw
}

func testEvent(t *testing.T, eventType EventType, payload any) Event {
	t.Helper()
	planned := Actual
	if eventType == EventTripAssigned {
		planned = Planned
	}
	event := Event{
		Type:     eventType,
		Planned:  planned,
		FactDate: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
		DateOnly: true,
	}
	if payload != nil {
		event.Payload = marshalPayload(t, payload)
	}
	return event
}

func baseAxisState() AxisState {
	return AxisState{
		LocationMode:   "at_facility",
		FacilityID:     int64Ptr(10),
		LastFacilityID: int64Ptr(10),
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	}
}

func assertAxisState(t *testing.T, got, want AxisState) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("state = %+v, want %+v", got, want)
	}
}

func assertTransitionError(t *testing.T, err error) ErrTransition {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want ErrTransition")
	}
	var transition ErrTransition
	if !errors.As(err, &transition) {
		t.Fatalf("error = %v (%T), want ErrTransition", err, err)
	}
	if transition.Reason == "" {
		t.Errorf("ErrTransition.Reason is empty")
	}
	return transition
}

func TestEventConstants(t *testing.T) {
	types := []struct {
		got  EventType
		want string
	}{
		{EventGateIn, "GATE_IN"},
		{EventGateOut, "GATE_OUT"},
		{EventTripAssigned, "TRIP_ASSIGNED"},
		{EventTripReleased, "TRIP_RELEASED"},
		{EventLeaseIssued, "LEASE_ISSUED"},
		{EventLeaseReturned, "LEASE_RETURNED"},
		{EventSurveyCompleted, "SURVEY_COMPLETED"},
		{EventRepairDispatched, "REPAIR_DISPATCHED"},
		{EventRepairCompleted, "REPAIR_COMPLETED"},
		{EventInventoryConfirmed, "INVENTORY_CONFIRMED"},
		{EventCorrection, "CORRECTION"},
	}
	for _, tc := range types {
		if string(tc.got) != tc.want {
			t.Errorf("event type constant = %q, want %q", tc.got, tc.want)
		}
	}
	if string(Planned) != "planned" || string(Actual) != "actual" {
		t.Errorf("planned actual constants = %q/%q, want planned/actual", Planned, Actual)
	}
}

func assertPayloadKeys(t *testing.T, value any, wantKeys ...string) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal payload struct: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("json.Unmarshal payload struct: %v", err)
	}
	if len(got) != len(wantKeys) {
		t.Errorf("payload %T has keys %v, want %v", value, got, wantKeys)
	}
	for _, key := range wantKeys {
		if _, ok := got[key]; !ok {
			t.Errorf("payload %T missing key %q", value, key)
		}
	}
}

func TestPayloadJSONFieldNames(t *testing.T) {
	share := int64(50)
	assertPayloadKeys(t, GateInPayload{FacilityID: 1, LoadStatus: "full"}, "facility_id", "load_status")
	assertPayloadKeys(t, TripAssignedPayload{TripNumber: "T-1"}, "trip_number")
	assertPayloadKeys(t, TripReleasedPayload{TripNumber: "T-1"}, "trip_number")
	assertPayloadKeys(t, LeaseIssuedPayload{LeaseID: 1}, "lease_id")
	assertPayloadKeys(t, LeaseIssuedPayload{LeaseID: 1, Terms: json.RawMessage(`{"rate_minor":120000}`)}, "lease_id", "terms")
	assertPayloadKeys(t, LeaseReturnedPayload{LeaseID: 1, FacilityID: 2, LoadStatus: "empty"}, "lease_id", "facility_id", "load_status")
	assertPayloadKeys(t, SurveyCompletedPayload{SurveyID: 1, Verdict: "wear"}, "survey_id", "verdict")
	assertPayloadKeys(t, RepairDispatchedPayload{RepairJobID: 1, ContractorFacilityID: 2}, "repair_job_id", "contractor_facility_id")
	assertPayloadKeys(t, RepairCompletedPayload{RepairJobID: 1, ResultCondition: "ok", CostMinor: 100, Payer: "operator", CompanyShareMinor: &share}, "repair_job_id", "result_condition", "cost_minor", "payer", "company_share_minor")
	assertPayloadKeys(t, InventoryConfirmedPayload{LocationMode: "at_facility", FacilityID: int64Ptr(1), LastFacilityID: nil, LoadStatus: "full", TripStatus: "none", TripNumber: "", TechCondition: "ok"}, "location_mode", "facility_id", "last_facility_id", "load_status", "trip_status", "trip_number", "tech_condition")
	assertPayloadKeys(t, CorrectionPayload{TargetEventID: 1, LocationMode: "unknown", FacilityID: nil, LastFacilityID: nil, LoadStatus: "unknown", TripStatus: "none", TripNumber: "", TechCondition: "unknown"}, "target_event_id", "location_mode", "facility_id", "last_facility_id", "load_status", "trip_status", "trip_number", "tech_condition")
}

func TestErrTransitionError(t *testing.T) {
	err := ErrTransition{Reason: "forbidden transition"}
	if !strings.Contains(err.Error(), "forbidden transition") {
		t.Errorf("ErrTransition.Error() = %q, want reason text", err.Error())
	}
	if (ErrTransition{}).Error() == "" {
		t.Errorf("empty ErrTransition.Error() must be non-empty")
	}
}

func TestReduceTransitions(t *testing.T) {
	idle := baseAxisState()
	assigned := baseAxisState()
	assigned.TripStatus = "active"
	assigned.TripNumber = "T-1"
	inTransit := AxisState{
		LocationMode:   "in_transit",
		FacilityID:     nil,
		LastFacilityID: int64Ptr(10),
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	}
	inTransitAssigned := AxisState{
		LocationMode:   "in_transit",
		FacilityID:     nil,
		LastFacilityID: int64Ptr(10),
		LoadStatus:     "full",
		TripStatus:     "active",
		TripNumber:     "T-1",
		TechCondition:  "ok",
	}
	inTransitInRepair := inTransitAssigned
	inTransitInRepair.TechCondition = "in_repair"
	awaiting := baseAxisState()
	awaiting.TechCondition = "awaiting_survey"
	damaged := baseAxisState()
	damaged.TechCondition = "damaged"
	inRepair := baseAxisState()
	inRepair.TechCondition = "in_repair"

	wantAssigned := baseAxisState()
	wantAssigned.TripStatus = "active"
	wantAssigned.TripNumber = "T-100"
	wantReleased := baseAxisState()
	wantReleasedInTransit := inTransitAssigned
	wantReleasedInTransit.TripStatus = "none"
	wantReleasedInTransit.TripNumber = ""
	wantGateOut := AxisState{
		LocationMode:   "in_transit",
		FacilityID:     nil,
		LastFacilityID: int64Ptr(10),
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	}
	wantGateOutNoMove := AxisState{
		LocationMode:   "in_transit",
		FacilityID:     nil,
		LastFacilityID: int64Ptr(7),
		LoadStatus:     "empty",
		TripStatus:     "active",
		TripNumber:     "T-9",
		TechCondition:  "damaged",
	}
	wantGateIn := baseAxisState()
	wantGateIn.FacilityID = int64Ptr(20)
	wantGateIn.LastFacilityID = int64Ptr(20)
	wantGateIn.LoadStatus = "empty"
	wantGateInLeased := baseAxisState()
	wantGateInLeased.FacilityID = int64Ptr(20)
	wantGateInLeased.LastFacilityID = int64Ptr(20)
	wantGateInTrip := baseAxisState()
	wantGateInTrip.FacilityID = int64Ptr(20)
	wantGateInTrip.LastFacilityID = int64Ptr(20)
	wantGateInTrip.LoadStatus = "empty"
	wantGateInTrip.TripStatus = "active"
	wantGateInTrip.TripNumber = "T-1"
	wantSurveyOK := baseAxisState()
	wantSurveyDamaged := baseAxisState()
	wantSurveyDamaged.TechCondition = "damaged"
	wantRepairDispatched := damaged
	wantRepairDispatched.TechCondition = "in_repair"
	wantRepairDoneInTransit := inTransitAssigned
	wantRepairDoneInTransit.TechCondition = "ok"
	wantRepairDoneDamaged := inTransitAssigned
	wantRepairDoneDamaged.TechCondition = "damaged"
	wantRepairDoneNoShare := inRepair
	wantRepairDoneNoShare.TechCondition = "ok"
	wantLeaseReturned := inTransitAssigned
	wantLeaseReturned.LocationMode = "at_facility"
	wantLeaseReturned.FacilityID = int64Ptr(20)
	wantLeaseReturned.LastFacilityID = int64Ptr(20)
	wantLeaseReturned.LoadStatus = "empty"
	wantLeaseReturned.TechCondition = "awaiting_survey"
	wantInventory := AxisState{
		LocationMode:   "at_facility",
		FacilityID:     int64Ptr(30),
		LastFacilityID: int64Ptr(30),
		LoadStatus:     "empty",
		TripStatus:     "active",
		TripNumber:     "T-42",
		TechCondition:  "ok",
	}
	wantInventoryNormalized := AxisState{
		LocationMode:   "in_transit",
		FacilityID:     nil,
		LastFacilityID: int64Ptr(7),
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "awaiting_survey",
	}
	wantInventoryExplicitLast := baseAxisState()
	wantInventoryExplicitLast.FacilityID = int64Ptr(30)
	wantInventoryExplicitLast.LastFacilityID = int64Ptr(15)
	wantCorrection := AxisState{
		LocationMode:   "at_facility",
		FacilityID:     int64Ptr(40),
		LastFacilityID: int64Ptr(15),
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "damaged",
	}

	tests := []struct {
		name    string
		cur     AxisState
		ev      Event
		flags   Flags
		want    AxisState
		wantErr bool
	}{
		{
			name: "trip assigned sets active trip",
			cur:  idle,
			ev:   testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "T-100"}),
			want: wantAssigned,
		},
		{
			name:    "trip assigned forbidden with active lease",
			cur:     idle,
			ev:      testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "T-100"}),
			flags:   Flags{HasActiveLease: true},
			wantErr: true,
		},
		{
			name:    "trip assigned forbidden with active repair",
			cur:     idle,
			ev:      testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "T-100"}),
			flags:   Flags{HasActiveRepair: true},
			wantErr: true,
		},
		{
			name:    "trip assigned forbidden while awaiting survey",
			cur:     idle,
			ev:      testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "T-100"}),
			flags:   Flags{AwaitingSurvey: true},
			wantErr: true,
		},
		{
			name:    "trip assigned forbidden when trip already active",
			cur:     assigned,
			ev:      testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "T-2"}),
			wantErr: true,
		},
		{
			name:    "trip assigned rejects empty trip number",
			cur:     idle,
			ev:      testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "   "}),
			wantErr: true,
		},
		{
			name:    "trip assigned rejects damaged tech condition with zero flags",
			cur:     damaged,
			ev:      testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "T-100"}),
			flags:   Flags{},
			wantErr: true,
		},
		{
			name:    "trip assigned rejects in_repair tech condition with zero flags",
			cur:     inRepair,
			ev:      testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "T-100"}),
			flags:   Flags{},
			wantErr: true,
		},
		{
			name:    "trip assigned rejects awaiting_survey tech condition with zero flags",
			cur:     awaiting,
			ev:      testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "T-100"}),
			flags:   Flags{},
			wantErr: true,
		},
		{
			name: "trip assigned rejects invalid current tech condition",
			cur: AxisState{
				LocationMode:   "at_facility",
				FacilityID:     int64Ptr(10),
				LastFacilityID: int64Ptr(10),
				LoadStatus:     "full",
				TripStatus:     "none",
				TechCondition:  "broken",
			},
			ev:      testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "T-100"}),
			wantErr: true,
		},
		{
			name: "trip assigned rejects invalid current trip status",
			cur: AxisState{
				LocationMode:   "at_facility",
				FacilityID:     int64Ptr(10),
				LastFacilityID: int64Ptr(10),
				LoadStatus:     "full",
				TripStatus:     "bogus",
				TechCondition:  "ok",
			},
			ev:      testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "T-100"}),
			wantErr: true,
		},
		{
			name: "trip released closes active trip",
			cur:  assigned,
			ev: func() Event {
				ev := testEvent(t, EventTripReleased, TripReleasedPayload{TripNumber: "T-1"})
				ev.Reason = "completed"
				return ev
			}(),
			want: wantReleased,
		},
		{
			name: "trip released matches trimmed trip numbers",
			cur: func() AxisState {
				cur := assigned
				cur.TripNumber = " T-1\t"
				return cur
			}(),
			ev: func() Event {
				ev := testEvent(t, EventTripReleased, TripReleasedPayload{TripNumber: "\tT-1 "})
				ev.Reason = "completed"
				return ev
			}(),
			want: wantReleased,
		},
		{
			name: "trip released keeps in_transit location",
			cur:  inTransitAssigned,
			ev: func() Event {
				ev := testEvent(t, EventTripReleased, TripReleasedPayload{TripNumber: "T-1"})
				ev.Reason = "completed"
				return ev
			}(),
			want: wantReleasedInTransit,
		},
		{
			name: "trip released requires active trip",
			cur:  idle,
			ev: func() Event {
				ev := testEvent(t, EventTripReleased, TripReleasedPayload{TripNumber: "T-1"})
				ev.Reason = "completed"
				return ev
			}(),
			wantErr: true,
		},
		{
			name: "trip released rejects empty trip number",
			cur:  assigned,
			ev: func() Event {
				ev := testEvent(t, EventTripReleased, TripReleasedPayload{TripNumber: ""})
				ev.Reason = "completed"
				return ev
			}(),
			wantErr: true,
		},
		{
			name:    "trip released rejects malformed payload",
			cur:     assigned,
			ev:      Event{Type: EventTripReleased, Planned: Actual, Reason: "completed", Payload: json.RawMessage("{")},
			wantErr: true,
		},
		{
			name: "gate out from facility updates last facility",
			cur:  idle,
			ev:   testEvent(t, EventGateOut, nil),
			want: wantGateOut,
		},
		{
			name:    "planned gate out is rejected",
			cur:     idle,
			ev:      Event{Type: EventGateOut, Planned: Planned},
			wantErr: true,
		},
		{
			name:    "planned gate in is rejected",
			cur:     idle,
			ev:      Event{Type: EventGateIn, Planned: Planned, Payload: marshalPayload(t, GateInPayload{FacilityID: 20, LoadStatus: "empty"})},
			wantErr: true,
		},
		{
			name: "gate out without facility keeps last facility",
			cur: AxisState{
				LocationMode:   "in_transit",
				FacilityID:     nil,
				LastFacilityID: int64Ptr(7),
				LoadStatus:     "empty",
				TripStatus:     "active",
				TripNumber:     "T-9",
				TechCondition:  "damaged",
			},
			ev:   testEvent(t, EventGateOut, nil),
			want: wantGateOutNoMove,
		},
		{
			name: "gate out allowed without active trip",
			cur: AxisState{
				LocationMode:  "unknown",
				LoadStatus:    "unknown",
				TripStatus:    "none",
				TechCondition: "unknown",
			},
			ev: testEvent(t, EventGateOut, nil),
			want: AxisState{
				LocationMode:  "in_transit",
				LoadStatus:    "unknown",
				TripStatus:    "none",
				TechCondition: "unknown",
			},
		},
		{
			name: "gate in sets facility and load",
			cur:  inTransit,
			ev:   testEvent(t, EventGateIn, GateInPayload{FacilityID: 20, LoadStatus: "empty"}),
			want: wantGateIn,
		},
		{
			name:  "gate in with active lease updates only location",
			cur:   baseAxisState(),
			ev:    testEvent(t, EventGateIn, GateInPayload{FacilityID: 20, LoadStatus: "empty"}),
			flags: Flags{HasActiveLease: true},
			want:  wantGateInLeased,
		},
		{
			name: "gate in does not clear active trip",
			cur:  assigned,
			ev:   testEvent(t, EventGateIn, GateInPayload{FacilityID: 20, LoadStatus: "empty"}),
			want: wantGateInTrip,
		},
		{
			name:    "gate in rejects non-positive facility",
			cur:     idle,
			ev:      testEvent(t, EventGateIn, GateInPayload{FacilityID: 0, LoadStatus: "full"}),
			wantErr: true,
		},
		{
			name:    "gate in rejects invalid load status",
			cur:     idle,
			ev:      testEvent(t, EventGateIn, GateInPayload{FacilityID: 20, LoadStatus: "half"}),
			wantErr: true,
		},
		{
			name: "survey wear sets ok",
			cur:  awaiting,
			ev:   testEvent(t, EventSurveyCompleted, SurveyCompletedPayload{SurveyID: 1, Verdict: "wear"}),
			want: wantSurveyOK,
		},
		{
			name: "survey damage sets damaged",
			cur:  awaiting,
			ev:   testEvent(t, EventSurveyCompleted, SurveyCompletedPayload{SurveyID: 1, Verdict: "damage"}),
			want: wantSurveyDamaged,
		},
		{
			name: "survey bad repair sets damaged",
			cur:  awaiting,
			ev:   testEvent(t, EventSurveyCompleted, SurveyCompletedPayload{SurveyID: 1, Verdict: "bad_repair"}),
			want: wantSurveyDamaged,
		},
		{
			name:    "survey rejects unknown verdict",
			cur:     awaiting,
			ev:      testEvent(t, EventSurveyCompleted, SurveyCompletedPayload{SurveyID: 1, Verdict: "scratch"}),
			wantErr: true,
		},
		{
			name:    "survey requires awaiting_survey condition",
			cur:     idle,
			ev:      testEvent(t, EventSurveyCompleted, SurveyCompletedPayload{SurveyID: 1, Verdict: "wear"}),
			wantErr: true,
		},
		{
			name:    "survey rejects non-positive survey id",
			cur:     awaiting,
			ev:      testEvent(t, EventSurveyCompleted, SurveyCompletedPayload{SurveyID: 0, Verdict: "wear"}),
			wantErr: true,
		},
		{
			name: "repair dispatch sets in_repair without moving location",
			cur:  damaged,
			ev:   testEvent(t, EventRepairDispatched, RepairDispatchedPayload{RepairJobID: 5, ContractorFacilityID: 99}),
			want: wantRepairDispatched,
		},
		{
			name:    "repair dispatch requires damaged condition",
			cur:     idle,
			ev:      testEvent(t, EventRepairDispatched, RepairDispatchedPayload{RepairJobID: 5, ContractorFacilityID: 99}),
			wantErr: true,
		},
		{
			name:    "repair dispatch forbidden with active repair",
			cur:     damaged,
			ev:      testEvent(t, EventRepairDispatched, RepairDispatchedPayload{RepairJobID: 5, ContractorFacilityID: 99}),
			flags:   Flags{HasActiveRepair: true},
			wantErr: true,
		},
		{
			name:    "repair dispatch rejects zero job id",
			cur:     damaged,
			ev:      testEvent(t, EventRepairDispatched, RepairDispatchedPayload{RepairJobID: 0, ContractorFacilityID: 99}),
			wantErr: true,
		},
		{
			name:    "repair dispatch rejects zero contractor id",
			cur:     damaged,
			ev:      testEvent(t, EventRepairDispatched, RepairDispatchedPayload{RepairJobID: 5, ContractorFacilityID: 0}),
			wantErr: true,
		},
		{
			name: "repair completed ok keeps location",
			cur:  inTransitInRepair,
			ev:   testEvent(t, EventRepairCompleted, RepairCompletedPayload{RepairJobID: 5, ResultCondition: "ok", CostMinor: 500000, Payer: "operator"}),
			want: wantRepairDoneInTransit,
		},
		{
			name: "repair completed damaged result",
			cur:  inTransitInRepair,
			ev: testEvent(t, EventRepairCompleted, RepairCompletedPayload{
				RepairJobID:       5,
				ResultCondition:   "damaged",
				CostMinor:         500000,
				Payer:             "operator",
				CompanyShareMinor: int64Ptr(480000),
			}),
			want: wantRepairDoneDamaged,
		},
		{
			name:    "repair completed rejects invalid result",
			cur:     inRepair,
			ev:      testEvent(t, EventRepairCompleted, RepairCompletedPayload{RepairJobID: 5, ResultCondition: "bad", CostMinor: 100}),
			wantErr: true,
		},
		{
			name:    "repair completed requires in_repair condition",
			cur:     damaged,
			ev:      testEvent(t, EventRepairCompleted, RepairCompletedPayload{RepairJobID: 5, ResultCondition: "ok", CostMinor: 100}),
			wantErr: true,
		},
		{
			name:    "repair completed rejects negative cost",
			cur:     inRepair,
			ev:      testEvent(t, EventRepairCompleted, RepairCompletedPayload{RepairJobID: 5, ResultCondition: "ok", CostMinor: -1}),
			wantErr: true,
		},
		{
			name:    "repair completed rejects share above cost",
			cur:     inRepair,
			ev:      testEvent(t, EventRepairCompleted, RepairCompletedPayload{RepairJobID: 5, ResultCondition: "ok", CostMinor: 100, CompanyShareMinor: int64Ptr(101)}),
			wantErr: true,
		},
		{
			name:    "repair completed rejects negative share",
			cur:     inRepair,
			ev:      testEvent(t, EventRepairCompleted, RepairCompletedPayload{RepairJobID: 5, ResultCondition: "ok", CostMinor: 100, CompanyShareMinor: int64Ptr(-1)}),
			wantErr: true,
		},
		{
			name: "repair completed allows unknown share with payer",
			cur:  inRepair,
			ev:   testEvent(t, EventRepairCompleted, RepairCompletedPayload{RepairJobID: 5, ResultCondition: "ok", CostMinor: 0, Payer: "operator"}),
			want: wantRepairDoneNoShare,
		},
		{
			name: "repair completed allows share equal to cost",
			cur:  inRepair,
			ev:   testEvent(t, EventRepairCompleted, RepairCompletedPayload{RepairJobID: 5, ResultCondition: "ok", CostMinor: 100, Payer: "operator", CompanyShareMinor: int64Ptr(100)}),
			want: wantRepairDoneNoShare,
		},
		{
			name:    "repair completed rejects empty payer",
			cur:     inRepair,
			ev:      testEvent(t, EventRepairCompleted, RepairCompletedPayload{RepairJobID: 5, ResultCondition: "ok", CostMinor: 100, Payer: ""}),
			wantErr: true,
		},
		{
			name:    "repair completed rejects non-positive job id",
			cur:     inRepair,
			ev:      testEvent(t, EventRepairCompleted, RepairCompletedPayload{RepairJobID: 0, ResultCondition: "ok", CostMinor: 100, Payer: "operator"}),
			wantErr: true,
		},
		{
			name:  "lease returned sets facility load and awaiting survey",
			cur:   inTransitAssigned,
			ev:    testEvent(t, EventLeaseReturned, LeaseReturnedPayload{LeaseID: 3, FacilityID: 20, LoadStatus: "empty"}),
			flags: Flags{HasActiveLease: true},
			want:  wantLeaseReturned,
		},
		{
			name:    "lease returned rejects when lease is not active",
			cur:     inTransitAssigned,
			ev:      testEvent(t, EventLeaseReturned, LeaseReturnedPayload{LeaseID: 3, FacilityID: 20, LoadStatus: "empty"}),
			flags:   Flags{},
			wantErr: true,
		},
		{
			name:    "lease returned rejects non-positive facility",
			cur:     idle,
			ev:      testEvent(t, EventLeaseReturned, LeaseReturnedPayload{LeaseID: 3, FacilityID: 0, LoadStatus: "empty"}),
			flags:   Flags{HasActiveLease: true},
			wantErr: true,
		},
		{
			name:    "lease returned rejects invalid load status",
			cur:     idle,
			ev:      testEvent(t, EventLeaseReturned, LeaseReturnedPayload{LeaseID: 3, FacilityID: 20, LoadStatus: "half"}),
			flags:   Flags{HasActiveLease: true},
			wantErr: true,
		},
		{
			name: "lease issued leaves axes unchanged",
			cur:  baseAxisState(),
			ev:   testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 7}),
			want: baseAxisState(),
		},
		{
			name: "lease issued accepts valid terms snapshot",
			cur:  baseAxisState(),
			ev:   Event{Type: EventLeaseIssued, Planned: Actual, Payload: json.RawMessage(`{"lease_id":7,"terms":{"rate_minor":120000,"free_days":2}}`)},
			want: baseAxisState(),
		},
		{
			name:    "lease issued rejects array terms snapshot",
			cur:     baseAxisState(),
			ev:      Event{Type: EventLeaseIssued, Planned: Actual, Payload: json.RawMessage(`{"lease_id":7,"terms":[1,2]}`)},
			wantErr: true,
		},
		{
			name:    "lease issued rejects scalar terms snapshot",
			cur:     baseAxisState(),
			ev:      Event{Type: EventLeaseIssued, Planned: Actual, Payload: json.RawMessage(`{"lease_id":7,"terms":"bad"}`)},
			wantErr: true,
		},
		{
			name:    "lease issued rejects null terms snapshot",
			cur:     baseAxisState(),
			ev:      Event{Type: EventLeaseIssued, Planned: Actual, Payload: json.RawMessage(`{"lease_id":7,"terms":null}`)},
			wantErr: true,
		},
		{
			name:    "lease issued rejects non-positive lease id",
			cur:     baseAxisState(),
			ev:      testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 0}),
			wantErr: true,
		},
		{
			name:    "lease issued rejects active lease",
			cur:     baseAxisState(),
			ev:      testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 7}),
			flags:   Flags{HasActiveLease: true},
			wantErr: true,
		},
		{
			name:    "lease issued rejects active repair flag",
			cur:     baseAxisState(),
			ev:      testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 7}),
			flags:   Flags{HasActiveRepair: true},
			wantErr: true,
		},
		{
			name:    "lease issued rejects awaiting survey flag",
			cur:     baseAxisState(),
			ev:      testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 7}),
			flags:   Flags{AwaitingSurvey: true},
			wantErr: true,
		},
		{
			name:    "lease issued rejects damaged tech condition",
			cur:     damaged,
			ev:      testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 7}),
			flags:   Flags{},
			wantErr: true,
		},
		{
			name:    "lease issued rejects in_repair tech condition",
			cur:     inRepair,
			ev:      testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 7}),
			flags:   Flags{},
			wantErr: true,
		},
		{
			name:    "lease issued rejects awaiting_survey tech condition",
			cur:     awaiting,
			ev:      testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 7}),
			flags:   Flags{},
			wantErr: true,
		},
		{
			name:    "lease issued rejects active trip",
			cur:     assigned,
			ev:      testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 7}),
			flags:   Flags{},
			wantErr: true,
		},
		{
			name: "lease issued allows unknown tech and none trip",
			cur: AxisState{
				LocationMode:  "unknown",
				LoadStatus:    "unknown",
				TripStatus:    "none",
				TechCondition: "unknown",
			},
			ev:    testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 7}),
			flags: Flags{},
			want: AxisState{
				LocationMode:  "unknown",
				LoadStatus:    "unknown",
				TripStatus:    "none",
				TechCondition: "unknown",
			},
		},
		{
			name:    "lease returned rejects non-positive lease id",
			cur:     idle,
			ev:      testEvent(t, EventLeaseReturned, LeaseReturnedPayload{LeaseID: 0, FacilityID: 20, LoadStatus: "empty"}),
			flags:   Flags{HasActiveLease: true},
			wantErr: true,
		},
		{
			name: "inventory confirmed sets all axes",
			cur:  AxisState{},
			ev: testEvent(t, EventInventoryConfirmed, InventoryConfirmedPayload{
				LocationMode:   "at_facility",
				FacilityID:     int64Ptr(30),
				LastFacilityID: nil,
				LoadStatus:     "empty",
				TripStatus:     "active",
				TripNumber:     "T-42",
				TechCondition:  "ok",
			}),
			want: wantInventory,
		},
		{
			name: "inventory confirmed preserves explicit last facility",
			cur:  idle,
			ev: testEvent(t, EventInventoryConfirmed, InventoryConfirmedPayload{
				LocationMode:   "at_facility",
				FacilityID:     int64Ptr(30),
				LastFacilityID: int64Ptr(15),
				LoadStatus:     "full",
				TripStatus:     "none",
				TripNumber:     "",
				TechCondition:  "ok",
			}),
			want: wantInventoryExplicitLast,
		},
		{
			name: "inventory confirmed normalizes none trip number",
			cur:  idle,
			ev: testEvent(t, EventInventoryConfirmed, InventoryConfirmedPayload{
				LocationMode:   "in_transit",
				FacilityID:     nil,
				LastFacilityID: int64Ptr(7),
				LoadStatus:     "full",
				TripStatus:     "none",
				TripNumber:     "stale",
				TechCondition:  "awaiting_survey",
			}),
			want: wantInventoryNormalized,
		},
		{
			name: "inventory confirmed rejects facility on non-facility location",
			cur:  idle,
			ev: testEvent(t, EventInventoryConfirmed, InventoryConfirmedPayload{
				LocationMode:  "unknown",
				FacilityID:    int64Ptr(30),
				LoadStatus:    "full",
				TripStatus:    "none",
				TechCondition: "ok",
			}),
			wantErr: true,
		},
		{
			name: "inventory confirmed rejects at_facility without facility",
			cur:  idle,
			ev: testEvent(t, EventInventoryConfirmed, InventoryConfirmedPayload{
				LocationMode:  "at_facility",
				FacilityID:    nil,
				LoadStatus:    "full",
				TripStatus:    "none",
				TechCondition: "ok",
			}),
			wantErr: true,
		},
		{
			name: "inventory confirmed rejects invalid load",
			cur:  idle,
			ev: testEvent(t, EventInventoryConfirmed, InventoryConfirmedPayload{
				LocationMode:  "in_transit",
				LoadStatus:    "half",
				TripStatus:    "none",
				TechCondition: "ok",
			}),
			wantErr: true,
		},
		{
			name: "inventory confirmed rejects active trip without number",
			cur:  idle,
			ev: testEvent(t, EventInventoryConfirmed, InventoryConfirmedPayload{
				LocationMode:  "in_transit",
				LoadStatus:    "full",
				TripStatus:    "active",
				TripNumber:    " ",
				TechCondition: "ok",
			}),
			wantErr: true,
		},
		{
			name: "inventory confirmed rejects invalid location",
			cur:  idle,
			ev: testEvent(t, EventInventoryConfirmed, InventoryConfirmedPayload{
				LocationMode:  "warehouse",
				LoadStatus:    "full",
				TripStatus:    "none",
				TechCondition: "ok",
			}),
			wantErr: true,
		},
		{
			name: "inventory confirmed rejects invalid tech condition",
			cur:  idle,
			ev: testEvent(t, EventInventoryConfirmed, InventoryConfirmedPayload{
				LocationMode:  "in_transit",
				LoadStatus:    "full",
				TripStatus:    "none",
				TechCondition: "broken",
			}),
			wantErr: true,
		},
		{
			name: "correction sets explicit axes",
			cur:  baseAxisState(),
			ev: func() Event {
				ev := testEvent(t, EventCorrection, CorrectionPayload{
					TargetEventID:  77,
					LocationMode:   "at_facility",
					FacilityID:     int64Ptr(40),
					LastFacilityID: int64Ptr(15),
					LoadStatus:     "full",
					TripStatus:     "none",
					TripNumber:     "stale",
					TechCondition:  "damaged",
				})
				ev.Reason = "corrected location"
				return ev
			}(),
			want: wantCorrection,
		},
		{
			name: "correction rejects zero target event id",
			cur:  baseAxisState(),
			ev: func() Event {
				ev := testEvent(t, EventCorrection, CorrectionPayload{
					TargetEventID: 0,
					LocationMode:  "in_transit",
					LoadStatus:    "full",
					TripStatus:    "none",
					TechCondition: "ok",
				})
				ev.Reason = "fix"
				return ev
			}(),
			wantErr: true,
		},
		{
			name: "correction rejects empty reason",
			cur:  baseAxisState(),
			ev: testEvent(t, EventCorrection, CorrectionPayload{
				TargetEventID: 77,
				LocationMode:  "in_transit",
				LoadStatus:    "full",
				TripStatus:    "none",
				TechCondition: "ok",
			}),
			wantErr: true,
		},
		{
			name: "correction rejects invalid axis value",
			cur:  baseAxisState(),
			ev: func() Event {
				ev := testEvent(t, EventCorrection, CorrectionPayload{
					TargetEventID: 77,
					LocationMode:  "in_transit",
					LoadStatus:    "half",
					TripStatus:    "none",
					TechCondition: "ok",
				})
				ev.Reason = "fix"
				return ev
			}(),
			wantErr: true,
		},
		{
			name:    "unknown event type rejected",
			cur:     idle,
			ev:      Event{Type: EventType("UNKNOWN"), Planned: Actual},
			wantErr: true,
		},
		{
			name:    "invalid planned or actual rejected",
			cur:     idle,
			ev:      Event{Type: EventGateOut, Planned: PlannedActual("future")},
			wantErr: true,
		},
		{
			name:    "gate in rejects malformed payload",
			cur:     idle,
			ev:      Event{Type: EventGateIn, Planned: Actual, Payload: json.RawMessage("{")},
			wantErr: true,
		},
		{
			name:    "gate in rejects missing payload",
			cur:     idle,
			ev:      testEvent(t, EventGateIn, nil),
			wantErr: true,
		},
		{
			name:    "gate in rejects wrong payload field type",
			cur:     idle,
			ev:      Event{Type: EventGateIn, Planned: Actual, Payload: json.RawMessage(`{"facility_id":"20","load_status":"full"}`)},
			wantErr: true,
		},
		{
			name:    "gate out rejects malformed payload",
			cur:     idle,
			ev:      Event{Type: EventGateOut, Planned: Actual, Payload: json.RawMessage("{")},
			wantErr: true,
		},
		{
			name: "gate out accepts null payload",
			cur:  idle,
			ev:   Event{Type: EventGateOut, Planned: Actual, Payload: json.RawMessage("null")},
			want: wantGateOut,
		},
		{
			name: "gate out accepts empty object payload",
			cur:  idle,
			ev:   Event{Type: EventGateOut, Planned: Actual, Payload: json.RawMessage("{}")},
			want: wantGateOut,
		},
		{
			name:    "gate out rejects array payload",
			cur:     idle,
			ev:      Event{Type: EventGateOut, Planned: Actual, Payload: json.RawMessage("[]")},
			wantErr: true,
		},
		{
			name:    "gate out rejects scalar payload",
			cur:     idle,
			ev:      Event{Type: EventGateOut, Planned: Actual, Payload: json.RawMessage(`"value"`)},
			wantErr: true,
		},
		{
			name:    "inventory rejects null payload",
			cur:     idle,
			ev:      Event{Type: EventInventoryConfirmed, Planned: Actual, Payload: json.RawMessage("null")},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Reduce(tc.cur, tc.ev, tc.flags)
			if tc.wantErr {
				assertTransitionError(t, err)
				if !reflect.DeepEqual(got, AxisState{}) {
					t.Errorf("state on error = %+v, want zero AxisState", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Reduce returned unexpected error: %v", err)
			}
			assertAxisState(t, got, tc.want)
		})
	}
}

func TestReduceRejectsEmptyPlannedActual(t *testing.T) {
	cur := baseAxisState()
	ev := testEvent(t, EventGateOut, nil)
	ev.Planned = ""
	got, err := Reduce(cur, ev, Flags{})
	if transition := assertTransitionError(t, err); transition.Reason != "invalid planned_or_actual" {
		t.Errorf("ErrTransition.Reason = %q, want invalid planned_or_actual", transition.Reason)
	}
	assertAxisState(t, got, AxisState{})
}

func TestReduceTripReleaseRejectsForeignTrip(t *testing.T) {
	before := baseAxisState()
	before.TripStatus = "active"
	before.TripNumber = "T-1"
	cur := baseAxisState()
	cur.TripStatus = before.TripStatus
	cur.TripNumber = before.TripNumber

	ev := testEvent(t, EventTripReleased, TripReleasedPayload{TripNumber: " T-2 "})
	ev.Reason = "completed"
	got, err := Reduce(cur, ev, Flags{})
	assertTransitionError(t, err)
	assertAxisState(t, got, AxisState{})
	assertAxisState(t, cur, before)
}

func TestReduceRepairCompletedRequiresInRepairState(t *testing.T) {
	cur := baseAxisState()
	cur.TechCondition = "in_repair"
	ev := testEvent(t, EventRepairCompleted, RepairCompletedPayload{
		RepairJobID:       5,
		ResultCondition:   "ok",
		CostMinor:         500000,
		Payer:             "operator",
		CompanyShareMinor: int64Ptr(480000),
	})
	got, err := Reduce(cur, ev, Flags{})
	if err != nil {
		t.Fatalf("Reduce returned unexpected error: %v", err)
	}
	want := cur
	want.TechCondition = "ok"
	assertAxisState(t, got, want)
}

func TestReduceRepairCompletedOKOnInRepairState(t *testing.T) {
	cur := inTransitForPurity()
	cur.TechCondition = "in_repair"
	ev := testEvent(t, EventRepairCompleted, RepairCompletedPayload{
		RepairJobID:       5,
		ResultCondition:   "ok",
		CostMinor:         0,
		Payer:             "operator",
		CompanyShareMinor: nil,
	})
	got, err := Reduce(cur, ev, Flags{})
	if err != nil {
		t.Fatalf("Reduce returned unexpected error: %v", err)
	}
	want := cur
	want.TechCondition = "ok"
	assertAxisState(t, got, want)
}

func inTransitForPurity() AxisState {
	return AxisState{
		LocationMode:   "in_transit",
		FacilityID:     nil,
		LastFacilityID: int64Ptr(10),
		LoadStatus:     "empty",
		TripStatus:     "active",
		TripNumber:     "T-5",
		TechCondition:  "ok",
	}
}

func TestReduceZeroStateTreatsTripAsNone(t *testing.T) {
	got, err := Reduce(AxisState{}, testEvent(t, EventTripAssigned, TripAssignedPayload{TripNumber: "T-1"}), Flags{})
	if err != nil {
		t.Fatalf("Reduce zero state returned unexpected error: %v", err)
	}
	if got.TripStatus != "active" || got.TripNumber != "T-1" {
		t.Errorf("trip = %q/%q, want active/T-1", got.TripStatus, got.TripNumber)
	}
}

func TestReducePureAndNoPointerAliasing(t *testing.T) {
	facility := int64(10)
	last := int64(5)
	cur := AxisState{
		LocationMode:   "at_facility",
		FacilityID:     &facility,
		LastFacilityID: &last,
		LoadStatus:     "full",
		TripStatus:     "active",
		TripNumber:     "T-1",
		TechCondition:  "ok",
	}
	copyBefore := AxisState{
		LocationMode:   cur.LocationMode,
		FacilityID:     int64Ptr(*cur.FacilityID),
		LastFacilityID: int64Ptr(*cur.LastFacilityID),
		LoadStatus:     cur.LoadStatus,
		TripStatus:     cur.TripStatus,
		TripNumber:     cur.TripNumber,
		TechCondition:  cur.TechCondition,
	}

	ev := testEvent(t, EventTripReleased, TripReleasedPayload{TripNumber: "T-1"})
	ev.Reason = "completed"
	payloadBefore := append(json.RawMessage(nil), ev.Payload...)
	got, err := Reduce(cur, ev, Flags{})
	if err != nil {
		t.Fatalf("Reduce returned unexpected error: %v", err)
	}
	if !reflect.DeepEqual(cur, copyBefore) {
		t.Errorf("input state mutated: got %+v, want %+v", cur, copyBefore)
	}
	if !bytes.Equal(ev.Payload, payloadBefore) {
		t.Errorf("event payload mutated")
	}
	if got.FacilityID == cur.FacilityID || got.LastFacilityID == cur.LastFacilityID {
		t.Errorf("result aliases input pointers")
	}
	*got.FacilityID = 99
	*got.LastFacilityID = 88
	if *cur.FacilityID != *copyBefore.FacilityID || *cur.LastFacilityID != *copyBefore.LastFacilityID {
		t.Errorf("mutating result changed input state")
	}

	leaseCur := AxisState{
		LocationMode:   "at_facility",
		FacilityID:     int64Ptr(10),
		LastFacilityID: int64Ptr(10),
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	}
	leasedEvent := testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 7})
	leasedState, err := Reduce(leaseCur, leasedEvent, Flags{})
	if err != nil {
		t.Fatalf("Reduce lease issued returned unexpected error: %v", err)
	}
	if leasedState.FacilityID == leaseCur.FacilityID || leasedState.LastFacilityID == leaseCur.LastFacilityID {
		t.Errorf("lease issued result aliases input pointers")
	}
	if leasedState.LocationMode != leaseCur.LocationMode || leasedState.LoadStatus != leaseCur.LoadStatus ||
		leasedState.TripStatus != leaseCur.TripStatus || leasedState.TripNumber != leaseCur.TripNumber ||
		leasedState.TechCondition != leaseCur.TechCondition ||
		*leasedState.FacilityID != *leaseCur.FacilityID || *leasedState.LastFacilityID != *leaseCur.LastFacilityID {
		t.Errorf("lease issued changed state: got %+v, cur %+v", leasedState, leaseCur)
	}

	first, err := Reduce(cur, testEvent(t, EventGateOut, nil), Flags{})
	if err != nil {
		t.Fatalf("Reduce gate out returned unexpected error: %v", err)
	}
	second, err := Reduce(cur, testEvent(t, EventGateOut, nil), Flags{})
	if err != nil {
		t.Fatalf("Reduce gate out second call returned unexpected error: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Errorf("reducer is not deterministic: first %+v, second %+v", first, second)
	}
	if first.LastFacilityID == cur.FacilityID {
		t.Errorf("gate out last facility aliases input facility pointer")
	}
}

func TestReduceTripReleaseRequiresReason(t *testing.T) {
	assigned := baseAxisState()
	assigned.TripStatus = "active"
	assigned.TripNumber = "T-1"
	want := baseAxisState()

	tests := []struct {
		name    string
		reason  string
		wantErr bool
	}{
		{name: "positive reason", reason: "cancelled", wantErr: false},
		{name: "missing reason", reason: "", wantErr: true},
		{name: "whitespace reason", reason: " \t\n ", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev := testEvent(t, EventTripReleased, TripReleasedPayload{TripNumber: "T-1"})
			ev.Reason = tc.reason
			got, err := Reduce(assigned, ev, Flags{})
			if tc.wantErr {
				transition := assertTransitionError(t, err)
				if transition.Reason != "trip release reason is required" {
					t.Errorf("ErrTransition.Reason = %q, want trip release reason is required", transition.Reason)
				}
				assertAxisState(t, got, AxisState{})
				return
			}
			if err != nil {
				t.Fatalf("Reduce returned unexpected error: %v", err)
			}
			assertAxisState(t, got, want)
		})
	}
}

func TestReduceGateEventsRequireActual(t *testing.T) {
	idle := baseAxisState()
	inTransit := AxisState{
		LocationMode:   "in_transit",
		FacilityID:     nil,
		LastFacilityID: int64Ptr(10),
		LoadStatus:     "empty",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	}

	plannedIn := Event{
		Type:    EventGateIn,
		Planned: Planned,
		Payload: marshalPayload(t, GateInPayload{FacilityID: 20, LoadStatus: "empty"}),
	}
	got, err := Reduce(inTransit, plannedIn, Flags{})
	if transition := assertTransitionError(t, err); transition.Reason != "gate_in requires actual" {
		t.Errorf("ErrTransition.Reason = %q, want gate_in requires actual", transition.Reason)
	}
	assertAxisState(t, got, AxisState{})

	plannedOut := Event{Type: EventGateOut, Planned: Planned}
	got, err = Reduce(idle, plannedOut, Flags{})
	if transition := assertTransitionError(t, err); transition.Reason != "gate_out requires actual" {
		t.Errorf("ErrTransition.Reason = %q, want gate_out requires actual", transition.Reason)
	}
	assertAxisState(t, got, AxisState{})

	actualIn := Event{
		Type:    EventGateIn,
		Planned: Actual,
		Payload: marshalPayload(t, GateInPayload{FacilityID: 20, LoadStatus: "empty"}),
	}
	got, err = Reduce(inTransit, actualIn, Flags{})
	if err != nil {
		t.Fatalf("actual gate_in returned unexpected error: %v", err)
	}
	wantIn := idle
	wantIn.FacilityID = int64Ptr(20)
	wantIn.LastFacilityID = int64Ptr(20)
	wantIn.LoadStatus = "empty"
	assertAxisState(t, got, wantIn)

	actualOut := Event{Type: EventGateOut, Planned: Actual}
	got, err = Reduce(idle, actualOut, Flags{})
	if err != nil {
		t.Fatalf("actual gate_out returned unexpected error: %v", err)
	}
	wantOut := idle
	wantOut.LocationMode = "in_transit"
	wantOut.FacilityID = nil
	wantOut.LastFacilityID = int64Ptr(10)
	assertAxisState(t, got, wantOut)
}

func TestReduceLeaseIssuedRejectionReasons(t *testing.T) {
	idle := baseAxisState()
	assigned := baseAxisState()
	assigned.TripStatus = "active"
	assigned.TripNumber = "T-1"
	damaged := baseAxisState()
	damaged.TechCondition = "damaged"
	inRepair := baseAxisState()
	inRepair.TechCondition = "in_repair"
	awaiting := baseAxisState()
	awaiting.TechCondition = "awaiting_survey"

	tests := []struct {
		name   string
		cur    AxisState
		flags  Flags
		reason string
	}{
		{name: "active lease", cur: idle, flags: Flags{HasActiveLease: true}, reason: "lease is already active"},
		{name: "active repair flag", cur: idle, flags: Flags{HasActiveRepair: true}, reason: "lease forbidden during active repair"},
		{name: "awaiting survey flag", cur: idle, flags: Flags{AwaitingSurvey: true}, reason: "lease forbidden while awaiting survey"},
		{name: "damaged tech", cur: damaged, reason: "lease forbidden by tech condition"},
		{name: "in_repair tech", cur: inRepair, reason: "lease forbidden by tech condition"},
		{name: "awaiting_survey tech", cur: awaiting, reason: "lease forbidden by tech condition"},
		{name: "active trip", cur: assigned, reason: "lease forbidden during active trip"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev := testEvent(t, EventLeaseIssued, LeaseIssuedPayload{LeaseID: 7})
			got, err := Reduce(tc.cur, ev, tc.flags)
			transition := assertTransitionError(t, err)
			if transition.Reason != tc.reason {
				t.Errorf("ErrTransition.Reason = %q, want %q", transition.Reason, tc.reason)
			}
			assertAxisState(t, got, AxisState{})
		})
	}
}

func TestReduceLeaseReturnedRequiresActiveLease(t *testing.T) {
	cur := AxisState{
		LocationMode:   "in_transit",
		FacilityID:     nil,
		LastFacilityID: int64Ptr(10),
		LoadStatus:     "full",
		TripStatus:     "active",
		TripNumber:     "T-1",
		TechCondition:  "ok",
	}
	ev := testEvent(t, EventLeaseReturned, LeaseReturnedPayload{LeaseID: 3, FacilityID: 20, LoadStatus: "empty"})
	got, err := Reduce(cur, ev, Flags{})
	transition := assertTransitionError(t, err)
	if transition.Reason != "lease is not active" {
		t.Errorf("ErrTransition.Reason = %q, want lease is not active", transition.Reason)
	}
	assertAxisState(t, got, AxisState{})

	got, err = Reduce(cur, ev, Flags{HasActiveLease: true})
	if err != nil {
		t.Fatalf("lease returned with active lease returned unexpected error: %v", err)
	}
	want := cur
	want.LocationMode = "at_facility"
	want.FacilityID = int64Ptr(20)
	want.LastFacilityID = int64Ptr(20)
	want.LoadStatus = "empty"
	want.TechCondition = "awaiting_survey"
	assertAxisState(t, got, want)
}

func TestReducePlannedActualMatrix(t *testing.T) {
	assignedState := func() AxisState {
		cur := baseAxisState()
		cur.TripStatus = "active"
		cur.TripNumber = "T-1"
		return cur
	}
	withTech := func(condition string) AxisState {
		cur := baseAxisState()
		cur.TechCondition = condition
		return cur
	}

	matrix := []struct {
		eventType EventType
		allowed   []PlannedActual
		setup     func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event)
	}{
		{
			eventType: EventGateIn,
			allowed:   []PlannedActual{Actual},
			setup: func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event) {
				return baseAxisState(), Flags{}, Event{
					Type:    EventGateIn,
					Planned: planned,
					Payload: marshalPayload(t, GateInPayload{FacilityID: 20, LoadStatus: "empty"}),
				}
			},
		},
		{
			eventType: EventGateOut,
			allowed:   []PlannedActual{Actual},
			setup: func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event) {
				return baseAxisState(), Flags{}, Event{Type: EventGateOut, Planned: planned}
			},
		},
		{
			eventType: EventTripAssigned,
			allowed:   []PlannedActual{Planned},
			setup: func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event) {
				return baseAxisState(), Flags{}, Event{
					Type:    EventTripAssigned,
					Planned: planned,
					Payload: marshalPayload(t, TripAssignedPayload{TripNumber: "T-1"}),
				}
			},
		},
		{
			eventType: EventTripReleased,
			allowed:   []PlannedActual{Planned, Actual},
			setup: func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event) {
				return assignedState(), Flags{}, Event{
					Type:    EventTripReleased,
					Planned: planned,
					Reason:  "completed",
					Payload: marshalPayload(t, TripReleasedPayload{TripNumber: "T-1"}),
				}
			},
		},
		{
			eventType: EventLeaseIssued,
			allowed:   []PlannedActual{Actual},
			setup: func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event) {
				return baseAxisState(), Flags{}, Event{
					Type:    EventLeaseIssued,
					Planned: planned,
					Payload: marshalPayload(t, LeaseIssuedPayload{LeaseID: 7}),
				}
			},
		},
		{
			eventType: EventLeaseReturned,
			allowed:   []PlannedActual{Actual},
			setup: func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event) {
				return baseAxisState(), Flags{HasActiveLease: true}, Event{
					Type:    EventLeaseReturned,
					Planned: planned,
					Payload: marshalPayload(t, LeaseReturnedPayload{LeaseID: 3, FacilityID: 20, LoadStatus: "empty"}),
				}
			},
		},
		{
			eventType: EventSurveyCompleted,
			allowed:   []PlannedActual{Actual},
			setup: func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event) {
				return withTech("awaiting_survey"), Flags{}, Event{
					Type:    EventSurveyCompleted,
					Planned: planned,
					Payload: marshalPayload(t, SurveyCompletedPayload{SurveyID: 1, Verdict: "wear"}),
				}
			},
		},
		{
			eventType: EventRepairDispatched,
			allowed:   []PlannedActual{Actual},
			setup: func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event) {
				return withTech("damaged"), Flags{}, Event{
					Type:    EventRepairDispatched,
					Planned: planned,
					Payload: marshalPayload(t, RepairDispatchedPayload{RepairJobID: 5, ContractorFacilityID: 99}),
				}
			},
		},
		{
			eventType: EventRepairCompleted,
			allowed:   []PlannedActual{Actual},
			setup: func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event) {
				return withTech("in_repair"), Flags{}, Event{
					Type:    EventRepairCompleted,
					Planned: planned,
					Payload: marshalPayload(t, RepairCompletedPayload{RepairJobID: 5, ResultCondition: "ok", CostMinor: 0, Payer: "operator"}),
				}
			},
		},
		{
			eventType: EventInventoryConfirmed,
			allowed:   []PlannedActual{Actual},
			setup: func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event) {
				return baseAxisState(), Flags{}, Event{
					Type:    EventInventoryConfirmed,
					Planned: planned,
					Payload: marshalPayload(t, InventoryConfirmedPayload{
						LocationMode:   "at_facility",
						FacilityID:     int64Ptr(30),
						LastFacilityID: int64Ptr(30),
						LoadStatus:     "full",
						TripStatus:     "none",
						TripNumber:     "",
						TechCondition:  "ok",
					}),
				}
			},
		},
		{
			eventType: EventCorrection,
			allowed:   []PlannedActual{Actual},
			setup: func(t *testing.T, planned PlannedActual) (AxisState, Flags, Event) {
				return baseAxisState(), Flags{}, Event{
					Type:    EventCorrection,
					Planned: planned,
					Reason:  "fix axes",
					Payload: marshalPayload(t, CorrectionPayload{
						TargetEventID:  77,
						LocationMode:   "at_facility",
						FacilityID:     int64Ptr(40),
						LastFacilityID: int64Ptr(40),
						LoadStatus:     "full",
						TripStatus:     "none",
						TripNumber:     "",
						TechCondition:  "ok",
					}),
				}
			},
		},
	}

	if len(matrix) != 11 {
		t.Fatalf("matrix covers %d event types, want 11", len(matrix))
	}
	candidates := []struct {
		value PlannedActual
		label string
	}{
		{Planned, "planned"},
		{Actual, "actual"},
		{PlannedActual(""), "empty"},
		{PlannedActual("future"), "future"},
	}
	for _, tc := range matrix {
		allowedSet := make(map[PlannedActual]bool, len(tc.allowed))
		for _, value := range tc.allowed {
			allowedSet[value] = true
		}
		for _, candidate := range candidates {
			t.Run(fmt.Sprintf("%s/%s", tc.eventType, candidate.label), func(t *testing.T) {
				cur, flags, ev := tc.setup(t, candidate.value)
				got, err := Reduce(cur, ev, flags)
				if allowedSet[candidate.value] {
					if err != nil {
						t.Fatalf("Reduce with allowed %s returned unexpected error: %v", candidate.label, err)
					}
					return
				}
				transition := assertTransitionError(t, err)
				assertAxisState(t, got, AxisState{})
				if candidate.value != Planned && candidate.value != Actual {
					if transition.Reason != "invalid planned_or_actual" {
						t.Errorf("ErrTransition.Reason = %q, want invalid planned_or_actual", transition.Reason)
					}
					return
				}
				wantReason := strings.ToLower(string(tc.eventType)) + " requires " + string(tc.allowed[0])
				if transition.Reason != wantReason {
					t.Errorf("ErrTransition.Reason = %q, want %q", transition.Reason, wantReason)
				}
			})
		}
	}
}
