package web

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
	"kudabox/internal/leases"
)

type surveyTestEnv struct {
	pool          *pgxpool.Pool
	baseURL       string
	photoDir      string
	containerID   int64
	returnEventID int64
	leaseID       int64
	terminalID    int64
	leaseMgrID    int64
	dispatcherID  int64
	accountantID  int64
	northID       int64
	store         *containers.Store
	gateway       *containers.Gateway
	leaseStore    *leases.Store
}

func surveyJPEGFixture(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x * 3), G: uint8(y * 4), B: uint8((x + y) % 255), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode survey jpeg fixture: %v", err)
	}
	return buf.Bytes()
}

func surveyHEICBytes() []byte {
	return []byte{
		0, 0, 0, 24, 'f', 't', 'y', 'p',
		'h', 'e', 'i', 'c', 0, 0, 0, 0,
		'm', 'i', 'f', '1', 'h', 'e', 'i', 'c',
	}
}

func setupSurveyEnv(t *testing.T) *surveyTestEnv {
	t.Helper()
	pool := startWebTestDB(t)
	photoDir := t.TempDir()
	deps := Deps{DB: pool, PhotoDir: photoDir}
	ts := startTestServer(t, withMiddleware(deps, routesMux(deps)))

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := leases.NewStore(pool, gw, cStore, leases.DefaultTerms())
	env := &surveyTestEnv{
		pool:         pool,
		baseURL:      ts.URL,
		photoDir:     photoDir,
		terminalID:   lookupUserID(t, pool, "terminal"),
		leaseMgrID:   lookupUserID(t, pool, "lease_mgr"),
		dispatcherID: lookupUserID(t, pool, "dispatcher"),
		accountantID: lookupUserID(t, pool, "accountant"),
		northID:      lookupFacilityID(t, pool, "terminal-severny"),
		store:        cStore,
		gateway:      gw,
		leaseStore:   lStore,
	}
	env.containerID, env.returnEventID, env.leaseID = env.issueAndReturn(t, "CSQU3054383", 3, 10)
	return env
}

func (e *surveyTestEnv) issueAndReturn(t *testing.T, number string, issueDay, returnDay int) (containerID, returnEventID, leaseID int64) {
	t.Helper()
	containerID = createFixtureContainer(t, e.pool, number, "42G1")
	issued := time.Date(2026, 12, issueDay, 9, 0, 0, 0, time.UTC)
	returned := time.Date(2026, 12, returnDay, 15, 0, 0, 0, time.UTC)
	leaseID, err := e.leaseStore.Issue(context.Background(), containerID, "ООО Тестовый арендатор", issued, 0, 120000, e.leaseMgrID)
	if err != nil {
		t.Fatalf("issue fixture lease %s: %v", number, err)
	}
	res, err := e.leaseStore.Return(context.Background(), leaseID, returned, e.northID, "empty", e.terminalID)
	if err != nil {
		t.Fatalf("return fixture lease %s: %v", number, err)
	}
	return containerID, res.ReturnEventID, leaseID
}

type surveyUpload struct {
	field       string
	filename    string
	contentType string
	data        []byte
}

func buildSurveyMultipart(t *testing.T, fields map[string]string, photo *surveyUpload) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for name, value := range fields {
		if err := writer.WriteField(name, value); err != nil {
			t.Fatalf("write multipart field %s: %v", name, err)
		}
	}
	if photo != nil {
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, photo.field, photo.filename))
		header.Set("Content-Type", photo.contentType)
		part, err := writer.CreatePart(header)
		if err != nil {
			t.Fatalf("create multipart photo part: %v", err)
		}
		if _, err := part.Write(photo.data); err != nil {
			t.Fatalf("write multipart photo: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close survey multipart: %v", err)
	}
	return buf.Bytes(), writer.FormDataContentType()
}

func postSurveyRaw(t *testing.T, client *http.Client, target string, body []byte, contentType string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("create survey POST %s: %v", target, err)
	}
	req.Header.Set("Content-Type", contentType)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST survey %s: %v", target, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read survey response %s: %v", target, err)
	}
	return resp, string(respBody)
}

func postSurvey(t *testing.T, client *http.Client, target string, fields map[string]string, photo *surveyUpload, headers map[string]string) (*http.Response, string) {
	t.Helper()
	body, contentType := buildSurveyMultipart(t, fields, photo)
	return postSurveyRaw(t, client, target, body, contentType, headers)
}

func surveyFormHidden(t *testing.T, body string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, name := range []string{"csrf_token", "operation_version", "form_token", "return_event_id"} {
		out[name] = hiddenInputValue(t, body, name)
	}
	return out
}

func surveyFormRange(t *testing.T, body string) (formStart, tagEnd, formEnd int) {
	t.Helper()
	attrIndex := strings.Index(body, "data-survey-form")
	if attrIndex == -1 {
		t.Fatalf("body missing data-survey-form: %s", body)
	}
	formStart = strings.LastIndex(body[:attrIndex], "<form")
	if formStart == -1 {
		t.Fatalf("body missing <form before data-survey-form: %s", body)
	}
	tagEndRel := strings.Index(body[formStart:], ">")
	if tagEndRel == -1 {
		t.Fatalf("unterminated survey form open tag: %s", body)
	}
	tagEnd = formStart + tagEndRel
	closeRel := strings.Index(body[tagEnd:], "</form>")
	if closeRel == -1 {
		t.Fatalf("survey form missing closing tag: %s", body)
	}
	formEnd = tagEnd + closeRel
	return formStart, tagEnd, formEnd
}

func assertSurveyErrorContract(t *testing.T, body string) {
	t.Helper()
	if got := strings.Count(body, `id="survey_error"`); got != 1 {
		t.Errorf("survey error page has %d elements with id survey_error, want exactly 1; body=%s", got, body)
	}
	if got := strings.Count(body, `role="alert"`); got != 1 {
		t.Errorf("survey error page has %d role=alert elements, want exactly 1; body=%s", got, body)
	}
	formStart, tagEnd, formEnd := surveyFormRange(t, body)
	errorIndex := strings.Index(body, `id="survey_error"`)
	if errorIndex <= tagEnd || errorIndex >= formEnd {
		t.Fatalf("survey_error must be rendered inside the survey form; formStart=%d tagEnd=%d formEnd=%d errorIndex=%d body=%s", formStart, tagEnd, formEnd, errorIndex, body)
	}
	if !strings.Contains(body[formStart:tagEnd+1], `aria-describedby="survey_error"`) {
		t.Errorf("survey form missing aria-describedby=survey_error on error; body=%s", body)
	}
	errorTail := body[errorIndex:]
	openEnd := strings.Index(errorTail, ">")
	closeRel := strings.Index(errorTail, "</p>")
	if openEnd == -1 || closeRel == -1 || closeRel <= openEnd || strings.TrimSpace(errorTail[openEnd+1:closeRel]) == "" {
		t.Errorf("survey_error element has no visible alert text; body=%s", body)
	}
}

func assertVerdictCard(t *testing.T, body, inputID, stamp, title string) {
	t.Helper()
	marker := `for="` + inputID + `"`
	index := strings.Index(body, marker)
	if index == -1 {
		t.Errorf("survey form missing verdict card label %s", marker)
		return
	}
	closeRel := strings.Index(body[index:], "</label>")
	if closeRel == -1 {
		t.Errorf("verdict card %s missing closing label", inputID)
		return
	}
	block := body[index : index+closeRel]
	for _, want := range []string{`type="radio"`, `id="` + inputID + `"`, `name="verdict"`, "required", ">" + stamp + "<", title} {
		if !strings.Contains(block, want) {
			t.Errorf("verdict card %s missing %q; block=%s", inputID, want, block)
		}
	}
}

func TestSurveyStaticAssetsUseDataURLPreviewAndNoLegacyBlobURLs(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", staticFileServer())
	ts := startTestServer(t, mux)

	resp, script := getWithClient(t, newBrowser(), ts.URL+"/static/survey.js")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/survey.js status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{
		"FileReader",
		"readAsDataURL",
		"Выберите файл JPEG или PNG.",
		"Не удалось выбрать фото камерой. Выберите файл JPEG или PNG из галереи.",
		"Отправляется…",
		"Ошибка отправки. Проверьте соединение и повторите отправку.",
		"Не удалось прочитать файл. Выберите файл JPEG или PNG.",
		"survey_photo_status",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("GET /static/survey.js missing %q", want)
		}
	}
	for _, banned := range []string{"createObjectURL", "revokeObjectURL", "blob:"} {
		if strings.Contains(script, banned) {
			t.Errorf("GET /static/survey.js must not contain %q", banned)
		}
	}
	cameraEmptyGuard := regexp.MustCompile(`(?s)camera\.addEventListener\("change", function \(\) \{.*?if \(!file\) \{\s*return;\s*\}\s*var transferred`)
	if !cameraEmptyGuard.MatchString(script) {
		t.Errorf("camera change handler must return without touching main/preview/status when no camera file is present")
	}

	resp, css := getWithClient(t, newBrowser(), ts.URL+"/static/styles.css")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/styles.css status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{".verdict-grid", ".verdict-card"} {
		if !strings.Contains(css, want) {
			t.Errorf("GET /static/styles.css missing %q", want)
		}
	}
	verdictGridBlock := cssDeclarationBlock(t, css, ".survey-form .verdict-grid")
	if !strings.Contains(verdictGridBlock, "minmax(300px, 1fr)") {
		t.Errorf(".survey-form .verdict-grid must use readable desktop columns minmax(300px, 1fr); got %q", strings.TrimSpace(verdictGridBlock))
	}
	verdictTitleBlock := cssDeclarationBlock(t, css, ".verdict-title")
	if strings.Contains(verdictTitleBlock, "overflow-wrap: anywhere") {
		t.Errorf(".verdict-title must not break Russian words mid-word with overflow-wrap: anywhere; got %q", strings.TrimSpace(verdictTitleBlock))
	}
	if !strings.Contains(verdictTitleBlock, "overflow-wrap: break-word") {
		t.Errorf(".verdict-title missing overflow-wrap: break-word; got %q", strings.TrimSpace(verdictTitleBlock))
	}
	mobileBlock := cssDeclarationBlock(t, css, "@media (max-width: 640px)")
	for _, want := range []string{
		".verdict-card",
		"display: grid;",
		"grid-template-areas:",
		`"radio stamp"`,
		`"copy copy"`,
		"grid-area: copy;",
	} {
		if !strings.Contains(mobileBlock, want) {
			t.Errorf("narrow-screen verdict card layout missing %q; media block=%s", want, mobileBlock)
		}
	}
	hintBlock := cssDeclarationBlock(t, css, ".survey-form .hint")
	if !strings.Contains(hintBlock, "overflow-wrap: anywhere") {
		t.Errorf(".survey-form .hint must wrap long photo status/filenames; got %q", strings.TrimSpace(hintBlock))
	}
	surveyPhotoItemBlock := cssDeclarationBlock(t, css, ".survey-photo-list li")
	if !strings.Contains(surveyPhotoItemBlock, "min-width: 0") {
		t.Errorf(".survey-photo-list li must allow shrinking in the card grid so long descriptions cannot overflow mobile viewports; got %q", strings.TrimSpace(surveyPhotoItemBlock))
	}
	surveyPhotoHintBlock := cssDeclarationBlock(t, css, ".survey-photo-list .hint")
	if !strings.Contains(surveyPhotoHintBlock, "overflow-wrap: anywhere") {
		t.Errorf(".survey-photo-list .hint must wrap long saved survey descriptions; got %q", strings.TrimSpace(surveyPhotoHintBlock))
	}
	if !strings.Contains(css, ".survey-form > noscript") {
		t.Errorf("styles.css missing .survey-form > noscript grid span selector")
	} else {
		noscriptBlock := cssDeclarationBlock(t, css, ".survey-form > noscript")
		if !strings.Contains(noscriptBlock, "grid-column: 1 / -1") {
			t.Errorf(".survey-form > noscript must span the form grid; got %q", strings.TrimSpace(noscriptBlock))
		}
	}
	noscriptWarningBlock := cssDeclarationBlock(t, css, ".noscript-warning")
	if strings.Contains(noscriptWarningBlock, "grid-column") {
		t.Errorf(".noscript-warning must not set grid-column (noscript element is the grid item); got %q", strings.TrimSpace(noscriptWarningBlock))
	}
}

func surveyFields(hidden map[string]string, verdict, damageType, cedexCode, description string) map[string]string {
	return map[string]string{
		"csrf_token":        hidden["csrf_token"],
		"operation_version": hidden["operation_version"],
		"form_token":        hidden["form_token"],
		"return_event_id":   hidden["return_event_id"],
		"verdict":           verdict,
		"damage_type":       damageType,
		"cedex_code":        cedexCode,
		"description":       description,
	}
}

func getSurveyForm(t *testing.T, client *http.Client, baseURL, number string) (string, map[string]string) {
	t.Helper()
	resp, body := getWithClient(t, client, baseURL+"/containers/"+number+"/survey")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET survey form %s status = %d, want 200; body=%s", number, resp.StatusCode, body)
	}
	return body, surveyFormHidden(t, body)
}

func surveyStagingFileCount(t *testing.T, photoDir string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(photoDir, ".staging"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("read survey staging dir: %v", err)
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			count++
		}
	}
	return count
}

func surveyRowCounts(t *testing.T, pool *pgxpool.Pool) (surveys, photos, events int) {
	t.Helper()
	for _, item := range []struct {
		table string
		dst   *int
	}{
		{"surveys", &surveys},
		{"photos", &photos},
		{"container_events", &events},
	} {
		if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+item.table).Scan(item.dst); err != nil {
			t.Fatalf("count %s: %v", item.table, err)
		}
	}
	return
}

func TestSurveySuccessPhotoRouteAndCardAction(t *testing.T) {
	env := setupSurveyEnv(t)
	terminal := newBrowser()
	loginClient(t, terminal, env.baseURL, "terminal", testDemoPassword)
	csrf := sessionCSRFForUser(t, env.pool, "terminal")
	jpegFixture := surveyJPEGFixture(t)

	// Card shows the action for a returned container waiting for survey.
	resp, cardBefore := getWithClient(t, terminal, env.baseURL+"/containers/CSQU3054383")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("terminal GET card status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(cardBefore, "Оформить осмотр") || !strings.Contains(cardBefore, `href="/containers/CSQU3054383/survey"`) {
		t.Fatalf("terminal card missing survey action: %s", cardBefore)
	}

	formBody, hidden := getSurveyForm(t, terminal, env.baseURL, "CSQU3054383")
	if hidden["csrf_token"] != csrf {
		t.Fatalf("survey form csrf = %q, want session csrf %q", hidden["csrf_token"], csrf)
	}
	if hidden["operation_version"] != strconv.FormatInt(currentStateVersion(t, env.pool, env.containerID), 10) {
		t.Fatalf("survey form version = %q, want current state version", hidden["operation_version"])
	}
	if hidden["return_event_id"] != strconv.FormatInt(env.returnEventID, 10) {
		t.Fatalf("survey form return_event_id = %q, want %d", hidden["return_event_id"], env.returnEventID)
	}
	for _, want := range []string{
		`accept="image/jpeg,image/png"`,
		`name="photo"`,
		`id="survey_photo"`,
		`id="survey_photo_camera"`,
		`id="survey_photo_preview_wrap"`,
		`id="survey_photo_preview"`,
		`id="survey_photo_retake"`,
		`id="survey_photo_status"`,
		`role="status"`,
		`aria-live="polite"`,
		`capture="environment"`,
		"Выбрать другое фото",
		"Оформить осмотр",
		`<button type="submit" class="primary">Сохранить осмотр</button>`,
		`<fieldset id="survey_verdict" class="verdict-grid">`,
		`id="survey_verdict_wear"`,
		`id="survey_verdict_damage"`,
		`id="survey_verdict_bad_repair"`,
		`type="radio"`,
		`name="verdict"`,
		`value="wear"`,
		`value="damage"`,
		`value="bad_repair"`,
		`name="damage_type"`,
		`name="cedex_code"`,
		`name="description"`,
		`hx-post="/containers/CSQU3054383/survey"`,
		`hx-encoding="multipart/form-data"`,
		`hx-headers=`,
		`hx-target="body"`,
		`hx-swap="innerHTML"`,
		`hx-disabled-elt="find button[type='submit']"`,
		`X-CSRF-Token`,
	} {
		if !strings.Contains(formBody, want) {
			t.Errorf("survey form missing %q", want)
		}
	}
	if strings.Contains(formBody, `<select id="survey_verdict"`) {
		t.Errorf("survey form still renders legacy verdict select")
	}
	radioLines := 0
	for _, line := range strings.Split(formBody, "\n") {
		if !strings.Contains(line, `name="verdict"`) {
			continue
		}
		radioLines++
		if !strings.Contains(line, `type="radio"`) || !strings.Contains(line, "required") {
			t.Errorf("verdict radio must be type=radio required: %s", strings.TrimSpace(line))
		}
	}
	if radioLines != 3 {
		t.Errorf("survey form has %d verdict radios, want 3", radioLines)
	}
	assertVerdictCard(t, formBody, "survey_verdict_wear", "OK", "Нормальный износ")
	assertVerdictCard(t, formBody, "survey_verdict_damage", "DMG", "Повреждение")
	assertVerdictCard(t, formBody, "survey_verdict_bad_repair", "CHK", "Некачественный ремонт")
	noscriptStart := strings.Index(formBody, "<noscript>")
	noscriptEnd := strings.Index(formBody, "</noscript>")
	if noscriptStart == -1 || noscriptEnd == -1 || noscriptEnd <= noscriptStart {
		t.Fatalf("survey form missing noscript warning")
	}
	formStart, _, formEnd := surveyFormRange(t, formBody)
	if noscriptStart <= formStart || noscriptStart >= formEnd {
		t.Fatalf("survey noscript warning must be inside the survey form")
	}
	noscript := strings.ToLower(formBody[noscriptStart:noscriptEnd])
	for _, want := range []string{"javascript", "csrf", "htmx"} {
		if !strings.Contains(noscript, want) {
			t.Errorf("survey noscript warning missing %q: %s", want, noscript)
		}
	}
	if strings.Contains(formBody, `id="survey_error"`) || strings.Contains(formBody, `aria-describedby="survey_error"`) {
		t.Errorf("survey success page must not render error markup")
	}

	fields := surveyFields(hidden, "damage", "SCF-10", "CEDEX-42", "Вмятина на двери")
	photo := &surveyUpload{field: "photo", filename: "vmyatina.jpg", contentType: "image/jpeg", data: jpegFixture}
	resp, body := postSurvey(t, terminal, env.baseURL+"/containers/CSQU3054383/survey", fields, photo, map[string]string{CSRFHeaderName: csrf})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("valid survey POST = %d Location=%q body=%s, want 303 /containers/CSQU3054383", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	if surveyStagingFileCount(t, env.photoDir) != 0 {
		t.Fatal("successful survey left staging temp file")
	}

	var (
		surveyID, photoID, returnEventID            int64
		verdict, damageType, cedexCode, description string
		storedPath, mime                            string
		sizeBytes                                   int64
		techCondition                               string
		techEventID                                 int64
	)
	if err := env.pool.QueryRow(context.Background(), `
		SELECT s.id, s.return_event_id, s.verdict, s.damage_type, s.cedex_code, s.description,
		       p.id, p.stored_path, p.mime, p.size_bytes
		FROM surveys s JOIN photos p ON p.survey_id = s.id`).
		Scan(&surveyID, &returnEventID, &verdict, &damageType, &cedexCode, &description,
			&photoID, &storedPath, &mime, &sizeBytes); err != nil {
		t.Fatalf("load saved survey and photo: %v", err)
	}
	if returnEventID != env.returnEventID || verdict != "damage" || damageType != "SCF-10" || cedexCode != "CEDEX-42" || description != "Вмятина на двери" {
		t.Fatalf("saved survey = return %d %s/%s/%s/%q", returnEventID, verdict, damageType, cedexCode, description)
	}
	if mime != "image/jpeg" || !strings.HasSuffix(storedPath, ".jpg") || sizeBytes <= 0 || photoID <= 0 || surveyID <= 0 {
		t.Fatalf("saved photo = id %d path %q mime %q size %d", photoID, storedPath, mime, sizeBytes)
	}
	storedAbs := filepath.Join(env.photoDir, storedPath)
	storedBytes, err := os.ReadFile(storedAbs)
	if err != nil {
		t.Fatalf("read stored photo %s: %v", storedAbs, err)
	}
	if int64(len(storedBytes)) != sizeBytes {
		t.Fatalf("stored photo size = %d, db size_bytes = %d", len(storedBytes), sizeBytes)
	}
	if err := env.pool.QueryRow(context.Background(), `
		SELECT tech_condition, tech_event_id FROM container_state WHERE container_id = $1`, env.containerID).
		Scan(&techCondition, &techEventID); err != nil {
		t.Fatalf("load projection after survey: %v", err)
	}
	if techCondition != "damaged" || techEventID <= 0 {
		t.Fatalf("projection after survey = %s/%d, want damaged with event", techCondition, techEventID)
	}
	var eventType string
	if err := env.pool.QueryRow(context.Background(), `SELECT event_type FROM container_events WHERE id = $1`, techEventID).Scan(&eventType); err != nil {
		t.Fatalf("load survey event: %v", err)
	}
	if eventType != "SURVEY_COMPLETED" {
		t.Fatalf("projection event type = %q, want SURVEY_COMPLETED", eventType)
	}

	// Card no longer offers the survey action after the state changed.
	_, cardAfter := getWithClient(t, terminal, env.baseURL+"/containers/CSQU3054383")
	if strings.Contains(cardAfter, "Оформить осмотр") {
		t.Fatalf("card after survey still shows survey action")
	}
	if !strings.Contains(cardAfter, `data-value="damaged"`) {
		t.Fatalf("card after survey missing damaged technical condition")
	}
	if !strings.Contains(cardAfter, fmt.Sprintf(`href="/photos/%d"`, photoID)) {
		t.Fatalf("card after survey missing photo link /photos/%d", photoID)
	}
	if !strings.Contains(cardAfter, "Фото осмотра") {
		t.Fatalf("card after survey missing survey photo block")
	}
	if !strings.Contains(cardAfter, "Данные события скрыты для вашей роли") {
		t.Fatalf("terminal card timeline payload should remain hidden")
	}

	// Photo route returns stored image with safe headers.
	photoResp, photoBody := getWithClient(t, terminal, fmt.Sprintf("%s/photos/%d", env.baseURL, photoID))
	if photoResp.StatusCode != http.StatusOK {
		t.Fatalf("terminal GET photo status = %d, want 200; body=%s", photoResp.StatusCode, photoBody)
	}
	if !bytes.Equal([]byte(photoBody), storedBytes) {
		t.Fatalf("photo response bytes differ from stored photo")
	}
	for name, want := range map[string]string{
		"Content-Type":           "image/jpeg",
		"X-Content-Type-Options": "nosniff",
		"Cache-Control":          "private, no-store",
	} {
		if got := photoResp.Header.Get(name); got != want {
			t.Errorf("photo header %s = %q, want %q", name, got, want)
		}
	}
	if got := photoResp.Header.Get("Content-Disposition"); !strings.Contains(got, "inline") || !strings.Contains(got, fmt.Sprintf("photo-%d.jpg", photoID)) {
		t.Errorf("photo Content-Disposition = %q, want inline photo-%d.jpg", got, photoID)
	}

	// Unauthorized photo access is forbidden.
	anonymous := newBrowser()
	anonResp, _ := getWithClient(t, anonymous, fmt.Sprintf("%s/photos/%d", env.baseURL, photoID))
	if anonResp.StatusCode != http.StatusForbidden {
		t.Fatalf("anonymous GET photo status = %d, want 403", anonResp.StatusCode)
	}
	leaseMgr := newBrowser()
	loginClient(t, leaseMgr, env.baseURL, "lease_mgr", testDemoPassword)
	lmPhotoResp, _ := getWithClient(t, leaseMgr, fmt.Sprintf("%s/photos/%d", env.baseURL, photoID))
	if lmPhotoResp.StatusCode != http.StatusForbidden {
		t.Fatalf("lease_mgr GET photo status = %d, want 403", lmPhotoResp.StatusCode)
	}
	_, lmCard := getWithClient(t, leaseMgr, env.baseURL+"/containers/CSQU3054383")
	if strings.Contains(lmCard, "/photos/") {
		t.Fatalf("lease_manager card exposed survey photo link/href")
	}
	for _, tc := range []struct {
		name     string
		username string
	}{
		{"dispatcher", "dispatcher"},
		{"accountant", "accountant"},
	} {
		client := newBrowser()
		loginClient(t, client, env.baseURL, tc.username, testDemoPassword)
		_, card := getWithClient(t, client, env.baseURL+"/containers/CSQU3054383")
		photoHref := fmt.Sprintf(`href="/photos/%d"`, photoID)
		if !strings.Contains(card, photoHref) {
			t.Fatalf("%s card missing survey photo link %s", tc.name, photoHref)
		}
		pResp, _ := getWithClient(t, client, fmt.Sprintf("%s/photos/%d", env.baseURL, photoID))
		if pResp.StatusCode != http.StatusOK {
			t.Fatalf("%s GET survey photo status = %d, want 200", tc.name, pResp.StatusCode)
		}
	}

	// A new browser session after a server restart still reaches the photo from the card.
	restartDeps := Deps{DB: env.pool, PhotoDir: env.photoDir}
	restartTS := startTestServer(t, withMiddleware(restartDeps, routesMux(restartDeps)))
	restartedTerminal := newBrowser()
	loginClient(t, restartedTerminal, restartTS.URL, "terminal", testDemoPassword)
	_, restartedCard := getWithClient(t, restartedTerminal, restartTS.URL+"/containers/CSQU3054383")
	photoHref := fmt.Sprintf(`href="/photos/%d"`, photoID)
	if !strings.Contains(restartedCard, photoHref) {
		t.Fatalf("restarted-session card missing survey photo link %s", photoHref)
	}
	restartedPhotoResp, restartedPhotoBody := getWithClient(t, restartedTerminal, restartTS.URL+fmt.Sprintf("/photos/%d", photoID))
	if restartedPhotoResp.StatusCode != http.StatusOK || !bytes.Equal([]byte(restartedPhotoBody), storedBytes) {
		t.Fatalf("restarted-session photo fetch = %d/%d bytes, want 200 matching stored photo", restartedPhotoResp.StatusCode, len(restartedPhotoBody))
	}

	// Direct filesystem/web paths do not expose photos.
	for _, direct := range []string{
		"/" + storedPath,
		"/data/photos/" + storedPath,
		"/photos/" + storedPath,
	} {
		directResp, directBody := getWithClient(t, terminal, env.baseURL+direct)
		if directResp.StatusCode != http.StatusNotFound {
			t.Errorf("direct GET %s status = %d, want 404", direct, directResp.StatusCode)
		}
		if directBody == string(storedBytes) {
			t.Errorf("direct GET %s exposed photo bytes", direct)
		}
	}

	// Exact replay after state change returns the existing survey without duplicates.
	surveysBefore, photosBefore, eventsBefore := surveyRowCounts(t, env.pool)
	replayResp, replayBody := postSurvey(t, terminal, env.baseURL+"/containers/CSQU3054383/survey", fields, photo, map[string]string{CSRFHeaderName: csrf})
	if replayResp.StatusCode != http.StatusSeeOther || replayResp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("replay survey POST = %d Location=%q body=%s, want 303 card", replayResp.StatusCode, replayResp.Header.Get("Location"), replayBody)
	}
	if s, p, e := surveyRowCounts(t, env.pool); s != surveysBefore || p != photosBefore || e != eventsBefore {
		t.Fatalf("replay created rows: surveys/photos/events = %d/%d/%d, want %d/%d/%d", s, p, e, surveysBefore, photosBefore, eventsBefore)
	}
	if surveyStagingFileCount(t, env.photoDir) != 0 {
		t.Fatal("replay left staging temp file")
	}

	// Unauthorized exact replay is rejected after a role change.
	if _, err := env.pool.Exec(context.Background(), `UPDATE users SET role = 'dispatcher' WHERE username = 'terminal'`); err != nil {
		t.Fatalf("change terminal role: %v", err)
	}
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `UPDATE users SET role = 'terminal_worker' WHERE username = 'terminal'`)
	})
	deniedResp, _ := postSurvey(t, terminal, env.baseURL+"/containers/CSQU3054383/survey", fields, photo, map[string]string{CSRFHeaderName: csrf})
	if deniedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthorized exact replay status = %d, want 403", deniedResp.StatusCode)
	}
	if s, p, e := surveyRowCounts(t, env.pool); s != surveysBefore || p != photosBefore || e != eventsBefore {
		t.Fatalf("denied replay changed rows: %d/%d/%d", s, p, e)
	}
}

func TestSurveyValidationErrorsPreserveInputAndRejectUnsafeUploads(t *testing.T) {
	env := setupSurveyEnv(t)
	terminal := newBrowser()
	loginClient(t, terminal, env.baseURL, "terminal", testDemoPassword)
	csrf := sessionCSRFForUser(t, env.pool, "terminal")
	jpegFixture := surveyJPEGFixture(t)
	_, hidden := getSurveyForm(t, terminal, env.baseURL, "CSQU3054383")
	target := env.baseURL + "/containers/CSQU3054383/survey"
	headers := map[string]string{CSRFHeaderName: csrf}
	surveysBefore, photosBefore, eventsBefore := surveyRowCounts(t, env.pool)

	subtests := []struct {
		name       string
		fields     map[string]string
		photo      *surveyUpload
		wantStatus int
		wantBody   []string
	}{
		{
			name:       "missing photo preserves entered text",
			fields:     surveyFields(hidden, "damage", "SCF-10", "C-1", "Описание без фото"),
			photo:      nil,
			wantStatus: http.StatusBadRequest,
			wantBody:   []string{"Описание без фото", `value="damage" checked`, "SCF-10", "C-1", "Выберите фото"},
		},
		{
			name:       "heic rejected with clear message and preserved text",
			fields:     surveyFields(hidden, "wear", "", "", "HEIC описание"),
			photo:      &surveyUpload{field: "photo", filename: "photo.heic", contentType: "image/heic", data: surveyHEICBytes()},
			wantStatus: http.StatusBadRequest,
			wantBody:   []string{"HEIC описание", "HEIC", "JPEG", `value="wear" checked`},
		},
		{
			name:       "spoofed mime rejected and text preserved",
			fields:     surveyFields(hidden, "bad_repair", "BR-2", "C-2", "Подмена MIME"),
			photo:      &surveyUpload{field: "photo", filename: "fake.jpg", contentType: "image/jpeg", data: []byte("plain text not an image")},
			wantStatus: http.StatusBadRequest,
			wantBody:   []string{"Подмена MIME", "JPEG", "PNG"},
		},
		{
			name:       "invalid verdict preserves description",
			fields:     surveyFields(hidden, "broken", "", "", "Неверный вердикт"),
			photo:      &surveyUpload{field: "photo", filename: "ok.jpg", contentType: "image/jpeg", data: jpegFixture},
			wantStatus: http.StatusBadRequest,
			wantBody:   []string{"Неверный вердикт"},
		},
		{
			name:   "oversized 11 MB rejected",
			fields: surveyFields(hidden, "damage", "", "", "Большое фото"),
			photo: &surveyUpload{field: "photo", filename: "big.jpg", contentType: "image/jpeg", data: func() []byte {
				data := make([]byte, 11<<20)
				copy(data, jpegFixture)
				return data
			}()},
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name: "stale operation version preserves text",
			fields: func() map[string]string {
				f := surveyFields(hidden, "bad_repair", "BR-2", "", "Устаревшая форма")
				f["operation_version"] = "0"
				return f
			}(),
			photo:      &surveyUpload{field: "photo", filename: "ok.jpg", contentType: "image/jpeg", data: jpegFixture},
			wantStatus: http.StatusConflict,
			wantBody:   []string{"Устаревшая форма", `value="bad_repair" checked`},
		},
		{
			name: "missing operation version rejected",
			fields: func() map[string]string {
				f := surveyFields(hidden, "wear", "", "", "Без версии")
				delete(f, "operation_version")
				return f
			}(),
			photo:      &surveyUpload{field: "photo", filename: "ok.jpg", contentType: "image/jpeg", data: jpegFixture},
			wantStatus: http.StatusBadRequest,
			wantBody:   []string{"Без версии"},
		},
	}
	for _, tc := range subtests {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := postSurvey(t, terminal, target, tc.fields, tc.photo, headers)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("POST survey status = %d, want %d; body=%s", resp.StatusCode, tc.wantStatus, body)
			}
			for _, want := range tc.wantBody {
				if !strings.Contains(body, want) {
					t.Errorf("response body missing %q; body=%s", want, body)
				}
			}
			assertSurveyErrorContract(t, body)
			if surveyStagingFileCount(t, env.photoDir) != 0 {
				t.Fatal("failed survey left staging temp file")
			}
		})
	}

	t.Run("truncated multipart creates no survey and cleans temp", func(t *testing.T) {
		fields := surveyFields(hidden, "damage", "", "", "Обрыв загрузки")
		fullBody, contentType := buildSurveyMultipart(t, fields, &surveyUpload{
			field: "photo", filename: "ok.jpg", contentType: "image/jpeg", data: jpegFixture,
		})
		truncated := fullBody[:len(fullBody)*2/3]
		resp, body := postSurveyRaw(t, terminal, target, truncated, contentType, headers)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("truncated multipart status = %d, want 400; body=%s", resp.StatusCode, body)
		}
		if surveyStagingFileCount(t, env.photoDir) != 0 {
			t.Fatal("truncated multipart left staging temp file")
		}
	})

	if s, p, e := surveyRowCounts(t, env.pool); s != surveysBefore || p != photosBefore || e != eventsBefore {
		t.Fatalf("failed survey uploads created rows: surveys/photos/events = %d/%d/%d, want %d/%d/%d", s, p, e, surveysBefore, photosBefore, eventsBefore)
	}
}

func TestSurveyRBACCSRFStaleStateAndReturnEventConflicts(t *testing.T) {
	env := setupSurveyEnv(t)
	terminal := newBrowser()
	loginClient(t, terminal, env.baseURL, "terminal", testDemoPassword)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, env.baseURL, "dispatcher", testDemoPassword)
	accountant := newBrowser()
	loginClient(t, accountant, env.baseURL, "accountant", testDemoPassword)
	leaseMgr := newBrowser()
	loginClient(t, leaseMgr, env.baseURL, "lease_mgr", testDemoPassword)
	terminalCSRF := sessionCSRFForUser(t, env.pool, "terminal")
	dispatcherCSRF := sessionCSRFForUser(t, env.pool, "dispatcher")
	jpegFixture := surveyJPEGFixture(t)
	target := env.baseURL + "/containers/CSQU3054383/survey"

	// Card action is only for terminal_worker and only for confirmed LEASE_RETURNED waiting survey.
	_, terminalCard := getWithClient(t, terminal, env.baseURL+"/containers/CSQU3054383")
	if !strings.Contains(terminalCard, "Оформить осмотр") {
		t.Fatal("terminal card missing survey action")
	}
	for _, client := range []*http.Client{dispatcher, accountant, leaseMgr} {
		_, card := getWithClient(t, client, env.baseURL+"/containers/CSQU3054383")
		if strings.Contains(card, "Оформить осмотр") {
			t.Fatal("non-terminal card exposed survey action")
		}
	}

	// A container awaiting survey without a confirmed LEASE_RETURNED event gets no action or form.
	wrongContainerID := createFixtureContainer(t, env.pool, "TGHU1234567", "22G1")
	if err := env.gateway.WithCommand(context.Background(), wrongContainerID, containers.Actor{ID: env.dispatcherID, Role: RoleDispatcher}, func(tx *containers.Tx, locked containers.Container) error {
		_, _, appendErr := env.store.AppendEvent(context.Background(), tx, locked.ID, env.dispatcherID, "inventory", "seed-await-inv", "seed-await-inv", domain.Event{
			Type:     domain.EventInventoryConfirmed,
			Planned:  domain.Actual,
			FactDate: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
			Payload: mustJSON(t, domain.InventoryConfirmedPayload{
				LocationMode: "at_facility", FacilityID: &env.northID, LastFacilityID: &env.northID,
				LoadStatus: "empty", TripStatus: "none", TechCondition: "awaiting_survey",
			}),
		})
		return appendErr
	}); err != nil {
		t.Fatalf("seed awaiting_survey inventory container: %v", err)
	}
	_, wrongCard := getWithClient(t, terminal, env.baseURL+"/containers/TGHU1234567")
	if strings.Contains(wrongCard, "Оформить осмотр") {
		t.Fatal("card showed survey action without confirmed LEASE_RETURNED event")
	}
	noFormResp, _ := getWithClient(t, terminal, env.baseURL+"/containers/TGHU1234567/survey")
	if noFormResp.StatusCode != http.StatusConflict {
		t.Fatalf("GET survey form for non-return awaiting container status = %d, want 409", noFormResp.StatusCode)
	}

	// RBAC: non-terminal and anonymous denied on GET/POST.
	dispatchFormResp, _ := getWithClient(t, dispatcher, env.baseURL+"/containers/CSQU3054383/survey")
	if dispatchFormResp.StatusCode != http.StatusForbidden {
		t.Fatalf("dispatcher GET survey form status = %d, want 403", dispatchFormResp.StatusCode)
	}
	anonClient := newBrowser()
	anonFormResp, _ := getWithClient(t, anonClient, env.baseURL+"/containers/CSQU3054383/survey")
	if anonFormResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous GET survey form status = %d, want 401", anonFormResp.StatusCode)
	}
	_, hidden := getSurveyForm(t, terminal, env.baseURL, "CSQU3054383")
	validPhoto := &surveyUpload{field: "photo", filename: "ok.jpg", contentType: "image/jpeg", data: jpegFixture}
	dispatchPost, _ := postSurvey(t, dispatcher, target, surveyFields(hidden, "wear", "", "", "Не та роль"), validPhoto, map[string]string{CSRFHeaderName: dispatcherCSRF})
	if dispatchPost.StatusCode != http.StatusForbidden {
		t.Fatalf("dispatcher POST survey status = %d, want 403", dispatchPost.StatusCode)
	}

	// CSRF fail-closed for multipart: header required even if field is present.
	noHeaderResp, _ := postSurvey(t, terminal, target, surveyFields(hidden, "wear", "", "", "Без CSRF"), validPhoto, nil)
	if noHeaderResp.StatusCode != http.StatusForbidden {
		t.Fatalf("multipart survey without X-CSRF-Token status = %d, want 403", noHeaderResp.StatusCode)
	}
	wrongHeaderResp, _ := postSurvey(t, terminal, target, surveyFields(hidden, "wear", "", "", "Неверный CSRF"), validPhoto, map[string]string{CSRFHeaderName: dispatcherCSRF})
	if wrongHeaderResp.StatusCode != http.StatusForbidden {
		t.Fatalf("multipart survey with foreign CSRF status = %d, want 403", wrongHeaderResp.StatusCode)
	}

	// Stale form after another state change: version bumps while still awaiting survey.
	if err := env.gateway.WithCommand(context.Background(), env.containerID, containers.Actor{ID: env.dispatcherID, Role: RoleDispatcher}, func(tx *containers.Tx, locked containers.Container) error {
		now := time.Now().UTC()
		_, _, appendErr := env.store.AppendEvent(context.Background(), tx, locked.ID, env.dispatcherID, "form", "survey-stale-gate-in", "survey-stale-gate-in", domain.Event{
			Type:     domain.EventGateIn,
			Planned:  domain.Actual,
			FactDate: now,
			Payload:  mustJSON(t, domain.GateInPayload{FacilityID: env.northID, LoadStatus: "empty"}),
		})
		return appendErr
	}); err != nil {
		t.Fatalf("bump container version before stale survey POST: %v", err)
	}
	staleResp, staleBody := postSurvey(t, terminal, target, surveyFields(hidden, "wear", "", "", "Устаревшая форма после смены состояния"), validPhoto, map[string]string{CSRFHeaderName: terminalCSRF})
	if staleResp.StatusCode != http.StatusConflict {
		t.Fatalf("stale form after state change status = %d, want 409; body=%s", staleResp.StatusCode, staleBody)
	}
	if !strings.Contains(staleBody, "Устаревшая форма после смены состояния") {
		t.Fatalf("stale form error did not preserve description: %s", staleBody)
	}
	if surveyStagingFileCount(t, env.photoDir) != 0 {
		t.Fatal("stale form conflict left staging temp")
	}

	// Wrong event type and foreign event are rejected with 409 and no survey.
	_, freshHidden := getSurveyForm(t, terminal, env.baseURL, "CSQU3054383")
	var leaseIssuedEventID int64
	if err := env.pool.QueryRow(context.Background(), `
		SELECT id FROM container_events WHERE container_id = $1 AND event_type = 'LEASE_ISSUED' ORDER BY id LIMIT 1`, env.containerID).Scan(&leaseIssuedEventID); err != nil {
		t.Fatalf("load LEASE_ISSUED event id: %v", err)
	}
	wrongTypeFields := surveyFields(freshHidden, "wear", "", "", "Событие другого типа")
	wrongTypeFields["return_event_id"] = strconv.FormatInt(leaseIssuedEventID, 10)
	wrongTypeResp, wrongTypeBody := postSurvey(t, terminal, target, wrongTypeFields, validPhoto, map[string]string{CSRFHeaderName: terminalCSRF})
	if wrongTypeResp.StatusCode != http.StatusConflict {
		t.Fatalf("wrong event type POST status = %d, want 409; body=%s", wrongTypeResp.StatusCode, wrongTypeBody)
	}
	if !strings.Contains(wrongTypeBody, "Событие другого типа") {
		t.Fatalf("wrong event type error did not preserve description")
	}
	wrongTypeHidden := surveyFormHidden(t, wrongTypeBody)
	if wrongTypeHidden["return_event_id"] != strconv.FormatInt(env.returnEventID, 10) {
		t.Fatalf("wrong-type error form return_event_id = %q, want current projection %d", wrongTypeHidden["return_event_id"], env.returnEventID)
	}
	if wrongTypeHidden["operation_version"] != strconv.FormatInt(currentStateVersion(t, env.pool, env.containerID), 10) {
		t.Fatalf("wrong-type error form version = %q, want current version", wrongTypeHidden["operation_version"])
	}

	_, otherReturnEventID, _ := env.issueAndReturn(t, "CSQU3050080", 1, 2)
	foreignFields := surveyFields(freshHidden, "wear", "", "", "Событие чужого контейнера")
	foreignFields["return_event_id"] = strconv.FormatInt(otherReturnEventID, 10)
	foreignResp, foreignBody := postSurvey(t, terminal, target, foreignFields, validPhoto, map[string]string{CSRFHeaderName: terminalCSRF})
	if foreignResp.StatusCode != http.StatusConflict {
		t.Fatalf("foreign return event POST status = %d, want 409; body=%s", foreignResp.StatusCode, foreignBody)
	}
	if !strings.Contains(foreignBody, "Событие чужого контейнера") {
		t.Fatalf("foreign event error did not preserve description")
	}
	foreignHidden := surveyFormHidden(t, foreignBody)
	if foreignHidden["return_event_id"] != strconv.FormatInt(env.returnEventID, 10) {
		t.Fatalf("foreign error form return_event_id = %q, want current projection %d", foreignHidden["return_event_id"], env.returnEventID)
	}
	if foreignHidden["operation_version"] != strconv.FormatInt(currentStateVersion(t, env.pool, env.containerID), 10) {
		t.Fatalf("foreign error form version = %q, want current version", foreignHidden["operation_version"])
	}
	if surveyStagingFileCount(t, env.photoDir) != 0 {
		t.Fatal("return event conflicts left staging temp")
	}
	if s, p, _ := surveyRowCounts(t, env.pool); s != 0 || p != 0 {
		t.Fatalf("rejected requests created rows: surveys/photos = %d/%d", s, p)
	}

	// Two confirmed returns: old returnEventID -> 409, current returnEventID succeeds.
	var secondReturn int64
	if err := env.pool.QueryRow(context.Background(), `
		INSERT INTO container_events (
			container_id, append_seq, event_type, planned_or_actual, fact_date,
			date_only, author_id, source, source_ref, external_id, reason, payload, payload_hash
		)
		SELECT $1, COALESCE(MAX(append_seq), 0) + 1,
		       'LEASE_RETURNED', 'actual', $2, FALSE, $3,
		       'form', 'seed-second-return', 'seed-second-return',
		       'Второй подтверждённый возврат', $4::jsonb, $5
		FROM container_events WHERE container_id = $1
		RETURNING id`,
		env.containerID, time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC), env.terminalID,
		fmt.Sprintf(`{"lease_id":999,"facility_id":%d,"load_status":"empty"}`, env.northID),
		strings.Repeat("e", 64)).Scan(&secondReturn); err != nil {
		t.Fatalf("insert second confirmed return event: %v", err)
	}
	if _, err := env.pool.Exec(context.Background(), `
		UPDATE container_state
		SET tech_condition = 'awaiting_survey', tech_event_id = $1, version = version + 1
		WHERE container_id = $2`, secondReturn, env.containerID); err != nil {
		t.Fatalf("point projection at second return: %v", err)
	}
	_, newHidden := getSurveyForm(t, terminal, env.baseURL, "CSQU3054383")
	if newHidden["return_event_id"] != strconv.FormatInt(secondReturn, 10) {
		t.Fatalf("form return_event_id after second return = %q, want %d", newHidden["return_event_id"], secondReturn)
	}
	oldReturnFields := surveyFields(newHidden, "damage", "", "", "Старый подтверждённый возврат")
	oldReturnFields["return_event_id"] = strconv.FormatInt(env.returnEventID, 10)
	oldResp, oldBody := postSurvey(t, terminal, target, oldReturnFields, validPhoto, map[string]string{CSRFHeaderName: terminalCSRF})
	if oldResp.StatusCode != http.StatusConflict {
		t.Fatalf("old returnEventID POST status = %d, want 409; body=%s", oldResp.StatusCode, oldBody)
	}
	if !strings.Contains(oldBody, "Старый подтверждённый возврат") {
		t.Fatalf("old return event error did not preserve description")
	}
	oldErrorHidden := surveyFormHidden(t, oldBody)
	if oldErrorHidden["return_event_id"] != strconv.FormatInt(secondReturn, 10) {
		t.Fatalf("old-return error form return_event_id = %q, want current projection %d", oldErrorHidden["return_event_id"], secondReturn)
	}
	if oldErrorHidden["operation_version"] != strconv.FormatInt(currentStateVersion(t, env.pool, env.containerID), 10) {
		t.Fatalf("old-return error form version = %q, want current version", oldErrorHidden["operation_version"])
	}
	if s, p, _ := surveyRowCounts(t, env.pool); s != 0 || p != 0 {
		t.Fatalf("old return request created rows: surveys/photos = %d/%d", s, p)
	}

	// Resubmitting directly from the 409 error page uses the refreshed hidden
	// return_event_id and operation_version and succeeds.
	newFields := surveyFields(oldErrorHidden, "damage", "SCF-10", "CEDEX-7", "Актуальный возврат")
	newResp, newBody := postSurvey(t, terminal, target, newFields, validPhoto, map[string]string{CSRFHeaderName: terminalCSRF})
	if newResp.StatusCode != http.StatusSeeOther || newResp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("current returnEventID POST = %d Location=%q body=%s, want 303 card", newResp.StatusCode, newResp.Header.Get("Location"), newBody)
	}
	var savedReturnID int64
	if err := env.pool.QueryRow(context.Background(), `SELECT return_event_id FROM surveys ORDER BY id DESC LIMIT 1`).Scan(&savedReturnID); err != nil {
		t.Fatalf("load saved survey return event: %v", err)
	}
	if savedReturnID != secondReturn {
		t.Fatalf("saved survey return_event_id = %d, want %d", savedReturnID, secondReturn)
	}
}

func TestSurveySameDayReturnHTTPSucceedsWithoutReviewOrOrphan(t *testing.T) {
	pool := startWebTestDB(t)
	photoDir := t.TempDir()
	deps := Deps{DB: pool, PhotoDir: photoDir}
	ts := startTestServer(t, withMiddleware(deps, routesMux(deps)))
	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := leases.NewStore(pool, gw, cStore, leases.DefaultTerms())
	env := &surveyTestEnv{
		pool:         pool,
		baseURL:      ts.URL,
		photoDir:     photoDir,
		terminalID:   lookupUserID(t, pool, "terminal"),
		leaseMgrID:   lookupUserID(t, pool, "lease_mgr"),
		dispatcherID: lookupUserID(t, pool, "dispatcher"),
		accountantID: lookupUserID(t, pool, "accountant"),
		northID:      lookupFacilityID(t, pool, "terminal-severny"),
		store:        cStore,
		gateway:      gw,
		leaseStore:   lStore,
	}
	loc, err := time.LoadLocation(domain.DefaultOperatorTimezone)
	if err != nil {
		t.Fatalf("load operator timezone: %v", err)
	}
	nowLocal := time.Now().In(loc)
	today := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, time.UTC)
	env.containerID = createFixtureContainer(t, pool, "CSQU3054383", "42G1")
	leaseID, err := lStore.Issue(context.Background(), env.containerID, "ООО Сегодня", today.AddDate(0, 0, -1), 0, 120000, env.leaseMgrID)
	if err != nil {
		t.Fatalf("issue same-day lease: %v", err)
	}
	res, err := lStore.Return(context.Background(), leaseID, today, env.northID, "empty", env.terminalID)
	if err != nil {
		t.Fatalf("same-day return: %v", err)
	}
	env.returnEventID = res.ReturnEventID
	env.leaseID = leaseID

	terminal := newBrowser()
	loginClient(t, terminal, env.baseURL, "terminal", testDemoPassword)
	csrf := sessionCSRFForUser(t, pool, "terminal")
	_, hidden := getSurveyForm(t, terminal, env.baseURL, "CSQU3054383")
	fields := surveyFields(hidden, "damage", "SCF-10", "", "Осмотр в день возврата")
	photo := &surveyUpload{field: "photo", filename: "today.jpg", contentType: "image/jpeg", data: surveyJPEGFixture(t)}
	resp, body := postSurvey(t, terminal, env.baseURL+"/containers/CSQU3054383/survey", fields, photo, map[string]string{CSRFHeaderName: csrf})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("same-day survey POST = %d Location=%q body=%s, want 303 card", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	var pending, surveys, photosCount int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, env.containerID).Scan(&pending); err != nil {
		t.Fatalf("count pending reviews: %v", err)
	}
	if pending != 0 {
		t.Fatalf("same-day survey pending reviews = %d, want 0", pending)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM surveys WHERE container_id = $1`, env.containerID).Scan(&surveys); err != nil {
		t.Fatalf("count surveys: %v", err)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM photos WHERE survey_id IN (SELECT id FROM surveys WHERE container_id = $1)`, env.containerID).Scan(&photosCount); err != nil {
		t.Fatalf("count photos: %v", err)
	}
	if surveys != 1 || photosCount != 1 {
		t.Fatalf("same-day survey rows = surveys %d photos %d, want 1/1", surveys, photosCount)
	}
	var techCondition string
	if err := pool.QueryRow(context.Background(), `SELECT tech_condition FROM container_state WHERE container_id = $1`, env.containerID).Scan(&techCondition); err != nil {
		t.Fatalf("load tech condition: %v", err)
	}
	if techCondition != "damaged" {
		t.Fatalf("same-day survey tech_condition = %q, want damaged", techCondition)
	}
	if surveyStagingFileCount(t, photoDir) != 0 {
		t.Fatal("same-day survey left staging temp file")
	}
	entries, err := os.ReadDir(photoDir)
	if err != nil {
		t.Fatalf("read photo dir: %v", err)
	}
	fileCount := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			fileCount++
		}
	}
	if fileCount != 1 {
		t.Fatalf("same-day survey finalized files = %d, want exactly 1 referenced photo", fileCount)
	}
}
