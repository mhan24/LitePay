package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/sign"
	"litepay/internal/store"
)

func TestBEpusdtCaseVariantKeysCannotTamperSignedFields(t *testing.T) {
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
	cfg.Order.ExpireMinutes = 10
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	token := mgr.Get().BEpusdt.APIToken

	signedCreate := map[string]any{
		"order_id":     "case-tamper-order",
		"amount":       json.Number("12.34"),
		"notify_url":   "https://shop.example/notify",
		"redirect_url": "https://shop.example/return",
		"currencies":   "USDT",
		"reselect":     false,
		"timeout":      300,
		"name":         "VIP Plan",
	}
	signedCreate["signature"] = sign.BEpusdtSignGeneric(signedCreate, token)

	// Append empty/null case-variant keys that BEpusdtVerifyGeneric skips.
	signedCreate["CURRENCIES"] = ""
	signedCreate["RESELECT"] = nil
	signedCreate["TIMEOUT"] = nil
	signedCreate["NAME"] = ""
	signedCreate["ORDER_ID"] = ""

	raw, err := json.Marshal(signedCreate)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/order/create-order", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	var created struct {
		StatusCode int `json:"status_code"`
		Data       struct {
			TradeID string `json:"trade_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.StatusCode != 200 || created.Data.TradeID == "" {
		t.Fatalf("unexpected create response: %s (%v)", w.Body.String(), err)
	}

	o, err := st.GetByTradeNo(ctx, created.Data.TradeID)
	if err != nil {
		t.Fatal(err)
	}
	if o.CurrencyLimit != "USDT" {
		t.Fatalf("currencies overridden by case-variant key: %q", o.CurrencyLimit)
	}
	if o.Reselect {
		t.Fatalf("reselect overridden by case-variant key")
	}
	if o.Name != "VIP Plan" {
		t.Fatalf("name overridden by case-variant key: %q", o.Name)
	}
	if ttl := o.ExpiresAt.Sub(o.CreatedAt); ttl < 290*time.Second || ttl > 310*time.Second {
		t.Fatalf("timeout overridden by case-variant key: ttl=%v", ttl)
	}

	// Cancel: signed mismatch with TRADE_ID="" must still be rejected as mismatched.
	other, err := st.Create(ctx, model.Order{
		TradeNo:     "case-tamper-other",
		OutTradeNo:  "case-tamper-other-out",
		OriginUnits: 1_000_000,
		ExpiresAt:   time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	cancelMismatch := map[string]any{
		"trade_id": o.TradeNo,
		"order_id": other.OutTradeNo,
	}
	cancelMismatch["signature"] = sign.BEpusdtSignGeneric(cancelMismatch, token)
	cancelMismatch["TRADE_ID"] = ""
	rawCancel, _ := json.Marshal(cancelMismatch)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/order/cancel-transaction", bytes.NewReader(rawCancel))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	var cancelResp bepusdtResponse
	if err := json.Unmarshal(w.Body.Bytes(), &cancelResp); err != nil || cancelResp.StatusCode == 200 {
		t.Fatalf("expected mismatched cancel to fail even with TRADE_ID=\"\": %s", w.Body.String())
	}
	fresh, err := st.GetByTradeNo(ctx, o.TradeNo)
	if err != nil || fresh.Status != model.Pending {
		t.Fatalf("order status mutated on mismatched cancel: %+v (%v)", fresh, err)
	}
}

func TestBEpusdtRejectsInvalidFieldTypesAndNilBodySafely(t *testing.T) {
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
	token := mgr.Get().BEpusdt.APIToken

	for name, payload := range map[string]map[string]any{
		"float_timeout": {
			"order_id": "t1", "amount": json.Number("10"), "notify_url": "https://shop.example/n",
			"redirect_url": "https://shop.example/r", "timeout": json.Number("120.5"),
		},
		"string_reselect": {
			"order_id": "t2", "amount": json.Number("10"), "notify_url": "https://shop.example/n",
			"redirect_url": "https://shop.example/r", "reselect": "false",
		},
		"long_fiat": {
			"order_id": "t3", "amount": json.Number("10"), "notify_url": "https://shop.example/n",
			"redirect_url": "https://shop.example/r", "fiat": strings.Repeat("X", 64),
		},
	} {
		t.Run(name, func(t *testing.T) {
			payload["signature"] = sign.BEpusdtSignGeneric(payload, token)
			raw, _ := json.Marshal(payload)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/order/create-order", bytes.NewReader(raw))
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)
			var resp bepusdtResponse
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.StatusCode == 200 {
				t.Fatalf("expected rejection for %s, got %s", name, w.Body.String())
			}
		})
	}

	// Direct call with nil Request.Body must not panic.
	h := &Handlers{cfg: mgr, st: st}
	for _, call := range []func(*gin.Context){h.BEpusdtCreateOrder, h.BEpusdtCancelOrder} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = &http.Request{Method: http.MethodPost, Body: nil}
		call(c)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status_code":400`) {
			t.Fatalf("unexpected response for nil body: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestCancelRequestSchema(t *testing.T) {
	for _, key := range []string{"amount", "timestamp", "status", "unused"} {
		if _, err := parseBEpusdtCancelRequest(map[string]any{"order_id": "test", key: "1"}); err == nil {
			t.Errorf("unexpected field %q accepted in cancellation message", key)
		}
	}
}

func TestBEpusdtReselectOnlyWhileOrderAcceptsPayment(t *testing.T) {
	cfg := config.Default()
	now := time.Now()
	for _, tc := range []struct {
		status string
		expiry time.Time
		want   bool
	}{
		{model.Ready, now.Add(time.Minute), true},
		{model.Ready, now.Add(-time.Minute), false},
		{model.Expired, now.Add(-time.Minute), false},
		{model.Canceled, now.Add(time.Minute), false},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		order := &model.Order{Status: tc.status, ExpiresAt: tc.expiry, Reselect: true}
		(&Handlers{}).bepusdtCreated(c, cfg, order, true, []providerOption{{Key: config.ProviderBinance, Name: "Binance"}})
		var resp struct {
			Data struct {
				Reselect bool `json:"reselect"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Data.Reselect != tc.want {
			t.Fatalf("order %s expiring %v: %s", tc.status, tc.expiry, w.Body.String())
		}
	}
}

func TestCreateOnlyQuotesTheReservedMethodAndKeepsOriginalRules(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey, cfg.Binance.APISecret, cfg.Checkout.Binance.UID = "key", "secret", "receiver"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	request := func(id, amount, currency, expected string) string {
		t.Helper()
		body := map[string]any{"order_id": id, "amount": json.Number(amount), "notify_url": "https://shop.example/notify", "redirect_url": "https://shop.example/return"}
		w := signedCreateRequest(t, engine, mgr.Get(), body)
		var reply struct {
			Code int `json:"status_code"`
			Data struct {
				ID      string  `json:"trade_id"`
				Network []gin.H `json:"network"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Code != 200 || len(reply.Data.Network) != 2 {
			t.Fatalf("%s: %s", id, w.Body.String())
		}
		for _, method := range reply.Data.Network {
			if method["amount"] != amount {
				t.Fatal("merchant amount changed", method)
			}
			if method["currency"] == currency {
				if method["actual_amount"] != expected {
					t.Errorf("%s: wanted assigned amount %s, got %v", id, expected, method)
				}
			} else if _, ok := method["actual_amount"]; ok {
				t.Errorf("%s: unselected method quoted a payment amount: %v", id, method)
			}
		}
		return reply.Data.ID
	}
	choose := func(no, currency string) {
		t.Helper()
		w := postForm(engine, "/api/order/payment", url.Values{"trade_no": {no}, "provider": {"binance"}, "currency": {currency}})
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	id := request("first", "10.005", "", "")
	next := request("second", "10.005", "", "")
	minimum, step, precision, offset := "50", "0.000001", 6, 2
	if err := mgr.Update(t.Context(), settings.Patch{
		OrderMinAmount: &minimum, OrderAmountStep: &step, OrderAmountPrecision: &precision, OrderMaxOffset: &offset,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	choose(id, "USDT")
	choose(next, "USDT")
	request("first", "10.005", "USDT", "10.01")
	request("second", "10.005", "USDT", "10.02")
	// The prior quote remains reserved but is no longer the current payment method.
	if err := st.DB().Model(&model.Order{}).Where("trade_no=?", id).Update("last_selection_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	choose(id, "USDC")
	request("first", "10.005", "USDC", "10.01")
	id = request("third", "0.001", "", "")
	choose(id, "USDT")
	request("third", "0.001", "USDT", "50.000000")
	// The upper edge is valid with six decimals. Retrying and paying must
	// still work after the default precision changes back to two.
	top := request("top", "999999.999999", "", "")
	step, precision = "0.01", 2
	if err := mgr.Update(t.Context(), settings.Patch{OrderAmountStep: &step, OrderAmountPrecision: &precision}, "test"); err != nil {
		t.Fatal(err)
	}
	if got := request("top", "999999.999999", "", ""); got != top {
		t.Fatal("retry lost its original quote rules", got, top)
	}
	choose(top, "USDT")
	request("top", "999999.999999", "USDT", "999999.999999")
}

func TestCreateRetryRetainsMerchantTermsAndTerminalStatusDuringOutage(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.BEpusdt.Reselect = false
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	online, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	offline, err := New(mgr, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"order_id": "retry", "amount": 10, "notify_url": "https://shop.example/notify", "redirect_url": "https://shop.example/return"}
	type result struct {
		Code int `json:"status_code"`
		Data struct {
			ID       string  `json:"trade_id"`
			Status   int     `json:"status"`
			Reselect bool    `json:"reselect"`
			Network  []gin.H `json:"network"`
		} `json:"data"`
	}
	request := func(engine http.Handler) result {
		t.Helper()
		w := signedCreateRequest(t, engine, mgr.Get(), payload)
		var got result
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	first := request(online)
	id := first.Data.ID
	if first.Code != 200 || id == "" || first.Data.Reselect {
		t.Fatalf("unexpected new order: %+v", first)
	}
	enabled := true
	if err := mgr.Update(ctx, settings.Patch{BEpusdtReselect: &enabled}, "operator"); err != nil {
		t.Fatal(err)
	}
	if got := request(online); got.Code != 200 || got.Data.ID != id || got.Data.Reselect {
		t.Fatalf("settings change altered the original order: %+v", got)
	}
	payload["reselect"] = false
	if got := request(online); got.Code == 200 {
		t.Fatal("accepted changed merchant terms")
	}
	delete(payload, "reselect")
	// Pre-upgrade orders recorded only the effective permission at creation.
	if err := st.DB().Model(&model.Order{}).Where("trade_no = ?", id).Update("merchant_reselect", nil).Error; err != nil {
		t.Fatal(err)
	}
	if got := request(online); got.Code != 200 || got.Data.ID != id || got.Data.Reselect {
		t.Fatalf("legacy retry after enabling reselect: %+v", got)
	}
	if got := request(offline); got.Code == 200 {
		t.Fatal("returned an open checkout during outage")
	}
	selectPayment(t, online, id, "binance")
	change := postForm(online, "/api/order/payment", url.Values{"trade_no": {id}, "provider": {"binance"}, "currency": {"USDC"}})
	if change.Code != http.StatusBadRequest || !strings.Contains(change.Body.String(), "不允许更换") {
		t.Fatalf("legacy checkout allowed a switch: %d %s", change.Code, change.Body.String())
	}
	o, err := st.GetByTradeNo(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if o.Reselect || o.MerchantReselect != nil {
		t.Fatal("retry changed the legacy order's stored permissions")
	}
	if got := request(online); got.Code != 200 || len(got.Data.Network) != 1 ||
		got.Data.Network[0]["network"] != "Binance" || got.Data.Network[0]["currency"] != o.Currency ||
		got.Data.Network[0]["actual_amount"] != o.PayAmount() {
		t.Fatalf("retry advertised a method outside the locked order: %+v", got)
	}
	_, err = st.Process(ctx, model.Transaction{Provider: o.Provider, EventID: "retry-receipt", Receiver: o.Receiver, Currency: o.Currency, Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}, id)
	if err != nil {
		t.Fatal(err)
	}
	if got := request(offline); got.Code != 200 || got.Data.Status != 2 || got.Data.ID != id || got.Data.Reselect || len(got.Data.Network) != 0 {
		t.Fatalf("paid retry during outage: %+v", got)
	}
	payload["amount"] = 11
	if got := request(offline); got.Code == 200 {
		t.Fatal("returned paid status for a different amount")
	}
	payload["order_id"] = "new-during-outage"
	if got := request(offline); got.Code == 200 {
		t.Fatal("created a new order during outage")
	}
	var count int64
	if err := st.DB().Model(&model.Order{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestCreateRetryReturnsTerminalWhenCancelSyncPaused(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Server.CancelSyncRequired = true
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	recovery, err := st.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	health := model.IntegrationHealth{
		Name: "dujiao_cancel_sync", Generation: recovery.Generation,
		Healthy: true, ReportedAt: time.Now().Unix() - 5,
	}
	if err = st.AcknowledgeRecovery(ctx, recovery.Generation, true, health); err != nil {
		t.Fatal(err)
	}
	p := verifiedPoller(t, mgr, st)
	primeScanners(t, p, mgr)
	engine, err := New(mgr, st, p)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"order_id": "paused-terminal-retry", "amount": 10,
		"notify_url": "https://shop.example/notify", "redirect_url": "https://shop.example/return",
	}
	type result struct {
		Code int `json:"status_code"`
		Data struct {
			ID     string `json:"trade_id"`
			Status int    `json:"status"`
		} `json:"data"`
	}
	request := func(body map[string]any) result {
		t.Helper()
		w := signedCreateRequest(t, engine, mgr.Get(), body)
		var got result
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode create response: %v (%s)", err, w.Body.String())
		}
		return got
	}
	created := request(payload)
	if created.Code != 200 || created.Data.ID == "" {
		t.Fatalf("initial create: %+v", created)
	}
	selectPayment(t, engine, created.Data.ID, "binance")
	order, err := st.GetByTradeNo(ctx, created.Data.ID)
	if err != nil {
		t.Fatal(err)
	}
	receipt := model.Transaction{
		Provider: order.Provider, EventID: "paused-terminal-receipt", Reference: "paused-terminal-retry",
		Receiver: order.Receiver, Currency: order.Currency, Units: order.PayUnits,
		OccurredAt: time.Now(), State: model.Confirmed,
	}
	if result, err := st.Process(ctx, receipt, ""); err != nil || result != "paid" {
		t.Fatalf("payment: result=%q err=%v", result, err)
	}
	health.Healthy, health.ReportedAt = false, health.ReportedAt+10
	if err = st.AcknowledgeRecovery(ctx, recovery.Generation, false, health); err != nil {
		t.Fatal(err)
	}
	if got := request(payload); got.Code != 200 || got.Data.ID != created.Data.ID || got.Data.Status != 2 {
		t.Fatalf("terminal retry during cancellation pause: %+v", got)
	}
	payload["order_id"] = "paused-new-order"
	if got := request(payload); got.Code == 200 {
		t.Fatalf("new order admitted during cancellation pause: %+v", got)
	}
}

func TestCreateRetryKeepsReservedMethodDuringPartialProviderOutage(t *testing.T) {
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
	cfg.Checkout.Binance.UID, cfg.Checkout.OKX.UID = "binance-receiver", "okx-receiver"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	poller := verifiedPoller(t, mgr, st)
	engine, err := New(mgr, st, poller)
	if err != nil {
		t.Fatal(err)
	}

	type result struct {
		Code int `json:"status_code"`
		Data struct {
			ID      string `json:"trade_id"`
			Network []struct {
				Network      string `json:"network"`
				Currency     string `json:"currency"`
				ActualAmount string `json:"actual_amount"`
			} `json:"network"`
		} `json:"data"`
	}
	request := func(payload map[string]any) result {
		t.Helper()
		w := signedCreateRequest(t, engine, mgr.Get(), payload)
		var got result
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode create response: %v (%s)", err, w.Body.String())
		}
		return got
	}
	payloads := []map[string]any{
		{
			"order_id": "retry-selected-no-reselect", "amount": 10,
			"notify_url": "https://shop.example/notify", "redirect_url": "https://shop.example/return",
			"reselect": false,
		},
		{
			"order_id": "retry-selected-reselect", "amount": 11,
			"notify_url": "https://shop.example/notify", "redirect_url": "https://shop.example/return",
			"reselect": true,
		},
	}
	ids := make([]string, len(payloads))
	amounts := make([]string, len(payloads))
	for i, payload := range payloads {
		created := request(payload)
		if created.Code != 200 || created.Data.ID == "" {
			t.Fatalf("create %d: %+v", i, created)
		}
		ids[i] = created.Data.ID
		selectPayment(t, engine, ids[i], "binance")
		order, err := st.GetByTradeNo(ctx, ids[i])
		if err != nil {
			t.Fatal(err)
		}
		amounts[i] = order.PayAmount()
	}

	// A settings snapshot change invalidates the first provider's scan scope
	// while leaving the second provider ready. The stored order and another
	// ready provider still make the idempotent create retry admissible.
	lookback := cfg.Binance.LookbackBuffer + 1
	if err := mgr.Update(ctx, settings.Patch{BinanceLookback: &lookback}, "test"); err != nil {
		t.Fatal(err)
	}
	binanceReady, err := poller.ProviderReady(ctx, mgr.Get(), config.ProviderBinance)
	if err != nil || binanceReady {
		t.Fatalf("binance should be unavailable after scope change: ready=%v err=%v", binanceReady, err)
	}
	okxReady, err := poller.ProviderReady(ctx, mgr.Get(), config.ProviderOKX)
	if err != nil || !okxReady {
		t.Fatalf("okx should remain ready: ready=%v err=%v", okxReady, err)
	}

	for i, payload := range payloads {
		retried := request(payload)
		if retried.Code != 200 || retried.Data.ID != ids[i] {
			t.Fatalf("retry %d changed the order or failed: %+v", i, retried)
		}
		foundSelected, foundAlternative := false, false
		for _, method := range retried.Data.Network {
			if method.Network == "Binance" {
				if method.Currency != "USDT" {
					t.Fatalf("retry %d advertised an unavailable Binance currency: %+v", i, method)
				}
				foundSelected = true
				if method.ActualAmount != amounts[i] {
					t.Fatalf("retry %d actual_amount=%q, want %q", i, method.ActualAmount, amounts[i])
				}
			}
			if method.Network == "OKX" {
				foundAlternative = true
			}
		}
		if !foundSelected {
			t.Fatalf("retry %d dropped the reserved Binance method: %+v", i, retried)
		}
		if i == 0 && (foundAlternative || len(retried.Data.Network) != 1) {
			t.Fatalf("locked retry advertised alternatives: %+v", retried)
		}
		if i == 1 && !foundAlternative {
			t.Fatalf("reselectable retry lost ready alternatives: %+v", retried)
		}
	}
}

func TestTerminalCreateRetryIgnoresCurrentNotifyHostPolicy(t *testing.T) {
	ctx := t.Context()
	t.Setenv("LITEPAY_MASTER_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = true
	cfg.Server.BaseURL = "https://pay.example"
	cfg.Server.NotifyHosts = []string{"shop.example"}
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	online, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"order_id": "terminal-notify-policy", "amount": 10,
		"notify_url": "https://shop.example/notify", "redirect_url": "https://shop.example/return",
	}
	first := signedCreateRequest(t, online, mgr.Get(), payload)
	var created struct {
		Code int `json:"status_code"`
		Data struct {
			TradeNo string `json:"trade_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &created); err != nil || created.Code != 200 || created.Data.TradeNo == "" {
		t.Fatalf("first create=%s err=%v", first.Body.String(), err)
	}
	o, err := st.GetByTradeNo(ctx, created.Data.TradeNo)
	if err != nil {
		t.Fatal(err)
	}
	selectPayment(t, online, o.TradeNo, "binance")
	tightened := config.Default()
	*tightened = *cfg
	tightened.Server.NotifyHosts = []string{"other.example"}
	tightened.BEpusdt.APIToken = "new-policy-secret"
	tightenedManager := settings.New(tightened, st)
	if err := tightenedManager.Load(ctx); err != nil {
		t.Fatal(err)
	}
	offline, err := New(tightenedManager, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&model.Order{}).Where("id=?", o.ID).Update("status", model.Canceled).Error; err != nil {
		t.Fatal(err)
	}
	retry := signedCreateRequest(t, offline, tightenedManager.Get(), payload)
	var terminal struct {
		Code int `json:"status_code"`
		Data struct {
			TradeNo string `json:"trade_id"`
			Status  int    `json:"status"`
		} `json:"data"`
	}
	if err := json.Unmarshal(retry.Body.Bytes(), &terminal); err != nil || terminal.Code != 200 ||
		terminal.Data.TradeNo != o.TradeNo || terminal.Data.Status != 4 {
		t.Fatalf("terminal retry=%s err=%v", retry.Body.String(), err)
	}
	changed := make(map[string]any, len(payload))
	for k, v := range payload {
		changed[k] = v
	}
	changed["amount"] = 11
	if got := signedCreateRequest(t, offline, tightenedManager.Get(), changed); strings.Contains(got.Body.String(), `"status_code":200`) {
		t.Fatalf("changed terminal retry accepted: %s", got.Body.String())
	}
	payload["order_id"] = "new-policy-rejected"
	if got := signedCreateRequest(t, offline, tightenedManager.Get(), payload); !strings.Contains(got.Body.String(), "商户回调主机未列入") {
		t.Fatalf("new order bypassed callback validation: %s", got.Body.String())
	}
}
