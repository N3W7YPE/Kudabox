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

//go:embed templates/import_registry.html
var importRegistryTemplateFS embed.FS

const importRegistryTemplatePath = "templates/import_registry.html"

// RegistryImportHandler реализует минимальный серверный сценарий загрузки реестра:
// форма загрузки, предпросмотр серверной загрузки и подтверждение выбранных строк.
//
// Аутентификация и CSRF подключаются снаружи через T6/T9; обработчик получает
// ID текущего автора через CurrentAuthor и проверяет права в RegistryImporter.
type RegistryImportHandler struct {
	// Importer выполняет серверную проверку прав и операций с БД.
	Importer *imports.RegistryImporter
	// CurrentAuthor возвращает ID текущего сотрудника для запроса.
	CurrentAuthor func(r *http.Request) (int64, error)
	// Profile задает профиль листа реестра.
	Profile imports.SheetProfile
	// Limit задает лимиты загрузки.
	Limit imports.RowLimit
	tmpl  *template.Template
}

// NewRegistryImportHandler создает обработчик с внедренными зависимостями.
func NewRegistryImportHandler(importer *imports.RegistryImporter, currentAuthor func(r *http.Request) (int64, error)) (*RegistryImportHandler, error) {
	if importer == nil {
		return nil, errors.New("web: registry import handler requires importer")
	}
	if currentAuthor == nil {
		return nil, errors.New("web: registry import handler requires current author resolver")
	}
	tmpl, err := template.New("import_registry.html").ParseFS(importRegistryTemplateFS, importRegistryTemplatePath)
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

type importRegistryPage struct {
	Stage        string
	Error        string
	SheetName    string
	NumberColumn string
	TypeColumn   string
	MaxBytesMB   int64
	MaxRows      int
	BatchID      int64
	FileName     string
	FileSHA256   string
	Rows         []importRegistryRowView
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

func (h *RegistryImportHandler) newPage(stage string) importRegistryPage {
	maxMB := (h.Limit.MaxBytes + (1 << 20) - 1) >> 20
	if maxMB < 1 {
		maxMB = 1
	}
	return importRegistryPage{
		Stage:        stage,
		SheetName:    h.Profile.SheetName,
		NumberColumn: h.Profile.NumberColumn,
		TypeColumn:   h.Profile.TypeColumn,
		MaxBytesMB:   maxMB,
		MaxRows:      h.Limit.MaxRows,
	}
}

func (h *RegistryImportHandler) render(w http.ResponseWriter, status int, page importRegistryPage) {
	var buf bytes.Buffer
	if err := h.tmpl.ExecuteTemplate(&buf, "import_registry.html", page); err != nil {
		http.Error(w, "Не удалось сформировать страницу импорта.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (h *RegistryImportHandler) renderError(w http.ResponseWriter, status int, message string) {
	page := h.newPage("upload")
	page.Error = message
	h.render(w, status, page)
}

func (h *RegistryImportHandler) renderImportError(w http.ResponseWriter, err error) {
	message := "Не удалось прочитать файл XLSX."
	switch {
	case errors.Is(err, imports.ErrLayout):
		message = "Раскладка листа не совпадает с профилем: проверьте лист, колонки номера и типа и строку заголовков."
	case errors.Is(err, imports.ErrLimit):
		message = fmt.Sprintf("Превышен лимит импорта: файл до %d МБ, строк до %d, листов до %d.", (h.Limit.MaxBytes+(1<<20)-1)>>20, h.Limit.MaxRows, h.Limit.MaxSheets)
	}
	h.renderError(w, http.StatusBadRequest, message)
}

func (h *RegistryImportHandler) renderServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, imports.ErrForbidden):
		h.renderError(w, http.StatusForbidden, "Недостаточно прав: импорт реестра доступен только диспетчеру.")
	case errors.Is(err, imports.ErrInvalidFileHash), errors.Is(err, imports.ErrBatchNotFound),
		errors.Is(err, imports.ErrBatchKind), errors.Is(err, imports.ErrRowNotInBatch),
		errors.Is(err, imports.ErrLayout):
		h.renderError(w, http.StatusBadRequest, "Некорректная загрузка или выбранные строки. Обновите страницу и повторите действие.")
	default:
		h.renderError(w, http.StatusInternalServerError, "Не удалось выполнить операцию импорта. Повторите попытку.")
	}
}

func (h *RegistryImportHandler) handleForm(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.tmpl == nil || h.Importer == nil || h.CurrentAuthor == nil {
		http.Error(w, "Импорт недоступен.", http.StatusInternalServerError)
		return
	}
	if _, err := h.CurrentAuthor(r); err != nil {
		http.Error(w, "Требуется вход.", http.StatusUnauthorized)
		return
	}
	h.render(w, http.StatusOK, h.newPage("upload"))
}

func (h *RegistryImportHandler) handlePreview(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.tmpl == nil || h.Importer == nil || h.CurrentAuthor == nil {
		http.Error(w, "Импорт недоступен.", http.StatusInternalServerError)
		return
	}
	authorID, err := h.CurrentAuthor(r)
	if err != nil || authorID <= 0 {
		http.Error(w, "Требуется вход.", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, h.Limit.MaxBytes)
	if err := r.ParseMultipartForm(h.Limit.MaxBytes); err != nil {
		h.renderError(w, http.StatusRequestEntityTooLarge, "Файл больше допустимого размера или форма загрузки повреждена.")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		h.renderError(w, http.StatusBadRequest, "Выберите файл XLSX.")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, h.Limit.MaxBytes+1))
	if err != nil {
		h.renderError(w, http.StatusBadRequest, "Не удалось прочитать файл.")
		return
	}
	if int64(len(data)) > h.Limit.MaxBytes {
		h.renderError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Файл больше %d МБ.", (h.Limit.MaxBytes+(1<<20)-1)>>20))
		return
	}
	if len(data) == 0 {
		h.renderError(w, http.StatusBadRequest, "Файл пуст.")
		return
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	rows, err := imports.ParseRegistry(bytes.NewReader(data), h.Profile, h.Limit)
	if err != nil {
		h.renderImportError(w, err)
		return
	}
	batchID, err := h.Importer.StageRegistry(r.Context(), header.Filename, hash, h.Profile, rows, authorID)
	if err != nil {
		h.renderServiceError(w, err)
		return
	}
	staged, err := h.Importer.BatchRows(r.Context(), batchID, authorID)
	if err != nil {
		h.renderServiceError(w, err)
		return
	}
	page := h.newPage("preview")
	page.BatchID = batchID
	page.FileName = header.Filename
	page.FileSHA256 = hash
	for _, row := range staged {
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
			Selected:      true,
		})
	}
	h.render(w, http.StatusOK, page)
}

func (h *RegistryImportHandler) handleConfirm(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.tmpl == nil || h.Importer == nil || h.CurrentAuthor == nil {
		http.Error(w, "Импорт недоступен.", http.StatusInternalServerError)
		return
	}
	authorID, err := h.CurrentAuthor(r)
	if err != nil || authorID <= 0 {
		http.Error(w, "Требуется вход.", http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Некорректная форма подтверждения.")
		return
	}
	batchID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("batch_id")), 10, 64)
	if err != nil || batchID <= 0 {
		h.renderError(w, http.StatusBadRequest, "Не указан номер загрузки.")
		return
	}
	rawIDs := r.Form["row_id"]
	rowIDs := make([]int64, 0, len(rawIDs))
	for _, raw := range rawIDs {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || id <= 0 {
			h.renderError(w, http.StatusBadRequest, "Некорректный список выбранных строк.")
			return
		}
		rowIDs = append(rowIDs, id)
	}
	outcomes, err := h.Importer.ConfirmRegistry(r.Context(), batchID, rowIDs, authorID)
	if err != nil {
		h.renderServiceError(w, err)
		return
	}
	page := h.newPage("confirm")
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
