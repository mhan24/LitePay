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
