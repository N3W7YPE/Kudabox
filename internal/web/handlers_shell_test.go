package web

import (
	"context"
	"encoding/json"
	"image"
	_ "image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

type manifestIcon struct {
	Src   string `json:"src"`
	Sizes string `json:"sizes"`
	Type  string `json:"type"`
}

type manifestFile struct {
	Name            string         `json:"name"`
	ShortName       string         `json:"short_name"`
	StartURL        string         `json:"start_url"`
	Display         string         `json:"display"`
	BackgroundColor string         `json:"background_color"`
	ThemeColor      string         `json:"theme_color"`
	Icons           []manifestIcon `json:"icons"`
}

func getWithRequestHeaders(t *testing.T, client *http.Client, target string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("create GET %s: %v", target, err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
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

func setCookieHeader(cookies ...string) map[string]string {
	return map[string]string{"Cookie": strings.Join(cookies, "; ")}
}

func htmlAttrValue(t *testing.T, body, attr string) string {
	t.Helper()
	match := regexp.MustCompile(attr + `="([^"]*)"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("html missing %s attribute: %s", attr, body)
	}
	return match[1]
}

func htmlHasElement(body, fragment string) bool {
	return strings.Contains(body, fragment)
}

func assertAbsent(t *testing.T, body, label, fragment string) {
	t.Helper()
	if strings.Contains(body, fragment) {
		t.Errorf("%s must not contain %q", label, fragment)
	}
}

func TestShellPerRoleNavigationAndTopbar(t *testing.T) {
	pool := startWebTestDB(t)
	_ = seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)

	roleCases := []struct {
		username      string
		role          string
		roleLabel     string
		wantImportReg bool
		wantImportEv  bool
		wantAccruals  bool
	}{
		{username: "dispatcher", role: RoleDispatcher, roleLabel: "Диспетчер", wantImportReg: true, wantImportEv: true, wantAccruals: false},
		{username: "lease_mgr", role: RoleLeaseManager, roleLabel: "Менеджер по аренде", wantImportReg: false, wantImportEv: false, wantAccruals: true},
		{username: "accountant", role: RoleAccountant, roleLabel: "Бухгалтер", wantImportReg: false, wantImportEv: false, wantAccruals: true},
		{username: "terminal", role: RoleTerminalWorker, roleLabel: "Сотрудник терминала", wantImportReg: false, wantImportEv: false, wantAccruals: false},
	}

	for _, tc := range roleCases {
		t.Run(tc.username, func(t *testing.T) {
			client := newBrowser()
			loginClient(t, client, baseURL, tc.username, testDemoPassword)
			csrf := sessionCSRFForUser(t, pool, tc.username)
			resp, body := getWithClient(t, client, baseURL+"/containers")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /containers status = %d, want 200; body=%s", resp.StatusCode, body)
			}
			if got := htmlAttrValue(t, body, "data-theme"); got != "light" {
				t.Errorf("default data-theme = %q, want light", got)
			}
			for _, want := range []string{
				`<link rel="manifest" href="/static/manifest.webmanifest">`,
				`<meta name="theme-color" content="#162231">`,
				`viewport-fit=cover`,
				`apple-mobile-web-app-capable`,
				`class="skip-link"`,
				`href="#main"`,
				`<div class="app-shell">`,
				`<aside class="sidebar"`,
				`<header class="topbar"`,
				`<main id="main" class="app-main"`,
				`<nav class="mobile-bottom-nav" aria-label="Нижняя навигация">`,
				`<script src="/static/theme.js" defer></script>`,
				`<form class="topbar-search" role="search" action="/containers" method="get">`,
				`id="shell_q" name="q"`,
				`type="button" data-theme-toggle`,
				`action="/logout" method="post"`,
				`Роль:`,
				tc.roleLabel,
			} {
				if !htmlHasElement(body, want) {
					t.Errorf("GET /containers missing %q", want)
				}
			}
			if !strings.Contains(body, `name="csrf_token" value="`+csrf+`"`) {
				t.Errorf("shell logout form missing hidden csrf_token %q", csrf)
			}
			if strings.Count(body, `action="/logout"`) != 1 {
				t.Errorf("logout form count = %d, want 1", strings.Count(body, `action="/logout"`))
			}
			if strings.Count(body, `id="shell_q"`) != 1 {
				t.Errorf("global search input count = %d, want 1", strings.Count(body, `id="shell_q"`))
			}
			if strings.Count(body, `<header class="page-header"`) != 1 {
				t.Errorf("page header count = %d, want 1 (no duplicated header)", strings.Count(body, `<header class="page-header"`))
			}
			assertAbsent(t, body, "containers page", `class="top-nav"`)
			assertAbsent(t, body, "containers page", `<script src="/static/survey.js"`)
			assertAbsent(t, body, "containers page", `<script src="/static/scan.js"`)

			if tc.wantImportReg != strings.Contains(body, `href="/imports/registry"`) {
				t.Errorf("href=/imports/registry presence = %v, want %v", strings.Contains(body, `href="/imports/registry"`), tc.wantImportReg)
			}
			if tc.wantImportEv != strings.Contains(body, `href="/imports/events"`) {
				t.Errorf("href=/imports/events presence = %v, want %v", strings.Contains(body, `href="/imports/events"`), tc.wantImportEv)
			}
			if tc.wantAccruals != strings.Contains(body, `href="/accruals"`) {
				t.Errorf("href=/accruals presence = %v, want %v", strings.Contains(body, `href="/accruals"`), tc.wantAccruals)
			}

			// Mobile bottom navigation follows role permissions.
			mobileStart := strings.Index(body, `<nav class="mobile-bottom-nav"`)
			if mobileStart == -1 {
				t.Fatalf("mobile bottom nav missing")
			}
			mobileEnd := strings.Index(body[mobileStart:], `</nav>`)
			if mobileEnd == -1 {
				t.Fatalf("mobile bottom nav unterminated")
			}
			mobileNav := body[mobileStart : mobileStart+mobileEnd]
			if !strings.Contains(mobileNav, `href="/containers"`) {
				t.Errorf("mobile nav missing park link: %s", mobileNav)
			}
			if tc.wantImportReg != strings.Contains(mobileNav, `href="/imports/registry"`) {
				t.Errorf("mobile nav /imports/registry presence = %v, want %v", strings.Contains(mobileNav, `href="/imports/registry"`), tc.wantImportReg)
			}
			if tc.wantAccruals != strings.Contains(mobileNav, `href="/accruals"`) {
				t.Errorf("mobile nav /accruals presence = %v, want %v", strings.Contains(mobileNav, `href="/accruals"`), tc.wantAccruals)
			}
			if !strings.Contains(mobileNav, `href="/summary"`) {
				t.Errorf("mobile nav missing summary link: %s", mobileNav)
			}
			if strings.Contains(mobileNav, `href="/imports/events"`) {
				t.Errorf("mobile nav should not link /imports/events directly: %s", mobileNav)
			}
		})
	}
}

func TestShellThemeCookie(t *testing.T) {
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)

	client := newBrowser()
	loginClient(t, client, baseURL, "dispatcher", testDemoPassword)

	cases := []struct {
		name   string
		cookie string
		want   string
	}{
		{name: "default light", cookie: "", want: "light"},
		{name: "dark cookie", cookie: "kudabox_theme=dark", want: "dark"},
		{name: "light cookie", cookie: "kudabox_theme=light", want: "light"},
		{name: "unknown value defaults light", cookie: "kudabox_theme=sepia", want: "light"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, baseURL+"/containers", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.cookie != "" {
				req.Header.Set("Cookie", tc.cookie)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /containers status = %d, want 200", resp.StatusCode)
			}
			if got := htmlAttrValue(t, string(body), "data-theme"); got != tc.want {
				t.Errorf("data-theme = %q, want %q", got, tc.want)
			}
		})
	}

	// Login also honors the theme cookie for data-theme but has no shell.
	resp, body := getWithRequestHeaders(t, newBrowser(), baseURL+"/login", setCookieHeader("kudabox_theme=dark"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login status = %d, want 200", resp.StatusCode)
	}
	if got := htmlAttrValue(t, body, "data-theme"); got != "dark" {
		t.Errorf("login data-theme = %q, want dark", got)
	}
}

func TestShellLoginNoShellAndCenteredForm(t *testing.T) {
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)

	resp, body := getWithRequestHeaders(t, newBrowser(), baseURL+"/login", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{
		`class="login-page"`,
		`class="login-form-container"`,
		`class="login-form"`,
		`action="/login"`,
		`name="username"`,
		`name="password"`,
		`<link rel="manifest" href="/static/manifest.webmanifest">`,
		`<script src="/static/theme.js" defer></script>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("login page missing %q", want)
		}
	}
	for _, forbidden := range []string{
		`class="app-shell"`,
		`class="sidebar"`,
		`class="topbar"`,
		`class="mobile-bottom-nav"`,
		`class="skip-link"`,
		`id="shell_q"`,
		`data-theme-toggle`,
		`action="/logout"`,
		`/static/survey.js`,
		`/static/scan.js`,
	} {
		assertAbsent(t, body, "login page", forbidden)
	}

	_, css := getWithClient(t, newBrowser(), baseURL+"/static/styles.css")
	loginBlock := cssDeclarationBlock(t, css, ".login-form")
	if !regexp.MustCompile(`(?i)max-width\s*:\s*\d+px`).MatchString(loginBlock) {
		t.Errorf(".login-form must be bounded by max-width; got %q", strings.TrimSpace(loginBlock))
	}
	containerBlock := cssDeclarationBlock(t, css, ".login-form-container")
	if !regexp.MustCompile(`(?i)max-width\s*:\s*\d+px`).MatchString(containerBlock) {
		t.Errorf(".login-form-container must be bounded by max-width; got %q", strings.TrimSpace(containerBlock))
	}
}

func TestShellLogoutCSRF(t *testing.T) {
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)
	client := newBrowser()
	loginClient(t, client, baseURL, "dispatcher", testDemoPassword)
	csrf := sessionCSRFForUser(t, pool, "dispatcher")

	noCSRF := postForm(t, client, baseURL+"/logout", url.Values{})
	noCSRF.Body.Close()
	if noCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /logout without CSRF status = %d, want 403", noCSRF.StatusCode)
	}
	resp, _ := getWithClient(t, client, baseURL+"/containers")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("session must remain valid after rejected logout, status = %d", resp.StatusCode)
	}
	logoutResp := postForm(t, client, baseURL+"/logout", url.Values{"csrf_token": {csrf}})
	logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /logout with CSRF status = %d, want 303", logoutResp.StatusCode)
	}
	if loc := logoutResp.Header.Get("Location"); loc != "/login" {
		t.Fatalf("logout Location = %q, want /login", loc)
	}
}

func TestShellSurveyScriptConditionalAndMobileNav(t *testing.T) {
	env := setupSurveyEnv(t)
	terminal := newBrowser()
	loginClient(t, terminal, env.baseURL, "terminal", testDemoPassword)

	resp, surveyBody := getWithClient(t, terminal, env.baseURL+"/containers/CSQU3054383/survey")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET survey status = %d, want 200; body=%s", resp.StatusCode, surveyBody)
	}
	if !strings.Contains(surveyBody, `<script src="/static/survey.js" defer></script>`) {
		t.Errorf("survey page missing survey.js script")
	}
	assertAbsent(t, surveyBody, "survey page", `<script src="/static/scan.js"`)
	mobileStart := strings.Index(surveyBody, `<nav class="mobile-bottom-nav"`)
	if mobileStart == -1 {
		t.Fatalf("survey page missing mobile bottom nav")
	}
	mobileEnd := strings.Index(surveyBody[mobileStart:], `</nav>`)
	if mobileEnd == -1 {
		t.Fatalf("survey page mobile bottom nav unterminated")
	}
	mobileNav := surveyBody[mobileStart : mobileStart+mobileEnd]
	if !strings.Contains(mobileNav, `href="/containers"`) || !strings.Contains(mobileNav, "Осмотр") {
		t.Errorf("survey mobile nav must contain Park and Survey links: %s", mobileNav)
	}
	if strings.Contains(mobileNav, `href="/summary"`) {
		t.Errorf("survey mobile nav should be Park/Survey per brief: %s", mobileNav)
	}

	dispatcher := newBrowser()
	loginClient(t, dispatcher, env.baseURL, "dispatcher", testDemoPassword)
	resp, summaryBody := getWithClient(t, dispatcher, env.baseURL+"/summary")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET summary status = %d, want 200", resp.StatusCode)
	}
	assertAbsent(t, summaryBody, "summary page", `<script src="/static/survey.js"`)
	assertAbsent(t, summaryBody, "summary page", `<script src="/static/scan.js"`)
	assertAbsent(t, summaryBody, "summary page", `class="top-nav"`)
}

func TestShellParkCountersMatchBuckets(t *testing.T) {
	pool := startWebTestDB(t)
	_ = seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	resp, body := getWithClient(t, dispatcher, baseURL+"/containers")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /containers status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "Статусы парка") {
		t.Fatalf("sidebar missing «Статусы парка» section")
	}
	asideStart := strings.Index(body, `<aside class="sidebar"`)
	if asideStart == -1 {
		t.Fatalf("sidebar missing")
	}
	asideEnd := strings.Index(body[asideStart:], `</aside>`)
	if asideEnd == -1 {
		t.Fatalf("sidebar unterminated")
	}
	aside := body[asideStart : asideStart+asideEnd]
	sidebarCounts := map[string]int{}
	sidebarLinks := map[string]string{}
	for _, match := range regexp.MustCompile(`<a href="([^"]+)"[^>]*data-park-counter="([^"]+)"[^>]*data-count="(\d+)"`).FindAllStringSubmatch(aside, -1) {
		sidebarLinks[match[2]] = match[1]
		n, err := strconv.Atoi(match[3])
		if err != nil {
			t.Fatalf("parse sidebar counter %s: %v", match[2], err)
		}
		sidebarCounts[match[2]] = n
	}
	if len(sidebarCounts) != 5 {
		t.Fatalf("sidebar counters count = %d, want 5; aside=%s", len(sidebarCounts), aside)
	}
	listCounts := availabilityCountsByKey(t, body)
	for _, key := range []string{"on_review", "in_repair", "in_use", "idle", "unavailable"} {
		if got, want := sidebarCounts[key], listCounts[key]; got != want {
			t.Errorf("sidebar counter %s = %d, list counter = %d, want parity", key, got, want)
		}
		if link := sidebarLinks[key]; link != "/containers?availability="+key {
			t.Errorf("sidebar counter %s link = %q, want /containers?availability=%s", key, link, key)
		}
	}
}

func TestShellTopbar320MarkupAndCSS(t *testing.T) {
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	_, body := getWithClient(t, dispatcher, baseURL+"/containers")
	for _, want := range []string{
		`<header class="topbar">`,
		`class="topbar-brand"`,
		`class="topbar-search"`,
		`class="topbar-actions"`,
		`class="topbar-role"`,
		`class="theme-toggle"`,
		`class="logout-form"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("topbar markup missing %q", want)
		}
	}

	_, css := getWithClient(t, newBrowser(), baseURL+"/static/styles.css")
	mobileBlock := cssDeclarationBlock(t, css, "@media (max-width: 767px)")
	for _, want := range []string{
		".topbar",
		".topbar-search",
		"flex: 1 0 100%",
	} {
		if !strings.Contains(mobileBlock, want) {
			t.Errorf("mobile topbar CSS block missing %q; block=%s", want, mobileBlock)
		}
	}
	if !strings.Contains(css, ".topbar-brand") || !strings.Contains(css, ".topbar-role") {
		t.Errorf("styles.css missing mobile topbar brand/role rules")
	}
}

func TestShellDataForAndCookieTheme(t *testing.T) {
	cases := []struct {
		role        string
		label       string
		wantImport  bool
		wantAccrual bool
	}{
		{role: RoleDispatcher, label: "Диспетчер", wantImport: true, wantAccrual: false},
		{role: RoleLeaseManager, label: "Менеджер по аренде", wantImport: false, wantAccrual: true},
		{role: RoleAccountant, label: "Бухгалтер", wantImport: false, wantAccrual: true},
		{role: RoleTerminalWorker, label: "Сотрудник терминала", wantImport: false, wantAccrual: false},
	}
	for _, tc := range cases {
		data := shellDataFor(tc.role, tc.label, "csrf-1", "dark", nil)
		if !data.ShowShell || !data.ShowLogout {
			t.Errorf("shellDataFor(%s) ShowShell=%v ShowLogout=%v, want true/true", tc.role, data.ShowShell, data.ShowLogout)
		}
		if data.Role != tc.role || data.RoleLabel != tc.label || data.CSRFToken != "csrf-1" {
			t.Errorf("shellDataFor(%s) identity fields = %+v", tc.role, data)
		}
		if data.Theme != "dark" {
			t.Errorf("shellDataFor(%s) theme = %q, want dark", tc.role, data.Theme)
		}
		if data.CanImport != tc.wantImport || data.CanReadAccrual != tc.wantAccrual {
			t.Errorf("shellDataFor(%s) CanImport=%v CanReadAccrual=%v, want %v/%v", tc.role, data.CanImport, data.CanReadAccrual, tc.wantImport, tc.wantAccrual)
		}
		if data.IncludeSurveyJS || data.IncludeScanJS || data.Flash != "" {
			t.Errorf("shellDataFor(%s) unexpected defaults: survey=%v scan=%v flash=%q", tc.role, data.IncludeSurveyJS, data.IncludeScanJS, data.Flash)
		}
		if data.ParkCounters != nil {
			t.Errorf("shellDataFor(%s) nil counters became %v, want nil", tc.role, data.ParkCounters)
		}
	}
	for _, tc := range []struct {
		in   string
		want string
	}{
		{in: "dark", want: "dark"},
		{in: "light", want: "light"},
		{in: "", want: "light"},
		{in: "sepia", want: "light"},
	} {
		if got := shellDataFor(RoleDispatcher, "Диспетчер", "", tc.in, nil).Theme; got != tc.want {
			t.Errorf("shellDataFor theme(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	counters := []shellCounter{{Key: "idle", Label: "Простой", Count: 3, Href: "/containers?availability=idle"}}
	if got := shellDataFor(RoleDispatcher, "Диспетчер", "", "light", counters).ParkCounters; len(got) != 1 || got[0].Count != 3 {
		t.Errorf("shellDataFor counters = %+v, want the provided counters", got)
	}

	if got := cookieTheme(nil); got != "light" {
		t.Errorf("cookieTheme(nil) = %q, want light", got)
	}
	if got := cookieTheme(httptest.NewRequest(http.MethodGet, "/containers", nil)); got != "light" {
		t.Errorf("cookieTheme(no cookie) = %q, want light", got)
	}
	reqDark := httptest.NewRequest(http.MethodGet, "/containers", nil)
	reqDark.AddCookie(&http.Cookie{Name: "kudabox_theme", Value: "dark"})
	if got := cookieTheme(reqDark); got != "dark" {
		t.Errorf("cookieTheme(dark) = %q, want dark", got)
	}
	reqGarbage := httptest.NewRequest(http.MethodGet, "/containers", nil)
	reqGarbage.AddCookie(&http.Cookie{Name: "kudabox_theme", Value: "other"})
	if got := cookieTheme(reqGarbage); got != "light" {
		t.Errorf("cookieTheme(other) = %q, want light", got)
	}
	if got := loadShellCounters(context.Background(), nil); got != nil {
		t.Errorf("loadShellCounters(nil db) = %v, want nil", got)
	}
}

func TestThemeManifestStaticAssets(t *testing.T) {
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)
	anonymous := newBrowser()

	resp, themeJS := getWithClient(t, anonymous, baseURL+"/static/theme.js")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/theme.js status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{"kudabox_theme", "data-theme", "max-age=31536000", "samesite=lax", "dataset.theme", "data-theme-toggle"} {
		if !strings.Contains(themeJS, want) {
			t.Errorf("theme.js missing %q", want)
		}
	}
	assertAbsent(t, themeJS, "theme.js", "<script")
	assertAbsent(t, themeJS, "theme.js", "onclick=")

	resp, manifestBody := getWithClient(t, anonymous, baseURL+"/static/manifest.webmanifest")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/manifest.webmanifest status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/manifest+json" {
		t.Errorf("manifest Content-Type = %q, want application/manifest+json", ct)
	}
	var manifest manifestFile
	if err := json.Unmarshal([]byte(manifestBody), &manifest); err != nil {
		t.Fatalf("manifest JSON invalid: %v; body=%s", err, manifestBody)
	}
	if manifest.Name != "Kudabox" || manifest.ShortName != "Kudabox" {
		t.Errorf("manifest name/short_name = %q/%q, want Kudabox/Kudabox", manifest.Name, manifest.ShortName)
	}
	if manifest.StartURL != "/containers" || manifest.Display != "standalone" {
		t.Errorf("manifest start_url/display = %q/%q, want /containers/standalone", manifest.StartURL, manifest.Display)
	}
	if manifest.BackgroundColor != "#F3F4F6" || manifest.ThemeColor != "#162231" {
		t.Errorf("manifest colors = %q/%q, want #F3F4F6/#162231", manifest.BackgroundColor, manifest.ThemeColor)
	}
	iconSizes := map[string]bool{}
	for _, icon := range manifest.Icons {
		iconSizes[icon.Sizes] = true
		if !strings.HasPrefix(icon.Src, "/static/icon-") || !strings.HasSuffix(icon.Src, ".png") || icon.Type != "image/png" {
			t.Errorf("unexpected manifest icon %+v", icon)
		}
	}
	if !iconSizes["192x192"] || !iconSizes["512x512"] {
		t.Errorf("manifest icons = %+v, want 192x192 and 512x512", manifest.Icons)
	}

	for _, tc := range []struct {
		path string
		size int
	}{
		{path: "/static/icon-192.png", size: 192},
		{path: "/static/icon-512.png", size: 512},
	} {
		resp, err := anonymous.Get(baseURL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("GET %s status = %d, want 200", tc.path, resp.StatusCode)
		}
		cfg, format, err := image.DecodeConfig(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatalf("decode %s: %v", tc.path, err)
		}
		if format != "png" {
			t.Errorf("%s format = %q, want png", tc.path, format)
		}
		if cfg.Width != tc.size || cfg.Height != tc.size {
			t.Errorf("%s dimensions = %dx%d, want %dx%d", tc.path, cfg.Width, cfg.Height, tc.size, tc.size)
		}
	}
}
