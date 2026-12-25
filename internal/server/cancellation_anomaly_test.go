package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/sign"
	"litepay/internal/store"
	"litepay/internal/worker"
)

// A real gateway notification writes the merchant's closed-order success shape,
// then the shipped bridge reconciles it over signed HTTP through manual closure.
func TestCanceledMerchantLateSuccessCallbackCreatesAuditedFundsConflict(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root := t.TempDir()
	sourcePath := filepath.Join(root, "merchant.db")
	commerce, err := gorm.Open(sqlite.Open(sourcePath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sourceSQL, _ := commerce.DB()
	defer sourceSQL.Close()
	for _, sql := range []string{
		"CREATE TABLE orders(id INTEGER PRIMARY KEY,status,paid_at,canceled_at,deleted_at)",
		"CREATE TABLE payments(id INTEGER PRIMARY KEY,order_id,channel_id,provider_type,status,paid_at,deleted_at,provider_ref,gateway_order_no,pay_url,exception_code,updated_at)",
		"CREATE TABLE payment_channels(id INTEGER PRIMARY KEY,provider_type,config_json)",
		"CREATE INDEX payments_updates ON payments(updated_at)",
		"INSERT INTO orders VALUES(1,'pending_payment',NULL,NULL,NULL)",
	} {
		if err = commerce.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	var callbacks atomic.Int32
	merchant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		if decoder.Decode(&body) != nil || !sign.BEpusdtVerifyGeneric(body, mgr.Get().BEpusdt.APIToken) {
			http.Error(w, "invalid", http.StatusForbidden)
			return
		}
		// Dujiao's verified callback keeps the canceled order closed and records this exception.
		if err := commerce.Exec("UPDATE payments SET status='success',paid_at=?,exception_code='closed_order_payment_succeeded',updated_at=? WHERE id=1", time.Now(), time.Now()).Error; err != nil {
			http.Error(w, "database", 500)
			return
		}
		callbacks.Add(1)
		w.Write([]byte("success"))
	}))
	defer merchant.Close()
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(engine)
	defer gateway.Close()
	_, err = st.Create(ctx, model.Order{TradeNo: "late-callback", OutTradeNo: "closed-merchant-payment", OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour), NotifyURL: merchant.URL})
	if err != nil {
		t.Fatal(err)
	}
	order, err := st.Select(ctx, "late-callback", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	channel, _ := json.Marshal(map[string]string{"gateway_url": gateway.URL, "auth_token": mgr.Get().BEpusdt.APIToken})
	if err = commerce.Exec("INSERT INTO payment_channels VALUES(1,'bepusdt',?)", string(channel)).Error; err != nil {
		t.Fatal(err)
	}
	if err = commerce.Exec("INSERT INTO payments VALUES(1,1,1,'bepusdt','expired',NULL,NULL,?,?,?,'',?)", order.TradeNo, order.OutTradeNo, gateway.URL+"/pay/"+order.TradeNo, time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	if err = commerce.Exec("UPDATE orders SET status='canceled',canceled_at=? WHERE id=1", time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	funds := model.Transaction{Provider: "binance", EventID: "late-real-funds", Receiver: "receiver", Currency: "USDT", Units: order.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}
	if result, e := st.Process(ctx, funds, ""); e != nil || result != "paid" {
		t.Fatal(result, e)
	}
	extra := funds
	extra.EventID = "conflicting-extra"
	if result, err := st.Process(ctx, extra, ""); err != nil || result != "additional_payment" {
		t.Fatal(result, err)
	}
	extra.Units++
	if result, err := st.Process(ctx, extra, ""); err != nil || result != model.Ambiguous {
		t.Fatal(result, err)
	}
	notifier := worker.NewNotifier(mgr, st)
	notifier.UseTestTransport()
	if delivered, e := notifier.Deliver(ctx); e != nil || !delivered || callbacks.Load() != 1 {
		t.Fatal(delivered, e, callbacks.Load())
	}
	var merchantState struct {
		Status string
		PaidAt *time.Time
	}
	if err = commerce.Table("orders").First(&merchantState).Error; err != nil || merchantState.Status != "canceled" || merchantState.PaidAt != nil {
		t.Fatal(merchantState, err)
	}
	bridge, journal := openTestBridge(t, sourcePath, filepath.Join(root, "journal.db"), gateway)
	checkBridgeCycle(t, bridge, false)
	assertJournalValue(t, journal, "SELECT count(*) FROM cancellations", 0)
	assertJournalValue(t, journal, "SELECT outcome FROM payment_anomalies", "paid_conflict")
	if err := bridge.ReviewConflict(ctx, "late-callback", "no actual refund evidence yet"); err == nil {
		t.Fatal("unproved refund closed conflict")
	}
	assertJournalValue(t, journal, "SELECT outcome FROM payment_anomalies", "paid_conflict")
	var reviews int64
	st.DB().Model(&model.CancellationReview{}).Where("order_id=?", order.ID).Count(&reviews)
	if reviews != 1 {
		t.Fatal("late callback funds absent from refund queue", reviews)
	}
	health, err := st.IntegrationHealth(ctx)
	if err != nil || health.Healthy || health.Conflicts != 1 {
		t.Fatal(health, err)
	}
	if err = st.RecordCancellationRefund(ctx, order.TradeNo, "binance", funds.EventID, "operator", "external-refund-fixture", "verified canceled delivery and actual external refund"); err != nil {
		t.Fatal(err)
	}
	if err := bridge.ReviewConflict(ctx, order.TradeNo, "disputed extra event still open"); err == nil {
		t.Fatal("bridge cleared conflict before disputed receipt was checked")
	}
	assertJournalValue(t, journal, "SELECT count(*) FROM conflict_reviews", 0)
	rec, err := st.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordCancellationDispute(ctx, order.TradeNo, model.CancellationDisputeAudit{
		Provider: extra.Provider, EventID: extra.EventID, Generation: rec.Generation, Operator: "operator",
		Outcome: "excluded", Reference: "platform-case", Reason: "platform verified no additional receipt",
	}); err != nil {
		t.Fatal(err)
	}
	if err := bridge.ReviewConflict(ctx, "late-callback", "verified original funds, canceled fulfillment, and actual refund proof"); err != nil {
		t.Fatal(err)
	}
	assertJournalValue(t, journal, "SELECT outcome FROM payment_anomalies", "reviewed_conflict")
	assertJournalValue(t, journal, "SELECT count(*) FROM conflict_reviews", 1)
	// The gateway conservatively retains a failed heartbeat over a healthy one in the same second.
	time.Sleep(time.Until(time.Unix(health.ReportedAt+1, 0)))
	checkBridgeCycle(t, bridge, true)
	health, err = st.IntegrationHealth(ctx)
	if err != nil || !health.Healthy || health.Conflicts != 0 {
		t.Fatal(health, err)
	}
	paid, err := st.GetByTradeNo(ctx, order.TradeNo)
	if err != nil || paid.Status != model.Paid || callbacks.Load() != 1 {
		t.Fatal(paid, callbacks.Load(), err)
	}
	var stored model.Transaction
	if err = st.DB().First(&stored, "provider=? AND event_id=?", funds.Provider, funds.EventID).Error; err != nil || stored.OrderID == nil || *stored.OrderID != order.ID {
		t.Fatal("original unique claim changed", stored, err)
	}
	w := getRequest(engine, "/pay/"+order.TradeNo)
	env, result := decodeBootstrapData[CashierData](t, w.Body.String())
	if w.Code != http.StatusOK || env.Page != "result" || !result.CancellationReview || !result.RefundRecorded {
		t.Fatalf("expected refund_recorded on public result page: page=%s data=%+v", env.Page, result)
	}
}
