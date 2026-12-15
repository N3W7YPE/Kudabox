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

// Classify возвращает корзину контейнера по состоянию, флагам и признаку ревью.
//
// Приоритет корзин: on_review > in_repair > in_use > idle > unavailable.
// Неизвестные или противоречивые оси и pending-ревью попадают в on_review.
// AxisState не содержит типа площадки, поэтому at_facility для idle считается
// известной площадкой оператора; проверку operator site может добавить T12.
func Classify(state AxisState, flags Flags, hasPendingReview bool) Bucket {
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
	if tech == techOK &&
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
	if location == locationUnknown || load == loadUnknown || tech == techUnknown {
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
