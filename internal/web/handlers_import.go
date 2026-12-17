package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"strconv"
	"strings"

	"kudabox/internal/imports"
)

//go:embed templates/layout.html templates/import_registry.html
var importRegistryTemplateFS embed.FS

const importRegistryTemplatePath = "templates/import_registry.html"

const (
	// multipartOverheadAllowance отделяет лимит файла XLSX от общего лимита
	// тела multipart-запроса: границы, заголовки частей и служебные поля
	// формы не должны уменьшать допустимый размер самого файла.
	multipartOverheadAllowance int64 = 1 << 20
	// multipartParseMemory ограничивает память, которую ParseMultipartForm
	// держит в RAM; более крупные части разбираются через временные файлы.
	multipartParseMemory int64 = 1 << 20
)

// optionalCSRFToken returns the session CSRF token for rendering, or an empty
// string when the import handler is exercised in isolation without auth middleware.
func optionalCSRFToken(r *http.Request) string {
	token, err := CSRFToken(r)
	if err != nil {
		return ""
	}
	return token
}

// registryRequestBodyLimit возвращает предел тела multipart-запроса с запасом
// на служебную оболочку вокруг файла.
func registryRequestBodyLimit(fileLimit int64) int64 {
	const maxInt64 = int64(^uint64(0) >> 1)
	if fileLimit <= 0 {
		return multipartOverheadAllowance
	}
	if fileLimit > maxInt64-multipartOverheadAllowance {
		return maxInt64
	}
	return fileLimit + multipartOverheadAllowance
}

// RegistryImportHandler реализует минимальный серверный сценарий загрузки реестра:
// форма загрузки, предпросмотр серверной загрузки и подтверждение выбранных строк.
//
// Аутентификация и CSRF подключаются снаружи через T6/T9; обработчик получает
// ID текущего автора через CurrentAuthor и проверяет права в RegistryImporter.
type RegistryImportHandler struct {
	// Importer выполняет серверную проверку прав и операций с БД.
	Importer *imports.RegistryImporter
	// CurrentAuthor возвращает ID и роль текущего сотрудника для запроса.
	CurrentAuthor func(r *http.Request) (id int64, role string, err error)
	// Profile задает профиль листа реестра.
	Profile imports.SheetProfile
	// Limit задает лимиты загрузки.
	Limit imports.RowLimit
	tmpl  *template.Template
}

// NewRegistryImportHandler создает обработчик с внедренными зависимостями.
func NewRegistryImportHandler(importer *imports.RegistryImporter, currentAuthor func(r *http.Request) (id int64, role string, err error)) (*RegistryImportHandler, error) {
	if importer == nil {
		return nil, errors.New("web: registry import handler requires importer")
	}
	if currentAuthor == nil {
		return nil, errors.New("web: registry import handler requires current author resolver")
	}
	tmpl, err := template.New("layout").ParseFS(importRegistryTemplateFS, "templates/layout.html", importRegistryTemplatePath)
	if err != nil {
		return nil, fmt.Errorf("parse import registry template: %w", err)
	}
	return &RegistryImportHandler{
		Importer:      importer,
		CurrentAuthor: currentAuthor,
		Profile:       imports.RegistryProfile,
		Limit:         imports.DefaultRowLimit(),
		tmpl:          tmpl,
	}, nil
}

// RegisterRoutes регистрирует маршруты загрузки реестра в переданном mux.
func (h *RegistryImportHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /imports/registry", h.handleForm)
	mux.HandleFunc("POST /imports/registry/preview", h.handlePreview)
	mux.HandleFunc("POST /imports/registry/confirm", h.handleConfirm)
}

// Handler возвращает http.Handler с зарегистрированными маршрутами.
func (h *RegistryImportHandler) Handler() http.Handler {
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	return mux
}

type importRegistryRowView struct {
	RowID         int64
	RowNo         int
	NumberRaw     string
	SizeTypeRaw   string
	Status        string
	StatusLabel   string
	Reason        string
	ExpectedDigit int
	ContainerID   *int64
	Selected      bool
}

type importRegistryOutcomeView struct {
	RowID         int64
	RowNo         int
	Status        string
	StatusLabel   string
	Reason        string
	ExpectedDigit int
	ContainerID   *int64
}

type importStatusCount struct {
	Status string
	Label  string
	Count  int
}

var importStatusOrder = []string{
	imports.StatusOK,
	imports.StatusDuplicate,
	imports.StatusConflict,
	imports.StatusError,
	imports.StatusInvalid,
}

func importStatusCounts(statuses []string) []importStatusCount {
	counts := make(map[string]int, len(importStatusOrder))
	for _, status := range statuses {
		counts[status]++
	}
	result := make([]importStatusCount, 0, len(importStatusOrder))
	for _, status := range importStatusOrder {
		if count := counts[status]; count > 0 {
			result = append(result, importStatusCount{
				Status: status,
				Label:  registryStatusLabel(status),
				Count:  count,
			})
		}
	}
	return result
}

type importRegistryPage struct {
	Title        string
	Shell        shellData
	Stage        string
	Error        string
	CSRFToken    string
	SheetName    string
	NumberColumn string
	TypeColumn   string
	MaxBytesMB   int64
	MaxRows      int
	BatchID      int64
	FileName     string
	FileSHA256   string
	Rows         []importRegistryRowView
	StatusCounts []importStatusCount
	Outcomes     []importRegistryOutcomeView
}

func registryStatusLabel(status string) string {
	switch status {
	case imports.StatusOK, "ready":
		return "Готова"
	case imports.StatusCreated:
		return "Создана"
	case imports.StatusDuplicate:
		return "Дубль"
	case imports.StatusConflict:
		return "Конфликт"
	case imports.StatusError:
		return "Ошибка"
	case imports.StatusInvalid:
		return "Некорректная строка"
	case imports.StatusNotProcessed:
		return "Не обработана"
	default:
		return status
	}
}

func (h *RegistryImportHandler) newPage(r *http.Request, role, stage string) importRegistryPage {
	maxMB := (h.Limit.MaxBytes + (1 << 20) - 1) >> 20
	if maxMB < 1 {
		maxMB = 1
	}
	csrf := optionalCSRFToken(r)
	return importRegistryPage{
		Title:        "Импорт реестра контейнеров",
		Shell:        shellDataFor(role, ruRole(role), csrf, cookieTheme(r), nil),
		Stage:        stage,
		CSRFToken:    csrf,
		SheetName:    h.Profile.SheetName,
		NumberColumn: h.Profile.NumberColumn,
		TypeColumn:   h.Profile.TypeColumn,
		MaxBytesMB:   maxMB,
		MaxRows:      h.Limit.MaxRows,
	}
}

func (h *RegistryImportHandler) newErrorPage(r *http.Request, stage string) importRegistryPage {
	page := h.newPage(r, "", stage)
	page.Shell.ShowShell = false
	page.Shell.ShowLogout = false
	page.Shell.IncludeSurveyJS = false
	return page
}

func (h *RegistryImportHandler) render(w http.ResponseWriter, status int, page importRegistryPage) {
	if status == http.StatusForbidden {
		page.Stage = "error"
	}
	if status == http.StatusForbidden || page.Stage == "error" || page.Error != "" {
		page.Shell.ShowShell = false
		page.Shell.ShowLogout = false
		page.Shell.IncludeSurveyJS = false
	}
	var buf bytes.Buffer
	if err := h.tmpl.ExecuteTemplate(&buf, "layout", page); err != nil {
		http.Error(w, "Не удалось сформировать страницу импорта.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (h *RegistryImportHandler) renderErrorWithStage(w http.ResponseWriter, r *http.Request, status int, stage, message string) {
	page := h.newErrorPage(r, stage)
	page.Error = message
	h.render(w, status, page)
}

func (h *RegistryImportHandler) renderError(w http.ResponseWriter, r *http.Request, status int, message string) {
	h.renderErrorWithStage(w, r, status, "upload", message)
}

// dispatcherAuthor проверяет авторизацию и роль диспетчера до чтения тела
// запроса, чтобы отказ не разбирал загружаемый XLSX.
func (h *RegistryImportHandler) dispatcherAuthor(w http.ResponseWriter, r *http.Request) (int64, string, bool) {
	authorID, role, err := h.CurrentAuthor(r)
	if err != nil || authorID <= 0 {
		http.Error(w, "Требуется вход.", http.StatusUnauthorized)
		return 0, "", false
	}
	if role != "dispatcher" {
		h.renderErrorWithStage(w, r, http.StatusForbidden, "error", "Недостаточно прав: импорт реестра доступен только диспетчеру.")
		return 0, "", false
	}
	return authorID, role, true
}

func (h *RegistryImportHandler) renderImportError(w http.ResponseWriter, r *http.Request, err error) {
	message := "Не удалось прочитать файл XLSX."
	switch {
	case errors.Is(err, imports.ErrLayout):
		message = "Раскладка листа не совпадает с профилем: проверьте лист, колонки номера и типа и строку заголовков."
	case errors.Is(err, imports.ErrLimit):
		message = fmt.Sprintf("Превышен лимит импорта: файл до %d МБ, строк до %d, листов до %d.", (h.Limit.MaxBytes+(1<<20)-1)>>20, h.Limit.MaxRows, h.Limit.MaxSheets)
	}
	h.renderError(w, r, http.StatusBadRequest, message)
}

func (h *RegistryImportHandler) renderServiceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, imports.ErrForbidden):
		h.renderErrorWithStage(w, r, http.StatusForbidden, "error", "Недостаточно прав: импорт реестра доступен только диспетчеру.")
	case errors.Is(err, imports.ErrInvalidFileHash), errors.Is(err, imports.ErrBatchNotFound),
		errors.Is(err, imports.ErrBatchKind), errors.Is(err, imports.ErrRowNotInBatch),
		errors.Is(err, imports.ErrLayout):
		h.renderError(w, r, http.StatusBadRequest, "Некорректная загрузка или выбранные строки. Обновите страницу и повторите действие.")
	default:
		h.renderError(w, r, http.StatusInternalServerError, "Не удалось выполнить операцию импорта. Повторите попытку.")
	}
}

func (h *RegistryImportHandler) handleForm(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.tmpl == nil || h.Importer == nil || h.CurrentAuthor == nil {
		http.Error(w, "Импорт недоступен.", http.StatusInternalServerError)
		return
	}
	_, role, ok := h.dispatcherAuthor(w, r)
	if !ok {
		return
	}
	h.render(w, http.StatusOK, h.newPage(r, role, "upload"))
}

func (h *RegistryImportHandler) handlePreview(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.tmpl == nil || h.Importer == nil || h.CurrentAuthor == nil {
		http.Error(w, "Импорт недоступен.", http.StatusInternalServerError)
		return
	}
	authorID, role, ok := h.dispatcherAuthor(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, registryRequestBodyLimit(h.Limit.MaxBytes))
	if err := r.ParseMultipartForm(multipartParseMemory); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.renderError(w, r, http.StatusRequestEntityTooLarge, fmt.Sprintf("Файл больше %d МБ.", (h.Limit.MaxBytes+(1<<20)-1)>>20))
		} else {
			h.renderError(w, r, http.StatusBadRequest, "Форма загрузки повреждена.")
		}
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		h.renderError(w, r, http.StatusBadRequest, "Выберите файл XLSX.")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, h.Limit.MaxBytes+1))
	if err != nil {
		h.renderError(w, r, http.StatusBadRequest, "Не удалось прочитать файл.")
		return
	}
	if int64(len(data)) > h.Limit.MaxBytes {
		h.renderError(w, r, http.StatusRequestEntityTooLarge, fmt.Sprintf("Файл больше %d МБ.", (h.Limit.MaxBytes+(1<<20)-1)>>20))
		return
	}
	if len(data) == 0 {
		h.renderError(w, r, http.StatusBadRequest, "Файл пуст.")
		return
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	rows, err := imports.ParseRegistry(bytes.NewReader(data), h.Profile, h.Limit)
	if err != nil {
		h.renderImportError(w, r, err)
		return
	}
	batchID, err := h.Importer.StageRegistry(r.Context(), header.Filename, hash, h.Profile, rows, authorID)
	if err != nil {
		h.renderServiceError(w, r, err)
		return
	}
	staged, err := h.Importer.BatchRows(r.Context(), batchID, authorID)
	if err != nil {
		h.renderServiceError(w, r, err)
		return
	}
	page := h.newPage(r, role, "preview")
	page.BatchID = batchID
	page.FileName = header.Filename
	page.FileSHA256 = hash
	statuses := make([]string, 0, len(staged))
	for _, row := range staged {
		statuses = append(statuses, row.Status)
		page.Rows = append(page.Rows, importRegistryRowView{
			RowID:         row.RowID,
			RowNo:         row.RowNo,
			NumberRaw:     row.NumberRaw,
			SizeTypeRaw:   row.SizeTypeRaw,
			Status:        row.Status,
			StatusLabel:   registryStatusLabel(row.Status),
			Reason:        row.Reason,
			ExpectedDigit: row.ExpectedDigit,
			ContainerID:   row.ContainerID,
			Selected:      row.Status == imports.StatusOK,
		})
	}
	page.StatusCounts = importStatusCounts(statuses)
	h.render(w, http.StatusOK, page)
}

func (h *RegistryImportHandler) handleConfirm(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.tmpl == nil || h.Importer == nil || h.CurrentAuthor == nil {
		http.Error(w, "Импорт недоступен.", http.StatusInternalServerError)
		return
	}
	authorID, role, ok := h.dispatcherAuthor(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderError(w, r, http.StatusBadRequest, "Некорректная форма подтверждения.")
		return
	}
	batchID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("batch_id")), 10, 64)
	if err != nil || batchID <= 0 {
		h.renderError(w, r, http.StatusBadRequest, "Не указан номер загрузки.")
		return
	}
	rawIDs := r.Form["row_id"]
	rowIDs := make([]int64, 0, len(rawIDs))
	for _, raw := range rawIDs {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || id <= 0 {
			h.renderError(w, r, http.StatusBadRequest, "Некорректный список выбранных строк.")
			return
		}
		rowIDs = append(rowIDs, id)
	}
	outcomes, err := h.Importer.ConfirmRegistry(r.Context(), batchID, rowIDs, authorID)
	if err != nil {
		h.renderServiceError(w, r, err)
		return
	}
	page := h.newPage(r, role, "confirm")
	page.BatchID = batchID
	for _, outcome := range outcomes {
		page.Outcomes = append(page.Outcomes, importRegistryOutcomeView{
			RowID:         outcome.RowID,
			RowNo:         outcome.RowNo,
			Status:        outcome.Status,
			StatusLabel:   registryStatusLabel(outcome.Status),
			Reason:        outcome.Reason,
			ExpectedDigit: outcome.ExpectedDigit,
			ContainerID:   outcome.ContainerID,
		})
	}
	h.render(w, http.StatusOK, page)
}
