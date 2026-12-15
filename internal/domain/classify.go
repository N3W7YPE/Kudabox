package domain

import "strings"

// Bucket задает корзину сводки по парку.
type Bucket string

// Корзины сводки в порядке приоритета.
const (
	BucketOnReview    Bucket = "on_review"
	BucketInRepair    Bucket = "in_repair"
	BucketInUse       Bucket = "in_use"
	BucketIdle        Bucket = "idle"
	BucketUnavailable Bucket = "unavailable"
)

// Classify возвращает корзину контейнера по состоянию, флагам, признаку
// неразрешённого ревью и принадлежности текущей площадки оператору.
//
// Приоритет корзин: on_review > in_repair > in_use > idle > unavailable.
// on_review - только неразрешённое pending-ревью (hasPendingReview=true),
// конфликт осей, противоречивые или невалидные значения осей (например,
// at_facility без facility_id, активный рейс без trip_number или недопустимый
// enum). Вызывающая сторона передаёт hasPendingReview=true только для
// неразрешённого pending-ревью; accepted/rejected-ревью уже решены и не
// удерживают контейнер в on_review.
//
// Неизвестное, но согласованное и неполное состояние (unknown
// location/load/condition) не является конфликтом: оно проходит по приоритету
// и при отсутствии in_repair/in_use становится unavailable. Корзина idle
// требует известной гружёности (full или empty), ok, at_facility с валидным
// facility_id на площадке оператора и отсутствия активных операций.
// onOperatorSite определяет только доступность корзины idle и должен
// вычисляться по тому же снапшоту facilities, что и состояние, в T9/T12.
func Classify(state AxisState, flags Flags, hasPendingReview, onOperatorSite bool) Bucket {
	location := effectiveLocationMode(state.LocationMode)
	load := effectiveLoadStatus(state.LoadStatus)
	trip := effectiveTripStatus(state.TripStatus)
	tech := effectiveTechCondition(state.TechCondition)

	if hasPendingReview || hasAxisConflict(state, location, load, trip, tech) {
		return BucketOnReview
	}
	if flags.HasActiveRepair || tech == techInRepair {
		return BucketInRepair
	}
	if trip == tripActive || location == locationInTransit || flags.HasActiveLease {
		return BucketInUse
	}
	if onOperatorSite &&
		(load == loadFull || load == loadEmpty) &&
		tech == techOK &&
		location == locationAtFacility &&
		state.FacilityID != nil &&
		*state.FacilityID > 0 &&
		trip == tripNone &&
		!flags.HasActiveLease &&
		!flags.HasActiveRepair &&
		!flags.AwaitingSurvey {
		return BucketIdle
	}
	return BucketUnavailable
}

func hasAxisConflict(state AxisState, location, load, trip, tech string) bool {
	if !isValidLocationMode(location) || !isValidLoadStatus(load) ||
		!isValidTripStatus(trip) || !isValidTechCondition(tech) {
		return true
	}
	if location == locationAtFacility {
		if state.FacilityID == nil || *state.FacilityID <= 0 {
			return true
		}
	} else if state.FacilityID != nil {
		return true
	}
	if state.LastFacilityID != nil && *state.LastFacilityID <= 0 {
		return true
	}
	tripNumber := strings.TrimSpace(state.TripNumber)
	if trip == tripActive && tripNumber == "" {
		return true
	}
	if trip == tripNone && tripNumber != "" {
		return true
	}
	return false
}
