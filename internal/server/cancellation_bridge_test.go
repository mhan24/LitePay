package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"litepay/internal/cancelsync"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/store"
)

// Use the shipped Go bridge, a real journal and a local Gin gateway.
func TestCancellationBridgeAgainstGateway(t *testing.T) {
	ctx := context.Background()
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
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	var sent atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/order/cancel-transaction" {
			sent.Add(1)
		}
		engine.ServeHTTP(w, r)
	}))
	defer gateway.Close()
	var payments []model.Transaction
	for _, no := range []string{"bridge-cancel", "bridge-paid"} {
		_, err = st.Create(ctx, model.Order{TradeNo: no, OutTradeNo: no, OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		o, e := st.Select(ctx, no, "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
		if e != nil {
			t.Fatal(e)
		}
		payments = append(payments, model.Transaction{Provider: "binance", EventID: no, Receiver: "receiver", Currency: "USDT", Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed})
	}
	if _, err = st.Process(ctx, payments[1], ""); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	merchant := filepath.Join(root, "merchant.db")
	seedCanceledMerchant(t, merchant, gateway.URL, mgr.Get().BEpusdt.APIToken, [][2]string{
		{"bridge-cancel", "bridge-cancel"}, {"bridge-paid", "bridge-paid"},
	})
	runner, journal := openTestBridge(t, merchant, filepath.Join(root, "journal.db"), gateway)
	checkBridgeCycle(t, runner, false)
	assertJournalValue(t, journal, "SELECT outcome FROM cancellations WHERE trade_id='bridge-cancel'", "closed")
	assertJournalValue(t, journal, "SELECT outcome FROM cancellations WHERE trade_id='bridge-paid'", "paid_conflict")
	requests := sent.Load()
	checkBridgeCycle(t, runner, false)
	if sent.Load() != requests {
		t.Fatal("bridge resent a completed cancellation")
	}
	if result, e := st.Process(ctx, payments[0], ""); e != nil || result != "order_closed" {
		t.Fatal(result, e)
	}
	health, e := st.IntegrationHealth(ctx)
	if e != nil || health.Healthy || health.Source != "sqlite" || health.Conflicts != 1 {
		t.Fatal(health, e)
	}
	canceled, _ := st.GetByTradeNo(ctx, "bridge-cancel")
	if canceled.Status != model.Canceled {
		t.Fatal(canceled.Status)
	}
	var count int64
	st.DB().Model(&model.Callback{}).Where("order_id = ?", canceled.ID).Count(&count)
	if count != 0 {
		t.Fatal("canceled order got callback")
	}

	if err = st.RecordCancellationRefund(ctx, "bridge-paid", "binance", "bridge-paid", "operator", "actual-refund-proof", "verified merchant cancellation and completed external refund"); err != nil {
		t.Fatal(err)
	}
	if err := runner.ReviewConflict(ctx, "bridge-paid", "Actual external refund recorded and independently checked"); err != nil {
		t.Fatal(err)
	}
	assertJournalValue(t, journal, "SELECT outcome FROM cancellations WHERE trade_id='bridge-paid'", "reviewed_conflict")
	checkBridgeCycle(t, runner, true)
	var cb model.Callback
	if err = st.DB().First(&cb, "order_id=(SELECT id FROM orders WHERE trade_no=?)", "bridge-paid").Error; err != nil || cb.State != "canceled_refunded" {
		t.Fatal(cb, err)
	}
}

// The fixture mirrors the columns the RN process reads from Dujiao.
func seedCanceledMerchant(t *testing.T, path, gateway, token string, refs [][2]string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range []string{
		"CREATE TABLE orders(id INTEGER PRIMARY KEY,status,paid_at,canceled_at,deleted_at)",
		"CREATE TABLE payments(id INTEGER PRIMARY KEY,order_id,channel_id,provider_type,status,paid_at,deleted_at,provider_ref,gateway_order_no,pay_url,exception_code,updated_at)",
		"CREATE TABLE payment_channels(id INTEGER PRIMARY KEY,provider_type,config_json)",
	} {
		if _, err = db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	channel, err := json.Marshal(map[string]string{"gateway_url": gateway, "auth_token": token})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO payment_channels VALUES(1,'bepusdt',?)", string(channel)); err != nil {
		t.Fatal(err)
	}
	for i, ref := range refs {
		id := i + 1
		if _, err = db.Exec("INSERT INTO orders VALUES(?,'canceled',NULL,'2026-11-10',NULL)", id); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("INSERT INTO payments(id,order_id,channel_id,provider_type,status,provider_ref,gateway_order_no,pay_url) VALUES(?,?,1,'bepusdt','expired',?,?,?)", id, id, ref[0], ref[1], gateway+"/pay/"+ref[0]); err != nil {
			t.Fatal(err)
		}
	}
}

func openTestBridge(t *testing.T, commerce, journal string, gateway *httptest.Server) (*cancelsync.Runner, *sql.DB) {
	t.Helper()
	ctx := t.Context()
	source, err := cancelsync.OpenSource(ctx, commerce)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { source.Close() })
	state, err := cancelsync.OpenJournal(ctx, journal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	return cancelsync.NewRunner(source, state, gateway.URL, gateway.Client()), state
}

func checkBridgeCycle(t *testing.T, runner *cancelsync.Runner, wantHealthy bool) {
	t.Helper()
	healthy, err := runner.Cycle(t.Context(), true)
	if err != nil || healthy != wantHealthy {
		t.Fatalf("bridge cycle healthy=%v (want %v), error=%v", healthy, wantHealthy, err)
	}
}

func assertJournalValue[T comparable](t *testing.T, db *sql.DB, query string, want T) {
	t.Helper()
	var got T
	if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
		t.Fatalf("journal %q: got %v, want %v, error=%v", query, got, want, err)
	}
}
