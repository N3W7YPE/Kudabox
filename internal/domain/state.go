package domain

import (
	"bytes"
	"encoding/json"
	"strings"
)

const (
	locationUnknown    = "unknown"
	locationAtFacility = "at_facility"
	locationInTransit  = "in_transit"

	loadUnknown = "unknown"
	loadFull    = "full"
	loadEmpty   = "empty"

	tripNone   = "none"
	tripActive = "active"

	techUnknown        = "unknown"
	techOK             = "ok"
	techDamaged        = "damaged"
	techAwaitingSurvey = "awaiting_survey"
	techInRepair       = "in_repair"
)

// AxisState хранит четыре независимые оси состояния контейнера.
//
// Пустые строковые значения трактуются как значения по умолчанию: location
// unknown, load unknown, trip none и tech unknown. Это соответствует
// начальному состоянию импортированного, но не подтвержденного контейнера.
type AxisState struct {
	LocationMode   string
	FacilityID     *int64
	LastFacilityID *int64
	LoadStatus     string
	TripStatus     string
	TripNumber     string
	TechCondition  string
}

// Flags хранит производные признаки активных операций для reducer и классификации.
type Flags struct {
	HasActiveLease  bool
	HasActiveRepair bool
	AwaitingSurvey  bool
}

// ErrTransition сообщает о недопустимом событии, payload или переходе состояния.
type ErrTransition struct {
	// Reason - внутренняя причина отказа на английском языке.
	Reason string
}

// Error возвращает описание ошибки перехода.
func (e ErrTransition) Error() string {
	if e.Reason == "" {
		return "invalid transition"
	}
	return "invalid transition: " + e.Reason
}

// Reduce применяет событие к осям состояния и возвращает новое состояние.
//
// Функция чистая и детерминированная: она не изменяет cur, указатели в cur и
// event.Payload и не сохраняет ссылки на входные указатели. Все ошибки
// перехода, неизвестный тип события и некорректный payload возвращаются как
// ErrTransition; при ошибке возвращается нулевой AxisState.
//
// Матрица planned_or_actual по типам событий:
//   - GATE_IN, GATE_OUT: только actual;
//   - TRIP_ASSIGNED: только planned;
//   - TRIP_RELEASED: planned или actual;
//   - LEASE_ISSUED, LEASE_RETURNED, SURVEY_COMPLETED, REPAIR_DISPATCHED,
//     REPAIR_COMPLETED, INVENTORY_CONFIRMED, CORRECTION: только actual.
//
// Иные комбинации, включая пустое значение, отклоняются ErrTransition.
//
// Флаги flags и состояние cur описывают состояние до применения команды.
// Reducer проверяет предкомандные flags и отклоняет невозможные состояния
// (например, возврат или выдачу аренды при несовместимых флагах/осях).
//
// Контракт передачи в T5/T10 (код T5/T10 в этом PR не меняется): T5 сохраняет
// Event.Reason и передаёт предкомандные flags; для LEASE_RETURNED требуется
// HasActiveLease=true до закрытия аренды в той же команде. T10/gateway
// обеспечивают точное совпадение активной аренды по lease_id и атомарность
// транзакции «аренда + событие + начисление»; T10 не должен учитывать строку
// аренды, создаваемую этой же командой, при вычислении предкомандных flags.
// Replay/rebuild обязан проходить через тот же Reduce с теми же предкомандными
// flags и проверками.
func Reduce(cur AxisState, ev Event, flags Flags) (AxisState, error) {
	if ev.Planned != Planned && ev.Planned != Actual {
		return AxisState{}, ErrTransition{Reason: "invalid planned_or_actual"}
	}
	if err := validatePlannedActual(ev.Type, ev.Planned); err != nil {
		return AxisState{}, err
	}
	switch ev.Type {
	case EventGateIn:
		return reduceGateIn(cur, ev, flags)
	case EventGateOut:
		return reduceGateOut(cur, ev)
	case EventTripAssigned:
		return reduceTripAssigned(cur, ev, flags)
	case EventTripReleased:
		return reduceTripReleased(cur, ev)
	case EventLeaseIssued:
		return reduceLeaseIssued(cur, ev, flags)
	case EventLeaseReturned:
		return reduceLeaseReturned(cur, ev, flags)
	case EventSurveyCompleted:
		return reduceSurveyCompleted(cur, ev)
	case EventRepairDispatched:
		return reduceRepairDispatched(cur, ev, flags)
	case EventRepairCompleted:
		return reduceRepairCompleted(cur, ev)
	case EventInventoryConfirmed:
		return reduceInventoryConfirmed(ev)
	case EventCorrection:
		return reduceCorrection(ev)
	default:
		return AxisState{}, ErrTransition{Reason: "unknown event type"}
	}
}

func validatePlannedActual(eventType EventType, planned PlannedActual) error {
	switch eventType {
	case EventTripAssigned:
		if planned != Planned {
			return ErrTransition{Reason: "trip_assigned requires planned"}
		}
	case EventTripReleased:
		// TRIP_RELEASED допускает и planned, и actual.
	case EventGateIn, EventGateOut, EventLeaseIssued, EventLeaseReturned,
		EventSurveyCompleted, EventRepairDispatched, EventRepairCompleted,
		EventInventoryConfirmed, EventCorrection:
		if planned != Actual {
			return ErrTransition{Reason: strings.ToLower(string(eventType)) + " requires actual"}
		}
	}
	return nil
}

func reduceGateIn(cur AxisState, ev Event, flags Flags) (AxisState, error) {
	var payload GateInPayload
	if err := decodeEventPayload(ev.Payload, &payload); err != nil {
		return AxisState{}, err
	}
	if payload.FacilityID <= 0 {
		return AxisState{}, ErrTransition{Reason: "facility_id must be positive"}
	}
	if !isValidLoadStatus(payload.LoadStatus) {
		return AxisState{}, ErrTransition{Reason: "invalid load_status"}
	}
	next := cloneAxisState(cur)
	next.LocationMode = locationAtFacility
	next.FacilityID = newInt64Ptr(payload.FacilityID)
	next.LastFacilityID = newInt64Ptr(payload.FacilityID)
	if !flags.HasActiveLease {
		next.LoadStatus = payload.LoadStatus
	}
	return next, nil
}

func reduceGateOut(cur AxisState, ev Event) (AxisState, error) {
	if err := validateOptionalObjectPayload(ev.Payload); err != nil {
		return AxisState{}, err
	}
	next := cloneAxisState(cur)
	next.LocationMode = locationInTransit
	if cur.FacilityID != nil {
		next.LastFacilityID = newInt64Ptr(*cur.FacilityID)
	} else {
		next.LastFacilityID = cloneInt64Ptr(cur.LastFacilityID)
	}
	next.FacilityID = nil
	return next, nil
}

func reduceTripAssigned(cur AxisState, ev Event, flags Flags) (AxisState, error) {
	var payload TripAssignedPayload
	if err := decodeEventPayload(ev.Payload, &payload); err != nil {
		return AxisState{}, err
	}
	if strings.TrimSpace(payload.TripNumber) == "" {
		return AxisState{}, ErrTransition{Reason: "trip_number is required"}
	}
	if flags.HasActiveLease {
		return AxisState{}, ErrTransition{Reason: "trip assignment forbidden during active lease"}
	}
	if flags.HasActiveRepair {
		return AxisState{}, ErrTransition{Reason: "trip assignment forbidden during active repair"}
	}
	if flags.AwaitingSurvey {
		return AxisState{}, ErrTransition{Reason: "trip assignment forbidden while awaiting survey"}
	}
	tech := effectiveTechCondition(cur.TechCondition)
	switch tech {
	case techUnknown, techOK:
	case techDamaged, techInRepair, techAwaitingSurvey:
		return AxisState{}, ErrTransition{Reason: "trip assignment forbidden by tech condition"}
	default:
		return AxisState{}, ErrTransition{Reason: "invalid current tech condition"}
	}
	tripStatus := effectiveTripStatus(cur.TripStatus)
	if tripStatus != tripNone {
		if tripStatus == tripActive {
			return AxisState{}, ErrTransition{Reason: "trip is already active"}
		}
		return AxisState{}, ErrTransition{Reason: "invalid current trip status"}
	}
	next := cloneAxisState(cur)
	next.TripStatus = tripActive
	next.TripNumber = payload.TripNumber
	return next, nil
}

// reduceTripReleased снимает активное назначение на перевозку.
//
// Причина снятия (ev.Reason) обязательна и не может быть пустой или состоять
// из пробелов. Контракт интеграции: T5 сохраняет причину в Event.Reason, T8
// требует непустую причину в строке TRIP_RELEASED, T9-формы обязаны требовать
// непустую причину перед отправкой события.
func reduceTripReleased(cur AxisState, ev Event) (AxisState, error) {
	var payload TripReleasedPayload
	if err := decodeEventPayload(ev.Payload, &payload); err != nil {
		return AxisState{}, err
	}
	if strings.TrimSpace(ev.Reason) == "" {
		return AxisState{}, ErrTransition{Reason: "trip release reason is required"}
	}
	tripNumber := strings.TrimSpace(payload.TripNumber)
	if tripNumber == "" {
		return AxisState{}, ErrTransition{Reason: "trip_number is required"}
	}
	if effectiveTripStatus(cur.TripStatus) != tripActive {
		return AxisState{}, ErrTransition{Reason: "trip is not active"}
	}
	if tripNumber != strings.TrimSpace(cur.TripNumber) {
		return AxisState{}, ErrTransition{Reason: "trip_number does not match active trip"}
	}
	next := cloneAxisState(cur)
	next.TripStatus = tripNone
	next.TripNumber = ""
	return next, nil
}

// reduceLeaseIssued проверяет выдачу аренды по предкомандным флагам и осям.
//
// Оси состояния аренда не меняет. Точное сопоставление активной аренды по
// lease_id и атомарность транзакции «аренда + событие» относятся к
// gateway/T10; reducer и replay отклоняют невозможные предкомандные состояния.
// T10 не должен учитывать строку аренды, создаваемую этой же командой, при
// вычислении предкомандных flags; T5 передаёт предкомандные flags.
func reduceLeaseIssued(cur AxisState, ev Event, flags Flags) (AxisState, error) {
	var payload LeaseIssuedPayload
	if err := decodeEventPayload(ev.Payload, &payload); err != nil {
		return AxisState{}, err
	}
	if payload.LeaseID <= 0 {
		return AxisState{}, ErrTransition{Reason: "lease_id must be positive"}
	}
	if err := validateLeaseTerms(payload.Terms); err != nil {
		return AxisState{}, err
	}
	if flags.HasActiveLease {
		return AxisState{}, ErrTransition{Reason: "lease is already active"}
	}
	if flags.HasActiveRepair {
		return AxisState{}, ErrTransition{Reason: "lease forbidden during active repair"}
	}
	if flags.AwaitingSurvey {
		return AxisState{}, ErrTransition{Reason: "lease forbidden while awaiting survey"}
	}
	tech := effectiveTechCondition(cur.TechCondition)
	switch tech {
	case techUnknown, techOK:
	case techDamaged, techInRepair, techAwaitingSurvey:
		return AxisState{}, ErrTransition{Reason: "lease forbidden by tech condition"}
	default:
		return AxisState{}, ErrTransition{Reason: "invalid current tech condition"}
	}
	tripStatus := effectiveTripStatus(cur.TripStatus)
	if tripStatus != tripNone {
		if tripStatus == tripActive {
			return AxisState{}, ErrTransition{Reason: "lease forbidden during active trip"}
		}
		return AxisState{}, ErrTransition{Reason: "invalid current trip status"}
	}
	return cloneAxisState(cur), nil
}

// reduceLeaseReturned закрывает аренду и переводит контейнер в awaiting_survey.
//
// Возврат допустим только при активной предкомандной аренде (flags.HasActiveLease).
// Точное сопоставление активной аренды по lease_id и атомарность транзакции
// «аренда + событие + начисление» относятся к gateway/T10; reducer и replay
// отклоняют невозможные предкомандные состояния. T10 не должен учитывать
// строку аренды, создаваемую этой же командой, при вычислении предкомандных
// flags; T5 передаёт предкомандные flags.
func reduceLeaseReturned(cur AxisState, ev Event, flags Flags) (AxisState, error) {
	var payload LeaseReturnedPayload
	if err := decodeEventPayload(ev.Payload, &payload); err != nil {
		return AxisState{}, err
	}
	if payload.LeaseID <= 0 {
		return AxisState{}, ErrTransition{Reason: "lease_id must be positive"}
	}
	if payload.FacilityID <= 0 {
		return AxisState{}, ErrTransition{Reason: "facility_id must be positive"}
	}
	if !isValidLoadStatus(payload.LoadStatus) {
		return AxisState{}, ErrTransition{Reason: "invalid load_status"}
	}
	if !flags.HasActiveLease {
		return AxisState{}, ErrTransition{Reason: "lease is not active"}
	}
	next := cloneAxisState(cur)
	next.LocationMode = locationAtFacility
	next.FacilityID = newInt64Ptr(payload.FacilityID)
	next.LastFacilityID = newInt64Ptr(payload.FacilityID)
	next.LoadStatus = payload.LoadStatus
	next.TechCondition = techAwaitingSurvey
	return next, nil
}

func reduceSurveyCompleted(cur AxisState, ev Event) (AxisState, error) {
	var payload SurveyCompletedPayload
	if err := decodeEventPayload(ev.Payload, &payload); err != nil {
		return AxisState{}, err
	}
	if payload.SurveyID <= 0 {
		return AxisState{}, ErrTransition{Reason: "survey_id must be positive"}
	}
	if effectiveTechCondition(cur.TechCondition) != techAwaitingSurvey {
		return AxisState{}, ErrTransition{Reason: "survey requires awaiting_survey condition"}
	}
	var nextCondition string
	switch payload.Verdict {
	case "wear":
		nextCondition = techOK
	case "damage", "bad_repair":
		nextCondition = techDamaged
	default:
		return AxisState{}, ErrTransition{Reason: "invalid survey verdict"}
	}
	next := cloneAxisState(cur)
	next.TechCondition = nextCondition
	return next, nil
}

func reduceRepairDispatched(cur AxisState, ev Event, flags Flags) (AxisState, error) {
	var payload RepairDispatchedPayload
	if err := decodeEventPayload(ev.Payload, &payload); err != nil {
		return AxisState{}, err
	}
	if payload.RepairJobID <= 0 {
		return AxisState{}, ErrTransition{Reason: "repair_job_id must be positive"}
	}
	if payload.ContractorFacilityID <= 0 {
		return AxisState{}, ErrTransition{Reason: "contractor_facility_id must be positive"}
	}
	if flags.HasActiveRepair {
		return AxisState{}, ErrTransition{Reason: "active repair already exists"}
	}
	if effectiveTechCondition(cur.TechCondition) != techDamaged {
		return AxisState{}, ErrTransition{Reason: "repair dispatch requires damaged condition"}
	}
	next := cloneAxisState(cur)
	next.TechCondition = techInRepair
	return next, nil
}

func reduceRepairCompleted(cur AxisState, ev Event) (AxisState, error) {
	var payload RepairCompletedPayload
	if err := decodeEventPayload(ev.Payload, &payload); err != nil {
		return AxisState{}, err
	}
	if payload.RepairJobID <= 0 {
		return AxisState{}, ErrTransition{Reason: "repair_job_id must be positive"}
	}
	if strings.TrimSpace(payload.Payer) == "" {
		return AxisState{}, ErrTransition{Reason: "payer is required"}
	}
	if payload.CostMinor < 0 {
		return AxisState{}, ErrTransition{Reason: "cost_minor must be non-negative"}
	}
	if payload.CompanyShareMinor != nil {
		if *payload.CompanyShareMinor < 0 || *payload.CompanyShareMinor > payload.CostMinor {
			return AxisState{}, ErrTransition{Reason: "company_share_minor must be between 0 and cost_minor"}
		}
	}
	var result string
	switch payload.ResultCondition {
	case techOK:
		result = techOK
	case techDamaged:
		result = techDamaged
	default:
		return AxisState{}, ErrTransition{Reason: "invalid result_condition"}
	}
	if effectiveTechCondition(cur.TechCondition) != techInRepair {
		return AxisState{}, ErrTransition{Reason: "repair completion requires in_repair condition"}
	}
	next := cloneAxisState(cur)
	next.TechCondition = result
	return next, nil
}

func reduceInventoryConfirmed(ev Event) (AxisState, error) {
	var payload InventoryConfirmedPayload
	if err := decodeEventPayload(ev.Payload, &payload); err != nil {
		return AxisState{}, err
	}
	return stateFromAxisPayload(payload.LocationMode, payload.FacilityID, payload.LastFacilityID, payload.LoadStatus, payload.TripStatus, payload.TripNumber, payload.TechCondition)
}

func reduceCorrection(ev Event) (AxisState, error) {
	var payload CorrectionPayload
	if err := decodeEventPayload(ev.Payload, &payload); err != nil {
		return AxisState{}, err
	}
	if payload.TargetEventID <= 0 {
		return AxisState{}, ErrTransition{Reason: "target_event_id must be positive"}
	}
	if strings.TrimSpace(ev.Reason) == "" {
		return AxisState{}, ErrTransition{Reason: "correction reason is required"}
	}
	return stateFromAxisPayload(payload.LocationMode, payload.FacilityID, payload.LastFacilityID, payload.LoadStatus, payload.TripStatus, payload.TripNumber, payload.TechCondition)
}

func stateFromAxisPayload(locationMode string, facilityID, lastFacilityID *int64, loadStatus, tripStatus, tripNumber, techCondition string) (AxisState, error) {
	if !isValidLocationMode(locationMode) {
		return AxisState{}, ErrTransition{Reason: "invalid location_mode"}
	}
	if !isValidLoadStatus(loadStatus) {
		return AxisState{}, ErrTransition{Reason: "invalid load_status"}
	}
	if !isValidTripStatus(tripStatus) {
		return AxisState{}, ErrTransition{Reason: "invalid trip_status"}
	}
	if !isValidTechCondition(techCondition) {
		return AxisState{}, ErrTransition{Reason: "invalid tech_condition"}
	}
	if locationMode == locationAtFacility {
		if facilityID == nil || *facilityID <= 0 {
			return AxisState{}, ErrTransition{Reason: "at_facility requires positive facility_id"}
		}
	} else if facilityID != nil {
		return AxisState{}, ErrTransition{Reason: "facility_id must be empty unless location_mode is at_facility"}
	}
	if lastFacilityID != nil && *lastFacilityID <= 0 {
		return AxisState{}, ErrTransition{Reason: "last_facility_id must be positive"}
	}
	if tripStatus == tripActive && strings.TrimSpace(tripNumber) == "" {
		return AxisState{}, ErrTransition{Reason: "active trip requires trip_number"}
	}
	next := AxisState{
		LocationMode:  locationMode,
		LoadStatus:    loadStatus,
		TripStatus:    tripNone,
		TechCondition: techCondition,
	}
	if locationMode == locationAtFacility {
		next.FacilityID = newInt64Ptr(*facilityID)
	}
	switch {
	case lastFacilityID != nil:
		next.LastFacilityID = newInt64Ptr(*lastFacilityID)
	case locationMode == locationAtFacility:
		next.LastFacilityID = newInt64Ptr(*facilityID)
	default:
		next.LastFacilityID = nil
	}
	if tripStatus == tripActive {
		next.TripStatus = tripActive
		next.TripNumber = tripNumber
	}
	return next, nil
}

func decodeEventPayload(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ErrTransition{Reason: "missing payload"}
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return ErrTransition{Reason: "malformed payload"}
	}
	return nil
}

func validateOptionalObjectPayload(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return ErrTransition{Reason: "malformed payload"}
	}
	return nil
}

func validateLeaseTerms(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] != '{' {
		return ErrTransition{Reason: "terms must be a JSON object"}
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return ErrTransition{Reason: "malformed terms"}
	}
	return nil
}

func newInt64Ptr(v int64) *int64 {
	return &v
}

func cloneInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	return newInt64Ptr(*v)
}

func cloneAxisState(cur AxisState) AxisState {
	return AxisState{
		LocationMode:   cur.LocationMode,
		FacilityID:     cloneInt64Ptr(cur.FacilityID),
		LastFacilityID: cloneInt64Ptr(cur.LastFacilityID),
		LoadStatus:     cur.LoadStatus,
		TripStatus:     cur.TripStatus,
		TripNumber:     cur.TripNumber,
		TechCondition:  cur.TechCondition,
	}
}

func isValidLocationMode(value string) bool {
	return value == locationUnknown || value == locationAtFacility || value == locationInTransit
}

func isValidLoadStatus(value string) bool {
	return value == loadUnknown || value == loadFull || value == loadEmpty
}

func isValidTripStatus(value string) bool {
	return value == tripNone || value == tripActive
}

func isValidTechCondition(value string) bool {
	return value == techUnknown || value == techOK || value == techDamaged || value == techAwaitingSurvey || value == techInRepair
}

func effectiveLocationMode(value string) string {
	if value == "" {
		return locationUnknown
	}
	return value
}

func effectiveLoadStatus(value string) string {
	if value == "" {
		return loadUnknown
	}
	return value
}

func effectiveTripStatus(value string) string {
	if value == "" {
		return tripNone
	}
	return value
}

func effectiveTechCondition(value string) string {
	if value == "" {
		return techUnknown
	}
	return value
}
