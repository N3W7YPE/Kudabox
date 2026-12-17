package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/ai"
	"kudabox/internal/config"
	"kudabox/internal/containers"
	"kudabox/internal/domain"
	"kudabox/internal/photos"
)

//go:embed templates/layout.html templates/containers.html templates/container_card.html
var containerTemplateFiles embed.FS

//go:embed static/htmx.min.js static/styles.css static/survey.js static/scan.js static/theme.js static/manifest.webmanifest static/icon-192.png static/icon-512.png
var staticFiles embed.FS

const (
	scanMultipartOverhead int64 = 1 << 20
	scanMultipartMemory   int64 = 1 << 20
)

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
	files := http.StripPrefix("/static/", http.FileServer(http.FS(sub)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(strings.ToLower(r.URL.Path), ".webmanifest") {
			w.Header().Set("Content-Type", "application/manifest+json")
		}
		files.ServeHTTP(w, r)
	})
}

type containerHandlers struct {
	db      *pgxpool.Pool
	store   *containers.Store
	gateway *containers.Gateway
	ocr     *ai.OCRService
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
	return &containerHandlers{db: db, store: store, gateway: gateway, ocr: deps.OCR}
}

func (h *containerHandlers) available() bool {
	return h != nil && h.db != nil && h.store != nil && h.gateway != nil
}

// scanActive reports whether the optional local OCR container-number scan
// surface is enabled. Off/nil OCR or a missing reader keeps the form, script
// tag and route inactive (fail-closed).
func (h *containerHandlers) scanActive() bool {
	if h == nil || h.ocr == nil {
		return false
	}
	if strings.TrimSpace(h.ocr.Mode) != config.OCRModeLocal {
		return false
	}
	return h.ocr.Reader != nil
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
	HasPendingReview        bool
}

type containerListPage struct {
	Title                string
	Shell                shellData
	Role                 string
	RoleLabel            string
	CanReadAccrual       bool
	SnapshotAtDisplay    string
	SnapshotAtISO        string
	Filter               listFilterState
	FilterFacilityOption int64
	Facilities           []facilityOption
	HasFilters           bool
	EmptyFleet           bool
	Chips                []listChip
	Counters             []availabilityCounter
	Rows                 []containerListRow
	LoadOptions          []filterOption
	TripOptions          []filterOption
	TechOptions          []filterOption
	AvailabilityOptions  []filterOption
	ScanResult           *scanResultView
}

type scanResultView struct {
	Error        string
	NoCandidates bool
	Candidates   []scanCandidateView
}

type scanCandidateView struct {
	Normalized       string
	ValidFormat      bool
	ValidCheckDigit  bool
	HomoglyphWarning bool
	CanSearch        bool
	SearchURL        string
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
	PhotoID       int64
}

type surveyPhotoView struct {
	PhotoID          int64
	SurveyID         int64
	Verdict          string
	VerdictLabel     string
	Description      string
	CreatedAtDisplay string
}

type financeView struct {
	Visible              bool
	HasLease             bool
	Lessee               string
	IssuedOn             string
	ReturnedOn           string
	FreeDays             int
	DailyRateMinor       int64
	DailyRateText        string
	LeaseIssueEventID    int64
	LeaseReturnEventID   int64
	HasAccrual           bool
	AccrualNumber        string
	AccrualPaidDays      int
	AccrualFreeDays      int
	AccrualBaseMinor     int64
	AccrualVatMinor      int64
	AccrualTotalMinor    int64
	AccrualBaseText      string
	AccrualVatText       string
	AccrualTotalText     string
	AccrualIssueEventID  int64
	AccrualReturnEventID int64
}

type gateInFormState struct {
	FacilityID int64
	LoadStatus string
	FactDate   string
	Reason     string
}

type gateOutFormState struct {
	Submitted bool
	FactDate  string
	Reason    string
}

type tripAssignedFormState struct {
	Submitted  bool
	TripNumber string
	FactDate   string
	Reason     string
}

type tripReleasedFormState struct {
	Submitted     bool
	TripNumber    string
	PlannedActual string
	FactDate      string
	Reason        string
}

type inventoryFormState struct {
	Submitted      bool
	LocationMode   string
	FacilityID     int64
	LastFacilityID int64
	LoadStatus     string
	TripStatus     string
	TripNumber     string
	TechCondition  string
	FactDate       string
	Reason         string
}

type correctionFormState struct {
	Submitted      bool
	TargetEventID  int64
	LocationMode   string
	FacilityID     int64
	LastFacilityID int64
	LoadStatus     string
	TripStatus     string
	TripNumber     string
	TechCondition  string
	FactDate       string
	Reason         string
}

type activeLeaseView struct {
	ID       int64
	IssuedOn string
}

type pendingReviewView struct {
	ID              int64
	EventType       string
	EventTypeLabel  string
	PendingReason   string
	ReasonLabel     string
	FactDisplay     string
	Source          string
	SourceLabel     string
	ExternalID      string
	ExistingEventID int64
	RejectOnly      bool
	RejectOnlyNote  string
	CanReject       bool
}

type leaseIssueFormState struct {
	Submitted bool
	Lessee    string
	IssuedOn  string
	FreeDays  string
	RateMinor string
	RateRub   string
}

type leaseReturnFormState struct {
	Submitted  bool
	ReturnedOn string
	FacilityID int64
	LoadStatus string
}

type repairDispatchFormState struct {
	Submitted            bool
	ContractorFacilityID int64
	DispatchedAt         string
}

type repairCompleteFormState struct {
	Submitted         bool
	ResultCondition   string
	CompletedAt       string
	CostMinor         string
	CostRub           string
	Payer             string
	CompanyShareMinor string
	CompanyShareRub   string
}

type repairConfirmShareFormState struct {
	Submitted         bool
	JobID             int64
	Payer             string
	CompanyShareMinor string
	CompanyShareRub   string
}

type repairJobView struct {
	ID                 int64
	ContractorName     string
	DispatchedDisplay  string
	DispatchedISO      string
	Completed          bool
	CompletedDisplay   string
	CompletedISO       string
	ResultCondition    string
	ResultLabel        string
	CostKnown          bool
	CostMinor          int64
	CostText           string
	Payer              string
	ShareConfirmed     bool
	ShareMinor         int64
	ShareText          string
	ProposedShareValue string
}

type cardFormSubmission struct {
	GateIn         gateInFormState
	GateOut        gateOutFormState
	TripAssigned   tripAssignedFormState
	TripReleased   tripReleasedFormState
	Inventory      inventoryFormState
	Correction     correctionFormState
	LeaseIssue     leaseIssueFormState
	LeaseReturn    leaseReturnFormState
	RepairDispatch repairDispatchFormState
	RepairComplete repairCompleteFormState
	RepairConfirm  repairConfirmShareFormState
}

type cardPrimaryAction struct {
	Label   string
	Href    string
	Visible bool
}

type containerCardPage struct {
	Title                   string
	Shell                   shellData
	ContainerID             int64
	Number                  string
	SizeTypeCode            string
	Role                    string
	RoleLabel               string
	AvailabilityReason      string
	AvailabilityReasonLabel string
	AvailabilityLabel       string
	PrimaryAction           cardPrimaryAction
	LocationAxis            cardAxis
	LoadAxis                cardAxis
	TripAxis                cardAxis
	TechAxis                cardAxis
	Timeline                []timelineRow
	Facilities              []facilityOption
	CanRecordMovement       bool
	CanAssignTrip           bool
	CanReleaseTrip          bool
	CanInventory            bool
	CanCorrectOperational   bool
	CanCorrectFinancial     bool
	CanIssueLease           bool
	CanReturnLease          bool
	CanStartSurvey          bool
	CanViewPhoto            bool
	CanReadAccrual          bool
	CanReviewConflict       bool
	CanDispatchRepair       bool
	CanCompleteRepair       bool
	CanConfirmShare         bool
	ActiveLease             *activeLeaseView
	ActiveRepair            *repairJobView
	RepairJobs              []repairJobView
	ContractorFacilities    []facilityOption
	PendingReviews          []pendingReviewView
	SurveyPhotos            []surveyPhotoView
	CSRFToken               string
	FormToken               string
	Version                 int64
	Form                    gateInFormState
	GateOutForm             gateOutFormState
	TripAssignedForm        tripAssignedFormState
	TripReleasedForm        tripReleasedFormState
	InventoryForm           inventoryFormState
	CorrectionForm          correctionFormState
	LeaseIssueForm          leaseIssueFormState
	LeaseReturnForm         leaseReturnFormState
	RepairDispatchForm      repairDispatchFormState
	RepairCompleteForm      repairCompleteFormState
	RepairConfirmForm       repairConfirmShareFormState
	GateInError             string
	FormErrors              map[string]string
	Finance                 financeView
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
	snapshot, facilities, _, err := h.loadFleetSnapshotWithTime(ctx)
	return snapshot, facilities, err
}

func (h *containerHandlers) loadFleetSnapshotWithTime(ctx context.Context) ([]fleetSnapshotRow, []facilityOption, time.Time, error) {
	tx, err := h.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, time.Time{}, fmt.Errorf("begin fleet snapshot: %w", err)
	}
	defer tx.Rollback(context.Background())

	var snapshotAt time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&snapshotAt); err != nil {
		return nil, nil, time.Time{}, fmt.Errorf("read fleet snapshot time: %w", err)
	}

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
		return nil, nil, time.Time{}, fmt.Errorf("query fleet snapshot: %w", err)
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
			return nil, nil, time.Time{}, fmt.Errorf("scan fleet snapshot: %w", err)
		}
		snapshot = append(snapshot, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, time.Time{}, fmt.Errorf("read fleet snapshot: %w", err)
	}
	rows.Close()

	facilities, err := queryFacilities(ctx, tx)
	if err != nil {
		return nil, nil, time.Time{}, fmt.Errorf("query facilities: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, time.Time{}, fmt.Errorf("commit fleet snapshot: %w", err)
	}
	return snapshot, facilities, snapshotAt, nil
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
	page, err := h.buildListPage(r, role)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	renderHTMLTemplate(w, containerListTemplate, http.StatusOK, page)
}

func (h *containerHandlers) buildListPage(r *http.Request, role string) (containerListPage, error) {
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

	snapshot, facilities, snapshotAt, err := h.loadFleetSnapshotWithTime(r.Context())
	if err != nil {
		return containerListPage{}, fmt.Errorf("load fleet: %w", err)
	}
	snapshotDisplay, snapshotISO := formatTimestamp(snapshotAt)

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
	filterWithoutAvailability := filter
	filterWithoutAvailability.Availability = ""
	for _, item := range snapshot {
		state := effectiveAxisState(item)
		bucket := classifySnapshotRow(item)
		if matchesListFilter(item, state, bucket, filterWithoutAvailability, selectedFacilityID) {
			bucketCounts[bucket]++
		}
		if !matchesListFilter(item, state, bucket, filter, selectedFacilityID) {
			continue
		}
		rows = append(rows, buildListRow(item, state, bucket))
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

	shell := newShellData(r)
	shell.IncludeScanJS = h.scanActive()
	page := containerListPage{
		Title:                "Парк контейнеров - Kudabox",
		Shell:                shell,
		Role:                 role,
		RoleLabel:            ruRole(role),
		CanReadAccrual:       Can(role, ActionReadAccrual) && FieldVisible(role, FieldMoney),
		SnapshotAtDisplay:    snapshotDisplay,
		SnapshotAtISO:        snapshotISO,
		Filter:               filter,
		FilterFacilityOption: selectedFacilityID,
		Facilities:           facilities,
		HasFilters:           filter.active(),
		EmptyFleet:           len(snapshot) == 0 && !filter.active(),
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
	return page, nil
}

// handleContainerScan handles the optional local OCR upload form. It never
// writes container events, projection, reviews or photos; OCRService only logs
// a metadata-only container_scan audit row.
func (h *containerHandlers) handleContainerScan(w http.ResponseWriter, r *http.Request) {
	if !h.scanActive() {
		http.NotFound(w, r)
		return
	}
	if !h.available() {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	authorID, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	if err := Authorize(role, ActionReadCard, RecordScope{}); err != nil {
		WriteAuthError(w, err)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, photos.MaxBytes+scanMultipartOverhead)
	if err := r.ParseMultipartForm(scanMultipartMemory); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.renderScanResult(w, r, role, http.StatusBadRequest,
				scanResultError("Фото больше допустимого размера 10 МБ. Выберите файл меньшего размера."))
			return
		}
		h.renderScanResult(w, r, role, http.StatusBadRequest,
			scanResultError("Форма загрузки повреждена. Выберите фото JPEG или PNG и отправьте форму ещё раз."))
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	file, _, err := r.FormFile("photo")
	if err != nil {
		h.renderScanResult(w, r, role, http.StatusBadRequest,
			scanResultError("Выберите фото с номером контейнера (JPEG или PNG, до 10 МБ)."))
		return
	}
	defer file.Close()

	imageBytes, err := io.ReadAll(io.LimitReader(file, photos.MaxBytes+1))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.renderScanResult(w, r, role, http.StatusBadRequest,
				scanResultError("Фото больше допустимого размера 10 МБ. Выберите файл меньшего размера."))
			return
		}
		h.renderScanResult(w, r, role, http.StatusBadRequest,
			scanResultError("Не удалось прочитать фото. Выберите корректное изображение JPEG или PNG."))
		return
	}
	if int64(len(imageBytes)) > photos.MaxBytes {
		h.renderScanResult(w, r, role, http.StatusBadRequest,
			scanResultError("Фото больше допустимого размера 10 МБ. Выберите файл меньшего размера."))
		return
	}
	if len(imageBytes) == 0 {
		h.renderScanResult(w, r, role, http.StatusBadRequest,
			scanResultError("Файл пустой. Выберите фото JPEG или PNG."))
		return
	}

	candidates, scanErr := h.ocr.Scan(r.Context(), authorID, role, imageBytes)
	if scanErr != nil {
		h.renderScanResult(w, r, role, http.StatusBadRequest, scanResultError(scanErrorMessage(scanErr)))
		return
	}
	h.renderScanResult(w, r, role, http.StatusOK, buildScanResult(candidates))
}

func scanResultError(message string) *scanResultView {
	return &scanResultView{Error: message}
}

func buildScanResult(candidates []ai.NumberCandidate) *scanResultView {
	result := &scanResultView{}
	if len(candidates) == 0 {
		result.NoCandidates = true
		return result
	}
	result.Candidates = make([]scanCandidateView, 0, len(candidates))
	for _, candidate := range candidates {
		normalized := strings.TrimSpace(candidate.Normalized)
		view := scanCandidateView{
			Normalized:       normalized,
			ValidFormat:      candidate.ValidFormat,
			ValidCheckDigit:  candidate.ValidCheckDigit,
			HomoglyphWarning: candidate.HomoglyphWarning,
		}
		view.CanSearch = candidate.ValidFormat && candidate.ValidCheckDigit &&
			!candidate.HomoglyphWarning && normalized != ""
		if view.CanSearch {
			view.SearchURL = "/containers?q=" + url.QueryEscape(normalized)
		}
		result.Candidates = append(result.Candidates, view)
	}
	return result
}

func scanErrorMessage(err error) string {
	switch {
	case errors.Is(err, photos.ErrImageTooLarge):
		return "Фото больше допустимого размера 10 МБ. Выберите файл меньшего размера."
	case errors.Is(err, photos.ErrUnsupportedImage):
		return "Формат HEIC/HEIF/AVIF не поддерживается: выберите фото в формате JPEG или PNG."
	case errors.Is(err, photos.ErrTooManyPixels):
		return "Изображение слишком большое по числу пикселей. Уменьшите фото и повторите."
	case errors.Is(err, photos.ErrInvalidImage):
		return "Файл не является корректным изображением JPEG или PNG."
	case errors.Is(err, ai.ErrOCRDisabled), errors.Is(err, ai.ErrOCRUnavailable):
		return "Сканирование номера недоступно. Введите номер вручную."
	default:
		return "Не удалось распознать номер на фото. Введите номер вручную или повторите попытку."
	}
}

func (h *containerHandlers) renderScanResult(w http.ResponseWriter, r *http.Request, role string, status int, result *scanResultView) {
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("HX-Request")), "true") {
		var buf bytes.Buffer
		page := containerListPage{ScanResult: result}
		if err := containerListTemplate.ExecuteTemplate(&buf, "scan_result", page); err != nil {
			http.Error(w, "Внутренняя ошибка", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_, _ = buf.WriteTo(w)
		return
	}
	page, err := h.buildListPage(r, role)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	page.ScanResult = result
	renderHTMLTemplate(w, containerListTemplate, status, page)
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
		HasPendingReview:        r.HasPendingReview,
	}
}

func (r containerListRow) LocationBadgeClass() string {
	switch r.LocationMode {
	case "at_facility":
		return "status-info"
	case "in_transit":
		return "status-warn"
	default:
		return "status-neutral"
	}
}

func (r containerListRow) LoadBadgeClass() string {
	switch r.LoadStatus {
	case "full":
		return "status-info"
	case "empty":
		return "status-ok"
	default:
		return "status-neutral"
	}
}

func (r containerListRow) TripBadgeClass() string {
	switch r.TripStatus {
	case "active":
		return "status-info"
	default:
		return "status-neutral"
	}
}

func (r containerListRow) TechBadgeClass() string {
	switch r.TechCondition {
	case "ok":
		return "status-ok"
	case "damaged", "in_repair":
		return "status-danger"
	case "awaiting_survey":
		return "status-warn"
	default:
		return "status-neutral"
	}
}

func (r containerListRow) AvailabilityBadgeClass() string {
	switch r.AvailabilityBucket {
	case "idle":
		return "status-ok"
	case "in_use":
		return "status-info"
	case "on_review":
		return "status-warn"
	case "in_repair":
		return "status-danger"
	default:
		return "status-neutral"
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
	data, found, err := h.loadCardData(r.Context(), r, number, role, cardFormSubmission{})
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

func (h *containerHandlers) loadCardData(ctx context.Context, r *http.Request, number, role string, forms cardFormSubmission) (containerCardPage, bool, error) {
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

	canViewPhoto := Can(role, ActionViewPhoto)
	timeline, err := loadCardTimeline(ctx, tx, containerID, FieldVisible(role, FieldMoney), canViewPhoto)
	if err != nil {
		return containerCardPage{}, false, err
	}
	var surveyPhotos []surveyPhotoView
	if canViewPhoto {
		surveyPhotos, err = loadCardSurveyPhotos(ctx, tx, containerID)
		if err != nil {
			return containerCardPage{}, false, err
		}
	}
	facilities, err := queryFacilities(ctx, tx)
	if err != nil {
		return containerCardPage{}, false, fmt.Errorf("query facilities for card: %w", err)
	}
	finance, err := loadCardFinance(ctx, tx, containerID, role)
	if err != nil {
		return containerCardPage{}, false, err
	}
	activeLease, err := loadCardActiveLease(ctx, tx, containerID)
	if err != nil {
		return containerCardPage{}, false, err
	}
	pendingReviews, err := loadCardPendingReviews(ctx, tx, containerID, Can(role, ActionReviewOperationalConflict))
	if err != nil {
		return containerCardPage{}, false, err
	}
	activeRepair, repairJobs, err := loadCardRepairJobs(ctx, tx, containerID, role)
	if err != nil {
		return containerCardPage{}, false, err
	}
	surveyReturnConfirmed := false
	if techCondition == "awaiting_survey" && techEventID != nil {
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM container_events
				WHERE id = $1 AND container_id = $2 AND event_type = 'LEASE_RETURNED'
			)`, *techEventID, containerID).Scan(&surveyReturnConfirmed); err != nil {
			return containerCardPage{}, false, fmt.Errorf("check survey return event: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return containerCardPage{}, false, fmt.Errorf("commit card snapshot: %w", err)
	}

	csrfToken, err := CSRFToken(r)
	if err != nil {
		return containerCardPage{}, false, err
	}
	formToken, err := randomToken()
	if err != nil {
		return containerCardPage{}, false, fmt.Errorf("generate card form token: %w", err)
	}
	form := forms.GateIn
	if form.FacilityID == 0 && facilityID != nil {
		form.FacilityID = *facilityID
	}
	gateOutForm := forms.GateOut
	assignedForm := forms.TripAssigned
	releasedForm := forms.TripReleased
	if releasedForm.PlannedActual == "" {
		releasedForm.PlannedActual = "actual"
	}
	if !releasedForm.Submitted {
		releasedForm.TripNumber = tripNumber
	}
	inventoryForm := forms.Inventory
	if !inventoryForm.Submitted {
		inventoryForm.LocationMode = locationMode
		inventoryForm.LoadStatus = loadStatus
		inventoryForm.TripStatus = tripStatus
		inventoryForm.TripNumber = tripNumber
		inventoryForm.TechCondition = techCondition
		inventoryForm.FacilityID = axisEventID(facilityID)
		inventoryForm.LastFacilityID = axisEventID(lastFacilityID)
	}
	correctionForm := forms.Correction
	if !correctionForm.Submitted {
		correctionForm.LocationMode = locationMode
		correctionForm.LoadStatus = loadStatus
		correctionForm.TripStatus = tripStatus
		correctionForm.TripNumber = tripNumber
		correctionForm.TechCondition = techCondition
		correctionForm.FacilityID = axisEventID(facilityID)
		correctionForm.LastFacilityID = axisEventID(lastFacilityID)
	}
	leaseIssueForm := forms.LeaseIssue
	if !leaseIssueForm.Submitted && leaseIssueForm.FreeDays == "" {
		leaseIssueForm.FreeDays = "0"
	}
	leaseReturnForm := forms.LeaseReturn
	if !leaseReturnForm.Submitted {
		if leaseReturnForm.FacilityID == 0 && facilityID != nil {
			leaseReturnForm.FacilityID = *facilityID
		}
		if leaseReturnForm.LoadStatus == "" {
			leaseReturnForm.LoadStatus = "empty"
		}
	}
	repairDispatchForm := forms.RepairDispatch
	repairCompleteForm := forms.RepairComplete
	if !repairCompleteForm.Submitted && repairCompleteForm.ResultCondition == "" {
		repairCompleteForm.ResultCondition = "ok"
	}
	repairConfirmForm := forms.RepairConfirm
	var contractorFacilities []facilityOption
	for _, facility := range facilities {
		if facility.Type == "contractor" {
			contractorFacilities = append(contractorFacilities, facility)
		}
	}

	page := containerCardPage{
		Title:                   numberOut + " - Kudabox",
		Shell:                   newShellData(r),
		ContainerID:             containerID,
		Number:                  numberOut,
		SizeTypeCode:            sizeType,
		Role:                    role,
		RoleLabel:               ruRole(role),
		AvailabilityReason:      availability,
		AvailabilityReasonLabel: ruAvailabilityReason(availability),
		AvailabilityLabel:       ruAvailabilityReason(availability),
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
		Timeline:              timeline,
		Facilities:            facilities,
		CanRecordMovement:     Can(role, ActionRecordMovement),
		CanAssignTrip:         Can(role, ActionAssignTrip),
		CanReleaseTrip:        Can(role, ActionReleaseTrip),
		CanInventory:          Can(role, ActionOpeningInventory),
		CanCorrectOperational: Can(role, ActionCorrectOperational),
		CanCorrectFinancial:   Can(role, ActionCorrectFinancial),
		CanIssueLease:         Can(role, ActionIssueLease),
		CanReturnLease:        Can(role, ActionReturnLease),
		CanStartSurvey:        Can(role, ActionCompleteSurvey) && Can(role, ActionUploadPhoto) && surveyReturnConfirmed,
		CanViewPhoto:          canViewPhoto,
		CanReadAccrual:        Can(role, ActionReadAccrual) && FieldVisible(role, FieldMoney),
		CanReviewConflict:     Can(role, ActionReviewOperationalConflict),
		CanDispatchRepair:     Can(role, ActionDispatchRepair),
		CanCompleteRepair:     Can(role, ActionCompleteRepair),
		CanConfirmShare:       Can(role, ActionConfirmRepairShare) && FieldVisible(role, FieldCompanyShareMinor),
		ActiveLease:           activeLease,
		ActiveRepair:          activeRepair,
		RepairJobs:            repairJobs,
		ContractorFacilities:  contractorFacilities,
		PendingReviews:        pendingReviews,
		SurveyPhotos:          surveyPhotos,
		CSRFToken:             csrfToken,
		FormToken:             formToken,
		Version:               version,
		Form:                  form,
		GateOutForm:           gateOutForm,
		TripAssignedForm:      assignedForm,
		TripReleasedForm:      releasedForm,
		InventoryForm:         inventoryForm,
		CorrectionForm:        correctionForm,
		LeaseIssueForm:        leaseIssueForm,
		LeaseReturnForm:       leaseReturnForm,
		RepairDispatchForm:    repairDispatchForm,
		RepairCompleteForm:    repairCompleteForm,
		RepairConfirmForm:     repairConfirmForm,
		FormErrors:            map[string]string{},
		Finance:               finance,
	}
	page.PrimaryAction = primaryCardAction(role, page)
	return page, true, nil
}

func primaryCardAction(role string, page containerCardPage) cardPrimaryAction {
	switch role {
	case RoleDispatcher:
		switch {
		case page.CanInventory && !page.LocationAxis.HasEvent:
			return cardPrimaryAction{Label: "Провести начальную сверку", Href: "#inventory-heading", Visible: true}
		case page.CanRecordMovement && (page.LocationAxis.ValueCode == "unknown" || page.LocationAxis.ValueCode == "in_transit"):
			return cardPrimaryAction{Label: "Отметить прибытие", Href: "#gate-in-heading", Visible: true}
		case page.CanReleaseTrip && page.TripAxis.ValueCode == "active":
			return cardPrimaryAction{Label: "Снять назначение перевозки", Href: "#trip-released-heading", Visible: true}
		case page.CanAssignTrip && page.TripAxis.ValueCode != "active":
			return cardPrimaryAction{Label: "Назначить перевозку", Href: "#trip-assigned-heading", Visible: true}
		}
	case RoleLeaseManager:
		if page.CanIssueLease {
			return cardPrimaryAction{Label: "Выдать в аренду", Href: "#lease-issue-heading", Visible: true}
		}
	case RoleTerminalWorker:
		switch {
		case page.ActiveLease != nil && page.CanReturnLease:
			return cardPrimaryAction{Label: "Оформить возврат из аренды", Href: "#lease-return-heading", Visible: true}
		case page.CanStartSurvey:
			return cardPrimaryAction{
				Label:   "Оформить осмотр",
				Href:    "/containers/" + url.PathEscape(page.Number) + "/survey",
				Visible: true,
			}
		case page.ActiveRepair != nil && page.CanCompleteRepair:
			return cardPrimaryAction{Label: "Завершить ремонт", Href: "#repair-complete-heading", Visible: true}
		case page.ActiveRepair == nil && page.CanDispatchRepair &&
			(page.TechAxis.ValueCode == "damaged" || page.TechAxis.ValueCode == ""):
			return cardPrimaryAction{Label: "Передать в ремонт", Href: "#repair-dispatch-heading", Visible: true}
		}
	case RoleAccountant:
		if page.CanConfirmShare {
			for _, job := range page.RepairJobs {
				if job.Completed && !job.ShareConfirmed {
					return cardPrimaryAction{
						Label:   "Подтвердить долю компании",
						Href:    fmt.Sprintf("#repair-%d", job.ID),
						Visible: true,
					}
				}
			}
		}
		if page.CanReadAccrual {
			return cardPrimaryAction{
				Label:   "Открыть начисления",
				Href:    "/accruals?container=" + url.QueryEscape(page.Number),
				Visible: true,
			}
		}
	}
	return cardPrimaryAction{}
}

func loadCardTimeline(ctx context.Context, tx pgx.Tx, containerID int64, canViewPayload, canViewPhoto bool) ([]timelineRow, error) {
	// Event payloads can contain financial fields (repair cost/share/payer,
	// lease terms). Roles without view_money must not receive the payload from
	// PostgreSQL or render it in HTML.
	payloadColumn := "''::text"
	if canViewPayload {
		payloadColumn = "ce.payload::text"
	}
	photoColumn := "0::bigint"
	if canViewPhoto {
		photoColumn = `COALESCE((
			SELECT p.id
			FROM surveys s
			JOIN photos p ON p.survey_id = s.id
			WHERE ce.event_type = 'SURVEY_COMPLETED'
			  AND s.container_id = ce.container_id
			  AND s.id = CASE
			      WHEN coalesce(ce.payload->>'survey_id', '') ~ '^[0-9]+$'
			      THEN (ce.payload->>'survey_id')::bigint
			      ELSE NULL
			  END
			LIMIT 1
		), 0)`
	}
	query := fmt.Sprintf(`
		SELECT ce.id, ce.append_seq, ce.event_type, ce.planned_or_actual,
		       ce.fact_date, ce.date_only, ce.recorded_at,
		       COALESCE(u.username, ''), ce.source, COALESCE(ce.source_ref, ''),
		       ce.external_id, ce.reason, %s, %s
		FROM container_events ce
		LEFT JOIN users u ON u.id = ce.author_id
		WHERE ce.container_id = $1
		ORDER BY ce.append_seq ASC`, payloadColumn, photoColumn)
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
			&row.ExternalID, &row.Reason, &payload, &row.PhotoID,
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

func loadCardSurveyPhotos(ctx context.Context, tx pgx.Tx, containerID int64) ([]surveyPhotoView, error) {
	rows, err := tx.Query(ctx, `
		SELECT p.id, s.id, s.verdict, s.description, s.created_at
		FROM surveys s
		JOIN photos p ON p.survey_id = s.id
		WHERE s.container_id = $1
		ORDER BY s.id DESC`, containerID)
	if err != nil {
		return nil, fmt.Errorf("query survey photos for card: %w", err)
	}
	defer rows.Close()
	var list []surveyPhotoView
	for rows.Next() {
		var (
			item    surveyPhotoView
			created time.Time
		)
		if err := rows.Scan(&item.PhotoID, &item.SurveyID, &item.Verdict, &item.Description, &created); err != nil {
			return nil, fmt.Errorf("scan survey photo: %w", err)
		}
		item.VerdictLabel = ruSurveyVerdict(item.Verdict)
		item.CreatedAtDisplay, _ = formatTimestamp(created)
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read survey photos for card: %w", err)
	}
	return list, nil
}

func loadCardActiveLease(ctx context.Context, tx pgx.Tx, containerID int64) (*activeLeaseView, error) {
	var v activeLeaseView
	err := tx.QueryRow(ctx, `
		SELECT id, issued_on::text
		FROM leases
		WHERE container_id = $1 AND status = 'active'
		ORDER BY id DESC
		LIMIT 1`, containerID).Scan(&v.ID, &v.IssuedOn)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query active lease: %w", err)
	}
	return &v, nil
}

func loadCardPendingReviews(ctx context.Context, tx pgx.Tx, containerID int64, canReviewConflict bool) ([]pendingReviewView, error) {
	rows, err := tx.Query(ctx, `
		SELECT er.id,
		       COALESCE(er.candidate_payload->>'event_type', ''),
		       COALESCE(er.candidate_payload->>'pending_reason', ''),
		       COALESCE(er.candidate_payload->>'fact_date', ''),
		       COALESCE((er.candidate_payload->>'date_only')::boolean, FALSE),
		       er.source,
		       er.external_id,
		       CASE WHEN (er.candidate_payload->>'existing_event_id') ~ '^[0-9]+$'
		            THEN (er.candidate_payload->>'existing_event_id')::bigint
		            ELSE 0 END,
		       COALESCE(ce.container_id, 0)
		FROM event_reviews er
		LEFT JOIN container_events ce
		  ON ce.id = CASE WHEN (er.candidate_payload->>'existing_event_id') ~ '^[0-9]+$'
		                  THEN (er.candidate_payload->>'existing_event_id')::bigint
		                  ELSE NULL END
		WHERE er.container_id = $1 AND er.status = 'pending'
		ORDER BY er.id ASC`, containerID)
	if err != nil {
		return nil, fmt.Errorf("query pending reviews: %w", err)
	}
	defer rows.Close()

	var list []pendingReviewView
	for rows.Next() {
		var (
			item                pendingReviewView
			factRaw             string
			dateOnly            bool
			existingContainerID int64
		)
		if err := rows.Scan(
			&item.ID, &item.EventType, &item.PendingReason, &factRaw, &dateOnly,
			&item.Source, &item.ExternalID, &item.ExistingEventID, &existingContainerID,
		); err != nil {
			return nil, fmt.Errorf("scan pending review: %w", err)
		}
		item.EventTypeLabel = ruEventType(item.EventType)
		item.ReasonLabel = ruPendingReviewReason(item.PendingReason)
		item.FactDisplay = formatReviewFactTime(factRaw, dateOnly)
		item.SourceLabel = ruSource(item.Source)

		isOperational := isOperationalReviewEventType(item.EventType)
		isLeaseReturn := item.EventType == string(domain.EventLeaseReturned)
		isRepairReview := item.EventType == string(domain.EventRepairDispatched) || item.EventType == string(domain.EventRepairCompleted)
		isCrossContainer := existingContainerID > 0 && existingContainerID != containerID
		item.CanReject = canReviewConflict && (isOperational || isLeaseReturn || isRepairReview)

		switch {
		case isLeaseReturn:
			item.RejectOnly = true
			item.RejectOnlyNote = "Возврат из аренды (LEASE_RETURNED) на сверке можно только отклонить: принятие через операционную сверку недоступно, так как возврат закрывает аренду и создаёт начисление. Отклоните запись для снятия статуса «На сверке»; если возврат валиден, закройте аренду датой без конфликта с более поздними событиями либо передайте корректировку периода бухгалтеру."
		case isRepairReview:
			item.RejectOnly = true
			item.RejectOnlyNote = "Запись ремонта (REPAIR_DISPATCHED или REPAIR_COMPLETED) на сверке можно только отклонить: принятие через операционную сверку недоступно. Отклоните запись для снятия статуса «На сверке», затем повторите действие с актуальной формой карточки."
		case isCrossContainer:
			item.RejectOnly = true
			item.RejectOnlyNote = "Конфликт external_id между контейнерами можно только отклонить; принятие недоступно."
		}
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read pending reviews: %w", err)
	}
	return list, nil
}

func isOperationalReviewEventType(eventType string) bool {
	switch domain.EventType(eventType) {
	case domain.EventGateIn, domain.EventGateOut, domain.EventTripAssigned, domain.EventTripReleased, domain.EventCorrection:
		return true
	default:
		return false
	}
}

func ruPendingReviewReason(code string) string {
	switch code {
	case "late_or_ambiguous_fact":
		return "Поздний или неоднозначный факт (конфликт по дате)"
	case "external_id_conflict":
		return "Конфликт внешнего идентификатора (external_id)"
	default:
		return code
	}
}

func formatReviewFactTime(factRaw string, dateOnly bool) string {
	trimmed := strings.TrimSpace(factRaw)
	if trimmed == "" {
		return ""
	}
	if dateOnly {
		if t, err := time.Parse("2006-01-02", trimmed); err == nil {
			display, _ := formatFactTime(t, true)
			return display
		}
		return trimmed
	}
	if t, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		display, _ := formatFactTime(t, false)
		return display
	}
	return trimmed
}

func loadCardFinance(ctx context.Context, tx pgx.Tx, containerID int64, role string) (financeView, error) {
	f := financeView{Visible: FieldVisible(role, FieldMoney)}
	if !f.Visible {
		return f, nil
	}
	var (
		lessee, issuedOn, returnedOn string
		freeDays                     int
		dailyRate                    int64
		leaseIssueEventID            *int64
		leaseReturnEventID           *int64
	)
	err := tx.QueryRow(ctx, `
		SELECT lessee, issued_on::text, COALESCE(returned_on::text, ''), free_days, daily_rate_minor, issued_event_id, returned_event_id
		FROM leases
		WHERE container_id = $1
		ORDER BY (status = 'active') DESC, issued_on DESC, id DESC
		LIMIT 1`, containerID).Scan(&lessee, &issuedOn, &returnedOn, &freeDays, &dailyRate, &leaseIssueEventID, &leaseReturnEventID)
	if err == nil {
		f.HasLease = true
		if FieldVisible(role, FieldDailyRateMinor) {
			f.Lessee = lessee
			f.IssuedOn = issuedOn
			f.ReturnedOn = returnedOn
			f.FreeDays = freeDays
			f.DailyRateMinor = dailyRate
			f.DailyRateText = formatMoneyMinor(dailyRate, "RUB")
			f.LeaseIssueEventID = axisEventID(leaseIssueEventID)
			f.LeaseReturnEventID = axisEventID(leaseReturnEventID)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return f, fmt.Errorf("query card lease: %w", err)
	}

	var (
		number, currency                string
		paidDays, freeDaysApplied       int
		baseMinor, vatMinor, totalMinor int64
		accrualIssueID, accrualReturnID *int64
	)
	err = tx.QueryRow(ctx, `
		SELECT a.number, a.paid_days, a.free_days_applied, a.base_minor, a.vat_minor, a.total_minor, a.currency, a.issue_event_id, a.return_event_id
		FROM accruals a
		JOIN leases l ON l.id = a.lease_id
		WHERE l.container_id = $1
		ORDER BY a.id DESC
		LIMIT 1`, containerID).Scan(&number, &paidDays, &freeDaysApplied, &baseMinor, &vatMinor, &totalMinor, &currency, &accrualIssueID, &accrualReturnID)
	if err == nil {
		f.HasAccrual = true
		if FieldVisible(role, FieldTotalMinor) {
			f.AccrualNumber = number
			f.AccrualPaidDays = paidDays
			f.AccrualFreeDays = freeDaysApplied
			f.AccrualBaseMinor = baseMinor
			f.AccrualVatMinor = vatMinor
			f.AccrualTotalMinor = totalMinor
			f.AccrualBaseText = formatMoneyMinor(baseMinor, currency)
			f.AccrualVatText = formatMoneyMinor(vatMinor, currency)
			f.AccrualTotalText = formatMoneyMinor(totalMinor, currency)
			f.AccrualIssueEventID = axisEventID(accrualIssueID)
			f.AccrualReturnEventID = axisEventID(accrualReturnID)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return f, fmt.Errorf("query card accrual: %w", err)
	}

	return f, nil
}

func loadCardRepairJobs(ctx context.Context, tx pgx.Tx, containerID int64, role string) (*repairJobView, []repairJobView, error) {
	rows, err := tx.Query(ctx, `
		SELECT rj.id, COALESCE(f.name_display, ''),
		       rj.dispatched_at, rj.completed_at,
		       rj.cost_minor, rj.payer, rj.company_share_minor,
		       rj.result_condition, rj.share_confirmed_at
		FROM repair_jobs rj
		JOIN facilities f ON f.id = rj.contractor_facility_id
		WHERE rj.container_id = $1
		ORDER BY (rj.completed_at IS NULL) DESC, rj.id DESC`, containerID)
	if err != nil {
		return nil, nil, fmt.Errorf("query card repair jobs: %w", err)
	}
	defer rows.Close()

	canViewMoney := FieldVisible(role, FieldMoney)
	var jobs []repairJobView
	for rows.Next() {
		var (
			item             repairJobView
			dispatchedAt     time.Time
			completedAt      *time.Time
			costMinor        *int64
			payer            *string
			companyShare     *int64
			resultCondition  *string
			shareConfirmedAt *time.Time
		)
		if err := rows.Scan(
			&item.ID, &item.ContractorName,
			&dispatchedAt, &completedAt,
			&costMinor, &payer, &companyShare,
			&resultCondition, &shareConfirmedAt,
		); err != nil {
			return nil, nil, fmt.Errorf("scan card repair job: %w", err)
		}
		item.DispatchedDisplay, item.DispatchedISO = formatTimestamp(dispatchedAt)
		if completedAt != nil {
			item.Completed = true
			item.CompletedDisplay, item.CompletedISO = formatTimestamp(*completedAt)
		}
		if resultCondition != nil {
			item.ResultCondition = *resultCondition
			item.ResultLabel = ruRepairResult(*resultCondition)
		}
		if canViewMoney {
			if costMinor != nil {
				item.CostKnown = true
				item.CostMinor = *costMinor
				item.CostText = formatMoneyMinor(*costMinor, "RUB")
			}
			if payer != nil {
				item.Payer = *payer
			}
			if companyShare != nil && FieldVisible(role, FieldCompanyShareMinor) {
				item.ProposedShareValue = formatRubInput(*companyShare)
				if shareConfirmedAt != nil {
					item.ShareConfirmed = true
					item.ShareMinor = *companyShare
					item.ShareText = formatMoneyMinor(*companyShare, "RUB")
				}
			}
		}
		jobs = append(jobs, item)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate card repair jobs: %w", err)
	}
	var active *repairJobView
	for i := range jobs {
		if !jobs[i].Completed {
			active = &jobs[i]
			break
		}
	}
	return active, jobs, nil
}

func ruRepairResult(code string) string {
	switch code {
	case "ok":
		return "Исправен"
	case "damaged":
		return "Повреждён"
	default:
		return code
	}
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

func normalizedFormToken(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		token, err := randomToken()
		if err != nil {
			return "", fmt.Errorf("generate form token: %w", err)
		}
		return token, nil
	}
	if len(raw) > 128 {
		return "", fmt.Errorf("%w: form token is too long", containers.ErrInvalid)
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return "", fmt.Errorf("%w: invalid form token", containers.ErrInvalid)
	}
	return raw, nil
}

func formEventIdentity(kind, token string) (sourceRef, externalID string) {
	return kind + ":" + token, "form-" + kind + "-" + token
}

func parseOptionalPositiveID(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%w: invalid identifier %q", containers.ErrInvalid, raw)
	}
	return id, nil
}

func int64PtrFromForm(id int64) *int64 {
	if id <= 0 {
		return nil
	}
	value := id
	return &value
}

func authorizeCommandActor(ctx context.Context, tx *containers.Tx, actorID int64, action string, containerID, objectContainerID int64) error {
	var currentRole string
	err := tx.QueryRow(ctx, `SELECT role FROM users WHERE id = $1 AND is_active = TRUE`, actorID).Scan(&currentRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: actor is inactive or unknown", ErrForbidden)
	}
	if err != nil {
		return fmt.Errorf("load current actor role: %w", err)
	}
	return Authorize(currentRole, action, RecordScope{
		ContainerID:       containerID,
		ObjectContainerID: objectContainerID,
	})
}

func (h *containerHandlers) lookupContainerID(ctx context.Context, number string) (int64, error) {
	var containerID int64
	err := h.db.QueryRow(ctx, `SELECT id FROM containers WHERE container_number = $1`, number).Scan(&containerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: container %s", containers.ErrNotFound, number)
	}
	if err != nil {
		return 0, fmt.Errorf("lookup container %s: %w", number, err)
	}
	return containerID, nil
}

func verifyContainerCommandLock(ctx context.Context, tx *containers.Tx, locked containers.Container, actorID int64, action string, token OperationToken) error {
	if err := authorizeCommandActor(ctx, tx, actorID, action, locked.ID, locked.ID); err != nil {
		return err
	}
	var currentVersion int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE((SELECT version FROM container_state WHERE container_id = $1), 0)`,
		locked.ID).Scan(&currentVersion); err != nil {
		return fmt.Errorf("load current operation version: %w", err)
	}
	return ValidateOperationToken(token, currentVersion)
}

func (h *containerHandlers) executeContainerCommand(
	r *http.Request,
	number string,
	actorID int64,
	role, action, kind, formToken string,
	token OperationToken,
	source string,
	build func(ctx context.Context, tx *containers.Tx, locked containers.Container) (domain.Event, error),
) error {
	ctx := r.Context()
	containerID, err := h.lookupContainerID(ctx, number)
	if err != nil {
		return err
	}
	if err := AuthorizeRequest(r, action, RecordScope{
		ContainerID:       containerID,
		ObjectContainerID: containerID,
	}); err != nil {
		return err
	}
	operationToken, err := normalizedFormToken(formToken)
	if err != nil {
		return err
	}
	sourceRef, externalID := formEventIdentity(kind, operationToken)
	return h.gateway.WithCommand(ctx, containerID, containers.Actor{ID: actorID, Role: role}, func(tx *containers.Tx, locked containers.Container) error {
		if err := verifyContainerCommandLock(ctx, tx, locked, actorID, action, token); err != nil {
			return err
		}
		if locked.ContainerNumber != number {
			return fmt.Errorf("%w: container number mismatch", containers.ErrInvalid)
		}
		event, err := build(ctx, tx, locked)
		if err != nil {
			return err
		}
		_, _, err = h.store.AppendEvent(ctx, tx, locked.ID, actorID, source, sourceRef, externalID, event)
		return err
	})
}

func validateFacilitiesExist(ctx context.Context, tx *containers.Tx, ids ...*int64) error {
	for _, idPtr := range ids {
		if idPtr == nil {
			continue
		}
		if *idPtr <= 0 {
			return fmt.Errorf("%w: facility id must be positive", containers.ErrInvalid)
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM facilities WHERE id = $1)`, *idPtr).Scan(&exists); err != nil {
			return fmt.Errorf("validate facility %d: %w", *idPtr, err)
		}
		if !exists {
			return fmt.Errorf("%w: unknown facility %d", containers.ErrInvalid, *idPtr)
		}
	}
	return nil
}

func parseAxisFormState(r *http.Request, includeTech bool) (inventoryFormState, error) {
	state := inventoryFormState{
		Submitted:    true,
		LocationMode: strings.ToLower(strings.TrimSpace(r.PostFormValue("location_mode"))),
		LoadStatus:   strings.ToLower(strings.TrimSpace(r.PostFormValue("load_status"))),
		TripStatus:   strings.ToLower(strings.TrimSpace(r.PostFormValue("trip_status"))),
		TripNumber:   strings.TrimSpace(r.PostFormValue("trip_number")),
	}
	if includeTech {
		state.TechCondition = strings.ToLower(strings.TrimSpace(r.PostFormValue("tech_condition")))
	}
	facilityID, err := parseOptionalPositiveID(r.PostFormValue("facility_id"))
	if err != nil {
		return state, err
	}
	lastFacilityID, err := parseOptionalPositiveID(r.PostFormValue("last_facility_id"))
	if err != nil {
		return state, err
	}
	state.FacilityID = facilityID
	state.LastFacilityID = lastFacilityID
	return state, nil
}

type currentOperationalAxes struct {
	LocationMode   string
	FacilityID     *int64
	LastFacilityID *int64
	LoadStatus     string
	TripStatus     string
	TripNumber     string
}

func loadCurrentOperationalAxes(ctx context.Context, tx *containers.Tx, containerID int64) (currentOperationalAxes, error) {
	state := currentOperationalAxes{
		LocationMode: "unknown",
		LoadStatus:   "unknown",
		TripStatus:   "none",
	}
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(location_mode, 'unknown'), facility_id, last_facility_id,
		       COALESCE(load_status, 'unknown'), COALESCE(trip_status, 'none'), COALESCE(trip_number, '')
		FROM container_state WHERE container_id = $1`, containerID).Scan(
		&state.LocationMode, &state.FacilityID, &state.LastFacilityID,
		&state.LoadStatus, &state.TripStatus, &state.TripNumber,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return currentOperationalAxes{}, fmt.Errorf("load current operational axes: %w", err)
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
	return state, nil
}

func optionalIDText(id *int64) string {
	if id == nil || *id <= 0 {
		return ""
	}
	return strconv.FormatInt(*id, 10)
}

func rejectAccountantOperationalChanges(r *http.Request, current currentOperationalAxes) error {
	forbidden := func(field string) error {
		return fmt.Errorf("%w: accountant cannot change operational axis %s", ErrForbidden, field)
	}
	postedValue := func(field string) (string, bool) {
		values, present := r.PostForm[field]
		if !present || len(values) == 0 {
			return "", present
		}
		return strings.TrimSpace(values[len(values)-1]), true
	}
	for _, check := range []struct {
		field   string
		current string
		lower   bool
	}{
		{field: "location_mode", current: current.LocationMode, lower: true},
		{field: "load_status", current: current.LoadStatus, lower: true},
		{field: "trip_status", current: current.TripStatus, lower: true},
		{field: "trip_number", current: strings.TrimSpace(current.TripNumber)},
	} {
		posted, present := postedValue(check.field)
		if !present {
			continue
		}
		expected := strings.TrimSpace(check.current)
		if check.lower {
			posted = strings.ToLower(posted)
			expected = strings.ToLower(expected)
		}
		if posted != expected {
			return forbidden(check.field)
		}
	}
	for _, check := range []struct {
		field   string
		current *int64
	}{
		{field: "facility_id", current: current.FacilityID},
		{field: "last_facility_id", current: current.LastFacilityID},
	} {
		posted, present := postedValue(check.field)
		if !present {
			continue
		}
		expected := optionalIDText(check.current)
		if posted == "" {
			if expected != "" {
				return forbidden(check.field)
			}
			continue
		}
		id, err := strconv.ParseInt(posted, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != expected {
			return forbidden(check.field)
		}
	}
	return nil
}

func (h *containerHandlers) respondContainerCommandError(w http.ResponseWriter, r *http.Request, number, role, formKey string, forms cardFormSubmission, err error) {
	switch {
	case errors.Is(err, ErrStaleOperation), errors.Is(err, ErrInvalidOperationToken),
		errors.Is(err, ErrForbidden), errors.Is(err, ErrUnauthenticated):
		WriteAuthError(w, err)
	case errors.Is(err, containers.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, containers.ErrConflict):
		h.renderCardFormError(w, r, number, role, forms, formKey, http.StatusConflict, "Запись отправлена на сверку и не изменила состояние контейнера")
	case errors.Is(err, containers.ErrDuplicate):
		h.renderCardFormError(w, r, number, role, forms, formKey, http.StatusConflict, "Такая запись уже существует")
	case errors.Is(err, containers.ErrInvalid):
		h.renderCardFormError(w, r, number, role, forms, formKey, http.StatusBadRequest, "Проверьте данные формы")
	default:
		WriteAuthError(w, fmt.Errorf("container command: %w", err))
	}
}

func (h *containerHandlers) renderCardFormError(w http.ResponseWriter, r *http.Request, number, role string, forms cardFormSubmission, formKey string, status int, message string) {
	data, found, err := h.loadCardData(r.Context(), r, number, role, forms)
	if err != nil {
		WriteAuthError(w, fmt.Errorf("load container card: %w", err))
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	if formKey == "gate-in" {
		data.GateInError = message
	} else {
		data.FormErrors[formKey] = message
	}
	renderHTMLTemplate(w, containerCardTemplate, status, data)
}

func redirectToCard(w http.ResponseWriter, r *http.Request, number string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/containers/"+url.PathEscape(number), http.StatusSeeOther)
}

func (h *containerHandlers) handleGateOut(w http.ResponseWriter, r *http.Request) {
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
		h.renderCardFormError(w, r, number, role, cardFormSubmission{GateOut: gateOutFormState{Submitted: true}}, "gate-out", http.StatusBadRequest, "Некорректная форма")
		return
	}
	form := gateOutFormState{
		Submitted: true,
		FactDate:  strings.TrimSpace(r.PostFormValue("fact_date")),
		Reason:    strings.TrimSpace(r.PostFormValue("reason")),
	}
	forms := cardFormSubmission{GateOut: form}
	factDate, dateOnly, parseErr := parseFactDateInput(form.FactDate)
	if parseErr != nil {
		h.renderCardFormError(w, r, number, role, forms, "gate-out", http.StatusBadRequest, "Укажите дату факта в формате ГГГГ-ММ-ДД")
		return
	}
	err = h.executeContainerCommand(r, number, actorID, role, ActionRecordMovement, "gate-out", strings.TrimSpace(r.PostFormValue("form_token")), token, "form",
		func(context.Context, *containers.Tx, containers.Container) (domain.Event, error) {
			return domain.Event{
				Type:     domain.EventGateOut,
				Planned:  domain.Actual,
				FactDate: factDate,
				DateOnly: dateOnly,
				Reason:   form.Reason,
				Payload:  json.RawMessage(`{}`),
			}, nil
		})
	if err != nil {
		h.respondContainerCommandError(w, r, number, role, "gate-out", forms, err)
		return
	}
	setFlash(w, r, "event_saved")
	redirectToCard(w, r, number)
}

func (h *containerHandlers) handleTripAssigned(w http.ResponseWriter, r *http.Request) {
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
		h.renderCardFormError(w, r, number, role, cardFormSubmission{TripAssigned: tripAssignedFormState{Submitted: true}}, "trip-assigned", http.StatusBadRequest, "Некорректная форма")
		return
	}
	form := tripAssignedFormState{
		Submitted:  true,
		TripNumber: strings.TrimSpace(r.PostFormValue("trip_number")),
		FactDate:   strings.TrimSpace(r.PostFormValue("fact_date")),
		Reason:     strings.TrimSpace(r.PostFormValue("reason")),
	}
	forms := cardFormSubmission{TripAssigned: form}
	if form.TripNumber == "" {
		h.renderCardFormError(w, r, number, role, forms, "trip-assigned", http.StatusBadRequest, "Укажите номер перевозки")
		return
	}
	factDate, dateOnly, parseErr := parseFactDateInput(form.FactDate)
	if parseErr != nil {
		h.renderCardFormError(w, r, number, role, forms, "trip-assigned", http.StatusBadRequest, "Укажите дату факта в формате ГГГГ-ММ-ДД")
		return
	}
	payload, err := json.Marshal(domain.TripAssignedPayload{TripNumber: form.TripNumber})
	if err != nil {
		WriteAuthError(w, fmt.Errorf("encode trip assigned payload: %w", err))
		return
	}
	err = h.executeContainerCommand(r, number, actorID, role, ActionAssignTrip, "trip-assigned", strings.TrimSpace(r.PostFormValue("form_token")), token, "form",
		func(context.Context, *containers.Tx, containers.Container) (domain.Event, error) {
			return domain.Event{
				Type:     domain.EventTripAssigned,
				Planned:  domain.Planned,
				FactDate: factDate,
				DateOnly: dateOnly,
				Reason:   form.Reason,
				Payload:  payload,
			}, nil
		})
	if err != nil {
		h.respondContainerCommandError(w, r, number, role, "trip-assigned", forms, err)
		return
	}
	setFlash(w, r, "event_saved")
	redirectToCard(w, r, number)
}

func (h *containerHandlers) handleTripReleased(w http.ResponseWriter, r *http.Request) {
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
		h.renderCardFormError(w, r, number, role, cardFormSubmission{TripReleased: tripReleasedFormState{Submitted: true}}, "trip-released", http.StatusBadRequest, "Некорректная форма")
		return
	}
	planned := strings.ToLower(strings.TrimSpace(r.PostFormValue("planned_or_actual")))
	if planned == "" {
		planned = string(domain.Actual)
	}
	form := tripReleasedFormState{
		Submitted:     true,
		TripNumber:    strings.TrimSpace(r.PostFormValue("trip_number")),
		PlannedActual: planned,
		FactDate:      strings.TrimSpace(r.PostFormValue("fact_date")),
		Reason:        strings.TrimSpace(r.PostFormValue("reason")),
	}
	forms := cardFormSubmission{TripReleased: form}
	if form.TripNumber == "" {
		h.renderCardFormError(w, r, number, role, forms, "trip-released", http.StatusBadRequest, "Укажите номер перевозки")
		return
	}
	if form.Reason == "" {
		h.renderCardFormError(w, r, number, role, forms, "trip-released", http.StatusBadRequest, "Укажите причину снятия перевозки")
		return
	}
	if planned != string(domain.Planned) && planned != string(domain.Actual) {
		h.renderCardFormError(w, r, number, role, forms, "trip-released", http.StatusBadRequest, "Выберите плановое или фактическое снятие")
		return
	}
	factDate, dateOnly, parseErr := parseFactDateInput(form.FactDate)
	if parseErr != nil {
		h.renderCardFormError(w, r, number, role, forms, "trip-released", http.StatusBadRequest, "Укажите дату факта в формате ГГГГ-ММ-ДД")
		return
	}
	payload, err := json.Marshal(domain.TripReleasedPayload{TripNumber: form.TripNumber})
	if err != nil {
		WriteAuthError(w, fmt.Errorf("encode trip released payload: %w", err))
		return
	}
	err = h.executeContainerCommand(r, number, actorID, role, ActionReleaseTrip, "trip-released", strings.TrimSpace(r.PostFormValue("form_token")), token, "form",
		func(context.Context, *containers.Tx, containers.Container) (domain.Event, error) {
			return domain.Event{
				Type:     domain.EventTripReleased,
				Planned:  domain.PlannedActual(planned),
				FactDate: factDate,
				DateOnly: dateOnly,
				Reason:   form.Reason,
				Payload:  payload,
			}, nil
		})
	if err != nil {
		h.respondContainerCommandError(w, r, number, role, "trip-released", forms, err)
		return
	}
	setFlash(w, r, "event_saved")
	redirectToCard(w, r, number)
}

func (h *containerHandlers) handleInventoryConfirmed(w http.ResponseWriter, r *http.Request) {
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
		h.renderCardFormError(w, r, number, role, cardFormSubmission{Inventory: inventoryFormState{Submitted: true}}, "inventory", http.StatusBadRequest, "Некорректная форма")
		return
	}
	form, parseErr := parseAxisFormState(r, true)
	form.FactDate = strings.TrimSpace(r.PostFormValue("fact_date"))
	form.Reason = strings.TrimSpace(r.PostFormValue("reason"))
	forms := cardFormSubmission{Inventory: form}
	if parseErr != nil {
		h.renderCardFormError(w, r, number, role, forms, "inventory", http.StatusBadRequest, "Проверьте числовые поля площадок")
		return
	}
	factDate, dateOnly, parseErr := parseFactDateInput(form.FactDate)
	if parseErr != nil {
		h.renderCardFormError(w, r, number, role, forms, "inventory", http.StatusBadRequest, "Укажите дату факта в формате ГГГГ-ММ-ДД")
		return
	}
	facilityID := int64PtrFromForm(form.FacilityID)
	lastFacilityID := int64PtrFromForm(form.LastFacilityID)
	err = h.executeContainerCommand(r, number, actorID, role, ActionOpeningInventory, "inventory", strings.TrimSpace(r.PostFormValue("form_token")), token, "inventory",
		func(ctx context.Context, tx *containers.Tx, _ containers.Container) (domain.Event, error) {
			if err := validateFacilitiesExist(ctx, tx, facilityID, lastFacilityID); err != nil {
				return domain.Event{}, err
			}
			payload, err := json.Marshal(domain.InventoryConfirmedPayload{
				LocationMode:   form.LocationMode,
				FacilityID:     facilityID,
				LastFacilityID: lastFacilityID,
				LoadStatus:     form.LoadStatus,
				TripStatus:     form.TripStatus,
				TripNumber:     form.TripNumber,
				TechCondition:  form.TechCondition,
			})
			if err != nil {
				return domain.Event{}, fmt.Errorf("encode inventory payload: %w", err)
			}
			return domain.Event{
				Type:     domain.EventInventoryConfirmed,
				Planned:  domain.Actual,
				FactDate: factDate,
				DateOnly: dateOnly,
				Reason:   form.Reason,
				Payload:  payload,
			}, nil
		})
	if err != nil {
		h.respondContainerCommandError(w, r, number, role, "inventory", forms, err)
		return
	}
	setFlash(w, r, "event_saved")
	redirectToCard(w, r, number)
}

func correctionActionForRole(role string) (string, bool) {
	switch role {
	case RoleDispatcher:
		return ActionCorrectOperational, true
	case RoleAccountant:
		return ActionCorrectFinancial, true
	default:
		return "", false
	}
}

func operationalCorrectionSourceEvent(eventType domain.EventType) bool {
	switch eventType {
	case domain.EventGateIn, domain.EventGateOut, domain.EventTripAssigned,
		domain.EventTripReleased, domain.EventInventoryConfirmed, domain.EventCorrection:
		return true
	default:
		return false
	}
}

var correctionProtectedFields = []string{
	"tech_condition", "cost_minor", "company_share_minor", "daily_rate_minor",
	"base_minor", "vat_minor", "total_minor", "payer", "amount", "amount_minor",
	"terms", "lease_terms",
}

func (h *containerHandlers) handleCorrection(w http.ResponseWriter, r *http.Request) {
	if !h.available() {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	actorID, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	action, ok := correctionActionForRole(role)
	if !ok {
		WriteAuthError(w, ErrForbidden)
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
		h.renderCardFormError(w, r, number, role, cardFormSubmission{Correction: correctionFormState{Submitted: true}}, "correction", http.StatusBadRequest, "Некорректная форма")
		return
	}
	if role == RoleDispatcher {
		for _, field := range correctionProtectedFields {
			if strings.TrimSpace(r.PostFormValue(field)) != "" {
				WriteAuthError(w, ErrForbidden)
				return
			}
		}
	}
	targetEventID, parseErr := parseOptionalPositiveID(r.PostFormValue("target_event_id"))
	if parseErr != nil || targetEventID <= 0 {
		h.renderCardFormError(w, r, number, role, cardFormSubmission{Correction: correctionFormState{Submitted: true}}, "correction", http.StatusBadRequest, "Выберите исходное событие")
		return
	}
	axisForm, parseErr := parseAxisFormState(r, role == RoleAccountant)
	form := correctionFormState{
		Submitted:      true,
		TargetEventID:  targetEventID,
		LocationMode:   axisForm.LocationMode,
		FacilityID:     axisForm.FacilityID,
		LastFacilityID: axisForm.LastFacilityID,
		LoadStatus:     axisForm.LoadStatus,
		TripStatus:     axisForm.TripStatus,
		TripNumber:     axisForm.TripNumber,
		TechCondition:  axisForm.TechCondition,
		FactDate:       strings.TrimSpace(r.PostFormValue("fact_date")),
		Reason:         strings.TrimSpace(r.PostFormValue("reason")),
	}
	forms := cardFormSubmission{Correction: form}
	if parseErr != nil {
		h.renderCardFormError(w, r, number, role, forms, "correction", http.StatusBadRequest, "Проверьте числовые поля площадок")
		return
	}
	if form.Reason == "" {
		h.renderCardFormError(w, r, number, role, forms, "correction", http.StatusBadRequest, "Укажите причину корректировки")
		return
	}
	factDate, dateOnly, parseErr := parseFactDateInput(form.FactDate)
	if parseErr != nil {
		h.renderCardFormError(w, r, number, role, forms, "correction", http.StatusBadRequest, "Укажите дату факта в формате ГГГГ-ММ-ДД")
		return
	}
	ctx := r.Context()
	containerID, err := h.lookupContainerID(ctx, number)
	if err != nil {
		h.respondContainerCommandError(w, r, number, role, "correction", forms, err)
		return
	}
	if err := AuthorizeRequest(r, action, RecordScope{
		ContainerID:       containerID,
		ObjectContainerID: containerID,
	}); err != nil {
		WriteAuthError(w, err)
		return
	}
	operationToken, err := normalizedFormToken(strings.TrimSpace(r.PostFormValue("form_token")))
	if err != nil {
		h.respondContainerCommandError(w, r, number, role, "correction", forms, err)
		return
	}
	sourceRef, externalID := formEventIdentity("correction", operationToken)
	err = h.gateway.WithCommand(ctx, containerID, containers.Actor{ID: actorID, Role: role}, func(tx *containers.Tx, locked containers.Container) error {
		var currentRole string
		if err := tx.QueryRow(ctx, `SELECT role FROM users WHERE id = $1 AND is_active = TRUE`, actorID).Scan(&currentRole); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: actor is inactive or unknown", ErrForbidden)
			}
			return fmt.Errorf("load current actor role: %w", err)
		}
		var targetType string
		var targetContainerID int64
		err := tx.QueryRow(ctx, `SELECT container_id, event_type FROM container_events WHERE id = $1`, targetEventID).Scan(&targetContainerID, &targetType)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: target event %d not found", containers.ErrInvalid, targetEventID)
		}
		if err != nil {
			return fmt.Errorf("load correction target event %d: %w", targetEventID, err)
		}
		if err := Authorize(currentRole, action, RecordScope{
			ContainerID:       locked.ID,
			ObjectContainerID: targetContainerID,
		}); err != nil {
			return err
		}
		if currentRole == RoleDispatcher && !operationalCorrectionSourceEvent(domain.EventType(targetType)) {
			return fmt.Errorf("%w: dispatcher cannot correct source event type %s", ErrForbidden, targetType)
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
		payloadLocationMode := form.LocationMode
		payloadFacilityID := int64PtrFromForm(form.FacilityID)
		payloadLastFacilityID := int64PtrFromForm(form.LastFacilityID)
		payloadLoadStatus := form.LoadStatus
		payloadTripStatus := form.TripStatus
		payloadTripNumber := form.TripNumber
		techCondition := form.TechCondition
		switch currentRole {
		case RoleAccountant:
			currentAxes, err := loadCurrentOperationalAxes(ctx, tx, locked.ID)
			if err != nil {
				return err
			}
			if err := rejectAccountantOperationalChanges(r, currentAxes); err != nil {
				return err
			}
			payloadLocationMode = currentAxes.LocationMode
			payloadFacilityID = currentAxes.FacilityID
			payloadLastFacilityID = currentAxes.LastFacilityID
			payloadLoadStatus = currentAxes.LoadStatus
			payloadTripStatus = currentAxes.TripStatus
			payloadTripNumber = currentAxes.TripNumber
		case RoleDispatcher:
			if err := tx.QueryRow(ctx, `
				SELECT COALESCE((SELECT tech_condition FROM container_state WHERE container_id = $1), 'unknown')`,
				locked.ID).Scan(&techCondition); err != nil {
				return fmt.Errorf("load current tech condition: %w", err)
			}
		}
		if err := validateFacilitiesExist(ctx, tx, payloadFacilityID, payloadLastFacilityID); err != nil {
			return err
		}
		payload, err := json.Marshal(domain.CorrectionPayload{
			TargetEventID:  targetEventID,
			LocationMode:   payloadLocationMode,
			FacilityID:     payloadFacilityID,
			LastFacilityID: payloadLastFacilityID,
			LoadStatus:     payloadLoadStatus,
			TripStatus:     payloadTripStatus,
			TripNumber:     payloadTripNumber,
			TechCondition:  techCondition,
		})
		if err != nil {
			return fmt.Errorf("encode correction payload: %w", err)
		}
		event := domain.Event{
			Type:     domain.EventCorrection,
			Planned:  domain.Actual,
			FactDate: factDate,
			DateOnly: dateOnly,
			Reason:   form.Reason,
			Payload:  payload,
		}
		_, _, err = h.store.AppendEvent(ctx, tx, locked.ID, actorID, "form", sourceRef, externalID, event)
		return err
	})
	if err != nil {
		h.respondContainerCommandError(w, r, number, role, "correction", forms, err)
		return
	}
	setFlash(w, r, "event_saved")
	redirectToCard(w, r, number)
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

	operationToken, err := normalizedFormToken(strings.TrimSpace(r.PostFormValue("form_token")))
	if err != nil {
		h.renderCardError(w, r, number, role, form, http.StatusBadRequest, "Проверьте данные формы прибытия")
		return
	}
	sourceRef, externalID := formEventIdentity("gate-in", operationToken)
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
		setFlash(w, r, "event_saved")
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
	h.renderCardFormError(w, r, number, role, cardFormSubmission{GateIn: form}, "gate-in", status, message)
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
