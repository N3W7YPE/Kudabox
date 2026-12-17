package web

import (
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

type cssTokenExpectation struct {
	Name string
	Want string
}

func TestStylesDefineContractClasses(t *testing.T) {
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)

	anonymous := newBrowser()
	resp, css := getWithClient(t, anonymous, baseURL+"/static/styles.css")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/styles.css status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/css") {
		t.Fatalf("GET /static/styles.css Content-Type = %q, want text/css", ct)
	}

	rootBlock := cssDeclarationBlock(t, css, ":root")
	rootTokens := parseCSSTokens(t, rootBlock)

	lightTokens := []cssTokenExpectation{
		{"--bg-canvas", "#F3F4F6"},
		{"--bg-surface", "#FFFFFF"},
		{"--bg-surface-alt", "#F8F9FA"},
		{"--bg-hover", "#F1F5F9"},
		{"--sidebar-bg", "#162231"},
		{"--sidebar-border", "#243447"},
		{"--sidebar-ink", "#CBD5E1"},
		{"--sidebar-ink-muted", "#8B9BB0"},
		{"--sidebar-active-bg", "#1E3A5F"},
		{"--sidebar-active-accent", "#38BDF8"},
		{"--ink-primary", "#111827"},
		{"--ink-secondary", "#374151"},
		{"--ink-muted", "#5B6470"},
		{"--ink-on-accent", "#FFFFFF"},
		{"--border-subtle", "#E2E8F0"},
		{"--border-strong", "#CBD5E1"},
		{"--accent", "#1D4ED8"},
		{"--accent-hover", "#1E40AF"},
		{"--accent-soft", "#EFF6FF"},
		{"--accent-border", "#BFDBFE"},
		{"--ok-ink", "#15803D"},
		{"--ok-bg", "#F0FDF4"},
		{"--ok-border", "#BBF7D0"},
		{"--warn-ink", "#B45309"},
		{"--warn-bg", "#FFFBEB"},
		{"--warn-border", "#FDE68A"},
		{"--danger-ink", "#B91C1C"},
		{"--danger-bg", "#FEF2F2"},
		{"--danger-border", "#FECACA"},
		{"--info-ink", "#0369A1"},
		{"--info-bg", "#F0F9FF"},
		{"--info-border", "#BAE6FD"},
		{"--neutral-ink", "#4B5563"},
		{"--neutral-bg", "#F3F4F6"},
		{"--neutral-border", "#D1D5DB"},
		{"--r-xs", "2px"},
		{"--r-sm", "3px"},
		{"--r-md", "4px"},
		{"--sidebar-w", "224px"},
		{"--topbar-h", "52px"},
		{"--nav-bottom-h", "58px"},
	}
	assertCSSTokens(t, "light :root", rootTokens, lightTokens)

	for _, required := range []string{"--font-sans", "--font-mono", "--focus-ring"} {
		if strings.TrimSpace(rootTokens[required]) == "" {
			t.Errorf("light :root missing token %s", required)
		}
	}
	if !strings.Contains(strings.ToLower(rootTokens["--font-mono"]), "ui-monospace") {
		t.Errorf("--font-mono = %q, want ui-monospace family", rootTokens["--font-mono"])
	}
	if !strings.Contains(strings.ToLower(rootTokens["--font-sans"]), "system-ui") {
		t.Errorf("--font-sans = %q, want system UI stack", rootTokens["--font-sans"])
	}
	if !regexp.MustCompile(`font-variant-numeric\s*:\s*tabular-nums`).MatchString(css) {
		t.Errorf("styles.css missing font-variant-numeric: tabular-nums declaration")
	}
	if regexp.MustCompile(`(?i)@media[^{]*prefers-color-scheme\s*:\s*dark`).MatchString(css) {
		t.Errorf("styles.css still switches tokens with @media (prefers-color-scheme: dark); use [data-theme=\"dark\"]")
	}
	if !regexp.MustCompile(`(?i)@media\s*\(\s*prefers-reduced-motion\s*:\s*reduce\s*\)`).MatchString(css) {
		t.Errorf("styles.css missing @media (prefers-reduced-motion: reduce)")
	}

	darkBlock := cssDeclarationBlock(t, css, `[data-theme="dark"]`)
	darkTokens := parseCSSTokens(t, darkBlock)
	darkExpectations := []cssTokenExpectation{
		{"--bg-canvas", "#0F141A"},
		{"--bg-surface", "#161D26"},
		{"--bg-surface-alt", "#1C2530"},
		{"--bg-hover", "#1F2A37"},
		{"--sidebar-bg", "#0B1016"},
		{"--sidebar-border", "#1E2936"},
		{"--sidebar-ink", "#CBD5E1"},
		{"--sidebar-ink-muted", "#7C8B9E"},
		{"--sidebar-active-bg", "#1B3048"},
		{"--sidebar-active-accent", "#60A5FA"},
		{"--ink-primary", "#F1F5F9"},
		{"--ink-secondary", "#CBD5E1"},
		{"--ink-muted", "#94A3B8"},
		{"--ink-on-accent", "#0F172A"},
		{"--border-subtle", "#263241"},
		{"--border-strong", "#37475B"},
		{"--accent", "#60A5FA"},
		{"--accent-hover", "#93C5FD"},
		{"--accent-soft", "#172536"},
		{"--accent-border", "#2B4C73"},
		{"--ok-ink", "#4ADE80"},
		{"--ok-bg", "#12281B"},
		{"--ok-border", "#225435"},
		{"--warn-ink", "#FBBF24"},
		{"--warn-bg", "#2B2110"},
		{"--warn-border", "#664917"},
		{"--danger-ink", "#F87171"},
		{"--danger-bg", "#2E1517"},
		{"--danger-border", "#6E292D"},
		{"--info-ink", "#38BDF8"},
		{"--info-bg", "#132838"},
		{"--info-border", "#255273"},
		{"--neutral-ink", "#9CA3AF"},
		{"--neutral-bg", "#1F262E"},
		{"--neutral-border", "#374151"},
		{"--focus-ring", "0 0 0 2px #161D26, 0 0 0 4px #60A5FA"},
	}
	assertCSSTokens(t, `[data-theme="dark"]`, darkTokens, darkExpectations)

	contrastPairs := []struct {
		FG   string
		BG   string
		Min  float64
		Desc string
	}{
		{"--ink-muted", "--bg-canvas", 4.5, "ink-muted on canvas"},
		{"--ink-muted", "--bg-surface", 4.5, "ink-muted on surface"},
		{"--ink-primary", "--bg-surface", 4.5, "ink-primary on surface"},
		{"--ink-secondary", "--bg-surface", 4.5, "ink-secondary on surface"},
	}
	for _, pair := range contrastPairs {
		ratio := contrastRatio(t, rootTokens[pair.FG], rootTokens[pair.BG])
		if ratio < pair.Min {
			t.Errorf("contrast %s = %.2f:1, want >= %.1f:1", pair.Desc, ratio, pair.Min)
		}
	}

	for _, theme := range []struct {
		Name   string
		Tokens map[string]string
	}{
		{"light", rootTokens},
		{"dark", darkTokens},
	} {
		ratio := contrastRatio(t, theme.Tokens["--sidebar-ink"], theme.Tokens["--sidebar-active-bg"])
		if ratio < 4.5 {
			t.Errorf("contrast %s sidebar-ink on sidebar-active-bg = %.2f:1, want >= 4.5:1", theme.Name, ratio)
		}
		for _, bg := range []string{"--bg-canvas", "--bg-surface"} {
			ratio := contrastRatio(t, theme.Tokens["--ink-muted"], theme.Tokens[bg])
			if ratio < 4.5 {
				t.Errorf("contrast %s ink-muted on %s = %.2f:1, want >= 4.5:1", theme.Name, bg, ratio)
			}
		}
	}
	placeholderBlock := cssDeclarationBlock(t, css, "::placeholder")
	if !regexp.MustCompile(`(?i)color\s*:\s*var\(--ink-muted\)`).MatchString(placeholderBlock) {
		t.Errorf("::placeholder must use var(--ink-muted) for WCAG AA contrast in both themes; got %q", strings.TrimSpace(placeholderBlock))
	}
	if !regexp.MustCompile(`(?i)opacity\s*:\s*1\s*;?`).MatchString(placeholderBlock) {
		t.Errorf("::placeholder must set opacity: 1 so Firefox does not dim the muted color; got %q", strings.TrimSpace(placeholderBlock))
	}
	sidebarHover := cssDeclarationBlock(t, css, ".sidebar a:hover")
	if !regexp.MustCompile(`(?i)color\s*:\s*var\(--sidebar-ink\)`).MatchString(sidebarHover) {
		t.Errorf(".sidebar a:hover must use var(--sidebar-ink) for readable contrast in both themes; got %q", strings.TrimSpace(sidebarHover))
	}

	for _, selector := range []string{`input[type="checkbox"]`, `input[type="radio"]`} {
		block := cssDeclarationBlock(t, css, selector)
		if regexp.MustCompile(`(?i)min-height\s*:\s*auto`).MatchString(block) {
			t.Errorf("%s must not reset min-height to auto; 44px targets are required", selector)
		}
		for _, declaration := range []string{`width\s*:\s*44px`, `height\s*:\s*44px`, `min-width\s*:\s*44px`, `min-height\s*:\s*44px`} {
			if !regexp.MustCompile(`(?i)` + declaration).MatchString(block) {
				t.Errorf("%s missing 44px target declaration matching %s", selector, declaration)
			}
		}
	}
	if hasCSSSelector("/* .comment-only-selector {} */", ".comment-only-selector") {
		t.Errorf("hasCSSSelector must ignore CSS comments")
	}

	requiredSelectors := []string{
		".summary-tile-list",
		".summary-tile",
		".summary-tile-count",
		".summary-tile-label",
		".summary-expense-total",
		".badge",
		".badge-mock",
		".badge-live",
		".data-table",
		".container-card",
		".timeline-section",
		".repair-job",
		".snapshot-as-of",
		".fleet-table",
		".review",
		".scroll",
		".error",
		".ok",
		".skip-link",
		".flash",
		".plate",
		".status-badge",
		".row-review",
		".important-now",
		".important-now-list",
		".important-now-item",
		".important-now-label",
		".important-now-as-of",
		".mobile-bottom-nav",
		".login-form",
		".app-shell",
		".sidebar",
		".topbar",
		".field",
		".menu",
		".top-nav",
		".scan-form",
		".scan-result",
		".scan-candidate",
		".scan-number",
		".scan-marks",
		".scan-warning",
	}
	for _, selector := range requiredSelectors {
		if !hasCSSSelector(css, selector) {
			t.Errorf("styles.css missing rule for %s", selector)
		}
	}
	importantItemLink := cssDeclarationBlock(t, css, ".important-now-item a")
	if !regexp.MustCompile(`(?i)min-height\s*:\s*44px`).MatchString(importantItemLink) {
		t.Errorf(".important-now-item a must keep a 44px target; got %q", strings.TrimSpace(importantItemLink))
	}
	importantBlock := cssDeclarationBlock(t, css, ".important-now")
	for _, token := range []string{"var(--bg-surface)", "var(--border-subtle)", "var(--accent)"} {
		if !strings.Contains(importantBlock, token) {
			t.Errorf(".important-now must use design token %s; got %q", token, strings.TrimSpace(importantBlock))
		}
	}
	scanFormBlock := cssDeclarationBlock(t, css, ".scan-form")
	for _, want := range []string{"flex-wrap: wrap", "var(--bg-surface)", "var(--border-subtle)"} {
		if !strings.Contains(scanFormBlock, want) {
			t.Errorf(".scan-form missing %q; got %q", want, strings.TrimSpace(scanFormBlock))
		}
	}
	scanFieldBlock := cssDeclarationBlock(t, css, ".scan-form .field")
	for _, want := range []string{"flex: 1 1", "min-width: 0"} {
		if !strings.Contains(scanFieldBlock, want) {
			t.Errorf(".scan-form .field missing %q; got %q", want, strings.TrimSpace(scanFieldBlock))
		}
	}
	scanFileBlock := cssDeclarationBlock(t, css, `.scan-form input[type="file"]`)
	if !regexp.MustCompile(`(?i)min-height\s*:\s*44px`).MatchString(scanFileBlock) {
		t.Errorf(".scan-form file input must keep a 44px target; got %q", strings.TrimSpace(scanFileBlock))
	}
	scanLinkBlock := cssDeclarationBlock(t, css, ".scan-candidate .button-link")
	if !regexp.MustCompile(`(?i)min-height\s*:\s*44px`).MatchString(scanLinkBlock) {
		t.Errorf(".scan-candidate .button-link must keep a 44px target; got %q", strings.TrimSpace(scanLinkBlock))
	}
	scanWarningBlock := cssDeclarationBlock(t, css, ".scan-warning")
	for _, token := range []string{"var(--warn-bg)", "var(--warn-border)", "var(--warn-ink)"} {
		if !strings.Contains(scanWarningBlock, token) {
			t.Errorf(".scan-warning must use design token %s; got %q", token, strings.TrimSpace(scanWarningBlock))
		}
	}
	scanErrorBlock := cssDeclarationBlock(t, css, ".scan-result .scan-error")
	for _, token := range []string{"var(--danger-bg)", "var(--danger-border)", "var(--danger-ink)"} {
		if !strings.Contains(scanErrorBlock, token) {
			t.Errorf(".scan-result .scan-error must use design token %s; got %q", token, strings.TrimSpace(scanErrorBlock))
		}
	}

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	resp, body := getWithClient(t, dispatcher, baseURL+"/summary")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /summary status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	for _, class := range []string{"summary-page", "summary-buckets", "summary-tile-list", "summary-tile", "important-now"} {
		if !htmlHasClass(body, class) {
			t.Errorf("GET /summary markup missing class %q", class)
		}
	}
	for _, marker := range []string{`data-important-now`, `aria-labelledby="important-now-heading"`, `aria-describedby="important-now-hint"`} {
		if !strings.Contains(body, marker) {
			t.Errorf("GET /summary markup missing %s", marker)
		}
	}

	// Default OCR mode is off: /containers keeps existing search markup, has no
	// scan form/script, and stays free of inline styles, scripts and handlers.
	resp, containersBody := getWithClient(t, dispatcher, baseURL+"/containers")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /containers status = %d, want 200; body=%s", resp.StatusCode, containersBody)
	}
	for _, preserved := range []string{`class="filters"`, `id="q" name="q"`, `data-row-count=`} {
		if !strings.Contains(containersBody, preserved) {
			t.Errorf("GET /containers missing existing markup %q", preserved)
		}
	}
	for _, absent := range []string{
		`class="scan-form"`,
		`action="/containers/scan"`,
		`hx-post="/containers/scan"`,
		`id="scan_photo"`,
		`id="scan-result"`,
		`<script src="/static/scan.js" defer></script>`,
	} {
		if strings.Contains(containersBody, absent) {
			t.Errorf("default off /containers must not contain %q", absent)
		}
	}
	if regexp.MustCompile(`(?i)<[^>]+\sstyle\s*=`).MatchString(containersBody) {
		t.Errorf("GET /containers must not contain inline style attributes")
	}
	if regexp.MustCompile(`(?i)<[^>]+\son[a-z]+\s*=`).MatchString(containersBody) {
		t.Errorf("GET /containers must not contain inline event handlers")
	}
	for _, match := range regexp.MustCompile(`(?i)<script[^>]*>`).FindAllString(containersBody, -1) {
		if !strings.Contains(match, `src=`) {
			t.Errorf("GET /containers must not contain inline script tags: %s", match)
		}
	}
}

func cssDeclarationBlock(t *testing.T, css, selector string) string {
	t.Helper()
	css = stripCSSComments(css)
	location := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(selector) + `\s*(?:,\s*[^{}]+)?\s*\{`).FindStringIndex(css)
	if location == nil {
		t.Fatalf("styles.css missing %s declaration block", selector)
	}
	start := strings.Index(css[location[0]:], "{") + location[0]
	depth := 0
	for i := start; i < len(css); i++ {
		switch css[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return css[start+1 : i]
			}
		}
	}
	t.Fatalf("styles.css has unterminated %s declaration block", selector)
	return ""
}

func parseCSSTokens(t *testing.T, block string) map[string]string {
	t.Helper()
	tokens := make(map[string]string)
	for _, match := range regexp.MustCompile(`--[A-Za-z0-9-]+\s*:\s*[^;]+;`).FindAllString(block, -1) {
		parts := strings.SplitN(match, ":", 2)
		name := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(strings.TrimSuffix(parts[1], ";"))
		tokens[name] = value
	}
	return tokens
}

func assertCSSTokens(t *testing.T, scope string, got map[string]string, expected []cssTokenExpectation) {
	t.Helper()
	for _, token := range expected {
		value, ok := got[token.Name]
		if !ok {
			t.Errorf("%s missing token %s", scope, token.Name)
			continue
		}
		if !strings.EqualFold(strings.Join(strings.Fields(value), " "), strings.Join(strings.Fields(token.Want), " ")) {
			t.Errorf("%s %s = %q, want %q", scope, token.Name, value, token.Want)
		}
	}
}

func contrastRatio(t *testing.T, fg, bg string) float64 {
	t.Helper()
	first := relativeLuminance(t, fg)
	second := relativeLuminance(t, bg)
	lighter, darker := first, second
	if second > first {
		lighter, darker = second, first
	}
	return (lighter + 0.05) / (darker + 0.05)
}

func relativeLuminance(t *testing.T, hex string) float64 {
	t.Helper()
	value := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(value) != 6 {
		t.Fatalf("color %q is not #RRGGBB", hex)
	}
	channels := [3]float64{}
	for i := 0; i < 3; i++ {
		parsed, err := strconv.ParseUint(value[i*2:i*2+2], 16, 8)
		if err != nil {
			t.Fatalf("parse color %q: %v", hex, err)
		}
		channel := float64(parsed) / 255
		if channel <= 0.03928 {
			channels[i] = channel / 12.92
		} else {
			channels[i] = math.Pow((channel+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*channels[0] + 0.7152*channels[1] + 0.0722*channels[2]
}

func stripCSSComments(css string) string {
	return regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
}

func hasCSSSelector(css, selector string) bool {
	return regexp.MustCompile(regexp.QuoteMeta(selector) + `(?:[^A-Za-z0-9_-]|$)`).MatchString(stripCSSComments(css))
}

func htmlHasClass(body, class string) bool {
	for _, match := range regexp.MustCompile(`class="([^"]*)"`).FindAllStringSubmatch(body, -1) {
		for _, token := range strings.Fields(match[1]) {
			if token == class {
				return true
			}
		}
	}
	return false
}

func TestFleetLedgerStylesMobileCardsAndFilterHierarchy(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", staticFileServer())
	ts := startTestServer(t, mux)

	resp, css := getWithClient(t, newBrowser(), ts.URL+"/static/styles.css")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/styles.css status = %d, want 200", resp.StatusCode)
	}
	if !hasCSSSelector(css, ".status-badge.status-neutral") {
		t.Errorf("styles.css missing .status-badge.status-neutral alias")
	}

	tableWrapBlock := cssDeclarationBlock(t, css, ".table-wrap")
	if !strings.Contains(tableWrapBlock, "overflow-x: auto") {
		t.Errorf(".table-wrap must contain horizontal scrolling; got %q", strings.TrimSpace(tableWrapBlock))
	}
	if strings.Contains(tableWrapBlock, "overflow-x: visible") {
		t.Errorf("global .table-wrap must keep scroll containment at all widths; got %q", strings.TrimSpace(tableWrapBlock))
	}
	fleetBlock := cssDeclarationBlock(t, css, ".fleet-table")
	if !strings.Contains(fleetBlock, "min-width: 780px") {
		t.Errorf("desktop .fleet-table should keep ledger min-width inside .table-wrap; got %q", strings.TrimSpace(fleetBlock))
	}
	plateFocusBlock := cssDeclarationBlock(t, css, ".plate:focus-visible")
	if !strings.Contains(plateFocusBlock, "box-shadow: var(--focus-ring)") {
		t.Errorf(".plate:focus-visible must keep the visible focus ring over the plate shadow; got %q", strings.TrimSpace(plateFocusBlock))
	}

	searchBlock := cssDeclarationBlock(t, css, ".filters .field-search")
	if !strings.Contains(searchBlock, "grid-column: 1 / -1") {
		t.Errorf(".filters .field-search must span the primary search row; got %q", strings.TrimSpace(searchBlock))
	}

	mobileBlock := cssDeclarationBlock(t, css, "@media (max-width: 719px)")
	for _, want := range []string{
		".fleet-table-wrap",
		"overflow-x: visible",
		".fleet-table",
		"display: block",
		"min-width: 0",
		"thead",
		"position: absolute",
		"tbody tr",
		"border-radius: var(--r-md)",
		"tbody td::before",
		"content: attr(data-label)",
		"tbody tr.row-review",
		"background: var(--warn-bg)",
		"min-height: 44px",
	} {
		if !strings.Contains(mobileBlock, want) {
			t.Errorf("@media (max-width: 719px) missing %q; block=%s", want, mobileBlock)
		}
	}
	if strings.Contains(mobileBlock, "min-width: 780px") {
		t.Errorf("@media (max-width: 719px) must not keep fleet table min-width 780px")
	}
	fleetWrapMobileBlock := cssDeclarationBlock(t, mobileBlock, ".fleet-table-wrap")
	if !strings.Contains(fleetWrapMobileBlock, "overflow-x: visible") {
		t.Errorf("mobile .fleet-table-wrap must release horizontal scroll for cards; got %q", strings.TrimSpace(fleetWrapMobileBlock))
	}
	if regexp.MustCompile(`(?m)^\s*\.table-wrap\s*[,{]`).MatchString(mobileBlock) {
		t.Errorf("@media (max-width: 719px) must not override global .table-wrap; scope mobile resets to .fleet-table-wrap")
	}
	mobileReviewBlock := cssDeclarationBlock(t, mobileBlock, ".fleet-table tbody tr.row-review")
	if !strings.Contains(mobileReviewBlock, "border-left: 4px solid var(--warn-ink)") {
		t.Errorf("mobile .row-review must keep its single 4px left stripe; got %q", strings.TrimSpace(mobileReviewBlock))
	}
	if regexp.MustCompile(`box-shadow\s*:\s*inset`).MatchString(mobileReviewBlock) {
		t.Errorf("mobile .row-review must not combine an inset box-shadow stripe with its left border; got %q", strings.TrimSpace(mobileReviewBlock))
	}
	if !regexp.MustCompile(`box-shadow\s*:\s*none`).MatchString(mobileReviewBlock) {
		t.Errorf("mobile .row-review must reset inherited box-shadow; got %q", strings.TrimSpace(mobileReviewBlock))
	}
}
