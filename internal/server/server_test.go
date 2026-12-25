package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/sign"
	"litepay/internal/store"
)

func TestAssetContentNegotiation(t *testing.T) {
	engine, err := New(settings.New(config.Default(), nil), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		accept []string
		want   string
	}{
		{nil, ""},
		{[]string{""}, ""},
		{[]string{"gzip, deflate, br"}, "gzip"},
		{[]string{"br", "GZip; Q=0.8"}, "gzip"},
		{[]string{"gzip;q=0, identity"}, ""},
		{[]string{"*;q=0.5, gzip;q=0.000"}, ""},
		{[]string{"gzip;q=0.3, identity;q=0.9"}, ""},
		{[]string{"notgzip"}, ""},
		{[]string{"gzip; q=invalid"}, ""},
		{[]string{"identity;q=0, *;q=0.6"}, "gzip"},
		{[]string{"*;q=0"}, "none"},
		{[]string{"br, gzip;q=0", "identity;q=0"}, "none"},
	} {
		r := httptest.NewRequest(http.MethodGet, appJSURL, nil)
		for _, value := range tc.accept {
			r.Header.Add("Accept-Encoding", value)
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		if w.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("Accept-Encoding %q: missing Vary", tc.accept)
		}
		if tc.want == "none" {
			if w.Code != http.StatusNotAcceptable || w.Body.Len() != 0 {
				t.Errorf("Accept-Encoding %q: expected 406 without a body, got %d", tc.accept, w.Code)
			}
			continue
		}
		data := appJS
		if tc.want == "gzip" {
			data = appJSGz
		}
		if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != tc.want || !bytes.Equal(w.Body.Bytes(), data) {
			t.Errorf("Accept-Encoding %q: got %d %q, want 200 %q", tc.accept, w.Code, w.Header().Get("Content-Encoding"), tc.want)
		}
	}
}

func TestPageRepresentationFollowsExplicitMediaTypes(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "test-password"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		accept []string
		json   bool
	}{
		{[]string{"*/*"}, false},
		{[]string{"application/json"}, true},
		{[]string{"application/jsonp"}, false},
		{[]string{"application/json;q=0, text/html"}, false},
		{[]string{"text/html, application/json;q=0.3"}, false},
		{[]string{"text/html;q=0.2", "Application/JSON; q=0.8"}, true},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, cfg.AdminPath()+"/login", nil)
		r.Header["Accept"] = tc.accept
		engine.ServeHTTP(w, r)
		if w.Code != http.StatusOK || json.Valid(w.Body.Bytes()) != tc.json ||
			strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") != tc.json {
			t.Errorf("Accept %q: got %d %q, want JSON = %t", tc.accept, w.Code, w.Header().Get("Content-Type"), tc.json)
		}
	}
}

func TestCashierReadFailureIsExplicitlyRetryable(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Server.Production = false
	mgr := settings.New(cfg, st)
	if err := mgr.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	w := getRequest(engine, "/pay/unavailable")
	env, data := decodeBootstrapData[struct {
		CanReselect bool `json:"can_reselect"`
		Retryable   bool `json:"retryable"`
	}](t, w.Body.String())
	if w.Code != http.StatusServiceUnavailable || env.Page != "buyer_error" || data.CanReselect || !data.Retryable {
		t.Fatalf("status=%d page=%q data=%+v", w.Code, env.Page, data)
	}
}

func TestResultReadFailureIsExplicitlyRetryable(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	mgr := settings.New(cfg, st)
	if err = mgr.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create(t.Context(), model.Order{
		TradeNo:     "result-snapshot-unavailable",
		OutTradeNo:  "result-snapshot-unavailable",
		OriginUnits: 1_000_000,
		ExpiresAt:   time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	// Keep the order readable by GetByTradeNo while making its result snapshot fail.
	if err = st.DB().Exec("DROP TABLE callbacks").Error; err != nil {
		t.Fatal(err)
	}
	w := getRequest(engine, "/pay/result-snapshot-unavailable")
	env, data := decodeBootstrapData[struct {
		CanReselect bool `json:"can_reselect"`
		Retryable   bool `json:"retryable"`
	}](t, w.Body.String())
	if w.Code != http.StatusServiceUnavailable || env.Page != "buyer_error" || data.CanReselect || !data.Retryable {
		t.Fatalf("status=%d page=%q data=%+v", w.Code, env.Page, data)
	}
}

func TestSignedCashierAndAdminPages(t *testing.T) {
	st, e := store.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "test-password"
	cfg.Server.BaseURL = "https://pay.example"
	cfg.Server.NotifyHosts = []string{"shop.example"}
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	mgr := settings.New(cfg, st)
	if e = mgr.Load(context.Background()); e != nil {
		t.Fatal(e)
	}
	engine, e := New(mgr, st, verifiedPoller(t, mgr, st))
	if e != nil {
		t.Fatal(e)
	}
	payload := map[string]any{"order_id": "shop-order", "amount": json.Number("10.001"), "notify_url": "https://shop.example/notify", "redirect_url": "https://shop.example/return", "fiat": "USD", "reselect": true, "currencies": "USDT"}
	payload["signature"] = sign.BEpusdtSignGeneric(payload, mgr.Get().BEpusdt.APIToken)
	body, _ := json.Marshal(payload)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/v1/order/create-order", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(w, r)
	var reply struct {
		Status int `json:"status_code"`
		Data   struct {
			ID string `json:"trade_id"`
		} `json:"data"`
	}
	if e = json.Unmarshal(w.Body.Bytes(), &reply); e != nil || reply.Status != 200 || reply.Data.ID == "" {
		t.Fatal(w.Body.String(), e)
	}
	no := reply.Data.ID
	for _, path := range []string{"/pay/" + no, "/pay/" + no + "?provider=binance"} {
		w = httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || strings.Contains(w.Body.String(), "ZgotmplZ") {
			t.Fatal(path, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "USDC") || !strings.Contains(w.Body.String(), "USDT") {
			t.Fatal(path, "cashier must show only currencies allowed for this order")
		}
	}
	form := url.Values{"trade_no": {no}, "provider": {"binance"}, "currency": {"USDT"}}
	w = httptest.NewRecorder()
	r = httptest.NewRequest("POST", "/api/order/payment", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	engine.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	o, e := st.GetByTradeNo(context.Background(), no)
	if e != nil || o.PayAmount() != "10.01" {
		t.Fatal(o, e)
	}
	retry := signedCreateRequest(t, engine, mgr.Get(), payload)
	var retried struct {
		Data struct {
			TradeID string `json:"trade_id"`
			Network []struct {
				Network      string `json:"network"`
				Currency     string `json:"currency"`
				ActualAmount string `json:"actual_amount"`
			} `json:"network"`
		} `json:"data"`
	}
	if err := json.Unmarshal(retry.Body.Bytes(), &retried); err != nil || retried.Data.TradeID != no {
		t.Fatalf("retry did not return the original order: %s", retry.Body.String())
	}
	var selectedAmount string
	for _, method := range retried.Data.Network {
		if method.Network == "Binance" && method.Currency == "USDT" {
			selectedAmount = method.ActualAmount
		}
	}
	if selectedAmount != o.PayAmount() {
		t.Fatalf("retry returned %q for the reserved payment amount %q", selectedAmount, o.PayAmount())
	}
	if e = st.DB().Model(o).Update("selection_changes", store.MaxSelectionChanges).Error; e != nil {
		t.Fatal(e)
	}
	locked := signedCreateRequest(t, engine, mgr.Get(), payload)
	var lockedReply struct {
		Data struct {
			Reselect bool
			Network  []struct{ Currency string }
		}
	}
	if e = json.Unmarshal(locked.Body.Bytes(), &lockedReply); e != nil || lockedReply.Data.Reselect ||
		len(lockedReply.Data.Network) != 1 || lockedReply.Data.Network[0].Currency != o.Currency {
		t.Fatalf("retry advertised a method switch after the last selection: %s", locked.Body.String())
	}
	reselectPage := getRequest(engine, "/pay/"+no+"?reselect=1")
	envReselect, cdReselect := decodeBootstrapData[CashierData](t, reselectPage.Body.String())
	if reselectPage.Code != 200 || envReselect.Page != "cashier" || cdReselect.Amount != "10.01" || cdReselect.CanReselect {
		t.Fatalf("cashier hid the reserved amount after the last selection: code=%d data=%+v", reselectPage.Code, cdReselect)
	}
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest("GET", "/pay/"+no, nil))
	envCashier, cdCashier := decodeBootstrapData[CashierData](t, w.Body.String())
	if envCashier.Page != "cashier" || cdCashier.Amount != "10.01" || cdCashier.OriginMoney != "10.001" {
		t.Fatalf("wrong payment display: %+v", cdCashier)
	}
	auth := newAdminAuth(mgr.Get())
	token, _, e := auth.issue()
	if e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{"/admin", "/admin/orders", "/admin/orders/" + no, "/admin/settings", "/admin/integration", "/admin/login", "/api/order/status?order_id=" + no} {
		w = httptest.NewRecorder()
		r = httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: adminCookieName, Value: token})
		engine.ServeHTTP(w, r)
		if w.Code != 200 && path != "/admin/login" {
			t.Fatal(path, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "<no value>") {
			t.Fatal(fmt.Sprint(path, " missing view data"))
		}
	}
}

// 上游商城（dujiao-next BEpusdt 适配器）回调验签用 %v(float64) 重算金额：
// 金额 >= 1000000 或 < 0.0001 会被渲染成指数形式（1e+06 / 1e-05），与网关按十进制
// 字符串生成的签名永远不一致，回调会被商城静默拒绝。创建订单时必须显式拒绝。
func TestBEpusdtCreateRejectsInteroperabilityRange(t *testing.T) {
	st, e := store.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	mgr := settings.New(cfg, st)
	if e = mgr.Load(context.Background()); e != nil {
		t.Fatal(e)
	}
	engine, e := New(mgr, st, verifiedPoller(t, mgr, st))
	if e != nil {
		t.Fatal(e)
	}
	token := mgr.Get().BEpusdt.APIToken
	for name, tc := range map[string]struct {
		amount string
		ok     bool
	}{
		"upper_edge_ok":   {"999999.99", true},
		"rounds_to_limit": {"999999.990001", false},
		"one_million":     {"1000000", false},
		"lower_edge_ok":   {"0.0001", true},
		"too_small":       {"0.000001", false},
	} {
		t.Run(name, func(t *testing.T) {
			payload := map[string]any{"order_id": "shop-" + name, "amount": json.Number(tc.amount), "notify_url": "https://shop.example/notify", "redirect_url": "https://shop.example/return", "fiat": "USD"}
			payload["signature"] = sign.BEpusdtSignGeneric(payload, token)
			body, _ := json.Marshal(payload)
			r := httptest.NewRequest("POST", "/api/v1/order/create-order", bytes.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, r)
			var reply struct {
				Status  int    `json:"status_code"`
				Message string `json:"message"`
				Data    struct {
					ID string `json:"trade_id"`
				} `json:"data"`
			}
			if e := json.Unmarshal(w.Body.Bytes(), &reply); e != nil {
				t.Fatal(w.Body.String(), e)
			}
			if tc.ok && (reply.Status != 200 || reply.Data.ID == "") {
				t.Fatal("expected acceptance", w.Body.String())
			}
			if !tc.ok && (reply.Status != 400 || reply.Data.ID != "" || !strings.Contains(reply.Message, "interoperable")) {
				t.Fatal("expected explicit interoperability rejection", w.Body.String())
			}
			if !tc.ok {
				var count int64
				if err := st.DB().Model(&model.Order{}).Where("out_trade_no=?", payload["order_id"]).Count(&count).Error; err != nil || count != 0 {
					t.Fatal("rejected order was persisted", count, err)
				}
			}
		})
	}
}

func TestGlobalReselectOffPreservesExistingReceiver(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// The order was selected before a restart changed the configured receiver.
	o, err := st.Create(ctx, model.Order{TradeNo: "old-quote", OutTradeNo: "merchant-quote",
		OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Hour), Reselect: true})
	if err != nil {
		t.Fatal(err)
	}
	o, err = st.Select(ctx, o.TradeNo, "binance", "USDT", "first", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(o).Update("last_selection_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.BEpusdt.Reselect = false
	cfg.Binance.APIKey, cfg.Binance.APISecret, cfg.Checkout.Binance.UID = "key", "secret", "second"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	w := postForm(engine, "/api/order/payment", url.Values{"trade_no": {o.TradeNo}, "provider": {"binance"}, "currency": {"USDT"}})
	after, err := st.GetByTradeNo(ctx, o.TradeNo)
	if err != nil || w.Code != http.StatusBadRequest || after.Receiver != "first" || after.SelectionChanges != o.SelectionChanges {
		t.Fatalf("disabled reselect replaced existing quote: response %d %s, order %+v, %v", w.Code, w.Body, after, err)
	}
}

// 已创建的旧订单仍能幂等重读，选择时仍要拒绝越界金额且不占用金额档位。
func TestPaymentSelectionRejectsAlignmentOverflow(t *testing.T) {
	st, e := store.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	mgr := settings.New(cfg, st)
	if e = mgr.Load(context.Background()); e != nil {
		t.Fatal(e)
	}
	engine, e := New(mgr, st, verifiedPoller(t, mgr, st))
	if e != nil {
		t.Fatal(e)
	}
	legacy := model.Order{TradeNo: "legacy-overflow", OutTradeNo: "shop-overflow", OriginUnits: 999_999_999_999,
		NotifyURL: "https://shop.example/notify", ReturnURL: "https://shop.example/return", ExpiresAt: time.Now().Add(time.Hour)}
	if _, err := st.Create(t.Context(), legacy); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"order_id": legacy.OutTradeNo, "amount": json.Number("999999.999999"), "notify_url": legacy.NotifyURL, "redirect_url": legacy.ReturnURL, "fiat": "USD"}
	payload["signature"] = sign.BEpusdtSignGeneric(payload, mgr.Get().BEpusdt.APIToken)
	body, _ := json.Marshal(payload)
	r := httptest.NewRequest("POST", "/api/v1/order/create-order", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, r)
	var reply struct {
		Status int `json:"status_code"`
		Data   struct {
			ID string `json:"trade_id"`
		} `json:"data"`
	}
	if e = json.Unmarshal(w.Body.Bytes(), &reply); e != nil || reply.Status != 200 || reply.Data.ID != legacy.TradeNo {
		t.Fatal(w.Body.String(), e)
	}
	no := reply.Data.ID
	form := url.Values{"trade_no": {no}, "provider": {"binance"}, "currency": {"USDT"}}
	w = httptest.NewRecorder()
	r = httptest.NewRequest("POST", "/api/order/payment", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	engine.ServeHTTP(w, r)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "可核销范围") {
		t.Fatal("alignment overflow accepted", w.Code, w.Body.String())
	}
	o, e := st.GetByTradeNo(context.Background(), no)
	if e != nil || o.Status != model.Pending || o.PayUnits != 0 || o.SelectedAt != nil {
		t.Fatal("rejected selection mutated the order", o, e)
	}
	var slots int64
	st.DB().Model(&model.Slot{}).Count(&slots)
	if slots != 0 {
		t.Fatalf("rejected selection reserved %d tiers", slots)
	}
}

func TestExpiredPendingOrderPhaseClosedAndURLHostValidation(t *testing.T) {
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
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.Create(ctx, model.Order{
		TradeNo:     "expired-pending-phase",
		OutTradeNo:  "expired-pending-phase",
		OriginUnits: 5_000_000,
		ExpiresAt:   time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	w := getRequest(engine, "/api/order/status?order_id=expired-pending-phase")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"payment_phase":"closed"`) || strings.Contains(w.Body.String(), `"payment_phase":"settling"`) {
		t.Fatalf("expired PENDING order reported wrong payment_phase: %s", w.Body.String())
	}

	// externalURL must reject backslashes in host authority as well as userinfo and non-HTTP schemes.
	for _, bad := range []string{
		"https://evil.com\\@shop.example/return",
		"https://user:pass@shop.example/return",
		"javascript:alert(1)",
		"https://shop.example\r\n/return",
		"https://shop.example:65536/return",
		"https://shop.example/return#bad\tfragment",
	} {
		if got := externalURL(bad); got != "" {
			t.Fatalf("externalURL accepted unsafe URL %q -> %q", bad, got)
		}
	}
	if got := externalURL("https://shop.example:65535/return?ok=1"); got != "https://shop.example:65535/return?ok=1" {
		t.Fatalf("externalURL rejected valid URL: %q", got)
	}

	// Embedded SPA bundle must check cancellation_review_status so reviewed orders reload.
	if _, err := st.Create(ctx, model.Order{
		TradeNo:     "cashier-review-js",
		OutTradeNo:  "cashier-review-js",
		OriginUnits: 5_000_000,
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	selectPayment(t, engine, "cashier-review-js", "binance")
	w = getRequest(engine, "/pay/cashier-review-js")
	if w.Code != http.StatusOK || !strings.Contains(string(appJS), "cancellation_review_status") {
		t.Fatalf("cashier bundle missing cancellation_review_status guard: %d", w.Code)
	}
}

func TestOrderStatusAndCashierReturn503OnDatabaseFailure(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	if w := getRequest(engine, "/api/order/status?order_id=any"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on DB error for OrderStatus, got %d: %s", w.Code, w.Body.String())
	}
	if w := getRequest(engine, "/pay/any"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on DB error for CashierPage, got %d: %s", w.Code, w.Body.String())
	}
}

func TestRestoredCallbackStatusPages(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "local-status-pages"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	o, err := st.Create(t.Context(), model.Order{TradeNo: "status-pages", OutTradeNo: "merchant-pages", OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	o, err = st.Select(t.Context(), o.TradeNo, "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := st.Process(t.Context(), model.Transaction{Provider: "binance", EventID: "status-receipt", Receiver: o.Receiver, Currency: o.Currency, Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}, ""); err != nil || result != "paid" {
		t.Fatal(result, err)
	}
	now := time.Now().In(time.FixedZone("historic-east", 11*3600)).String()
	if err = st.DB().Exec("UPDATE callbacks SET state=?,next_at=?,lease_until=? WHERE order_id=?", "merchant_review", now, now, o.ID).Error; err != nil {
		t.Fatal(err)
	}
	cookie, _, err := newAdminAuth(mgr.Get()).issue()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ state, ack string }{
		{"queued", "PENDING"}, {"exhausted", "EXHAUSTED"}, {"merchant_review", "PENDING"}, {"delivered", "SUCCESS"},
	} {
		delivered := tc.state == "delivered"
		if err := st.DB().Exec("UPDATE callbacks SET state=? WHERE order_id=?", tc.state, o.ID).Error; err != nil {
			t.Fatal(err)
		}
		if delivered {
			if err := st.DB().Exec("UPDATE callbacks SET delivered_at=? WHERE order_id=?", now, o.ID).Error; err != nil {
				t.Fatal(err)
			}
		}
		for _, path := range []string{"/pay/status-pages", "/api/order/status?order_id=status-pages", cfg.AdminPath() + "/", cfg.AdminPath() + "/orders/status-pages"} {
			req := httptest.NewRequest("GET", path, nil)
			req.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)
			if w.Code != 200 {
				t.Errorf("delivered=%t %s: HTTP %d", delivered, path, w.Code)
				continue
			}
			if strings.HasPrefix(path, "/api/") && !strings.Contains(w.Body.String(), fmt.Sprintf(`"merchant_confirmed":%t`, delivered)) {
				t.Errorf("incorrect merchant acknowledgement: %s", w.Body.String())
			}
			if strings.HasPrefix(path, "/pay/") {
				_, data := decodeBootstrapData[CashierData](t, w.Body.String())
				if data.NotifyStatus != tc.ack || data.MerchantReview != (tc.state == "merchant_review") || data.Amount != o.PayAmount() {
					t.Errorf("callback state %s: %+v", tc.state, data)
				}
			}
			if strings.HasSuffix(path, "/orders/status-pages") {
				_, data := decodeBootstrapData[struct{ Callbacks []CallbackDTO }](t, w.Body.String())
				if len(data.Callbacks) != 1 || (data.Callbacks[0].NextAt != "") != (tc.state == "queued") {
					t.Errorf("unexpected retry schedule for %s: %+v", tc.state, data.Callbacks)
				}
			}
		}
	}
}

func TestCashierProviderSuccessStatsPopulatesLabels(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "stats-test-password"
	cfg.Binance.APIKey = "k1"
	cfg.Binance.APISecret = "s1"
	cfg.Checkout.Binance.UID = "bin-uid"
	cfg.OKX.APIKey = "k2"
	cfg.OKX.APISecret = "s2"
	cfg.OKX.Passphrase = "p2"
	cfg.Checkout.OKX.UID = "okx-uid"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}

	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}

	// Create 2 paid orders and 1 manual_review confirmation task for binance (2/3 => 67%).
	for i := 1; i <= 2; i++ {
		tradeNo := fmt.Sprintf("stats-paid-%d", i)
		if _, err := st.Create(ctx, model.Order{TradeNo: tradeNo, OutTradeNo: tradeNo, OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		o, err := st.Select(ctx, tradeNo, config.ProviderBinance, "USDT", "bin-uid", 2, 10000, 10000, 99, 120)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := st.Process(ctx, model.Transaction{
			Provider: config.ProviderBinance, EventID: fmt.Sprintf("ev-paid-%d", i),
			Receiver: o.Receiver, Currency: o.Currency, Units: o.PayUnits,
			OccurredAt: time.Now(), State: model.Confirmed,
		}, ""); err != nil || res != "paid" {
			t.Fatalf("process paid %d: res=%q err=%v", i, res, err)
		}
	}
	if _, err := st.Create(ctx, model.Order{TradeNo: "stats-fail-1", OutTradeNo: "stats-fail-1", OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	failOrder, err := st.Select(ctx, "stats-fail-1", config.ProviderBinance, "USDT", "bin-uid", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&model.ConfirmationTask{
		OrderID:    &failOrder.ID,
		Provider:   config.ProviderBinance,
		EventID:    "ev-manual-1",
		State:      "manual_review",
		OccurredAt: time.Now(),
		Deadline:   time.Now().Add(time.Minute),
		UpdatedAt:  time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}

	if _, err := st.Create(ctx, model.Order{TradeNo: "stats-view", OutTradeNo: "stats-view", OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}

	w := getRequest(engine, "/pay/stats-view")
	env, cd := decodeBootstrapData[CashierData](t, w.Body.String())
	if w.Code != http.StatusOK || env.Page != "cashier" {
		t.Fatalf("GET /pay/stats-view failed: code=%d page=%s", w.Code, env.Page)
	}
	got := map[string]providerOption{}
	for _, opt := range cd.Providers {
		got[opt.Key] = opt
	}
	bin, ok := got[config.ProviderBinance]
	if !ok || !bin.HasSuccessRate || bin.SuccessLabel != "成功率 67%（3 笔）" {
		t.Fatalf("unexpected binance stats option: %+v", bin)
	}
	okx, ok := got[config.ProviderOKX]
	if !ok || okx.HasSuccessRate || okx.SuccessLabel != "暂无统计" {
		t.Fatalf("unexpected okx stats option: %+v", okx)
	}

	// Verify graceful fallback + warning log if ProviderSuccessStats returns an error.
	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(prevLogger)
	if err := st.DB().Exec("DROP TABLE confirmation_tasks").Error; err != nil {
		t.Fatal(err)
	}
	w = getRequest(engine, "/pay/stats-view")
	envFallback, cdFallback := decodeBootstrapData[CashierData](t, w.Body.String())
	if w.Code != http.StatusOK || envFallback.Page != "cashier" {
		t.Fatalf("expected graceful fallback on stats error, got code=%d page=%s", w.Code, envFallback.Page)
	}
	for _, opt := range cdFallback.Providers {
		if opt.HasSuccessRate || opt.SuccessLabel != "暂无统计" {
			t.Fatalf("expected fallback empty stats on error, got %+v", opt)
		}
	}
	if !strings.Contains(logBuf.String(), "查询收款平台成功率失败") {
		t.Fatalf("expected warning log when ProviderSuccessStats fails, got: %s", logBuf.String())
	}
}
