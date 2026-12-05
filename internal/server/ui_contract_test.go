package server

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/store"
)

func repoRootPath(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate repository root (go.mod)")
		}
		dir = parent
	}
}

func parseCSSVarBlock(t *testing.T, css, selector string) map[string]string {
	t.Helper()
	selRe := regexp.MustCompile(regexp.QuoteMeta(selector) + `\s*\{`)
	loc := selRe.FindStringIndex(css)
	if loc == nil {
		t.Fatalf("missing CSS selector %q", selector)
	}
	rest := css[loc[1]:]
	closeIdx := strings.Index(rest, "}")
	if closeIdx < 0 {
		t.Fatalf("missing closing brace for %q", selector)
	}
	block := rest[:closeIdx]
	vars := map[string]string{}
	re := regexp.MustCompile(`(--[a-zA-Z0-9-]+)\s*:\s*([^;]+);`)
	for _, m := range re.FindAllStringSubmatch(block, -1) {
		vars[strings.TrimSpace(m[1])] = strings.TrimSpace(m[2])
	}
	return vars
}

func parseHexRGB(t *testing.T, value string) (int, int, int) {
	t.Helper()
	v := strings.TrimSpace(value)
	if !strings.HasPrefix(v, "#") {
		t.Fatalf("expected hex color, got %q", value)
	}
	hex := v[1:]
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	if len(hex) != 6 {
		t.Fatalf("expected 6-digit hex color, got %q", value)
	}
	r, err1 := strconv.ParseInt(hex[0:2], 16, 64)
	g, err2 := strconv.ParseInt(hex[2:4], 16, 64)
	b, err3 := strconv.ParseInt(hex[4:6], 16, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		t.Fatalf("invalid hex color %q", value)
	}
	return int(r), int(g), int(b)
}

func relativeLuminance(r, g, b int) float64 {
	linearize := func(channel int) float64 {
		s := float64(channel) / 255.0
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*linearize(r) + 0.7152*linearize(g) + 0.0722*linearize(b)
}

func wcagContrastRatio(t *testing.T, fgHex, bgHex string) float64 {
	t.Helper()
	r1, g1, b1 := parseHexRGB(t, fgHex)
	r2, g2, b2 := parseHexRGB(t, bgHex)
	l1 := relativeLuminance(r1, g1, b1)
	l2 := relativeLuminance(r2, g2, b2)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

func TestDesignTokensMonochromeAndContrast(t *testing.T) {
	root := repoRootPath(t)
	raw, err := os.ReadFile(filepath.Join(root, "internal/server/templates/tokens.html"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)

	light := parseCSSVarBlock(t, src, ":root")
	dark := parseCSSVarBlock(t, src, `:root[data-theme="dark"]`)

	requiredTokens := []string{
		"--bg", "--bg-soft", "--surface", "--surface-2", "--surface-3",
		"--text", "--muted", "--faint", "--line", "--line-strong",
		"--accent", "--accent-ink", "--summary-bg", "--queue-bg",
		"--nav-bg", "--nav-ink", "--nav-muted",
		"--ok", "--ok-soft", "--warn", "--warn-soft", "--danger", "--danger-soft",
		"--focus",
	}
	for _, theme := range []struct {
		name string
		vars map[string]string
	}{
		{"light", light},
		{"dark", dark},
	} {
		for _, tok := range requiredTokens {
			if strings.TrimSpace(theme.vars[tok]) == "" {
				t.Errorf("%s theme missing required token %s", theme.name, tok)
			}
		}
	}

	expectedGeometry := map[string]string{
		"--radius-sm":     "6px",
		"--radius-md":     "8px",
		"--radius-lg":     "12px",
		"--radius-action": "8px",
		"--target-touch":  "2.75rem",
	}
	for tok, want := range expectedGeometry {
		if got := light[tok]; got != want {
			t.Errorf("light :root token %s = %q, want %q", tok, got, want)
		}
	}

	neutralTokens := []string{
		"--bg", "--bg-soft", "--surface", "--surface-2", "--surface-3",
		"--text", "--muted", "--faint", "--line", "--line-strong",
		"--accent", "--accent-ink", "--nav-bg", "--nav-ink",
	}
	for _, theme := range []struct {
		name string
		vars map[string]string
	}{
		{"light", light},
		{"dark", dark},
	} {
		for _, tok := range neutralTokens {
			r, g, b := parseHexRGB(t, theme.vars[tok])
			maxC := max(r, g, b)
			minC := min(r, g, b)
			if maxC-minC > 16 {
				t.Errorf("%s theme neutral token %s=%s violates monochrome neutrality (delta=%d > 16)", theme.name, tok, theme.vars[tok], maxC-minC)
			}
		}
	}

	contrastPairs := [][2]string{
		{"--text", "--bg"},
		{"--text", "--surface"},
		{"--muted", "--bg"},
		{"--muted", "--surface"},
		{"--accent-ink", "--accent"},
		{"--nav-ink", "--nav-bg"},
		{"--ok", "--surface"},
		{"--ok", "--ok-soft"},
		{"--warn", "--surface"},
		{"--warn", "--warn-soft"},
		{"--danger", "--surface"},
		{"--danger", "--danger-soft"},
	}
	for _, theme := range []struct {
		name string
		vars map[string]string
	}{
		{"light", light},
		{"dark", dark},
	} {
		for _, pair := range contrastPairs {
			fg, bg := pair[0], pair[1]
			ratio := wcagContrastRatio(t, theme.vars[fg], theme.vars[bg])
			if ratio < 4.5 {
				t.Errorf("%s theme contrast %s (%s) on %s (%s) = %.2f < 4.5", theme.name, fg, theme.vars[fg], bg, theme.vars[bg], ratio)
			}
		}
	}
}

func htmlAttr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val, true
		}
	}
	return "", false
}

func htmlText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(b.String())
}

func hasExternalURL(val string) bool {
	v := strings.ToLower(strings.TrimSpace(val))
	return strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "//")
}

func TestRenderedPagesUIContract(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "ui-contract-admin-password"
	cfg.Binance.APIKey = "k"
	cfg.Binance.APISecret = "s"
	cfg.Checkout.Binance.UID = "binance-uid"
	cfg.Checkout.Currencies = []string{"USDT", "USDC"}
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	poller := verifiedPoller(t, mgr, st)
	engine, err := New(mgr, st, poller)
	if err != nil {
		t.Fatal(err)
	}

	for _, state := range []string{"pending", "ready", "paid", "expired", "canceled"} {
		no := "ui-" + state
		if _, err := st.Create(ctx, model.Order{
			TradeNo:     no,
			OutTradeNo:  no,
			OriginUnits: 10_000_000,
			Reselect:    true,
			ExpiresAt:   time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		if state != "pending" {
			if _, err := st.Select(ctx, no, config.ProviderBinance, "USDT", "binance-uid", 2, 10000, 10000, 99, 120); err != nil {
				t.Fatal(err)
			}
		}
		if state != "pending" && state != "ready" {
			if err := st.DB().Model(&model.Order{}).Where("trade_no = ?", no).Update("status", strings.ToUpper(state)).Error; err != nil {
				t.Fatal(err)
			}
		}
	}

	// Create a canceled order with an incoming payment so /refund-record is rendered on its admin detail page.
	if _, err := st.Create(ctx, model.Order{
		TradeNo:     "ui-cancel-review",
		OutTradeNo:  "ui-cancel-review",
		OriginUnits: 12_000_000,
		Reselect:    true,
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	crOrder, err := st.Select(ctx, "ui-cancel-review", config.ProviderBinance, "USDT", "binance-uid", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Cancel(ctx, crOrder.TradeNo); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Process(ctx, model.Transaction{
		Provider:   config.ProviderBinance,
		EventID:    "ui-cr-tx-1",
		Receiver:   crOrder.Receiver,
		Currency:   crOrder.Currency,
		Units:      crOrder.PayUnits,
		OccurredAt: time.Now(),
		State:      model.Confirmed,
	}, ""); err != nil {
		t.Fatal(err)
	}

	token, _, err := newAdminAuth(mgr.Get()).issue()
	if err != nil {
		t.Fatal(err)
	}

	type routeSpec struct {
		path       string
		auth       bool
		wantStatus int
		isAdminNav bool
	}
	routes := []routeSpec{
		{"/admin/login", false, http.StatusOK, false},
		{"/admin", true, http.StatusOK, true},
		{"/admin/orders", true, http.StatusOK, true},
		{"/admin/orders/ui-ready", true, http.StatusOK, true},
		{"/admin/orders/ui-cancel-review", true, http.StatusOK, true},
		{"/admin/settings", true, http.StatusOK, true},
		{"/admin/integration", true, http.StatusOK, true},
		{"/pay/ui-pending", false, http.StatusOK, false},
		{"/pay/ui-ready", false, http.StatusOK, false},
		{"/pay/ui-paid", false, http.StatusOK, false},
		{"/pay/ui-expired", false, http.StatusOK, false},
		{"/pay/ui-canceled", false, http.StatusOK, false},
		{"/pay/missing", false, http.StatusNotFound, false},
	}

	dangerousSuffixes := []string{"/close", "/reconcile", "/refund-record", "/settings/token"}
	seenDangerous := map[string]bool{}
	seenCurrentPassword := 0
	importURLRe := regexp.MustCompile(`(?i)@import\s+(?:url\(\s*)?["']([^"']+)["']`)

	for _, rt := range routes {
		t.Run(rt.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, rt.path, nil)
			if rt.auth {
				req.AddCookie(&http.Cookie{Name: adminCookieName, Value: token})
			}
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)
			if w.Code != rt.wantStatus {
				t.Fatalf("GET %s status = %d, want %d", rt.path, w.Code, rt.wantStatus)
			}
			body := w.Body.String()
			if !strings.Contains(w.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("GET %s expected text/html, got %q", rt.path, w.Header().Get("Content-Type"))
			}
			if strings.Contains(body, "window.confirm(") {
				t.Errorf("GET %s contains forbidden window.confirm(", rt.path)
			}

			doc, err := html.Parse(strings.NewReader(body))
			if err != nil {
				t.Fatalf("GET %s html.Parse error: %v", rt.path, err)
			}

			// Collect IDs and <label for="..."> mappings across the document.
			ids := map[string]bool{}
			labelsByFor := map[string]string{}
			var collectMeta func(*html.Node)
			collectMeta = func(n *html.Node) {
				if n.Type == html.ElementNode {
					if id, ok := htmlAttr(n, "id"); ok && strings.TrimSpace(id) != "" {
						ids[strings.TrimSpace(id)] = true
					}
					if n.Data == "label" {
						if forID, ok := htmlAttr(n, "for"); ok && strings.TrimSpace(forID) != "" {
							labelsByFor[strings.TrimSpace(forID)] = htmlText(n)
						}
					}
				}
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					collectMeta(c)
				}
			}
			collectMeta(doc)

			themeToggleCount := 0
			ariaCurrentPageCount := 0
			skipLinkFound := false
			providerTabs := map[string]string{}

			var walk func(n *html.Node, formAction string, insideLabel bool)
			walk = func(n *html.Node, formAction string, insideLabel bool) {
				nextFormAction := formAction
				nextInsideLabel := insideLabel

				if n.Type == html.ElementNode {
					for _, a := range n.Attr {
						if strings.HasPrefix(strings.ToLower(a.Key), "on") {
							t.Errorf("GET %s element <%s> has inline JS handler %s", rt.path, n.Data, a.Key)
						}
					}

					switch n.Data {
					case "form":
						action, _ := htmlAttr(n, "action")
						nextFormAction = action
						for _, suffix := range dangerousSuffixes {
							if strings.HasSuffix(action, suffix) {
								seenDangerous[suffix] = true
								confirmVal, hasConfirm := htmlAttr(n, "data-confirm")
								if !hasConfirm || strings.TrimSpace(confirmVal) == "" {
									t.Errorf("GET %s dangerous form %q missing non-empty data-confirm", rt.path, action)
								}
								if !formHasHiddenCSRF(n) {
									t.Errorf("GET %s dangerous form %q missing hidden csrf input", rt.path, action)
								}
							}
						}
					case "label":
						if htmlText(n) != "" {
							nextInsideLabel = true
						}
					case "link":
						if href, ok := htmlAttr(n, "href"); ok && hasExternalURL(href) {
							t.Errorf("GET %s external <link href=%q> forbidden", rt.path, href)
						}
					case "script":
						if src, ok := htmlAttr(n, "src"); ok && hasExternalURL(src) {
							t.Errorf("GET %s external <script src=%q> forbidden", rt.path, src)
						}
					case "style":
						cssText := htmlText(n)
						for _, m := range importURLRe.FindAllStringSubmatch(cssText, -1) {
							if hasExternalURL(m[1]) {
								t.Errorf("GET %s external CSS @import %q forbidden", rt.path, m[1])
							}
						}
					case "select":
						idAttr, _ := htmlAttr(n, "id")
						nameAttr, _ := htmlAttr(n, "name")
						classAttr, _ := htmlAttr(n, "class")
						ariaLabel, _ := htmlAttr(n, "aria-label")
						if strings.Contains(strings.ToLower(idAttr+" "+nameAttr+" "+classAttr+" "+ariaLabel), "theme") ||
							strings.Contains(ariaLabel, "主题") {
							t.Errorf("GET %s must not have a <select> theme picker (id=%q name=%q)", rt.path, idAttr, nameAttr)
						}
						assertControlLabelled(t, rt.path, n, ids, labelsByFor, nextInsideLabel)
					case "input":
						typeAttr, _ := htmlAttr(n, "type")
						typeLower := strings.ToLower(strings.TrimSpace(typeAttr))
						nameAttr, _ := htmlAttr(n, "name")
						if nameAttr == "current_password" {
							seenCurrentPassword++
							if !strings.HasSuffix(formAction, "/admin/settings/account") {
								t.Errorf("GET %s current_password appeared inside form %q instead of /admin/settings/account", rt.path, formAction)
							}
						}
						if typeLower != "hidden" && typeLower != "submit" && typeLower != "button" && typeLower != "reset" && typeLower != "image" {
							assertControlLabelled(t, rt.path, n, ids, labelsByFor, nextInsideLabel)
						}
					case "a":
						if href, ok := htmlAttr(n, "href"); ok && strings.HasPrefix(href, "#") && len(href) > 1 {
							targetID := strings.TrimPrefix(href, "#")
							if classAttr, _ := htmlAttr(n, "class"); strings.Contains(classAttr, "skip") && ids[targetID] {
								skipLinkFound = true
							}
						}
						if cur, ok := htmlAttr(n, "aria-current"); ok && cur == "page" {
							ariaCurrentPageCount++
						}
					}

					if _, hasToggle := htmlAttr(n, "data-theme-toggle"); hasToggle {
						themeToggleCount++
						if n.Data != "button" {
							t.Errorf("GET %s [data-theme-toggle] must be a <button>, got <%s>", rt.path, n.Data)
						}
						if ariaLabel, ok := htmlAttr(n, "aria-label"); !ok || strings.TrimSpace(ariaLabel) == "" {
							t.Errorf("GET %s [data-theme-toggle] missing non-empty aria-label", rt.path)
						}
						if title, ok := htmlAttr(n, "title"); !ok || strings.TrimSpace(title) == "" {
							t.Errorf("GET %s [data-theme-toggle] missing non-empty title", rt.path)
						}
						if _, hasPressed := htmlAttr(n, "aria-pressed"); hasPressed {
							t.Errorf("GET %s [data-theme-toggle] must NOT have aria-pressed", rt.path)
						}
						if txt := htmlText(n); txt != "" {
							t.Errorf("GET %s [data-theme-toggle] must be icon-only, got text %q", rt.path, txt)
						}
						if countChildElements(n, "svg") == 0 {
							t.Errorf("GET %s [data-theme-toggle] missing SVG icon", rt.path)
						}
					}

					if view, ok := htmlAttr(n, "data-settings-view"); ok && rt.path == "/admin/settings" {
						providerTabs[view] = htmlText(n)
					}
				}

				for c := n.FirstChild; c != nil; c = c.NextSibling {
					walk(c, nextFormAction, nextInsideLabel)
				}
			}
			walk(doc, "", false)

			if themeToggleCount != 1 {
				t.Errorf("GET %s expected exactly 1 [data-theme-toggle] button, got %d", rt.path, themeToggleCount)
			}
			if rt.isAdminNav {
				if !skipLinkFound {
					t.Errorf("GET %s missing skip-to-content link targeting an element id", rt.path)
				}
				if ariaCurrentPageCount != 1 {
					t.Errorf("GET %s expected 1 aria-current=\"page\" link, got %d", rt.path, ariaCurrentPageCount)
				}
			}
			if rt.path == "/admin/settings" {
				wantProviders := map[string]string{
					"binance": "Binance",
					"okx":     "OKX",
					"bybit":   "Bybit",
					"bitget":  "Bitget",
				}
				for key, want := range wantProviders {
					if got := providerTabs[key]; got != want {
						t.Errorf("/admin/settings provider tab %q = %q, want %q", key, got, want)
					}
				}
			}
		})
	}

	for _, suffix := range dangerousSuffixes {
		if !seenDangerous[suffix] {
			t.Errorf("contract test did not exercise any form ending with %q", suffix)
		}
	}
	if seenCurrentPassword != 1 {
		t.Errorf("expected current_password input exactly once across rendered pages, saw %d", seenCurrentPassword)
	}

	// Static checks on editable UI sources (ui/templates/*.html and ui/styles.css).
	root := repoRootPath(t)
	templatePaths, err := filepath.Glob(filepath.Join(root, "ui/templates/*.html"))
	if err != nil {
		t.Fatal(err)
	}
	if len(templatePaths) == 0 {
		t.Fatal("no ui/templates/*.html files found")
	}

	scriptStyleRe := regexp.MustCompile(`(?is)<(script|style)\b[^>]*>.*?</(?:script|style)>`)
	goActionRe := regexp.MustCompile(`\{\{[\s\S]*?\}\}`)
	inlineHandlerRe := regexp.MustCompile(`(?i)<[^>]+\s+on[a-z]+\s*=`)
	linkTagRe := regexp.MustCompile(`(?is)<link\b[^>]*>`)
	scriptTagRe := regexp.MustCompile(`(?is)<script\b[^>]*>`)
	hrefAttrRe := regexp.MustCompile(`(?i)\bhref\s*=\s*["']([^"']+)["']`)
	srcAttrRe := regexp.MustCompile(`(?i)\bsrc\s*=\s*["']([^"']+)["']`)

	forbiddenCSSPatterns := []string{"linear-gradient", "radial-gradient", "backdrop-filter"}

	for _, p := range templatePaths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		name := filepath.Base(p)

		if strings.Contains(text, "window.confirm(") {
			t.Errorf("%s contains forbidden window.confirm(", name)
		}
		for _, pat := range forbiddenCSSPatterns {
			if strings.Contains(strings.ToLower(text), pat) {
				t.Errorf("%s contains forbidden CSS feature %q", name, pat)
			}
		}

		stripped := scriptStyleRe.ReplaceAllString(text, "")
		stripped = goActionRe.ReplaceAllString(stripped, "")
		if loc := inlineHandlerRe.FindString(stripped); loc != "" {
			t.Errorf("%s contains inline JS event handler: %q", name, loc)
		}

		for _, tag := range linkTagRe.FindAllString(text, -1) {
			if m := hrefAttrRe.FindStringSubmatch(tag); len(m) == 2 && hasExternalURL(m[1]) {
				t.Errorf("%s has external <link href=%q>", name, m[1])
			}
		}
		for _, tag := range scriptTagRe.FindAllString(text, -1) {
			if m := srcAttrRe.FindStringSubmatch(tag); len(m) == 2 && hasExternalURL(m[1]) {
				t.Errorf("%s has external <script src=%q>", name, m[1])
			}
		}
		for _, m := range importURLRe.FindAllStringSubmatch(text, -1) {
			if hasExternalURL(m[1]) {
				t.Errorf("%s has external @import %q", name, m[1])
			}
		}
		if name == "theme.html" && !strings.Contains(text, "@media (prefers-reduced-motion: reduce)") {
			t.Errorf("ui/templates/theme.html missing @media (prefers-reduced-motion: reduce)")
		}
	}

	stylesRaw, err := os.ReadFile(filepath.Join(root, "ui/styles.css"))
	if err != nil {
		t.Fatal(err)
	}
	stylesText := string(stylesRaw)
	for _, pat := range forbiddenCSSPatterns {
		if strings.Contains(strings.ToLower(stylesText), pat) {
			t.Errorf("ui/styles.css contains forbidden CSS feature %q", pat)
		}
	}
	for _, m := range importURLRe.FindAllStringSubmatch(stylesText, -1) {
		if hasExternalURL(m[1]) {
			t.Errorf("ui/styles.css has external @import %q", m[1])
		}
	}
}

func formHasHiddenCSRF(form *html.Node) bool {
	found := false
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if found {
			return
		}
		if n.Type == html.ElementNode && n.Data == "input" {
			typ, _ := htmlAttr(n, "type")
			name, _ := htmlAttr(n, "name")
			val, _ := htmlAttr(n, "value")
			if strings.EqualFold(typ, "hidden") && name == "csrf" && strings.TrimSpace(val) != "" {
				found = true
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(form)
	return found
}

func countChildElements(parent *html.Node, tag string) int {
	count := 0
	for c := parent.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == tag {
			count++
		}
	}
	return count
}

func assertControlLabelled(t *testing.T, route string, n *html.Node, ids map[string]bool, labelsByFor map[string]string, insideLabel bool) {
	t.Helper()
	if insideLabel {
		return
	}
	if id, ok := htmlAttr(n, "id"); ok && strings.TrimSpace(labelsByFor[strings.TrimSpace(id)]) != "" {
		return
	}
	if ariaLabel, ok := htmlAttr(n, "aria-label"); ok && strings.TrimSpace(ariaLabel) != "" {
		return
	}
	if labelledBy, ok := htmlAttr(n, "aria-labelledby"); ok {
		for _, ref := range strings.Fields(labelledBy) {
			if ids[ref] {
				return
			}
		}
	}
	name, _ := htmlAttr(n, "name")
	id, _ := htmlAttr(n, "id")
	t.Errorf("GET %s <%s id=%q name=%q> lacks associated <label>, aria-label, or aria-labelledby", route, n.Data, id, name)
}

func TestLicenseNoticesAndDocLinks(t *testing.T) {
	root := repoRootPath(t)

	requiredNotices := map[string]string{
		"ui/components/LICENSE.md":               "1564074e13439397221ffd522e2e504d56561994a23d371aa5e3ad43e4f5423f",
		"internal/server/static/ui/NOTICE.txt":   "770ccd3c431b8c8b27dd00d389c8709ccb8c184de81afe1dcb7ff2ae71317553",
		"internal/server/static/brand/README.md": "4b5388f8b136c8d5d856015cf91c9daa13e2774d674b81d2fbe6b8859c8d85a0",
	}
	for rel, want := range requiredNotices {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("missing required license/notice file %s: %v", rel, err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(raw)); got != want {
			t.Errorf("license/notice file %s changed: SHA-256 %s, want %s; verify upstream attribution before updating the expected hash", rel, got, want)
		}
	}

	skipDirs := map[string]bool{
		"node_modules":  true,
		".git":          true,
		"dist":          true,
		".workbuddy-ai": true,
	}
	mdLinkRe := regexp.MustCompile(`\[[^\]]*\]\(([^)]+)\)`)

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relMD, _ := filepath.Rel(root, path)
		for _, m := range mdLinkRe.FindAllStringSubmatch(string(raw), -1) {
			target := strings.TrimSpace(m[1])
			if target == "" {
				continue
			}
			lower := strings.ToLower(target)
			if strings.HasPrefix(lower, "http://") ||
				strings.HasPrefix(lower, "https://") ||
				strings.HasPrefix(target, "#") ||
				strings.HasPrefix(lower, "mailto:") {
				continue
			}
			// Strip optional markdown link title (e.g. `path "title"`) and anchor fragment.
			if fields := strings.Fields(target); len(fields) > 0 {
				target = fields[0]
			}
			target = strings.TrimPrefix(strings.TrimSuffix(target, ">"), "<")
			if hashIdx := strings.Index(target, "#"); hashIdx >= 0 {
				target = target[:hashIdx]
			}
			if target == "" {
				continue
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(path), target))
			if _, err := os.Stat(resolved); err != nil {
				t.Errorf("%s has broken relative link %q (resolved %s): %v", relMD, m[1], resolved, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
