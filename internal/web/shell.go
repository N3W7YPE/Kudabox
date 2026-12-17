package web

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/domain"
)

const (
	// ThemeCookieName stores the selected UI theme (light|dark).
	ThemeCookieName = "kudabox_theme"
	themeLight      = "light"
	themeDark       = "dark"
)

type shellCounter struct {
	Key   string
	Label string
	Count int
	Href  string
}

type shellData struct {
	ShowShell       bool
	ShowLogout      bool
	IncludeSurveyJS bool
	IncludeScanJS   bool
	Role            string
	RoleLabel       string
	CSRFToken       string
	Theme           string
	CanReadAccrual  bool
	CanImport       bool
	Flash           string
	ParkCounters    []shellCounter
}

func normalizeTheme(theme string) string {
	if strings.EqualFold(strings.TrimSpace(theme), themeDark) {
		return themeDark
	}
	return themeLight
}

// cookieTheme reads the selected UI theme from the kudabox_theme cookie.
func cookieTheme(r *http.Request) string {
	if r == nil {
		return themeLight
	}
	cookie, err := r.Cookie(ThemeCookieName)
	if err != nil {
		return themeLight
	}
	return normalizeTheme(cookie.Value)
}

// shellDataFor builds the shared application shell model from already resolved
// role, CSRF token and theme. It is safe for isolated handlers and tests that
// do not have middleware auth context.
func shellDataFor(role, roleLabel, csrf, theme string, counters []shellCounter) shellData {
	data := shellData{
		ShowShell:       true,
		ShowLogout:      true,
		Role:            role,
		RoleLabel:       roleLabel,
		CSRFToken:       csrf,
		Theme:           normalizeTheme(theme),
		CanReadAccrual:  Can(role, ActionReadAccrual) && FieldVisible(role, FieldMoney),
		CanImport:       Can(role, ActionImportRegistry),
		IncludeSurveyJS: false,
		IncludeScanJS:   false,
	}
	if len(counters) > 0 {
		data.ParkCounters = append([]shellCounter(nil), counters...)
	}
	return data
}

// newShellData builds shell data for middleware-authenticated pages. When the
// request has no auth context or valid session it degrades to a shell-less page.
func newShellData(r *http.Request) shellData {
	theme := cookieTheme(r)
	flash := flashMessageFromRequest(r)
	if r == nil || authEnvFrom(r) == nil {
		data := shellDataFor("", "", "", theme, nil)
		data.ShowShell = false
		data.ShowLogout = false
		data.Flash = flash
		return data
	}
	_, role, err := CurrentAuthor(r)
	if err != nil {
		data := shellDataFor("", "", "", theme, nil)
		data.ShowShell = false
		data.ShowLogout = false
		data.Flash = flash
		return data
	}
	csrf, _ := CSRFToken(r)
	var db *pgxpool.Pool
	if env := authEnvFrom(r); env != nil {
		db = env.db
	}
	data := shellDataFor(role, ruRole(role), csrf, theme, loadShellCounters(r.Context(), db))
	data.Flash = flash
	return data
}

// loadShellCounters computes «Статусы парка» sidebar counters from the same
// classification rules as the fleet list and summary. Any database error or
// missing pool omits the counters without failing the page.
func loadShellCounters(ctx context.Context, db *pgxpool.Pool) []shellCounter {
	if db == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := db.Query(ctx, `
		SELECT COALESCE(cs.location_mode, 'unknown'),
		       cs.facility_id,
		       cs.last_facility_id,
		       COALESCE(cs.load_status, 'unknown'),
		       COALESCE(cs.trip_status, 'none'),
		       COALESCE(cs.trip_number, ''),
		       COALESCE(cs.tech_condition, 'unknown'),
		       COALESCE(f.is_operator_site, FALSE),
		       EXISTS (SELECT 1 FROM leases l WHERE l.container_id = c.id AND l.status = 'active'),
		       EXISTS (SELECT 1 FROM repair_jobs rj WHERE rj.container_id = c.id AND rj.completed_at IS NULL),
		       EXISTS (SELECT 1 FROM event_reviews er WHERE er.container_id = c.id AND er.status = 'pending')
		FROM container_availability ca
		JOIN containers c ON c.id = ca.container_id
		LEFT JOIN container_state cs ON cs.container_id = c.id
		LEFT JOIN facilities f ON f.id = cs.facility_id`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	counts := map[domain.Bucket]int{}
	for rows.Next() {
		var (
			locationMode     string
			facilityID       *int64
			lastFacilityID   *int64
			loadStatus       string
			tripStatus       string
			tripNumber       string
			techCondition    string
			onOperatorSite   bool
			hasActiveLease   bool
			hasActiveRepair  bool
			hasPendingReview bool
		)
		if err := rows.Scan(
			&locationMode, &facilityID, &lastFacilityID,
			&loadStatus, &tripStatus, &tripNumber, &techCondition,
			&onOperatorSite, &hasActiveLease, &hasActiveRepair, &hasPendingReview,
		); err != nil {
			return nil
		}
		state := domain.AxisState{
			LocationMode:   locationMode,
			FacilityID:     facilityID,
			LastFacilityID: lastFacilityID,
			LoadStatus:     loadStatus,
			TripStatus:     tripStatus,
			TripNumber:     tripNumber,
			TechCondition:  techCondition,
		}
		flags := domain.Flags{
			HasActiveLease:  hasActiveLease,
			HasActiveRepair: hasActiveRepair,
			AwaitingSurvey:  techCondition == "awaiting_survey",
		}
		counts[domain.Classify(state, flags, hasPendingReview, onOperatorSite)]++
	}
	if err := rows.Err(); err != nil {
		return nil
	}

	order := []struct {
		bucket domain.Bucket
	}{
		{domain.BucketOnReview},
		{domain.BucketInRepair},
		{domain.BucketInUse},
		{domain.BucketIdle},
		{domain.BucketUnavailable},
	}
	counters := make([]shellCounter, 0, len(order))
	for _, item := range order {
		key := string(item.bucket)
		counters = append(counters, shellCounter{
			Key:   key,
			Label: ruAvailabilityBucket(item.bucket),
			Count: counts[item.bucket],
			Href:  "/containers?availability=" + key,
		})
	}
	return counters
}
