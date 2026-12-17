package web

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"kudabox/internal/exchange"
	"kudabox/internal/imports"
)

const testFlashCookieName = "kudabox_flash"

func flashRawSetCookieHeaders(resp *http.Response) []string {
	var out []string
	for _, header := range resp.Header.Values("Set-Cookie") {
		if strings.HasPrefix(strings.TrimSpace(header), testFlashCookieName+"=") {
			out = append(out, header)
		}
	}
	return out
}

func flashCookies(resp *http.Response) []*http.Cookie {
	var out []*http.Cookie
	for _, cookie := range resp.Cookies() {
		if cookie.Name == testFlashCookieName {
			out = append(out, cookie)
		}
	}
	return out
}

func wantFlashCookie(t *testing.T, resp *http.Response, code string, secure bool) *http.Cookie {
	t.Helper()
	raw := flashRawSetCookieHeaders(resp)
	if len(raw) != 1 {
		t.Fatalf("flash Set-Cookie count = %d, want 1 with %s=%s; headers=%v", len(raw), testFlashCookieName, code, resp.Header.Values("Set-Cookie"))
	}
	cookies := flashCookies(resp)
	if len(cookies) != 1 {
		t.Fatalf("parsed flash cookie count = %d, want 1; headers=%v", len(cookies), raw)
	}
	cookie := cookies[0]
	if cookie.Value != code {
		t.Errorf("flash cookie value = %q, want %q", cookie.Value, code)
	}
	if cookie.Path != "/" {
		t.Errorf("flash cookie Path = %q, want /", cookie.Path)
	}
	if cookie.MaxAge != 30 {
		t.Errorf("flash cookie MaxAge = %d, want 30", cookie.MaxAge)
	}
	if !cookie.HttpOnly {
		t.Errorf("flash cookie must be HttpOnly")
	}
	if cookie.Secure != secure {
		t.Errorf("flash cookie Secure = %v, want %v", cookie.Secure, secure)
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("flash cookie SameSite = %v, want Lax", cookie.SameSite)
	}
	return cookie
}

func wantFlashCleared(t *testing.T, resp *http.Response) {
	t.Helper()
	raw := flashRawSetCookieHeaders(resp)
	if len(raw) != 1 {
		t.Fatalf("flash clear Set-Cookie count = %d, want 1; headers=%v", len(raw), resp.Header.Values("Set-Cookie"))
	}
	cookies := flashCookies(resp)
	if len(cookies) != 1 {
		t.Fatalf("parsed flash clear cookie count = %d, want 1; headers=%v", len(cookies), raw)
	}
	cookie := cookies[0]
	if cookie.Value != "" {
		t.Errorf("flash clear cookie value = %q, want empty", cookie.Value)
	}
	expired := cookie.MaxAge < 0 || (!cookie.Expires.IsZero() && cookie.Expires.Before(time.Now()))
	if !expired {
		t.Errorf("flash clear cookie is not expired: MaxAge=%d Expires=%v; header=%s", cookie.MaxAge, cookie.Expires, raw[0])
	}
	if cookie.Path != "/" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("flash clear cookie attributes = %+v, want Path=/, HttpOnly, SameSite=Lax", cookie)
	}
}

func assertNoFlashCookieHeader(t *testing.T, resp *http.Response) {
	t.Helper()
	if raw := flashRawSetCookieHeaders(resp); len(raw) != 0 {
		t.Errorf("unexpected flash Set-Cookie headers: %v", raw)
	}
}

func assertFlashBanner(t *testing.T, body, message string) {
	t.Helper()
	if !strings.Contains(body, `class="flash" role="status"`) {
		t.Errorf("body missing flash role=status element")
	}
	want := `<p class="flash" role="status">` + message + `</p>`
	if !strings.Contains(body, want) {
		t.Errorf("body missing flash message %q; want %q", message, want)
	}
}

func assertNoFlashBanner(t *testing.T, body string) {
	t.Helper()
	if strings.Contains(body, `class="flash"`) {
		t.Errorf("body must not contain flash banner")
	}
}

func getWithFlashCookie(t *testing.T, client *http.Client, target, value string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("create GET %s: %v", target, err)
	}
	req.AddCookie(&http.Cookie{Name: testFlashCookieName, Value: value})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read GET %s: %v", target, err)
	}
	return resp, string(body)
}

func postFormWithFlashCookie(t *testing.T, client *http.Client, target string, values url.Values, cookieValue string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatalf("create POST %s: %v", target, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookieValue != "" {
		req.AddCookie(&http.Cookie{Name: testFlashCookieName, Value: cookieValue})
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", target, err)
	}
	return resp
}

func TestFlashAllowlistedMessagesAreShownOnceAndUnknownCodesIgnored(t *testing.T) {
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	cases := []struct {
		code    string
		message string
	}{
		{"event_saved", "Изменение сохранено"},
		{"lease_saved", "Аренда сохранена"},
		{"repair_saved", "Ремонт сохранён"},
		{"share_saved", "Доля компании подтверждена"},
		{"survey_saved", "Осмотр сохранён"},
		{"exchange_sent", "Начисление передано в 1С"},
		{"exchange_refreshed", "Статус обмена обновлён"},
		{"review_saved", "Решение по конфликту сохранено"},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			resp, body := getWithFlashCookie(t, dispatcher, baseURL+"/containers", tc.code)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /containers status = %d, want 200", resp.StatusCode)
			}
			assertFlashBanner(t, body, tc.message)
			wantFlashCleared(t, resp)

			resp2, body2 := getWithClient(t, dispatcher, baseURL+"/containers")
			if resp2.StatusCode != http.StatusOK {
				t.Fatalf("second GET /containers status = %d, want 200", resp2.StatusCode)
			}
			assertNoFlashBanner(t, body2)
			assertNoFlashCookieHeader(t, resp2)
		})
	}

	t.Run("unknown cookie ignored and cleared", func(t *testing.T) {
		resp, body := getWithFlashCookie(t, dispatcher, baseURL+"/containers", "forged_user_text")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /containers status = %d, want 200", resp.StatusCode)
		}
		assertNoFlashBanner(t, body)
		if strings.Contains(body, "forged_user_text") {
			t.Errorf("unknown flash cookie value leaked into body")
		}
		wantFlashCleared(t, resp)
	})

	t.Run("login shell-less page does not display flash and clears cookie", func(t *testing.T) {
		anonymous := newBrowser()
		resp, body := getWithFlashCookie(t, anonymous, baseURL+"/login", "survey_saved")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /login status = %d, want 200", resp.StatusCode)
		}
		assertNoFlashBanner(t, body)
		if strings.Contains(body, "Осмотр сохранён") {
			t.Errorf("login page displayed flash message")
		}
		wantFlashCleared(t, resp)
	})

	t.Run("import shell-less data path does not display flash and clears cookie", func(t *testing.T) {
		resp, body := getWithFlashCookie(t, dispatcher, baseURL+"/imports/events", "survey_saved")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /imports/events status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		assertNoFlashBanner(t, body)
		if strings.Contains(body, "Осмотр сохранён") {
			t.Errorf("import page displayed flash message")
		}
		wantFlashCleared(t, resp)
	})

	data := shellDataFor(RoleDispatcher, "Диспетчер", "csrf", "light", nil)
	if data.Flash != "" {
		t.Errorf("shellDataFor Flash = %q, want empty", data.Flash)
	}
}

func TestFlashGateInSuccessCookieBannerClearAndErrors(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	csrf := sessionCSRFForUser(t, pool, "dispatcher")

	_, initialBody := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	initialVersion := parseOperationVersion(t, initialBody)

	stale := postForm(t, dispatcher, baseURL+"/containers/CSQU3054383/gate-in", url.Values{
		"csrf_token":        {csrf},
		"facility_id":       {strconv.FormatInt(env.southID, 10)},
		"load_status":       {"empty"},
		"operation_version": {"1"},
	})
	stale.Body.Close()
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("stale gate-in status = %d, want 409", stale.StatusCode)
	}
	assertNoFlashCookieHeader(t, stale)

	invalid := postForm(t, dispatcher, baseURL+"/containers/CSQU3054383/gate-in", url.Values{
		"csrf_token":        {csrf},
		"facility_id":       {"999999"},
		"load_status":       {"full"},
		"operation_version": {initialVersion},
	})
	invalid.Body.Close()
	if invalid.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid gate-in status = %d, want 400", invalid.StatusCode)
	}
	assertNoFlashCookieHeader(t, invalid)

	ok := postForm(t, dispatcher, baseURL+"/containers/CSQU3054383/gate-in", url.Values{
		"csrf_token":        {csrf},
		"facility_id":       {strconv.FormatInt(env.southID, 10)},
		"load_status":       {"empty"},
		"fact_date":         {"2026-12-03"},
		"reason":            {"Прибытие на южный терминал"},
		"operation_version": {initialVersion},
	})
	ok.Body.Close()
	if ok.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid gate-in status = %d, want 303", ok.StatusCode)
	}
	if loc := ok.Header.Get("Location"); loc != "/containers/CSQU3054383" {
		t.Fatalf("valid gate-in Location = %q, want /containers/CSQU3054383", loc)
	}
	wantFlashCookie(t, ok, "event_saved", false)

	cardResp, cardBody := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	if cardResp.StatusCode != http.StatusOK {
		t.Fatalf("GET card after gate-in status = %d, want 200", cardResp.StatusCode)
	}
	assertFlashBanner(t, cardBody, "Изменение сохранено")
	wantFlashCleared(t, cardResp)

	secondResp, secondBody := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	if secondResp.StatusCode != http.StatusOK {
		t.Fatalf("second GET card status = %d, want 200", secondResp.StatusCode)
	}
	assertNoFlashBanner(t, secondBody)
	assertNoFlashCookieHeader(t, secondResp)
}

func TestFlashLeaseIssueSuccessCookieBanner(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	baseURL := startContainerTestServer(t, pool)

	createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "empty", "none", "", "ok", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))

	leaseMgr := newBrowser()
	loginClient(t, leaseMgr, baseURL, "lease_mgr", testDemoPassword)
	csrf := sessionCSRFForUser(t, pool, "lease_mgr")

	_, cardBody := getWithClient(t, leaseMgr, baseURL+"/containers/CSQU3054383")
	version := parseOperationVersion(t, cardBody)
	formToken := hiddenInputValue(t, cardBody, "form_token")

	stale := postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {csrf},
		"lessee":            {"ООО Устаревшая Версия"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"2"},
		"rate_minor":        {"120000"},
		"operation_version": {"0"},
		"form_token":        {formToken},
	})
	stale.Body.Close()
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("stale lease issue status = %d, want 409", stale.StatusCode)
	}
	assertNoFlashCookieHeader(t, stale)

	ok := postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {csrf},
		"lessee":            {"ООО Демо Арендатор"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"2"},
		"rate_minor":        {"120000"},
		"operation_version": {version},
		"form_token":        {formToken},
	})
	ok.Body.Close()
	if ok.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid lease issue status = %d, want 303", ok.StatusCode)
	}
	if loc := ok.Header.Get("Location"); loc != "/containers/CSQU3054383" {
		t.Fatalf("valid lease issue Location = %q, want /containers/CSQU3054383", loc)
	}
	wantFlashCookie(t, ok, "lease_saved", false)

	cardResp, cardAfter := getWithClient(t, leaseMgr, baseURL+"/containers/CSQU3054383")
	if cardResp.StatusCode != http.StatusOK {
		t.Fatalf("GET card after lease issue status = %d, want 200", cardResp.StatusCode)
	}
	assertFlashBanner(t, cardAfter, "Аренда сохранена")
	wantFlashCleared(t, cardResp)

	secondResp, secondBody := getWithClient(t, leaseMgr, baseURL+"/containers/CSQU3054383")
	if secondResp.StatusCode != http.StatusOK {
		t.Fatalf("second GET card status = %d, want 200", secondResp.StatusCode)
	}
	assertNoFlashBanner(t, secondBody)
	assertNoFlashCookieHeader(t, secondResp)

	// Returning the active lease also confirms the lease action with the same allowlisted code.
	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	terminalCSRF := sessionCSRFForUser(t, pool, "terminal")
	_, terminalCard := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	returnMatch := regexp.MustCompile(`action="(/leases/([0-9]+)/return)"`).FindStringSubmatch(terminalCard)
	if returnMatch == nil {
		t.Fatalf("terminal card missing active lease return form")
	}
	returnAction := returnMatch[1]
	returnVersion := parseOperationVersion(t, terminalCard)
	returnToken := hiddenInputValue(t, terminalCard, "form_token")
	returnOK := postForm(t, terminal, baseURL+returnAction, url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-10"},
		"facility_id":       {strconv.FormatInt(env.northID, 10)},
		"load_status":       {"empty"},
		"operation_version": {returnVersion},
		"form_token":        {returnToken},
	})
	returnOK.Body.Close()
	if returnOK.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid lease return status = %d, want 303", returnOK.StatusCode)
	}
	if loc := returnOK.Header.Get("Location"); loc != "/containers/CSQU3054383" {
		t.Fatalf("valid lease return Location = %q, want /containers/CSQU3054383", loc)
	}
	wantFlashCookie(t, returnOK, "lease_saved", false)

	returnCardResp, returnCardBody := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	if returnCardResp.StatusCode != http.StatusOK {
		t.Fatalf("GET card after lease return status = %d, want 200", returnCardResp.StatusCode)
	}
	assertFlashBanner(t, returnCardBody, "Аренда сохранена")
	wantFlashCleared(t, returnCardResp)
}

func TestFlashSurveySuccess303HTMXAndErrors(t *testing.T) {
	t.Run("normal 303 redirect", func(t *testing.T) {
		env := setupSurveyEnv(t)
		terminal := newBrowser()
		loginClient(t, terminal, env.baseURL, "terminal", testDemoPassword)
		csrf := sessionCSRFForUser(t, env.pool, "terminal")
		jpegFixture := surveyJPEGFixture(t)

		_, hidden := getSurveyForm(t, terminal, env.baseURL, "CSQU3054383")
		fields := surveyFields(hidden, "damage", "SCF-10", "CEDEX-42", "Вмятина на двери")

		badResp, badBody := postSurvey(t, terminal, env.baseURL+"/containers/CSQU3054383/survey", fields, nil, map[string]string{CSRFHeaderName: csrf})
		if badResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("survey without photo status = %d, want 400; body=%s", badResp.StatusCode, badBody)
		}
		assertNoFlashCookieHeader(t, badResp)

		_, hidden = getSurveyForm(t, terminal, env.baseURL, "CSQU3054383")
		staleFields := surveyFields(hidden, "damage", "SCF-10", "CEDEX-42", "Вмятина на двери")
		staleFields["operation_version"] = "0"
		photo := &surveyUpload{field: "photo", filename: "vmyatina.jpg", contentType: "image/jpeg", data: jpegFixture}
		staleResp, staleBody := postSurvey(t, terminal, env.baseURL+"/containers/CSQU3054383/survey", staleFields, photo, map[string]string{CSRFHeaderName: csrf})
		if staleResp.StatusCode != http.StatusConflict {
			t.Fatalf("stale survey status = %d, want 409; body=%s", staleResp.StatusCode, staleBody)
		}
		assertNoFlashCookieHeader(t, staleResp)

		_, hidden = getSurveyForm(t, terminal, env.baseURL, "CSQU3054383")
		fields = surveyFields(hidden, "damage", "SCF-10", "CEDEX-42", "Вмятина на двери")
		resp, body := postSurvey(t, terminal, env.baseURL+"/containers/CSQU3054383/survey", fields, photo, map[string]string{CSRFHeaderName: csrf})
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
			t.Fatalf("valid survey POST = %d Location=%q body=%s, want 303 /containers/CSQU3054383", resp.StatusCode, resp.Header.Get("Location"), body)
		}
		wantFlashCookie(t, resp, "survey_saved", false)

		cardResp, cardBody := getWithClient(t, terminal, env.baseURL+"/containers/CSQU3054383")
		if cardResp.StatusCode != http.StatusOK {
			t.Fatalf("GET card after survey status = %d, want 200", cardResp.StatusCode)
		}
		assertFlashBanner(t, cardBody, "Осмотр сохранён")
		wantFlashCleared(t, cardResp)

		secondResp, secondBody := getWithClient(t, terminal, env.baseURL+"/containers/CSQU3054383")
		if secondResp.StatusCode != http.StatusOK {
			t.Fatalf("second GET card status = %d, want 200", secondResp.StatusCode)
		}
		assertNoFlashBanner(t, secondBody)
		assertNoFlashCookieHeader(t, secondResp)
	})

	t.Run("htmx HX-Redirect success", func(t *testing.T) {
		env := setupSurveyEnv(t)
		terminal := newBrowser()
		loginClient(t, terminal, env.baseURL, "terminal", testDemoPassword)
		csrf := sessionCSRFForUser(t, env.pool, "terminal")
		jpegFixture := surveyJPEGFixture(t)

		_, hidden := getSurveyForm(t, terminal, env.baseURL, "CSQU3054383")
		fields := surveyFields(hidden, "wear", "", "", "Без замечаний")
		photo := &surveyUpload{field: "photo", filename: "ok.jpg", contentType: "image/jpeg", data: jpegFixture}
		resp, body := postSurvey(t, terminal, env.baseURL+"/containers/CSQU3054383/survey", fields, photo, map[string]string{
			CSRFHeaderName: csrf,
			"HX-Request":   "true",
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("htmx survey POST status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		if got := resp.Header.Get("HX-Redirect"); got != "/containers/CSQU3054383" {
			t.Errorf("HX-Redirect = %q, want /containers/CSQU3054383", got)
		}
		if got := resp.Header.Get("Location"); got != "" {
			t.Errorf("htmx survey Location = %q, want empty (no http.Redirect)", got)
		}
		wantFlashCookie(t, resp, "survey_saved", false)

		cardResp, cardBody := getWithClient(t, terminal, env.baseURL+"/containers/CSQU3054383")
		if cardResp.StatusCode != http.StatusOK {
			t.Fatalf("GET card after htmx survey status = %d, want 200", cardResp.StatusCode)
		}
		assertFlashBanner(t, cardBody, "Осмотр сохранён")
		wantFlashCleared(t, cardResp)

		secondResp, secondBody := getWithClient(t, terminal, env.baseURL+"/containers/CSQU3054383")
		if secondResp.StatusCode != http.StatusOK {
			t.Fatalf("second GET card status = %d, want 200", secondResp.StatusCode)
		}
		assertNoFlashBanner(t, secondBody)
		assertNoFlashCookieHeader(t, secondResp)
	})
}

func TestFlashOldCookieRaceKeepsSingleNewSetCookie(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	csrf := sessionCSRFForUser(t, pool, "dispatcher")

	_, initialBody := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	initialVersion := parseOperationVersion(t, initialBody)

	resp := postFormWithFlashCookie(t, dispatcher, baseURL+"/containers/CSQU3054383/gate-in", url.Values{
		"csrf_token":        {csrf},
		"facility_id":       {strconv.FormatInt(env.southID, 10)},
		"load_status":       {"empty"},
		"fact_date":         {"2026-12-03"},
		"reason":            {"Прибытие при старой flash cookie"},
		"operation_version": {initialVersion},
	}, "old")
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("gate-in with old flash cookie status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/containers/CSQU3054383" {
		t.Fatalf("gate-in Location = %q, want /containers/CSQU3054383", loc)
	}
	wantFlashCookie(t, resp, "event_saved", false)

	cardResp, cardBody := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	if cardResp.StatusCode != http.StatusOK {
		t.Fatalf("GET card status = %d, want 200", cardResp.StatusCode)
	}
	assertFlashBanner(t, cardBody, "Изменение сохранено")
	if strings.Contains(cardBody, "Аренда сохранена") {
		t.Errorf("stale old flash message rendered")
	}
	wantFlashCleared(t, cardResp)

	secondResp, secondBody := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	if secondResp.StatusCode != http.StatusOK {
		t.Fatalf("second GET card status = %d, want 200", secondResp.StatusCode)
	}
	assertNoFlashBanner(t, secondBody)
	assertNoFlashCookieHeader(t, secondResp)
}

func TestFlashRepairDispatchCompleteAndShareCodes(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()

	containerID, _ := createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "empty", "none", "", "damaged", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))

	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	terminalCSRF := sessionCSRFForUser(t, pool, "terminal")

	_, cardBody := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	version := parseOperationVersion(t, cardBody)
	formToken := hiddenInputValue(t, cardBody, "form_token")

	stale := postForm(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"dispatched_at":          {"2026-12-11T09:00"},
		"operation_version":      {"0"},
		"form_token":             {formToken},
	})
	stale.Body.Close()
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("stale dispatch status = %d, want 409", stale.StatusCode)
	}
	assertNoFlashCookieHeader(t, stale)

	dispatch := postForm(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"dispatched_at":          {"2026-12-11T09:00"},
		"operation_version":      {version},
		"form_token":             {formToken},
	})
	dispatch.Body.Close()
	if dispatch.StatusCode != http.StatusSeeOther || dispatch.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("valid dispatch = %d Location=%q, want 303 /containers/CSQU3054383", dispatch.StatusCode, dispatch.Header.Get("Location"))
	}
	wantFlashCookie(t, dispatch, "repair_saved", false)

	cardResp, cardAfterDispatch := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	if cardResp.StatusCode != http.StatusOK {
		t.Fatalf("GET card after dispatch status = %d, want 200", cardResp.StatusCode)
	}
	assertFlashBanner(t, cardAfterDispatch, "Ремонт сохранён")
	wantFlashCleared(t, cardResp)

	var jobID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM repair_jobs WHERE container_id = $1 AND completed_at IS NULL`, containerID).Scan(&jobID); err != nil {
		t.Fatalf("load dispatched repair job: %v", err)
	}
	_, completeCard := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	completeVersion := parseOperationVersion(t, completeCard)
	completeToken := hiddenInputValue(t, completeCard, "form_token")
	complete := postForm(t, terminal, baseURL+"/repair/"+strconv.FormatInt(jobID, 10)+"/complete", url.Values{
		"csrf_token":          {terminalCSRF},
		"operation_version":   {completeVersion},
		"form_token":          {completeToken},
		"result_condition":    {"ok"},
		"completed_at":        {"2026-12-11T12:00"},
		"cost_minor":          {"600000"},
		"payer":               {"ООО Компания"},
		"company_share_minor": {""},
	})
	complete.Body.Close()
	if complete.StatusCode != http.StatusSeeOther || complete.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("valid complete = %d Location=%q, want 303 /containers/CSQU3054383", complete.StatusCode, complete.Header.Get("Location"))
	}
	wantFlashCookie(t, complete, "repair_saved", false)

	completeCardResp, completeCardBody := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	if completeCardResp.StatusCode != http.StatusOK {
		t.Fatalf("GET card after complete status = %d, want 200", completeCardResp.StatusCode)
	}
	assertFlashBanner(t, completeCardBody, "Ремонт сохранён")
	wantFlashCleared(t, completeCardResp)

	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	accountantCSRF := sessionCSRFForUser(t, pool, "accountant")
	_, accountantCard := getWithClient(t, accountant, baseURL+"/containers/CSQU3054383")
	confirmVersion := parseOperationVersion(t, accountantCard)
	confirmToken := hiddenInputValue(t, accountantCard, "form_token")
	confirm := postForm(t, accountant, baseURL+"/repair/"+strconv.FormatInt(jobID, 10)+"/confirm-share", url.Values{
		"csrf_token":          {accountantCSRF},
		"operation_version":   {confirmVersion},
		"form_token":          {confirmToken},
		"payer":               {"ООО Компания"},
		"company_share_minor": {"480000"},
	})
	confirm.Body.Close()
	if confirm.StatusCode != http.StatusSeeOther || confirm.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("valid confirm-share = %d Location=%q, want 303 /containers/CSQU3054383", confirm.StatusCode, confirm.Header.Get("Location"))
	}
	wantFlashCookie(t, confirm, "share_saved", false)

	confirmCardResp, confirmCardBody := getWithClient(t, accountant, baseURL+"/containers/CSQU3054383")
	if confirmCardResp.StatusCode != http.StatusOK {
		t.Fatalf("GET card after confirm-share status = %d, want 200", confirmCardResp.StatusCode)
	}
	assertFlashBanner(t, confirmCardBody, "Доля компании подтверждена")
	wantFlashCleared(t, confirmCardResp)
}

func TestFlashExchangeSendAndRefreshCodes(t *testing.T) {
	pool := startWebTestDB(t)
	accrualID := seedAccrualForWebExchange(t, pool, "CSQU3054383", 120000,
		time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))
	fakeMock := newFakeMock1CForWeb()
	mockSrv := httptest.NewServer(fakeMock.handler())
	defer mockSrv.Close()
	exSvc, err := exchange.NewService(pool, exchange.Config{Mode: exchange.ModeMock, MockURL: mockSrv.URL})
	if err != nil {
		t.Fatalf("exchange.NewService: %v", err)
	}
	baseURL := startExchangeTestServer(t, pool, exSvc)

	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	csrf := sessionCSRFForUser(t, pool, "accountant")
	_, listBody := getWithClient(t, accountant, baseURL+"/accruals")
	sendPath := "/accruals/" + strconv.FormatInt(accrualID, 10) + "/exchange/send"
	refreshPath := "/accruals/" + strconv.FormatInt(accrualID, 10) + "/exchange/refresh"
	sendVersion := formFieldForAction(t, listBody, sendPath, "operation_version")
	sendToken := formFieldForAction(t, listBody, sendPath, "form_token")

	stale := postForm(t, accountant, baseURL+sendPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {"999"},
		"form_token":        {sendToken},
	})
	stale.Body.Close()
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("stale exchange send status = %d, want 409", stale.StatusCode)
	}
	assertNoFlashCookieHeader(t, stale)

	send := postForm(t, accountant, baseURL+sendPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {sendVersion},
		"form_token":        {sendToken},
	})
	send.Body.Close()
	if send.StatusCode != http.StatusSeeOther || send.Header.Get("Location") != "/accruals" {
		t.Fatalf("valid exchange send = %d Location=%q, want 303 /accruals", send.StatusCode, send.Header.Get("Location"))
	}
	wantFlashCookie(t, send, "exchange_sent", false)

	listResp, listAfterSend := getWithClient(t, accountant, baseURL+"/accruals")
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /accruals after send status = %d, want 200", listResp.StatusCode)
	}
	assertFlashBanner(t, listAfterSend, "Начисление передано в 1С")
	wantFlashCleared(t, listResp)

	refreshVersion := formFieldForAction(t, listAfterSend, refreshPath, "operation_version")
	refreshToken := formFieldForAction(t, listAfterSend, refreshPath, "form_token")
	refresh := postForm(t, accountant, baseURL+refreshPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {refreshVersion},
		"form_token":        {refreshToken},
	})
	refresh.Body.Close()
	if refresh.StatusCode != http.StatusSeeOther || refresh.Header.Get("Location") != "/accruals" {
		t.Fatalf("valid refresh = %d Location=%q, want 303 /accruals", refresh.StatusCode, refresh.Header.Get("Location"))
	}
	wantFlashCookie(t, refresh, "exchange_refreshed", false)

	listResp2, listAfterRefresh := getWithClient(t, accountant, baseURL+"/accruals")
	if listResp2.StatusCode != http.StatusOK {
		t.Fatalf("GET /accruals after refresh status = %d, want 200", listResp2.StatusCode)
	}
	assertFlashBanner(t, listAfterRefresh, "Статус обмена обновлён")
	wantFlashCleared(t, listResp2)

	secondResp, secondBody := getWithClient(t, accountant, baseURL+"/accruals")
	if secondResp.StatusCode != http.StatusOK {
		t.Fatalf("second GET /accruals status = %d, want 200", secondResp.StatusCode)
	}
	assertNoFlashBanner(t, secondBody)
	assertNoFlashCookieHeader(t, secondResp)
}

func TestFlashSecureCookieOverTLS(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	deps := Deps{DB: pool, PhotoDir: t.TempDir()}
	ts := httptest.NewUnstartedServer(withMiddleware(deps, routesMux(deps)))
	ts.StartTLS()
	defer ts.Close()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	client := ts.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	loginClient(t, client, ts.URL, "dispatcher", testDemoPassword)
	csrf := sessionCSRFForUser(t, pool, "dispatcher")
	_, cardBody := getWithClient(t, client, ts.URL+"/containers/CSQU3054383")
	version := parseOperationVersion(t, cardBody)

	resp := postForm(t, client, ts.URL+"/containers/CSQU3054383/gate-in", url.Values{
		"csrf_token":        {csrf},
		"facility_id":       {strconv.FormatInt(env.southID, 10)},
		"load_status":       {"empty"},
		"operation_version": {version},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("TLS gate-in status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/containers/CSQU3054383" {
		t.Fatalf("TLS gate-in Location = %q, want /containers/CSQU3054383", loc)
	}
	wantFlashCookie(t, resp, "event_saved", true)
}

func TestFlashReviewRejectSetsAllowlistedCookieAndErrorsDoNot(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	containerID := createFixtureContainer(t, pool, "CSQU3054383", "42G1")
	insertReviewFixture(t, pool, containerID, env.dispatcherID, "pending", "flash-review-pending", nil)

	var reviewID int64
	if err := pool.QueryRow(context.Background(), `SELECT id FROM event_reviews WHERE external_id = $1`, "flash-review-pending").Scan(&reviewID); err != nil {
		t.Fatalf("load pending review: %v", err)
	}

	handler, err := NewEventsImportHandler(imports.NewEventsImporter(pool), func(*http.Request) (int64, string, error) {
		return env.dispatcherID, "dispatcher", nil
	})
	if err != nil {
		t.Fatalf("NewEventsImportHandler: %v", err)
	}
	mux := handler.Handler()

	missing := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/reviews/999999/reject", strings.NewReader(url.Values{"reason": {"нет записи"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(missing, req)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing review reject status = %d, want 404", missing.Code)
	}
	assertNoFlashCookieHeader(t, missing.Result())

	recorde := httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/reviews/"+strconv.FormatInt(reviewID, 10)+"/reject", strings.NewReader(url.Values{"reason": {"дубль отклонён"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(recorde, req)
	if recorde.Code != http.StatusOK {
		t.Fatalf("review reject status = %d, want 200; body=%s", recorde.Code, recorde.Body.String())
	}
	resp := recorde.Result()
	wantFlashCookie(t, resp, "review_saved", false)
}
