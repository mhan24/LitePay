package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/store"
)

func TestMetricsAuditAndAnalytics(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.BEpusdt.APIToken = "0123456789abcdef0123456789abcdef"
	mgr := settings.New(cfg, st)
	eng, err := New(mgr, st, nil)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	// Seed one paid order so DailyPaidStats and OrderStatusCounts have data.
	now := time.Now()
	o := model.Order{
		TradeNo: "LP_TEST_METRICS_1", OutTradeNo: "OUT_TEST_METRICS_1", Name: "Test",
		OriginUnits: 10000000, PayUnits: 10000000, Precision: 2,
		Provider: "binance", Currency: "USDT", Status: model.Paid,
		ExpiresAt: now.Add(10 * time.Minute), PaidAt: &now,
		CreatedAt: now, UpdatedAt: now, NextExpiryCheckAt: now.Add(10 * time.Minute),
	}
	created, err := st.Create(context.Background(), o)
	if err != nil {
		t.Fatalf("create order: %v", err)
	}
	if err := st.DB().Model(created).Updates(map[string]any{"status": model.Paid, "paid_at": now, "pay_units": int64(10000000)}).Error; err != nil {
		t.Fatalf("mark paid: %v", err)
	}

	// /metrics from loopback returns 200 with Prometheus gauges.
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	rec := httptest.NewRecorder()
	eng.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"litepay_up 1", `litepay_orders_total{status="PAID"} 1`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in /metrics:\n%s", want, body)
		}
	}

	// /metrics from public IP without token returns 403.
	req = httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "198.51.100.10:54321"
	rec = httptest.NewRecorder()
	eng.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET /metrics public = %d, want 403", rec.Code)
	}

	// DailyPaidStats returns 14 days with 1 paid order today.
	daily, err := st.DailyPaidStats(context.Background(), 14)
	if err != nil {
		t.Fatalf("DailyPaidStats: %v", err)
	}
	if len(daily) != 14 {
		t.Fatalf("len(daily) = %d, want 14", len(daily))
	}
	if daily[len(daily)-1].Count != 1 {
		t.Fatalf("today count = %d, want 1", daily[len(daily)-1].Count)
	}

	// GlobalAuditLog succeeds cleanly even when empty.
	audits, err := st.GlobalAuditLog(context.Background(), 50)
	if err != nil {
		t.Fatalf("GlobalAuditLog: %v", err)
	}
	_ = audits

	// SSE endpoint returns text/event-stream and immediately closes for terminal PAID order.
	req = httptest.NewRequest(http.MethodGet, "/api/order/events?order_id=LP_TEST_METRICS_1", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	rec = httptest.NewRecorder()
	eng.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/order/events = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	if !strings.Contains(rec.Body.String(), `"status":"PAID"`) {
		t.Fatalf("SSE body missing PAID status: %s", rec.Body.String())
	}
}

func TestTelegramBotTokenEncryptedAtRest(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "enc.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	masterKey := []byte("0123456789abcdef0123456789abcdef")
	if err := st.SetMasterKey(masterKey); err != nil {
		t.Fatalf("set master key: %v", err)
	}
	cfg := config.Default()
	cfg.Server.Production = false
	mgr := settings.New(cfg, st)
	if err := mgr.Load(t.Context()); err != nil {
		t.Fatalf("load settings: %v", err)
	}
	secret := "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"
	if err := mgr.Update(t.Context(), settings.Patch{TelegramBotToken: &secret}, "admin"); err != nil {
		t.Fatalf("update telegram token: %v", err)
	}

	var rawPayload string
	if err := st.DB().Raw("SELECT payload FROM settings WHERE id = 1").Scan(&rawPayload).Error; err != nil {
		t.Fatalf("read raw payload: %v", err)
	}
	if strings.Contains(rawPayload, secret) {
		t.Fatalf("plaintext telegram_bot_token leaked in DB payload")
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(rawPayload), &parsed); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	encVal, _ := parsed["telegram_bot_token"].(string)
	if !store.IsEncryptedSecret(encVal) {
		t.Fatalf("telegram_bot_token not encrypted at rest: %q", encVal)
	}

	// Reload into a fresh manager and verify decryption restores the secret.
	mgr2 := settings.New(cfg, st)
	if err := mgr2.Load(t.Context()); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	if got := mgr2.Get().Notify.TelegramBotToken; got != secret {
		t.Fatalf("reloaded telegram_bot_token = %q, want %q", got, secret)
	}
}

func TestOrderBrokerTargetsAndCoalesces(t *testing.T) {
	b := newOrderBroker()
	first, leave, _ := b.TrySubscribe("a")
	second, _, _ := b.TrySubscribe("a")
	other, _, _ := b.TrySubscribe("b")
	b.Publish("a")
	b.Publish("a")
	if len(first) != 1 || len(second) != 1 || len(other) != 0 {
		t.Fatal("only subscribers to the changed order should wake once")
	}
	<-first
	leave()
	leave()
	b.Publish("a")
	if len(first) != 0 || b.Subscribers() != 2 {
		t.Fatal("unsubscribe did not detach exactly once")
	}
}
