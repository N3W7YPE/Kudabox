package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
)

//go:embed templates/layout.html templates/containers.html templates/container_card.html
var containerTemplateFiles embed.FS

//go:embed static/htmx.min.js static/styles.css
var staticFiles embed.FS

var (
	containerListTemplate = template.Must(template.ParseFS(
		containerTemplateFiles, "templates/layout.html", "templates/containers.html"))
	containerCardTemplate = template.Must(template.ParseFS(
		containerTemplateFiles, "templates/layout.html", "templates/container_card.html"))
)

func staticFileServer() http.Handler {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return http.NotFoundHandler()
	}
	return http.StripPrefix("/static/", http.FileServer(http.FS(sub)))
}

type containerHandlers struct {
	db      *pgxpool.Pool
	store   *containers.Store
	gateway *containers.Gateway
}

func newContainerHandlers(deps Deps) *containerHandlers {
	db := deps.DB
	store := deps.Store
	if store == nil && db != nil {
		store = containers.NewStore(db)
	}
	gateway := deps.Gateway
	if gateway == nil && db != nil {
		gateway = containers.NewGateway(db, store)
	}
	return &containerHandlers{db: db, store: store, gateway: gateway}
}

func (h *containerHandlers) available() bool {
	return h != nil && h.db != nil && h.store != nil && h.gateway != nil
}

type facilityOption struct {
	ID             int64
	NameDisplay    string
	NameNormalized string
	Type           string
	TypeLabel      string
	IsOperatorSite bool
}

type fleetSnapshotRow struct {
	ID                 int64
	Number             string
	LocationMode       string
	FacilityID         *int64
	FacilityName       string
	FacilityNormalized string
	LastFacilityID     *int64
	LastFacilityName   string
	LoadStatus         string
	TripStatus         string
	TripNumber         string
	TechCondition      string
	OnOperatorSite     bool
	HasActiveLease     bool
	HasActiveRepair    bool
	HasPendingReview   bool
	AvailabilityReason string
	Version            int64
}

type listFilterState struct {
	QRaw          string
	QNormalized   string
	FacilityRaw   string
	FacilityID    int64
	FacilityLabel string
	Load          string
	Trip          string
	Tech          string
	Availability  string
}

func (f listFilterState) active() bool {
	return f.QRaw != "" || f.FacilityRaw != "" || f.Load != "" ||
		f.Trip != "" || f.Tech != "" || f.Availability != ""
}

func (f listFilterState) values(omit string) url.Values {
	values := url.Values{}
	if f.QRaw != "" && omit != "q" {
		values.Set("q", f.QRaw)
	}
	if f.FacilityRaw != "" && omit != "facility" {
		values.Set("facility", f.FacilityRaw)
	}
	if f.Load != "" && omit != "load" {
		values.Set("load", f.Load)
	}
	if f.Trip != "" && omit != "trip" {
		values.Set("trip", f.Trip)
	}
	if f.Tech != "" && omit != "tech" {
		values.Set("tech", f.Tech)
	}
	if f.Availability != "" && omit != "availability" {
		values.Set("availability", f.Availability)
	}
	return values
}

type listChip struct {
	Key       string
	Label     string
	Value     string
	RemoveURL string
}

type availabilityCounter struct {
	Key    string
	Label  string
	Count  int
	Href   string
	Active bool
}

type containerListRow struct {
	ID                      int64
	Number                  string
	LocationMode            string
	LocationLabel           string
	FacilityName            string
	LastFacilityName        string
	LoadStatus              string
	LoadLabel               string
	TripStatus              string
	TripLabel               string
	TripNumber              string
	TechCondition           string
	TechLabel               string
	AvailabilityBucket      string
	AvailabilityLabel       string
	AvailabilityReason      string
	AvailabilityReasonLabel string
}

type containerListPage struct {
	Title                string
	Role                 string
	RoleLabel            string
	Filter               listFilterState
	FilterFacilityOption int64
	Facilities           []facilityOption
	HasFilters           bool
	Chips                []listChip
	Counters             []availabilityCounter
	Rows                 []containerListRow
	LoadOptions          []filterOption
	TripOptions          []filterOption
	TechOptions          []filterOption
	AvailabilityOptions  []filterOption
}

type filterOption struct {
	Value string
	Label string
}

type cardAxis struct {
	Label          string
	ValueCode      string
	ValueLabel     string
	Extra          string
	HasEvent       bool
	EventID        int64
	EventAtDisplay string
	EventAtISO     string
}

type timelineRow struct {
	ID            int64
	AppendSeq     int
	Type          string
	TypeLabel     string
	PlannedActual string
	PlannedLabel  string
	FactDisplay   string
	FactISO       string
	DateOnly      bool
	RecordedShow  string
	RecordedISO   string
	Author        string
	Source        string
	SourceLabel   string
	SourceRef     string
	ExternalID    string
	Reason        string
	PayloadPretty string
	PayloadHidden bool
}

type financeView struct {
	Visible              bool
	HasLease             bool
	Lessee               string
	IssuedOn             string
	ReturnedOn           string
	DailyRateMinor       int64
	DailyRateText        string
	HasAccrual           bool
	AccrualNumber        string
	AccrualBaseMinor     int64
	AccrualVatMinor      int64
	AccrualTotalMinor    int64
	AccrualBaseText      string
	AccrualVatText       string
	AccrualTotalText     string
	HasRepair            bool
	RepairCostKnown      bool
	RepairCostMinor      int64
	RepairCostText       string
	RepairShareConfirmed bool
	RepairShareMinor     int64
	RepairShareText      string
	RepairPayer          string
}

type gateInFormState struct {
	FacilityID int64
	LoadStatus string
	FactDate   string
	Reason     string
}

type containerCardPage struct {
	Title              string
	ContainerID        int64
	Number             string
	SizeTypeCode       string
	Role               string
	RoleLabel          string
	AvailabilityReason string
	AvailabilityLabel  string
	LocationAxis       cardAxis
	LoadAxis           cardAxis
	TripAxis           cardAxis
	TechAxis           cardAxis
	Timeline           []timelineRow
	Facilities         []facilityOption
	CanRecordMovement  bool
	CSRFToken          string
	Version            int64
	Form               gateInFormState
	GateInError        string
	Finance            financeView
}

func queryFacilities(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) ([]facilityOption, error) {
	rows, err := q.Query(ctx, `
		SELECT id, name_display, name_normalized, type, is_operator_site
		FROM facilities
		ORDER BY is_operator_site DESC, name_display ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var options []facilityOption
	for rows.Next() {
		var opt facilityOption
		if err := rows.Scan(&opt.ID, &opt.NameDisplay, &opt.NameNormalized, &opt.Type, &opt.IsOperatorSite); err != nil {
			return nil, err
		}
		opt.TypeLabel = ruFacilityType(opt.Type)
		options = append(options, opt)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return options, nil
}

func (h *containerHandlers) loadFleetSnapshot(ctx context.Context) ([]fleetSnapshotRow, []facilityOption, error) {
	tx, err := h.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, fmt.Errorf("begin fleet snapshot: %w", err)
	}
	defer tx.Rollback(context.Background())

	rows, err := tx.Query(ctx, `
		SELECT c.id, c.container_number,
		       COALESCE(cs.location_mode, 'unknown'),
		       cs.facility_id,
		       COALESCE(f.name_display, ''),
		       COALESCE(f.name_normalized, ''),
		       cs.last_facility_id,
		       COALESCE(lf.name_display, ''),
		       COALESCE(cs.load_status, 'unknown'),
		       COALESCE(cs.trip_status, 'none'),
		       COALESCE(cs.trip_number, ''),
		       COALESCE(cs.tech_condition, 'unknown'),
		       COALESCE(f.is_operator_site, FALSE),
		       EXISTS (SELECT 1 FROM leases l WHERE l.container_id = c.id AND l.status = 'active'),
		       EXISTS (SELECT 1 FROM repair_jobs rj WHERE rj.container_id = c.id AND rj.completed_at IS NULL),
		       EXISTS (SELECT 1 FROM event_reviews er WHERE er.container_id = c.id AND er.status = 'pending'),
		       COALESCE(ca.availability_reason, ''),
		       COALESCE(cs.version, 0)
		FROM containers c
		LEFT JOIN container_state cs ON cs.container_id = c.id
		LEFT JOIN facilities f ON f.id = cs.facility_id
		LEFT JOIN facilities lf ON lf.id = cs.last_facility_id
		LEFT JOIN container_availability ca ON ca.container_id = c.id
		ORDER BY c.container_number ASC`)
	if err != nil {
		return nil, nil, fmt.Errorf("query fleet snapshot: %w", err)
	}
	var snapshot []fleetSnapshotRow
	for rows.Next() {
		var r fleetSnapshotRow
		if err := rows.Scan(
			&r.ID, &r.Number, &r.LocationMode, &r.FacilityID,
			&r.FacilityName, &r.FacilityNormalized,
			&r.LastFacilityID, &r.LastFacilityName,
			&r.LoadStatus, &r.TripStatus, &r.TripNumber, &r.TechCondition,
			&r.OnOperatorSite, &r.HasActiveLease, &r.HasActiveRepair,
			&r.HasPendingReview, &r.AvailabilityReason, &r.Version,
		); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("scan fleet snapshot: %w", err)
		}
		snapshot = append(snapshot, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, fmt.Errorf("read fleet snapshot: %w", err)
	}
	rows.Close()

	facilities, err := queryFacilities(ctx, tx)
	if err != nil {
		return nil, nil, fmt.Errorf("query facilities: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("commit fleet snapshot: %w", err)
	}
	return snapshot, facilities, nil
}

func effectiveAxisState(r fleetSnapshotRow) domain.AxisState {
	state := domain.AxisState{
		LocationMode:   r.LocationMode,
		FacilityID:     r.FacilityID,
		LastFacilityID: r.LastFacilityID,
		LoadStatus:     r.LoadStatus,
		TripStatus:     r.TripStatus,
		TripNumber:     r.TripNumber,
		TechCondition:  r.TechCondition,
	}
	if state.LocationMode == "" {
		state.LocationMode = "unknown"
	}
	if state.LoadStatus == "" {
		state.LoadStatus = "unknown"
	}
	if state.TripStatus == "" {
		state.TripStatus = "none"
	}
	if state.TechCondition == "" {
		state.TechCondition = "unknown"
	}
	return state
}

func classifySnapshotRow(r fleetSnapshotRow) domain.Bucket {
	state := effectiveAxisState(r)
	flags := domain.Flags{
		HasActiveLease:  r.HasActiveLease,
		HasActiveRepair: r.HasActiveRepair,
		AwaitingSurvey:  state.TechCondition == "awaiting_survey",
	}
	return domain.Classify(state, flags, r.HasPendingReview, r.OnOperatorSite)
}

func (h *containerHandlers) handleList(w http.ResponseWriter, r *http.Request) {
	if !h.available() {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	_, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	if err := Authorize(role, ActionReadCard, RecordScope{}); err != nil {
		WriteAuthError(w, err)
		return
	}

	query := r.URL.Query()
	filter := listFilterState{
		QRaw:         strings.TrimSpace(query.Get("q")),
		FacilityRaw:  strings.TrimSpace(query.Get("facility")),
		Load:         strings.ToLower(strings.TrimSpace(query.Get("load"))),
		Trip:         strings.ToLower(strings.TrimSpace(query.Get("trip"))),
		Tech:         strings.ToLower(strings.TrimSpace(query.Get("tech"))),
		Availability: strings.ToLower(strings.TrimSpace(query.Get("availability"))),
	}
	filter.QNormalized = domain.NormalizeForSearch(filter.QRaw)
	if id, parseErr := strconv.ParseInt(filter.FacilityRaw, 10, 64); parseErr == nil && id > 0 {
		filter.FacilityID = id
	}

	snapshot, facilities, err := h.loadFleetSnapshot(r.Context())
	if err != nil {
		WriteAuthError(w, fmt.Errorf("load fleet: %w", err))
		return
	}

	var selectedFacilityID int64
	if filter.FacilityRaw != "" {
		if filter.FacilityID > 0 {
			selectedFacilityID = filter.FacilityID
			for _, f := range facilities {
				if f.ID == filter.FacilityID {
					filter.FacilityLabel = f.NameDisplay
					break
				}
			}
		} else {
			for _, f := range facilities {
				if strings.EqualFold(f.NameNormalized, filter.FacilityRaw) ||
					strings.EqualFold(f.NameDisplay, filter.FacilityRaw) {
					selectedFacilityID = f.ID
					filter.FacilityLabel = f.NameDisplay
					break
				}
			}
		}
		if filter.FacilityLabel == "" {
			filter.FacilityLabel = filter.FacilityRaw
		}
	}

	rows := make([]containerListRow, 0, len(snapshot))
	bucketCounts := map[domain.Bucket]int{}
	for _, item := range snapshot {
		state := effectiveAxisState(item)
		bucket := classifySnapshotRow(item)
		if !matchesListFilter(item, state, bucket, filter, selectedFacilityID) {
			continue
		}
		rows = append(rows, buildListRow(item, state, bucket))
		bucketCounts[bucket]++
	}

	chips := buildListChips(filter)
	counters := make([]availabilityCounter, 0, 5)
	for _, bucket := range []domain.Bucket{
		domain.BucketOnReview, domain.BucketInRepair, domain.BucketInUse,
		domain.BucketIdle, domain.BucketUnavailable,
	} {
		values := filter.values("availability")
		values.Set("availability", string(bucket))
		counters = append(counters, availabilityCounter{
			Key:    string(bucket),
			Label:  ruAvailabilityBucket(bucket),
			Count:  bucketCounts[bucket],
			Href:   "/containers?" + values.Encode(),
			Active: filter.Availability == string(bucket),
		})
	}

	page := containerListPage{
		Title:                "Парк контейнеров - Kudabox",
		Role:                 role,
		RoleLabel:            ruRole(role),
		Filter:               filter,
		FilterFacilityOption: selectedFacilityID,
		Facilities:           facilities,
		HasFilters:           filter.active(),
		Chips:                chips,
		Counters:             counters,
		Rows:                 rows,
		LoadOptions: []filterOption{
			{Value: "full", Label: ruLoadStatus("full")},
			{Value: "empty", Label: ruLoadStatus("empty")},
			{Value: "unknown", Label: ruLoadStatus("unknown")},
		},
		TripOptions: []filterOption{
			{Value: "active", Label: ruTripStatus("active")},
			{Value: "none", Label: ruTripStatus("none")},
		},
		TechOptions: []filterOption{
			{Value: "ok", Label: ruTechCondition("ok")},
			{Value: "damaged", Label: ruTechCondition("damaged")},
			{Value: "awaiting_survey", Label: ruTechCondition("awaiting_survey")},
			{Value: "in_repair", Label: ruTechCondition("in_repair")},
			{Value: "unknown", Label: ruTechCondition("unknown")},
		},
		AvailabilityOptions: []filterOption{
			{Value: "on_review", Label: ruAvailabilityBucket(domain.BucketOnReview)},
			{Value: "in_repair", Label: ruAvailabilityBucket(domain.BucketInRepair)},
			{Value: "in_use", Label: ruAvailabilityBucket(domain.BucketInUse)},
			{Value: "idle", Label: ruAvailabilityBucket(domain.BucketIdle)},
			{Value: "unavailable", Label: ruAvailabilityBucket(domain.BucketUnavailable)},
		},
	}
	renderHTMLTemplate(w, containerListTemplate, http.StatusOK, page)
}

func matchesListFilter(r fleetSnapshotRow, state domain.AxisState, bucket domain.Bucket, filter listFilterState, selectedFacilityID int64) bool {
	if filter.QNormalized != "" && !strings.Contains(r.Number, filter.QNormalized) {
		return false
	}
	if filter.FacilityRaw != "" {
		if selectedFacilityID <= 0 || r.FacilityID == nil || *r.FacilityID != selectedFacilityID {
			return false
		}
	}
	if filter.Load != "" && state.LoadStatus != filter.Load {
		return false
	}
	if filter.Trip != "" && state.TripStatus != filter.Trip {
		return false
	}
	if filter.Tech != "" && state.TechCondition != filter.Tech {
		return false
	}
	if filter.Availability != "" && string(bucket) != filter.Availability {
		return false
	}
	return true
}

func buildListRow(r fleetSnapshotRow, state domain.AxisState, bucket domain.Bucket) containerListRow {
	return containerListRow{
		ID:                      r.ID,
		Number:                  r.Number,
		LocationMode:            state.LocationMode,
		LocationLabel:           ruLocationMode(state.LocationMode),
		FacilityName:            r.FacilityName,
		LastFacilityName:        r.LastFacilityName,
		LoadStatus:              state.LoadStatus,
		LoadLabel:               ruLoadStatus(state.LoadStatus),
		TripStatus:              state.TripStatus,
		TripLabel:               ruTripStatus(state.TripStatus),
		TripNumber:              state.TripNumber,
		TechCondition:           state.TechCondition,
		TechLabel:               ruTechCondition(state.TechCondition),
		AvailabilityBucket:      string(bucket),
		AvailabilityLabel:       ruAvailabilityBucket(bucket),
		AvailabilityReason:      r.AvailabilityReason,
		AvailabilityReasonLabel: ruAvailabilityReason(r.AvailabilityReason),
	}
}

func buildListChips(filter listFilterState) []listChip {
	chips := make([]listChip, 0, 6)
	add := func(key, label, value string) {
		values := filter.values(key)
		href := "/containers"
		if encoded := values.Encode(); encoded != "" {
			href += "?" + encoded
		}
		chips = append(chips, listChip{Key: key, Label: label, Value: value, RemoveURL: href})
	}
	if filter.QRaw != "" {
		add("q", "Поиск", filter.QNormalized)
	}
	if filter.FacilityRaw != "" {
		add("facility", "Площадка", filter.FacilityLabel)
	}
	if filter.Load != "" {
		add("load", "Гружёность", ruLoadStatus(filter.Load))
	}
	if filter.Trip != "" {
		add("trip", "Перевозка", ruTripStatus(filter.Trip))
	}
	if filter.Tech != "" {
		add("tech", "Техсостояние", ruTechCondition(filter.Tech))
	}
	if filter.Availability != "" {
		add("availability", "Доступность", ruFilterAvailability(filter.Availability))
	}
	return chips
}

func (h *containerHandlers) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	_, _, err := CurrentAuthor(r)
	if err != nil {
		if errors.Is(err, ErrUnauthenticated) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		WriteAuthError(w, err)
		return
	}
	http.Redirect(w, r, "/containers", http.StatusSeeOther)
}

func (h *containerHandlers) handleCard(w http.ResponseWriter, r *http.Request) {
	if !h.available() {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	_, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	if err := Authorize(role, ActionReadCard, RecordScope{}); err != nil {
		WriteAuthError(w, err)
		return
	}
	number := domain.Normalize(r.PathValue("number"))
	if number == "" {
		http.NotFound(w, r)
		return
	}
	data, found, err := h.loadCardData(r.Context(), r, number, role, gateInFormState{})
	if err != nil {
		WriteAuthError(w, fmt.Errorf("load container card: %w", err))
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	if err := Authorize(role, ActionReadTimeline, RecordScope{ContainerID: data.ContainerID, ObjectContainerID: data.ContainerID}); err != nil {
		WriteAuthError(w, err)
		return
	}
	renderHTMLTemplate(w, containerCardTemplate, http.StatusOK, data)
}

func (h *containerHandlers) loadCardData(ctx context.Context, r *http.Request, number, role string, form gateInFormState) (containerCardPage, bool, error) {
	tx, err := h.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return containerCardPage{}, false, fmt.Errorf("begin card snapshot: %w", err)
	}
	defer tx.Rollback(context.Background())

	var (
		containerID      int64
		numberOut        string
		sizeType         string
		locationMode     string
		facilityID       *int64
		facilityName     string
		lastFacilityID   *int64
		lastFacilityName string
		loadStatus       string
		tripStatus       string
		tripNumber       string
		techCondition    string
		locationEventID  *int64
		locationAt       *time.Time
		loadEventID      *int64
		loadAt           *time.Time
		tripEventID      *int64
		tripAt           *time.Time
		techEventID      *int64
		techAt           *time.Time
		availability     string
		version          int64
	)
	err = tx.QueryRow(ctx, `
		SELECT c.id, c.container_number, c.size_type_code,
		       COALESCE(cs.location_mode, 'unknown'), cs.facility_id, COALESCE(f.name_display, ''),
		       cs.last_facility_id, COALESCE(lf.name_display, ''),
		       COALESCE(cs.load_status, 'unknown'),
		       COALESCE(cs.trip_status, 'none'), COALESCE(cs.trip_number, ''),
		       COALESCE(cs.tech_condition, 'unknown'),
		       cs.location_event_id, cs.location_at,
		       cs.load_event_id, cs.load_at,
		       cs.trip_event_id, cs.trip_at,
		       cs.tech_event_id, cs.tech_at,
		       COALESCE(ca.availability_reason, ''),
		       COALESCE(cs.version, 0)
		FROM containers c
		LEFT JOIN container_state cs ON cs.container_id = c.id
		LEFT JOIN facilities f ON f.id = cs.facility_id
		LEFT JOIN facilities lf ON lf.id = cs.last_facility_id
		LEFT JOIN container_availability ca ON ca.container_id = c.id
		WHERE c.container_number = $1`, number).Scan(
		&containerID, &numberOut, &sizeType,
		&locationMode, &facilityID, &facilityName,
		&lastFacilityID, &lastFacilityName,
		&loadStatus, &tripStatus, &tripNumber, &techCondition,
		&locationEventID, &locationAt,
		&loadEventID, &loadAt,
		&tripEventID, &tripAt,
		&techEventID, &techAt,
		&availability, &version,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return containerCardPage{}, false, nil
	}
	if err != nil {
		return containerCardPage{}, false, fmt.Errorf("query container card: %w", err)
	}

	timeline, err := loadCardTimeline(ctx, tx, containerID, FieldVisible(role, FieldMoney))
	if err != nil {
		return containerCardPage{}, false, err
	}
	facilities, err := queryFacilities(ctx, tx)
	if err != nil {
		return containerCardPage{}, false, fmt.Errorf("query facilities for card: %w", err)
	}
	finance, err := loadCardFinance(ctx, tx, containerID, role)
	if err != nil {
		return containerCardPage{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return containerCardPage{}, false, fmt.Errorf("commit card snapshot: %w", err)
	}

	csrfToken, err := CSRFToken(r)
	if err != nil {
		return containerCardPage{}, false, err
	}
	if form.FacilityID == 0 && facilityID != nil {
		form.FacilityID = *facilityID
	}

	page := containerCardPage{
		Title:              numberOut + " - Kudabox",
		ContainerID:        containerID,
		Number:             numberOut,
		SizeTypeCode:       sizeType,
		Role:               role,
		RoleLabel:          ruRole(role),
		AvailabilityReason: availability,
		AvailabilityLabel:  ruAvailabilityReason(availability),
		LocationAxis: cardAxis{
			Label:          "Местонахождение",
			ValueCode:      locationMode,
			ValueLabel:     ruLocationMode(locationMode),
			Extra:          locationAxisExtra(locationMode, facilityName, lastFacilityName),
			HasEvent:       locationEventID != nil,
			EventAtDisplay: axisEventDisplay(locationEventID, locationAt),
			EventAtISO:     axisEventISO(locationEventID, locationAt),
			EventID:        axisEventID(locationEventID),
		},
		LoadAxis: cardAxis{
			Label:          "Гружёность",
			ValueCode:      loadStatus,
			ValueLabel:     ruLoadStatus(loadStatus),
			HasEvent:       loadEventID != nil,
			EventAtDisplay: axisEventDisplay(loadEventID, loadAt),
			EventAtISO:     axisEventISO(loadEventID, loadAt),
			EventID:        axisEventID(loadEventID),
		},
		TripAxis: cardAxis{
			Label:          "Перевозка",
			ValueCode:      tripStatus,
			ValueLabel:     ruTripStatus(tripStatus),
			Extra:          tripAxisExtra(tripStatus, tripNumber),
			HasEvent:       tripEventID != nil,
			EventAtDisplay: axisEventDisplay(tripEventID, tripAt),
			EventAtISO:     axisEventISO(tripEventID, tripAt),
			EventID:        axisEventID(tripEventID),
		},
		TechAxis: cardAxis{
			Label:          "Техническое состояние",
			ValueCode:      techCondition,
			ValueLabel:     ruTechCondition(techCondition),
			HasEvent:       techEventID != nil,
			EventAtDisplay: axisEventDisplay(techEventID, techAt),
			EventAtISO:     axisEventISO(techEventID, techAt),
			EventID:        axisEventID(techEventID),
		},
		Timeline:          timeline,
		Facilities:        facilities,
		CanRecordMovement: Can(role, ActionRecordMovement),
		CSRFToken:         csrfToken,
		Version:           version,
		Form:              form,
		Finance:           finance,
	}
	return page, true, nil
}

func loadCardTimeline(ctx context.Context, tx pgx.Tx, containerID int64, canViewPayload bool) ([]timelineRow, error) {
	// Event payloads can contain financial fields (repair cost/share/payer,
	// lease terms). Roles without view_money must not receive the payload from
	// PostgreSQL or render it in HTML.
	payloadColumn := "''::text"
	if canViewPayload {
		payloadColumn = "ce.payload::text"
	}
	query := fmt.Sprintf(`
		SELECT ce.id, ce.append_seq, ce.event_type, ce.planned_or_actual,
		       ce.fact_date, ce.date_only, ce.recorded_at,
		       COALESCE(u.username, ''), ce.source, COALESCE(ce.source_ref, ''),
		       ce.external_id, ce.reason, %s
		FROM container_events ce
		LEFT JOIN users u ON u.id = ce.author_id
		WHERE ce.container_id = $1
		ORDER BY ce.append_seq ASC`, payloadColumn)
	rows, err := tx.Query(ctx, query, containerID)
	if err != nil {
		return nil, fmt.Errorf("query container timeline: %w", err)
	}
	defer rows.Close()
	var timeline []timelineRow
	for rows.Next() {
		var (
			row                  timelineRow
			factDate, recordedAt time.Time
			payload              string
		)
		if err := rows.Scan(
			&row.ID, &row.AppendSeq, &row.Type, &row.PlannedActual,
			&factDate, &row.DateOnly, &recordedAt,
			&row.Author, &row.Source, &row.SourceRef,
			&row.ExternalID, &row.Reason, &payload,
		); err != nil {
			return nil, fmt.Errorf("scan timeline row: %w", err)
		}
		row.TypeLabel = ruEventType(row.Type)
		row.PlannedLabel = ruPlannedActual(row.PlannedActual)
		row.SourceLabel = ruSource(row.Source)
		row.FactDisplay, row.FactISO = formatFactTime(factDate, row.DateOnly)
		row.RecordedShow, row.RecordedISO = formatTimestamp(recordedAt)
		if canViewPayload {
			row.PayloadPretty = prettyJSON([]byte(payload))
		} else {
			row.PayloadHidden = true
		}
		timeline = append(timeline, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read timeline rows: %w", err)
	}
	return timeline, nil
}

func loadCardFinance(ctx context.Context, tx pgx.Tx, containerID int64, role string) (financeView, error) {
	f := financeView{Visible: FieldVisible(role, FieldMoney)}
	if !f.Visible {
		return f, nil
	}
	var (
		lessee, issuedOn, returnedOn string
		dailyRate                    int64
	)
	err := tx.QueryRow(ctx, `
		SELECT lessee, issued_on::text, COALESCE(returned_on::text, ''), daily_rate_minor
		FROM leases
		WHERE container_id = $1
		ORDER BY (status = 'active') DESC, issued_on DESC, id DESC
		LIMIT 1`, containerID).Scan(&lessee, &issuedOn, &returnedOn, &dailyRate)
	if err == nil {
		f.HasLease = true
		if FieldVisible(role, FieldDailyRateMinor) {
			f.Lessee = lessee
			f.IssuedOn = issuedOn
			f.ReturnedOn = returnedOn
			f.DailyRateMinor = dailyRate
			f.DailyRateText = formatMoneyMinor(dailyRate, "RUB")
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return f, fmt.Errorf("query card lease: %w", err)
	}

	var (
		number, currency                string
		baseMinor, vatMinor, totalMinor int64
	)
	err = tx.QueryRow(ctx, `
		SELECT a.number, a.base_minor, a.vat_minor, a.total_minor, a.currency
		FROM accruals a
		JOIN leases l ON l.id = a.lease_id
		WHERE l.container_id = $1
		ORDER BY a.id DESC
		LIMIT 1`, containerID).Scan(&number, &baseMinor, &vatMinor, &totalMinor, &currency)
	if err == nil {
		f.HasAccrual = true
		if FieldVisible(role, FieldTotalMinor) {
			f.AccrualNumber = number
			f.AccrualBaseMinor = baseMinor
			f.AccrualVatMinor = vatMinor
			f.AccrualTotalMinor = totalMinor
			f.AccrualBaseText = formatMoneyMinor(baseMinor, currency)
			f.AccrualVatText = formatMoneyMinor(vatMinor, currency)
			f.AccrualTotalText = formatMoneyMinor(totalMinor, currency)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return f, fmt.Errorf("query card accrual: %w", err)
	}

	var (
		costMinor    *int64
		companyShare *int64
		payer        string
	)
	err = tx.QueryRow(ctx, `
		SELECT cost_minor, company_share_minor, COALESCE(payer, '')
		FROM repair_jobs
		WHERE container_id = $1 AND completed_at IS NOT NULL
		ORDER BY completed_at DESC, id DESC
		LIMIT 1`, containerID).Scan(&costMinor, &companyShare, &payer)
	if err == nil {
		f.HasRepair = true
		if FieldVisible(role, FieldCostMinor) {
			if costMinor != nil {
				f.RepairCostKnown = true
				f.RepairCostMinor = *costMinor
				f.RepairCostText = formatMoneyMinor(*costMinor, "RUB")
			}
			f.RepairPayer = payer
		}
		if companyShare != nil && FieldVisible(role, FieldCompanyShareMinor) {
			f.RepairShareConfirmed = true
			f.RepairShareMinor = *companyShare
			f.RepairShareText = formatMoneyMinor(*companyShare, "RUB")
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return f, fmt.Errorf("query card repair: %w", err)
	}
	return f, nil
}

func axisEventID(id *int64) int64 {
	if id == nil {
		return 0
	}
	return *id
}

func axisEventDisplay(id *int64, at *time.Time) string {
	if id == nil || at == nil {
		return ""
	}
	display, _ := formatTimestamp(*at)
	return display
}

func axisEventISO(id *int64, at *time.Time) string {
	if id == nil || at == nil {
		return ""
	}
	_, iso := formatTimestamp(*at)
	return iso
}

func locationAxisExtra(mode, facilityName, lastFacilityName string) string {
	var parts []string
	if mode == "at_facility" && facilityName != "" {
		parts = append(parts, facilityName)
	}
	if lastFacilityName != "" && lastFacilityName != facilityName {
		parts = append(parts, "последняя площадка: "+lastFacilityName)
	}
	return strings.Join(parts, " · ")
}

func tripAxisExtra(status, number string) string {
	if strings.TrimSpace(number) == "" {
		return ""
	}
	if status == "active" {
		return "Рейс " + number
	}
	return "Последний рейс " + number
}

func (h *containerHandlers) handleGateIn(w http.ResponseWriter, r *http.Request) {
	if !h.available() {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	actorID, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	number := domain.Normalize(r.PathValue("number"))
	if number == "" {
		http.NotFound(w, r)
		return
	}

	token, err := ParseOperationToken(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}

	if err := r.ParseForm(); err != nil {
		h.renderCardError(w, r, number, role, gateInFormState{}, http.StatusBadRequest, "Некорректная форма")
		return
	}
	form := gateInFormState{
		LoadStatus: strings.ToLower(strings.TrimSpace(r.PostFormValue("load_status"))),
		FactDate:   strings.TrimSpace(r.PostFormValue("fact_date")),
		Reason:     strings.TrimSpace(r.PostFormValue("reason")),
	}
	facilityRaw := strings.TrimSpace(r.PostFormValue("facility_id"))
	facilityID, parseErr := strconv.ParseInt(facilityRaw, 10, 64)
	if parseErr == nil && facilityID > 0 {
		form.FacilityID = facilityID
	}
	if parseErr != nil || facilityID <= 0 {
		h.renderCardError(w, r, number, role, form, http.StatusBadRequest, "Выберите площадку прибытия")
		return
	}
	switch form.LoadStatus {
	case "full", "empty", "unknown":
	default:
		h.renderCardError(w, r, number, role, form, http.StatusBadRequest, "Выберите гружёность контейнера")
		return
	}
	factDate, dateOnly, parseErr := parseFactDateInput(form.FactDate)
	if parseErr != nil {
		h.renderCardError(w, r, number, role, form, http.StatusBadRequest, "Укажите дату факта в формате ГГГГ-ММ-ДД")
		return
	}

	var containerID int64
	err = h.db.QueryRow(r.Context(), `SELECT id FROM containers WHERE container_number = $1`, number).Scan(&containerID)
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		WriteAuthError(w, fmt.Errorf("lookup container: %w", err))
		return
	}

	operationToken, err := randomToken()
	if err != nil {
		WriteAuthError(w, fmt.Errorf("generate operation id: %w", err))
		return
	}
	externalID := "form-gate-in-" + operationToken
	sourceRef := "gate-in:" + operationToken
	payload, err := json.Marshal(domain.GateInPayload{
		FacilityID: facilityID,
		LoadStatus: form.LoadStatus,
	})
	if err != nil {
		WriteAuthError(w, fmt.Errorf("encode gate-in payload: %w", err))
		return
	}
	event := domain.Event{
		Type:     domain.EventGateIn,
		Planned:  domain.Actual,
		FactDate: factDate,
		DateOnly: dateOnly,
		Reason:   form.Reason,
		Payload:  payload,
	}

	ctx := r.Context()
	err = h.gateway.WithCommand(ctx, containerID, containers.Actor{ID: actorID, Role: role}, func(tx *containers.Tx, locked containers.Container) error {
		var currentRole string
		if err := tx.QueryRow(ctx, `SELECT role FROM users WHERE id = $1 AND is_active = TRUE`, actorID).Scan(&currentRole); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrForbidden
			}
			return fmt.Errorf("load current actor role: %w", err)
		}
		if err := Authorize(currentRole, ActionRecordMovement, RecordScope{
			ContainerID:       locked.ID,
			ObjectContainerID: locked.ID,
		}); err != nil {
			return err
		}
		if locked.ContainerNumber != number {
			return fmt.Errorf("%w: container number mismatch", containers.ErrInvalid)
		}
		var currentVersion int64
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE((SELECT version FROM container_state WHERE container_id = $1), 0)`,
			locked.ID).Scan(&currentVersion); err != nil {
			return fmt.Errorf("load current operation version: %w", err)
		}
		if err := ValidateOperationToken(token, currentVersion); err != nil {
			return err
		}
		var facilityExists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM facilities WHERE id = $1)`, facilityID).Scan(&facilityExists); err != nil {
			return fmt.Errorf("validate facility: %w", err)
		}
		if !facilityExists {
			return fmt.Errorf("%w: unknown facility %d", containers.ErrInvalid, facilityID)
		}
		_, _, err := h.store.AppendEvent(ctx, tx, locked.ID, actorID, "form", sourceRef, externalID, event)
		return err
	})
	if err == nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/containers/"+url.PathEscape(number), http.StatusSeeOther)
		return
	}
	switch {
	case errors.Is(err, ErrStaleOperation):
		WriteAuthError(w, ErrStaleOperation)
	case errors.Is(err, ErrInvalidOperationToken):
		WriteAuthError(w, err)
	case errors.Is(err, ErrForbidden):
		WriteAuthError(w, ErrForbidden)
	case errors.Is(err, ErrUnauthenticated):
		WriteAuthError(w, err)
	case errors.Is(err, containers.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, containers.ErrConflict):
		h.renderCardError(w, r, number, role, form, http.StatusConflict, "Запись отправлена на сверку и не изменила состояние контейнера")
	case errors.Is(err, containers.ErrDuplicate):
		h.renderCardError(w, r, number, role, form, http.StatusConflict, "Такая запись уже существует")
	case errors.Is(err, containers.ErrInvalid):
		h.renderCardError(w, r, number, role, form, http.StatusBadRequest, "Проверьте данные формы прибытия")
	default:
		WriteAuthError(w, fmt.Errorf("gate-in command: %w", err))
	}
}

func (h *containerHandlers) renderCardError(w http.ResponseWriter, r *http.Request, number, role string, form gateInFormState, status int, message string) {
	data, found, err := h.loadCardData(r.Context(), r, number, role, form)
	if err != nil {
		WriteAuthError(w, fmt.Errorf("load container card: %w", err))
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	data.GateInError = message
	renderHTMLTemplate(w, containerCardTemplate, status, data)
}

func renderHTMLTemplate(w http.ResponseWriter, tmpl *template.Template, status int, data any) {
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "layout", data); err != nil {
		http.Error(w, "Внутренняя ошибка", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func parseFactDateInput(raw string) (time.Time, bool, error) {
	if raw == "" {
		return time.Now().UTC(), false, nil
	}
	if date, err := time.Parse("2006-01-02", raw); err == nil {
		return time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC), true, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02 15:04"} {
		if parsed, err := time.ParseInLocation(layout, raw, operatorTimeLocation()); err == nil {
			return parsed.UTC(), false, nil
		}
	}
	return time.Time{}, false, errors.New("invalid fact date")
}

func formatFactTime(t time.Time, dateOnly bool) (display, iso string) {
	if dateOnly {
		utc := t.UTC()
		return utc.Format("02.01.2006"), utc.Format("2006-01-02")
	}
	local := t.In(operatorTimeLocation())
	return local.Format("02.01.2006 15:04"), local.Format(time.RFC3339)
}

func formatTimestamp(t time.Time) (display, iso string) {
	if t.IsZero() {
		return "", ""
	}
	local := t.In(operatorTimeLocation())
	return local.Format("02.01.2006 15:04:05"), local.Format(time.RFC3339)
}

func operatorTimeLocation() *time.Location {
	loc, err := time.LoadLocation("Europe/Kaliningrad")
	if err != nil {
		return time.FixedZone("Europe/Kaliningrad", 2*60*60)
	}
	return loc
}

func prettyJSON(raw []byte) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, raw, "", "  "); err != nil {
		return string(raw)
	}
	return pretty.String()
}

func formatMoneyMinor(minor int64, currency string) string {
	sign := ""
	value := minor
	if value < 0 {
		sign = "−"
		value = -value
	}
	whole := strconv.FormatInt(value/100, 10)
	var grouped strings.Builder
	for i, digit := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			grouped.WriteByte(' ')
		}
		grouped.WriteRune(digit)
	}
	unit := "₽"
	if currency != "" && currency != "RUB" {
		unit = " " + currency
	}
	return fmt.Sprintf("%s%s,%02d %s", sign, grouped.String(), value%100, unit)
}

func ruRole(role string) string {
	switch role {
	case RoleDispatcher:
		return "Диспетчер"
	case RoleLeaseManager:
		return "Менеджер по аренде"
	case RoleTerminalWorker:
		return "Сотрудник терминала"
	case RoleAccountant:
		return "Бухгалтер"
	default:
		return role
	}
}

func ruFacilityType(code string) string {
	switch code {
	case "terminal":
		return "терминал"
	case "depo":
		return "депо"
	case "contractor":
		return "подрядчик"
	default:
		return code
	}
}

func ruLocationMode(code string) string {
	switch code {
	case "at_facility":
		return "На площадке"
	case "in_transit":
		return "В пути"
	case "unknown":
		return "Неизвестно"
	default:
		return code
	}
}

func ruLoadStatus(code string) string {
	switch code {
	case "full":
		return "Гружёный"
	case "empty":
		return "Порожний"
	case "unknown":
		return "Неизвестно"
	default:
		return code
	}
}

func ruTripStatus(code string) string {
	switch code {
	case "active":
		return "Активна"
	case "none":
		return "Нет"
	default:
		return code
	}
}

func ruTechCondition(code string) string {
	switch code {
	case "ok":
		return "Исправен"
	case "damaged":
		return "Повреждён"
	case "awaiting_survey":
		return "Ждёт осмотра"
	case "in_repair":
		return "В ремонте"
	case "unknown":
		return "Неизвестно"
	default:
		return code
	}
}

func ruAvailabilityBucket(bucket domain.Bucket) string {
	switch bucket {
	case domain.BucketOnReview:
		return "На сверке"
	case domain.BucketInRepair:
		return "В ремонте"
	case domain.BucketInUse:
		return "Используется"
	case domain.BucketIdle:
		return "Простой"
	case domain.BucketUnavailable:
		return "Недоступен"
	default:
		return string(bucket)
	}
}

func ruFilterAvailability(value string) string {
	switch value {
	case "on_review":
		return ruAvailabilityBucket(domain.BucketOnReview)
	case "in_repair":
		return ruAvailabilityBucket(domain.BucketInRepair)
	case "in_use":
		return ruAvailabilityBucket(domain.BucketInUse)
	case "idle":
		return ruAvailabilityBucket(domain.BucketIdle)
	case "unavailable":
		return ruAvailabilityBucket(domain.BucketUnavailable)
	default:
		return value
	}
}

func ruAvailabilityReason(code string) string {
	switch code {
	case "":
		return "Без ограничений"
	case "needs_review":
		return "На сверке"
	case "in_repair":
		return "В ремонте"
	case "awaiting_survey":
		return "Ждёт осмотра"
	case "damaged":
		return "Повреждён"
	case "lease_active":
		return "В аренде"
	case "trip_active":
		return "Назначен на перевозку"
	default:
		return code
	}
}

func ruSource(source string) string {
	switch source {
	case "form":
		return "Форма"
	case "import":
		return "Импорт"
	case "inventory":
		return "Сверка"
	default:
		return source
	}
}

func ruPlannedActual(value string) string {
	switch value {
	case "planned":
		return "Плановое"
	case "actual":
		return "Фактическое"
	default:
		return value
	}
}

func ruEventType(eventType string) string {
	switch eventType {
	case string(domain.EventGateIn):
		return "Прибытие"
	case string(domain.EventGateOut):
		return "Убытие"
	case string(domain.EventTripAssigned):
		return "Назначение перевозки"
	case string(domain.EventTripReleased):
		return "Снятие назначения"
	case string(domain.EventLeaseIssued):
		return "Выдача аренды"
	case string(domain.EventLeaseReturned):
		return "Возврат аренды"
	case string(domain.EventSurveyCompleted):
		return "Осмотр"
	case string(domain.EventRepairDispatched):
		return "Передача в ремонт"
	case string(domain.EventRepairCompleted):
		return "Завершение ремонта"
	case string(domain.EventInventoryConfirmed):
		return "Начальная сверка"
	case string(domain.EventCorrection):
		return "Корректировка"
	default:
		return eventType
	}
}
