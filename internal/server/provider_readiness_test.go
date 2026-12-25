package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"litepay/internal/sign"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"litepay/internal/amount"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/store"
	"litepay/internal/worker"
)

type outageSource struct {
	uid                     string
	identityErr, historyErr error
	rows                    []model.Transaction
}

func (f *outageSource) AccountUID(context.Context) (string, error) { return f.uid, f.identityErr }
func (f *outageSource) History(_ context.Context, from, to time.Time) ([]model.Transaction, error) {
	if f.historyErr != nil {
		return nil, f.historyErr
	}
	var rows []model.Transaction
	for _, r := range f.rows {
		if !r.OccurredAt.Before(from) && !r.OccurredAt.After(to) {
			rows = append(rows, r)
		}
	}
	return rows, nil
}

func TestProviderAdmissionRequiresCurrentAccountAndScanAndRecovers(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Server.ReadinessToken = "test-probe-token-long"
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	cfg.OKX.APIKey = "okx-key"
	cfg.OKX.APISecret = "okx-secret"
	cfg.OKX.Passphrase = "phrase"
	cfg.Checkout.OKX.UID = "receiver"
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	p := worker.NewPoller(mgr, st)
	binance := &outageSource{uid: "receiver"}
	okx := &outageSource{uid: "receiver"}
	p.UseTestSource("binance", binance)
	p.UseTestSource("okx", okx)
	engine, err := New(mgr, st, p)
	if err != nil {
		t.Fatal(err)
	}
	// A durable success from a previous process cannot substitute for this boot's verification.
	for _, provider := range []string{"binance", "okx"} {
		if err = st.ScanResult(ctx, provider, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
	}
	_, err = st.Create(ctx, model.Order{TradeNo: "old-instruction", OutTradeNo: "old-instruction", OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	old, err := st.Select(ctx, "old-instruction", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if w := getRequest(engine, "/pay/old-instruction"); w.Code != 503 || strings.Contains(w.Body.String(), "复制应付金额") {
		t.Fatal(w.Code, w.Body.String())
	}
	submit := func(no, provider string) int {
		t.Helper()
		w := postForm(engine, "/api/order/payment", url.Values{"trade_no": {no}, "provider": {provider}, "currency": {"USDT"}})
		return w.Code
	}
	if got := submit(old.TradeNo, "binance"); got != 503 {
		t.Fatal(got)
	}
	okx.identityErr = errors.New("HTTP 401")
	if err = p.Scan(ctx, "okx"); err == nil {
		t.Fatal("revoked account verified")
	}
	if ready, _ := p.ProviderReady(ctx, mgr.Get(), "okx"); ready {
		t.Fatal("failed initial verification admitted payments")
	}
	// Healthy Binance remains usable while OKX is unavailable.
	if err = p.Scan(ctx, "binance"); err != nil {
		t.Fatal(err)
	}
	if w := getProbeRequest(engine, "/readyz", "test-probe-token-long"); w.Code != 200 || !strings.Contains(w.Body.String(), `"degraded":true`) {
		t.Fatal("one failed provider removed healthy service", w.Code, w.Body.String())
	}
	if w := getRequest(engine, "/readyz/providers/binance"); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := getRequest(engine, "/readyz/providers/okx"); w.Code != 503 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := getProbeRequest(engine, "/readyz/providers/unknown", "test-probe-token-long"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	reply := signedCreateRequest(t, engine, mgr.Get(), map[string]any{"order_id": "degraded", "amount": 1, "notify_url": "https://shop.example/notify", "redirect_url": "https://shop.example/return"})
	var offered struct {
		Data struct{ Network []struct{ Network string } }
	}
	if err := json.Unmarshal(reply.Body.Bytes(), &offered); err != nil || len(offered.Data.Network) == 0 {
		t.Fatal(reply.Body.String(), err)
	}
	for _, method := range offered.Data.Network {
		if method.Network != "Binance" {
			t.Fatalf("create-order advertised unavailable provider %q", method.Network)
		}
	}
	originalUnits := old.PayUnits
	if err := st.DB().Model(old).Update("pay_units", 1_000_000_000_000).Error; err != nil {
		t.Fatal(err)
	}
	if w := getRequest(engine, "/pay/old-instruction"); w.Code != 409 || strings.Contains(w.Body.String(), "复制应付金额") {
		t.Fatalf("cashier offered uncollectable historical amount, status=%d", w.Code)
	}
	if w := getRequest(engine, "/api/order/status?order_id=old-instruction"); !strings.Contains(w.Body.String(), `"accepting_payment":false`) || !strings.Contains(w.Body.String(), `"amount":""`) {
		t.Fatal("public status offered uncollectable historical amount", w.Body.String())
	}
	invalidOrder, err := st.GetByTradeNo(ctx, old.TradeNo)
	if err != nil {
		t.Fatal(err)
	}
	forEachBEpusdtMethod(mgr.Get(), invalidOrder, []providerOption{{Key: "binance", Name: "Binance"}}, true, func(actual, currency, name string) {
		if name == "Binance" && currency == "USDT" {
			t.Fatal("create-order reply offered uncollectable historical amount", actual)
		}
	})
	if err := st.DB().Model(old).Update("pay_units", originalUnits).Error; err != nil {
		t.Fatal(err)
	}
	no := createOrderViaBEpusdt(t, engine, mgr.Get().BEpusdt.APIToken, "https://shop.example")
	if got := submit(no, "binance"); got != 200 {
		t.Fatal(got)
	}
	if got := submit(no, "okx"); got != 503 {
		t.Fatal(got)
	}
	binance.historyErr = errors.New("HTTP 401 revoked API key")
	if err = p.Scan(ctx, "binance"); err == nil {
		t.Fatal("scan did not fail")
	}
	if got := submit(no, "binance"); got != 503 {
		t.Fatal("failed scan admitted instructions", got)
	}
	if w := getRequest(engine, "/api/order/status?order_id="+no); !strings.Contains(w.Body.String(), `"accepting_payment":false`) {
		t.Fatal(w.Body.String())
	}
	// A valid signed create request must fail when every eligible platform is down.
	body := map[string]any{"order_id": "all-down", "amount": 10, "notify_url": "https://shop.example/notify", "redirect_url": "https://shop.example/return"}
	w := signedCreateRequest(t, engine, mgr.Get(), body)
	if !strings.Contains(w.Body.String(), "收款扫描尚未就绪") {
		t.Fatal(w.Body.String())
	}
	w = getRequest(engine, "/pay/"+no)
	envNoAlt, errNoAlt := decodeBootstrapData[struct {
		CanReselect bool `json:"can_reselect"`
		Retryable   bool `json:"retryable"`
	}](t, w.Body.String())
	if w.Code != 503 || envNoAlt.Page != "buyer_error" || errNoAlt.CanReselect || !errNoAlt.Retryable {
		t.Fatal("offered reselection without a healthy alternative")
	}
	okx.identityErr = nil
	if err := p.Scan(ctx, "okx"); err != nil {
		t.Fatal(err)
	}
	w = getRequest(engine, "/pay/"+no)
	envAlt, errAlt := decodeBootstrapData[struct {
		CanReselect bool   `json:"can_reselect"`
		TradeNo     string `json:"trade_no"`
	}](t, w.Body.String())
	if w.Code != 503 || envAlt.Page != "buyer_error" || !errAlt.CanReselect || strings.Contains(w.Body.String(), `"uid":`) {
		t.Fatal("failed provider should hide the old payment instructions and link to the available alternative")
	}
	if w := getRequest(engine, "/api/order/status?order_id="+no); !strings.Contains(w.Body.String(), `"accepting_payment":false`) ||
		!strings.Contains(w.Body.String(), `"reselection_available":true`) {
		t.Fatal("cannot distinguish available alternatives from a collection pause", w.Body.String())
	}
	if w := getRequest(engine, "/api/order/status?order_id="+old.TradeNo); !strings.Contains(w.Body.String(), `"reselection_available":false`) {
		t.Fatal("locked order can reselect", w.Body.String())
	}
	if page := getRequest(engine, "/pay/"+no+"?reselect=1"); page.Code != 200 {
		t.Fatal("alternative platform page unavailable")
	} else {
		envAltCashier, cd := decodeBootstrapData[CashierData](t, page.Body.String())
		okxEnabled := false
		for _, opt := range cd.Providers {
			if opt.Key == "okx" && opt.Enabled {
				okxEnabled = true
			}
		}
		if envAltCashier.Page != "cashier" || !okxEnabled {
			t.Fatal("alternative platform page missing enabled okx option")
		}
	}
	if w := getRequest(engine, "/pay/"+old.TradeNo); w.Code != 503 {
		t.Fatal("expected 503 for failed provider on locked order")
	} else {
		_, errLocked := decodeBootstrapData[struct {
			CanReselect bool `json:"can_reselect"`
			Retryable   bool `json:"retryable"`
		}](t, w.Body.String())
		if errLocked.CanReselect || !errLocked.Retryable {
			t.Fatal("locked cashier should offer retry but no alternative", errLocked)
		}
	}
	if o, err := st.GetByTradeNo(ctx, no); err != nil || o.Provider != "binance" {
		t.Fatal("opening the alternatives changed the buyer's payment selection", err)
	}
	// Past money is still collected and attributed once its source recovers; admission
	// does not gate the scanner or its evidence path.
	binance.historyErr = nil
	binance.rows = []model.Transaction{{Provider: "binance", EventID: "old-money", Reference: "old-money", Receiver: "receiver", Currency: "USDT", Units: old.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}}
	if err = p.Scan(ctx, "binance"); err != nil {
		t.Fatal(err)
	}
	paid, _ := st.GetByTradeNo(ctx, old.TradeNo)
	if paid.Status != model.Paid {
		t.Fatal("past funds lost", paid)
	}
	if got := submit(no, "binance"); got != 200 {
		t.Fatal("recovered platform stayed blocked", got)
	}
	// Current credentials, verification and scan coverage are bound together.
	changed := *mgr.Get()
	changed.Binance.APISecret = "rotated"
	if ready, _ := p.ProviderReady(ctx, &changed, "binance"); ready {
		t.Fatal("old scan authorized changed credentials")
	}
	for _, column := range []string{"last_success", "scanned_until"} {
		if err = st.DB().Model(&model.ScanCursor{}).Where("provider=?", "binance").Update(column, time.Now().Add(-4*time.Minute)).Error; err != nil {
			t.Fatal(err)
		}
		if got := submit(no, "binance"); got != 503 {
			t.Fatal("stale scan admitted instructions", column, got)
		}
		if err = p.Scan(ctx, "binance"); err != nil {
			t.Fatal(err)
		}
	}
	okx.identityErr = nil
	if err = p.Scan(ctx, "okx"); err != nil {
		t.Fatal(err)
	}
	if w := getRequest(engine, "/readyz"); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestStatusDoesNotOfferReselectionForUncollectableAmount(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey, cfg.Binance.APISecret = "binance-key", "binance-secret"
	cfg.OKX.APIKey, cfg.OKX.APISecret, cfg.OKX.Passphrase = "okx-key", "okx-secret", "okx-passphrase"
	cfg.Checkout.Binance.UID, cfg.Checkout.OKX.UID = "receiver", "receiver"
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	p := verifiedPoller(t, mgr, st)
	engine, err := New(mgr, st, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create(ctx, model.Order{
		TradeNo: "uncollectable-reselect", OutTradeNo: "uncollectable-reselect",
		OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour), Reselect: true,
	}); err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "uncollectable-reselect", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if err = st.DB().Model(&model.Order{}).Where("id=?", o.ID).
		Update("pay_units", amount.MaxMall).Error; err != nil {
		t.Fatal(err)
	}
	lookback := cfg.Binance.LookbackBuffer + 1
	if err = mgr.Update(ctx, settings.Patch{BinanceLookback: &lookback}, "test"); err != nil {
		t.Fatal(err)
	}
	w := getRequest(engine, "/api/order/status?order_id="+o.TradeNo)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"accepting_payment":false`) ||
		!strings.Contains(w.Body.String(), `"reselection_available":false`) {
		t.Fatalf("status advertised reselection for an uncollectable amount: %d %s", w.Code, w.Body.String())
	}
	if w := getRequest(engine, "/pay/"+o.TradeNo); w.Code != http.StatusConflict {
		t.Fatalf("ordinary landing page accepted the uncollectable order: %d", w.Code)
	}
}

func TestUnsupportedProviderCurrencyOffersReselectableSelectionPage(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	cfg.OKX.APIKey = "okx-key"
	cfg.OKX.APISecret = "okx-secret"
	cfg.OKX.Passphrase = "phrase"
	cfg.Checkout.OKX.UID = "receiver"
	cfg.Checkout.BinanceCurrencies = []string{"USDT"}
	cfg.Checkout.OKXCurrencies = []string{"USDC"}
	cfg.NormalizePaymentCurrencies()
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Create(ctx, model.Order{
		TradeNo: "limited-currency", OutTradeNo: "limited-currency", OriginUnits: 1_000_000,
		CurrencyLimit: "USDT", Reselect: true, ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}

	w := getRequest(engine, "/pay/limited-currency?provider=okx")
	env, data := decodeBootstrapData[struct {
		CanReselect bool   `json:"can_reselect"`
		TradeNo     string `json:"trade_no"`
	}](t, w.Body.String())
	if w.Code != http.StatusServiceUnavailable || env.Page != "buyer_error" ||
		!data.CanReselect || data.TradeNo != "limited-currency" {
		t.Fatalf("unsupported provider currency did not offer a route back to the selection page: status=%d page=%q data=%+v", w.Code, env.Page, data)
	}
	// The offered reselect target must still show an actually usable platform
	// while keeping the unsupported one disabled for this order.
	page := getRequest(engine, "/pay/limited-currency?reselect=1")
	_, cashier := decodeBootstrapData[CashierData](t, page.Body.String())
	states := make(map[string]bool, len(cashier.Providers))
	for _, p := range cashier.Providers {
		states[p.Key] = p.Enabled
	}
	if page.Code != http.StatusOK || !states["binance"] || states["okx"] {
		t.Fatalf("reselect target did not expose the usable alternative: status=%d providers=%+v", page.Code, cashier.Providers)
	}
}

func TestCashierCancellationPauseIsExplicitlyRetryable(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Server.CancelSyncRequired = true
	cfg.Binance.APIKey, cfg.Binance.APISecret, cfg.Checkout.Binance.UID = "key", "secret", "receiver"
	mgr := settings.New(cfg, st)
	if err = mgr.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	order, err := st.Create(t.Context(), model.Order{
		TradeNo: "retry-cancel-pause", OutTradeNo: "retry-cancel-pause",
		OriginUnits: 1_000_000, ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	w := getRequest(engine, "/pay/"+order.TradeNo)
	env, data := decodeBootstrapData[struct {
		CanReselect bool `json:"can_reselect"`
		Retryable   bool `json:"retryable"`
	}](t, w.Body.String())
	if w.Code != http.StatusServiceUnavailable || env.Page != "buyer_error" || data.CanReselect || !data.Retryable {
		t.Fatalf("cancel-sync pause should be retryable: status=%d page=%q data=%+v", w.Code, env.Page, data)
	}
}

func signedCreateRequest(t *testing.T, engine http.Handler, cfg *config.Config, payload map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	payload["signature"] = sign.BEpusdtSignGeneric(payload, cfg.BEpusdt.APIToken)
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/v1/order/create-order", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func getProbeRequest(engine http.Handler, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("X-Readiness-Token", token)
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func TestReadinessAuthThreeCallers(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Server.ReadinessToken = "readonly-probe-secret"
	cfg.Admin.Username = "admin"
	cfg.Admin.Password = "admin-password-12345"
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	cfg.OKX.APIKey = "okx-key"
	cfg.OKX.APISecret = "okx-secret"
	cfg.OKX.Passphrase = "phrase"
	cfg.Checkout.OKX.UID = "receiver"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	p := worker.NewPoller(mgr, st)
	p.UseTestSource("binance", &outageSource{uid: "receiver"})
	p.UseTestSource("okx", &outageSource{uid: "receiver", identityErr: errors.New("401")})
	if err := p.Scan(ctx, "binance"); err != nil {
		t.Fatal(err)
	}
	_ = p.Scan(ctx, "okx")

	engine, err := New(mgr, st, p)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unauthenticated caller (and invalid probe token caller) only receives {"ready":bool}.
	for _, token := range []string{"", "wrong-token", "readonly-probe-secret-extra"} {
		w := getProbeRequest(engine, "/readyz", token)
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"ready":true}` {
			t.Fatalf("unauthenticated /readyz leaked internal state (token=%q): code=%d body=%s", token, w.Code, w.Body.String())
		}
		w = getProbeRequest(engine, "/readyz/providers/okx", token)
		if w.Code != http.StatusServiceUnavailable || strings.TrimSpace(w.Body.String()) != `{"ready":false}` {
			t.Fatalf("unauthenticated /readyz/providers/okx leaked internal state (token=%q): code=%d body=%s", token, w.Code, w.Body.String())
		}
	}

	for _, path := range []string{"/readyz?token=readonly-probe-secret", "/readyz/providers/okx?token=readonly-probe-secret"} {
		w := getProbeRequest(engine, path, "")
		if strings.Contains(w.Body.String(), `"providers"`) || strings.Contains(w.Body.String(), `"reason"`) || strings.Contains(w.Body.String(), `"configured"`) {
			t.Fatalf("query token authorized details: %s", w.Body.String())
		}
	}

	// 2. Read-only probe token caller receives full providers, degraded flag, and failure reasons.
	for auth, authorized := range map[string]bool{
		"Bearer readonly-probe-secret": true,
		"readonly-probe-secret":        false,
	} {
		req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
		req.Header.Set("Authorization", auth)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), `"providers"`) != authorized {
			t.Fatalf("unexpected readiness details for Authorization header: %s", rec.Body.String())
		}
	}
	w := getProbeRequest(engine, "/readyz", "readonly-probe-secret")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"degraded":true`) || !strings.Contains(w.Body.String(), `"providers"`) {
		t.Fatalf("probe token caller missing details on /readyz: %s", w.Body.String())
	}
	w = getProbeRequest(engine, "/readyz/providers/okx", "readonly-probe-secret")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"reason"`) || !strings.Contains(w.Body.String(), `"configured":true`) {
		t.Fatalf("probe token caller missing details on /readyz/providers/okx: %s", w.Body.String())
	}

	// 3. A browser-administered session cookie reaches the readiness routes and
	// receives full providers, degraded flag, and failure reasons.
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(engine)
	defer server.Close()
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	login, err := client.PostForm(server.URL+"/admin/login", url.Values{
		"username": {"admin"}, "password": {"admin-password-12345"},
	})
	if err != nil {
		t.Fatal(err)
	}
	login.Body.Close()
	if login.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin login returned %s", login.Status)
	}
	for _, path := range []string{"/readyz", "/readyz/providers/okx"} {
		response, err := client.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !strings.Contains(string(body), `"reason"`) {
			t.Fatalf("logged-in admin missing details on %s: %s", path, body)
		}
	}
}

func TestCashierCanReturnFromProviderPreviewAndReplaceObsoleteCurrency(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.BEpusdt.Reselect = true
	cfg.Binance.APIKey, cfg.Binance.APISecret, cfg.Checkout.Binance.UID = "key", "secret", "receiver"
	cfg.Checkout.BinanceCurrencies = []string{"USDC"}
	cfg.Checkout.Currencies = []string{"USDC"}
	cfg.NormalizePaymentCurrencies()
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	newOrder := func(no string, reselect bool) *model.Order {
		t.Helper()
		o, err := st.Create(ctx, model.Order{TradeNo: no, OutTradeNo: no, OriginUnits: 1000000,
			Reselect: reselect, ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	preview := newOrder("preview", false)
	for _, provider := range []string{"binance", "okx"} {
		w := getRequest(engine, "/pay/"+preview.TradeNo+"?provider="+provider)
		env, data := decodeBootstrapData[CashierData](t, w.Body.String())
		if !data.CanReselect || data.TradeNo != preview.TradeNo ||
			(provider == "okx" && env.Page != "buyer_error") ||
			(provider == "binance" && (env.Page != "cashier" || !data.NeedsCurrency || data.ProviderName != "Binance")) {
			t.Errorf("no way back from %s preview: %s %+v", provider, env.Page, data)
		}
	}
	// A restored pending order may specify a provider before the buyer
	// has chosen a currency. The first choice must respect that provider.
	if err := st.DB().Model(preview).Update("provider", "binance").Error; err != nil {
		t.Fatal(err)
	}
	if w := getRequest(engine, "/api/order/status?order_id="+preview.TradeNo); !strings.Contains(w.Body.String(), `"accepting_payment":true`) {
		t.Errorf("pending selection was rejected: %s", w.Body.String())
	}
	if w := postForm(engine, "/api/order/payment", url.Values{"trade_no": {preview.TradeNo}, "provider": {"binance"}, "currency": {"USDC"}}); w.Code != 200 {
		t.Errorf("first currency selection was rejected: %s", w.Body.String())
	}
	unavailable := newOrder("offline-preset", true)
	if err := st.DB().Model(unavailable).Update("provider", "okx").Error; err != nil {
		t.Fatal(err)
	}
	if w := getRequest(engine, "/api/order/status?order_id="+unavailable.TradeNo); !strings.Contains(w.Body.String(), `"reselection_available":true`) {
		t.Errorf("offline preset would interrupt reselection: %s", w.Body.String())
	}
	// Simulate an existing instruction from a previous configuration.
	o := newOrder("prior-currency", true)
	o, err = st.Select(ctx, o.TradeNo, "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	w := getRequest(engine, "/pay/"+o.TradeNo)
	env, data := decodeBootstrapData[CashierData](t, w.Body.String())
	if env.Page != "buyer_error" || !data.CanReselect || data.UID != "" {
		t.Errorf("expected an alternative without exposing the old quote: %s %+v", env.Page, data)
	}
	w = getRequest(engine, "/api/order/status?order_id="+o.TradeNo)
	for _, field := range []string{`"accepting_payment":false`, `"amount":""`, `"reselection_available":true`, `"selection_changes":1`} {
		if !strings.Contains(w.Body.String(), field) {
			t.Errorf("missing %s in %s", field, w.Body.String())
		}
	}
	w = getRequest(engine, "/pay/"+o.TradeNo+"?reselect=1")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"selection_changes":1`) {
		t.Errorf("missing selection version in checkout: status=%d", w.Code)
	}
	// A stale tab can submit before its next poll, after the throttle has
	// expired. It must not allocate another amount or use a selection.
	if err := st.DB().Model(o).Update("last_selection_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	form := url.Values{"trade_no": {o.TradeNo}, "provider": {"binance"}, "currency": {"USDC"}, "selection_changes": {"0"}}
	if w := postForm(engine, "/api/order/payment", form); w.Code != http.StatusConflict {
		t.Fatalf("stale tab replaced the quote: %d %s", w.Code, w.Body.String())
	}
	if saved, err := st.GetByTradeNo(ctx, o.TradeNo); err != nil || saved.SelectionChanges != 1 || saved.Currency != "USDT" {
		t.Fatal("stale selection changed the order", saved, err)
	}
	form.Set("selection_changes", "1")
	for range 2 {
		if w := postForm(engine, "/api/order/payment", form); w.Code != http.StatusOK {
			t.Fatalf("current selection or exact retry rejected: %d %s", w.Code, w.Body.String())
		}
	}
	if saved, err := st.GetByTradeNo(ctx, o.TradeNo); err != nil || saved.SelectionChanges != 2 || saved.Currency != "USDC" {
		t.Fatal("idempotent selection changed the counter", saved, err)
	}
	if err := st.DB().Model(o).Update("last_selection_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	version := 1
	_, err = st.SelectWithPolicy(ctx, o.TradeNo, "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120,
		store.SelectionPolicy{AllowReselect: true, ExpectedChanges: &version})
	if !errors.Is(err, store.ErrSelectionChanged) {
		t.Fatalf("stale tab reactivated an old instruction: %v", err)
	}
}

func TestCheckoutDoesNotReportAnotherOrdersRefund(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey, cfg.Binance.APISecret, cfg.Checkout.Binance.UID = "key", "secret", "receiver"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	ready := func(no string) *model.Order {
		t.Helper()
		if _, err := st.Create(ctx, model.Order{TradeNo: no, OutTradeNo: no, OriginUnits: 1_000_000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		o, err := st.Select(ctx, no, "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	a, b := ready("canceled"), ready("other-candidate")
	if err := st.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", b.ID).Update("units", a.PayUnits).Error; err != nil {
		t.Fatal(err)
	}
	row := model.Transaction{EventID: "shared", Provider: a.Provider, Receiver: a.Receiver, Units: a.PayUnits,
		Currency: a.Currency, OccurredAt: time.Now(), State: model.Confirmed}
	if result, err := st.Process(ctx, row, ""); err != nil || result != "multiple_orders" {
		t.Fatal(result, err)
	}
	if err := st.Cancel(ctx, a.TradeNo); err != nil {
		t.Fatal(err)
	}
	r, err := st.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordCancellationDispute(ctx, a.TradeNo, model.CancellationDisputeAudit{Provider: row.Provider, EventID: row.EventID,
		Generation: r.Generation, Operator: "ops", Outcome: "refunded", Reference: "refund", Reason: "verified"}); err != nil {
		t.Fatal(err)
	}
	w := getRequest(engine, "/api/order/status?order_id="+b.TradeNo)
	if !strings.Contains(w.Body.String(), `"cancellation_review_status":"none"`) || !strings.Contains(w.Body.String(), `"amount":"`+b.PayAmount()+`"`) {
		t.Errorf("another order's refund hid the quote: %s", w.Body.String())
	}
	if err := st.DB().Model(b).Update("status", model.Expired).Error; err != nil {
		t.Fatal(err)
	}
	for _, o := range []*model.Order{a, b} {
		env, data := decodeBootstrapData[CashierData](t, getRequest(engine, "/pay/"+o.TradeNo).Body.String())
		if env.Page != "result" || data.RefundRecorded != (o.ID == a.ID) || data.CancellationReview != (o.ID == a.ID) {
			t.Errorf("incorrect public review for %s: %+v", o.TradeNo, data)
		}
	}
}
