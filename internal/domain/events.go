package domain

import (
	"encoding/json"
	"time"
)

// EventType задает тип события журнала контейнера.
type EventType string

// Типы событий журнала, согласованные с domain-model.md и схемой БД.
const (
	EventGateIn             EventType = "GATE_IN"
	EventGateOut            EventType = "GATE_OUT"
	EventTripAssigned       EventType = "TRIP_ASSIGNED"
	EventTripReleased       EventType = "TRIP_RELEASED"
	EventLeaseIssued        EventType = "LEASE_ISSUED"
	EventLeaseReturned      EventType = "LEASE_RETURNED"
	EventSurveyCompleted    EventType = "SURVEY_COMPLETED"
	EventRepairDispatched   EventType = "REPAIR_DISPATCHED"
	EventRepairCompleted    EventType = "REPAIR_COMPLETED"
	EventInventoryConfirmed EventType = "INVENTORY_CONFIRMED"
	EventCorrection         EventType = "CORRECTION"
)

// PlannedActual задает вид записи события: плановый или фактический.
type PlannedActual string

// Допустимые значения PlannedActual.
const (
	Planned PlannedActual = "planned"
	Actual  PlannedActual = "actual"
)

// Event описывает запись журнала, передаваемую в чистый reducer.
type Event struct {
	Type     EventType
	Planned  PlannedActual
	FactDate time.Time
	DateOnly bool
	Reason   string
	Payload  json.RawMessage
}

// GateInPayload содержит typed payload события GATE_IN.
type GateInPayload struct {
	FacilityID int64  `json:"facility_id"`
	LoadStatus string `json:"load_status"`
}

// TripAssignedPayload содержит typed payload события TRIP_ASSIGNED.
type TripAssignedPayload struct {
	TripNumber string `json:"trip_number"`
}

// TripReleasedPayload содержит typed payload события TRIP_RELEASED.
type TripReleasedPayload struct {
	TripNumber string `json:"trip_number"`
}

// LeaseIssuedPayload содержит typed payload события LEASE_ISSUED.
//
// Terms - необязательный JSON-объект со снапшотом условий аренды; его
// формирует T10, а reducer проверяет только форму объекта.
type LeaseIssuedPayload struct {
	LeaseID int64           `json:"lease_id"`
	Terms   json.RawMessage `json:"terms,omitempty"`
}

// LeaseReturnedPayload содержит typed payload события LEASE_RETURNED.
type LeaseReturnedPayload struct {
	LeaseID    int64  `json:"lease_id"`
	FacilityID int64  `json:"facility_id"`
	LoadStatus string `json:"load_status"`
}

// SurveyCompletedPayload содержит typed payload события SURVEY_COMPLETED.
type SurveyCompletedPayload struct {
	SurveyID int64  `json:"survey_id"`
	Verdict  string `json:"verdict"`
}

// RepairDispatchedPayload содержит typed payload события REPAIR_DISPATCHED.
type RepairDispatchedPayload struct {
	RepairJobID          int64 `json:"repair_job_id"`
	ContractorFacilityID int64 `json:"contractor_facility_id"`
}

// RepairCompletedPayload содержит typed payload события REPAIR_COMPLETED.
type RepairCompletedPayload struct {
	RepairJobID       int64  `json:"repair_job_id"`
	ResultCondition   string `json:"result_condition"`
	CostMinor         int64  `json:"cost_minor"`
	Payer             string `json:"payer"`
	CompanyShareMinor *int64 `json:"company_share_minor"`
}

// InventoryConfirmedPayload содержит typed payload события INVENTORY_CONFIRMED.
type InventoryConfirmedPayload struct {
	LocationMode   string `json:"location_mode"`
	FacilityID     *int64 `json:"facility_id"`
	LastFacilityID *int64 `json:"last_facility_id"`
	LoadStatus     string `json:"load_status"`
	TripStatus     string `json:"trip_status"`
	TripNumber     string `json:"trip_number"`
	TechCondition  string `json:"tech_condition"`
}

// CorrectionPayload содержит typed payload события CORRECTION.
type CorrectionPayload struct {
	TargetEventID  int64  `json:"target_event_id"`
	LocationMode   string `json:"location_mode"`
	FacilityID     *int64 `json:"facility_id"`
	LastFacilityID *int64 `json:"last_facility_id"`
	LoadStatus     string `json:"load_status"`
	TripStatus     string `json:"trip_status"`
	TripNumber     string `json:"trip_number"`
	TechCondition  string `json:"tech_condition"`
}
