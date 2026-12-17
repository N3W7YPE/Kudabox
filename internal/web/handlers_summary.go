package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/ai"
	"kudabox/internal/domain"
)

//go:embed templates/layout.html templates/summary.html
var summaryTemplateFiles embed.FS

var summaryTemplate = template.Must(template.ParseFS(
	summaryTemplateFiles, "templates/layout.html", "templates/summary.html"))

type summaryHandlers struct {
	db    *pgxpool.Pool
	cards *containerHandlers
	ai    *ai.Service
}

func newSummaryHandlers(deps Deps, cards *containerHandlers) *summaryHandlers {
	if cards == nil {
		cards = newContainerHandlers(deps)
	}
	return &summaryHandlers{db: deps.DB, cards: cards, ai: deps.AI}
}

type summaryBucketView struct {
	Key         string
	Label       string
	Count       int
	Href        string
	Description string
}

type summaryRepairRow struct {
	ID                int64
	ContainerID       int64
	ContainerNumber   string
	ContractorName    string
	CompletedDisplay  string
	CompletedISO      string
	ResultLabel       string
	Payer             string
	CostText          string
	Pending           bool
	ShareConfirmed    bool
	CompanyShareMinor int64
	CompanyShareText  string
}

type summaryExpenseView struct {
	Visible        bool
	From           string
	To             string
	Timezone       string
	ConfirmedMinor int64
	ConfirmedText  string
	ConfirmedCount int
	PendingCount   int
	Rows           []summaryRepairRow
}

type importantItem struct {
	Key   string
	Label string
	Count int
	Href  string
}

type summaryPageData struct {
	Title              string
	Shell              shellData
	RoleLabel          string
	CanReadAccrual     bool
	SnapshotAtDisplay  string
	SnapshotAtISO      string
	FleetTotal         int
	BucketSum          int
	Buckets            []summaryBucketView
	Important          []importantItem
	Expense            summaryExpenseView
	BriefText          string
	BriefSource        string
	BriefError         string
	BriefExplainHref   string
	AIExplainAvailable bool
}

func buildBriefFacts(items []importantItem, canViewExpense bool) []ai.BriefFact {
	facts := make([]ai.BriefFact, 0, len(items))
	for _, item := range items {
		if item.Key == "repairs_pending" && !canViewExpense {
			continue
		}
		facts = append(facts, ai.BriefFact{
			Key:   item.Key,
			Label: item.Label,
			Count: item.Count,
		})
	}
	return facts
}

func summaryExplainHref(query url.Values) string {
	values := url.Values{}
	if from := strings.TrimSpace(query.Get("from")); from != "" {
		values.Set("from", from)
	}
	if to := strings.TrimSpace(query.Get("to")); to != "" {
		values.Set("to", to)
	}
	values.Set("explain", "1")
	return "/summary?" + values.Encode()
}

const briefGenericFallbackError = "ИИ-объяснение недоступно, показан шаблон по правилам."

func buildImportantItems(snapshot []fleetSnapshotRow, counts map[domain.Bucket]int, expense summaryExpenseView, canViewExpense bool) []importantItem {
	awaitingSurvey := 0
	damaged := 0
	for _, row := range snapshot {
		switch row.TechCondition {
		case "awaiting_survey":
			awaitingSurvey++
		case "damaged":
			damaged++
		}
	}

	items := make([]importantItem, 0, 5)
	if count := counts[domain.BucketOnReview]; count > 0 {
		items = append(items, importantItem{
			Key:   "on_review",
			Label: "контейнеры на сверке/конфликте",
			Count: count,
			Href:  "/containers?availability=on_review",
		})
	}
	if awaitingSurvey > 0 {
		items = append(items, importantItem{
			Key:   "awaiting_survey",
			Label: "контейнеры, ждущие осмотра",
			Count: awaitingSurvey,
			Href:  "/containers?tech=awaiting_survey",
		})
	}
	if damaged > 0 {
		items = append(items, importantItem{
			Key:   "damaged",
			Label: "повреждённые контейнеры",
			Count: damaged,
			Href:  "/containers?tech=damaged",
		})
	}
	if count := counts[domain.BucketInRepair]; count > 0 {
		items = append(items, importantItem{
			Key:   "in_repair",
			Label: "контейнеры в ремонте",
			Count: count,
			Href:  "/containers?availability=in_repair",
		})
	}
	if canViewExpense && expense.PendingCount > 0 {
		query := url.Values{}
		if expense.From != "" {
			query.Set("from", expense.From)
		}
		if expense.To != "" {
			query.Set("to", expense.To)
		}
		href := "/summary"
		if encoded := query.Encode(); encoded != "" {
			href += "?" + encoded
		}
		href += "#summary-expenses-heading"
		items = append(items, importantItem{
			Key:   "repairs_pending",
			Label: "ремонты, ожидающие подтверждения доли, за выбранный период",
			Count: expense.PendingCount,
			Href:  href,
		})
	}
	return items
}

func (h *summaryHandlers) handleSummary(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.db == nil || h.cards == nil {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	actorID, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	if err := Authorize(role, ActionReadSummary, RecordScope{}); err != nil {
		WriteAuthError(w, err)
		return
	}

	snapshot, _, snapshotAt, err := h.cards.loadFleetSnapshotWithTime(r.Context())
	if err != nil {
		WriteAuthError(w, fmt.Errorf("load summary snapshot: %w", err))
		return
	}
	counts := map[domain.Bucket]int{}
	for _, item := range snapshot {
		counts[classifySnapshotRow(item)]++
	}
	sum := 0
	for _, count := range counts {
		sum += count
	}
	snapshotDisplay, snapshotISO := formatTimestamp(snapshotAt)
	page := summaryPageData{
		Title:             "Сводка по парку - Kudabox",
		Shell:             newShellData(r),
		RoleLabel:         ruRole(role),
		CanReadAccrual:    Can(role, ActionReadAccrual) && FieldVisible(role, FieldMoney),
		SnapshotAtDisplay: snapshotDisplay,
		SnapshotAtISO:     snapshotISO,
		FleetTotal:        len(snapshot),
		BucketSum:         sum,
	}

	descriptions := map[domain.Bucket]string{
		domain.BucketOnReview:    "Неразрешённые спорные записи и противоречивые данные",
		domain.BucketInRepair:    "Активный ремонт или состояние «В ремонте»",
		domain.BucketInUse:       "Активное назначение, путь или аренда",
		domain.BucketIdle:        "Исправен на площадке оператора без активных операций",
		domain.BucketUnavailable: "Ожидание осмотра, неизвестные данные и остаточные состояния",
	}
	for _, bucket := range []domain.Bucket{
		domain.BucketOnReview, domain.BucketInRepair, domain.BucketInUse,
		domain.BucketIdle, domain.BucketUnavailable,
	} {
		page.Buckets = append(page.Buckets, summaryBucketView{
			Key:         string(bucket),
			Label:       ruAvailabilityBucket(bucket),
			Count:       counts[bucket],
			Href:        "/containers?availability=" + string(bucket),
			Description: descriptions[bucket],
		})
	}

	canViewExpense := Can(role, ActionReadRepairExpense) && FieldVisible(role, FieldMoney)
	if canViewExpense {
		expense, err := h.loadRepairExpense(r.Context(), r, snapshotAt)
		if err != nil {
			var periodErr *summaryPeriodError
			if errors.As(err, &periodErr) {
				http.Error(w, "Некорректный период. Укажите даты в формате ГГГГ-ММ-ДД; начало периода должно быть раньше конца.", http.StatusBadRequest)
				return
			}
			WriteAuthError(w, fmt.Errorf("load summary repair expense: %w", err))
			return
		}
		page.Expense = expense
	}
	page.Important = buildImportantItems(snapshot, counts, page.Expense, canViewExpense)
	facts := buildBriefFacts(page.Important, canViewExpense)
	page.BriefText = ai.TemplateBrief(facts)
	page.BriefSource = "rules"
	if h.ai != nil && h.ai.Available() {
		page.AIExplainAvailable = true
		page.BriefExplainHref = summaryExplainHref(r.URL.Query())
		if strings.TrimSpace(r.URL.Query().Get("explain")) == "1" {
			text, source, err := h.ai.ExplainBrief(r.Context(), actorID, role, facts)
			if err != nil {
				page.BriefError = briefGenericFallbackError
			} else if source == "live" {
				page.BriefText = text
				page.BriefSource = "live"
			} else {
				page.BriefError = briefGenericFallbackError
			}
		}
	}

	var buf bytes.Buffer
	if err := summaryTemplate.ExecuteTemplate(&buf, "layout", page); err != nil {
		http.Error(w, "Внутренняя ошибка", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = buf.WriteTo(w)
}

type summaryPeriodError struct {
	message string
}

func (e *summaryPeriodError) Error() string {
	return e.message
}

func (h *summaryHandlers) loadRepairExpense(ctx context.Context, r *http.Request, now time.Time) (summaryExpenseView, error) {
	loc := operatorTimeLocation()
	nowLocal := now.In(loc)
	defaultFrom := time.Date(nowLocal.Year(), nowLocal.Month(), 1, 0, 0, 0, 0, loc)
	defaultTo := defaultFrom.AddDate(0, 1, 0)
	fromRaw := strings.TrimSpace(r.URL.Query().Get("from"))
	toRaw := strings.TrimSpace(r.URL.Query().Get("to"))
	if fromRaw == "" {
		fromRaw = defaultFrom.Format("2006-01-02")
	}
	if toRaw == "" {
		toRaw = defaultTo.Format("2006-01-02")
	}
	fromDate, err := time.ParseInLocation("2006-01-02", fromRaw, loc)
	if err != nil {
		return summaryExpenseView{}, &summaryPeriodError{message: "invalid from date"}
	}
	toDate, err := time.ParseInLocation("2006-01-02", toRaw, loc)
	if err != nil {
		return summaryExpenseView{}, &summaryPeriodError{message: "invalid to date"}
	}
	if !toDate.After(fromDate) {
		return summaryExpenseView{}, &summaryPeriodError{message: "to must be after from"}
	}

	view := summaryExpenseView{
		Visible:  true,
		From:     fromRaw,
		To:       toRaw,
		Timezone: domain.DefaultOperatorTimezone,
	}
	rows, err := h.db.Query(ctx, `
		SELECT rj.id, rj.container_id, c.container_number,
		       COALESCE(f.name_display, ''),
		       rj.completed_at, COALESCE(rj.result_condition, ''),
		       COALESCE(rj.payer, ''), rj.cost_minor,
		       rj.company_share_minor, rj.share_confirmed_at
		FROM repair_jobs rj
		JOIN containers c ON c.id = rj.container_id
		JOIN facilities f ON f.id = rj.contractor_facility_id
		WHERE rj.completed_at IS NOT NULL
		  AND rj.completed_at >= $1
		  AND rj.completed_at < $2
		ORDER BY rj.completed_at DESC, rj.id DESC`,
		fromDate.UTC(), toDate.UTC())
	if err != nil {
		return summaryExpenseView{}, fmt.Errorf("query repair expense rows: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			row             summaryRepairRow
			completedAt     time.Time
			resultCondition string
			payer           string
			costMinor       *int64
			shareMinor      *int64
			confirmedAt     *time.Time
		)
		if err := rows.Scan(
			&row.ID, &row.ContainerID, &row.ContainerNumber,
			&row.ContractorName,
			&completedAt, &resultCondition,
			&payer, &costMinor,
			&shareMinor, &confirmedAt,
		); err != nil {
			return summaryExpenseView{}, fmt.Errorf("scan repair expense row: %w", err)
		}
		row.CompletedDisplay, row.CompletedISO = formatTimestamp(completedAt)
		row.ResultLabel = ruRepairResult(resultCondition)
		row.Payer = payer
		if costMinor != nil {
			row.CostText = formatMoneyMinor(*costMinor, "RUB")
		}
		confirmed := confirmedAt != nil && shareMinor != nil
		if confirmed {
			row.ShareConfirmed = true
			row.CompanyShareMinor = *shareMinor
			row.CompanyShareText = formatMoneyMinor(*shareMinor, "RUB")
			view.ConfirmedMinor += *shareMinor
			view.ConfirmedCount++
		} else {
			row.Pending = true
			row.CompanyShareText = "Ожидает подтверждения"
			view.PendingCount++
		}
		view.Rows = append(view.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return summaryExpenseView{}, fmt.Errorf("iterate repair expense rows: %w", err)
	}
	view.ConfirmedText = formatMoneyMinor(view.ConfirmedMinor, "RUB")
	return view, nil
}
