package server

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/store"
	"litepay/internal/worker"
)

type recoveryReceipts struct {
	emptyScanner
	rows  []model.Transaction
	calls int
}

func (f *recoveryReceipts) History(_ context.Context, from, to time.Time) ([]model.Transaction, error) {
	f.calls++
	var rows []model.Transaction
	for _, row := range f.rows {
		if !row.OccurredAt.Before(from) && !row.OccurredAt.After(to) {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

// The snapshot predates the deposit but the merchant already recorded a late
// success. Replaying that cancellation cannot finish until we recover the receipt.
func TestRecoveryAllowsOnlyRequestedCanceledOrderEvidence(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production, cfg.Server.CancelSyncRequired = false, true
	cfg.Binance.APIKey, cfg.Binance.APISecret, cfg.Checkout.Binance.UID = "key", "secret", "receiver"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	scanner := &recoveryReceipts{emptyScanner: emptyScanner{"receiver"}}
	poller := worker.NewPoller(mgr, st)
	poller.UseTestSource("binance", scanner)
	engine, err := New(mgr, st, poller)
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(engine)
	defer gateway.Close()
	for _, id := range []string{"restored", "unrelated"} {
		if _, err := st.Create(ctx, model.Order{TradeNo: id, OutTradeNo: id, OriginUnits: 1_000_000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		o, err := st.Select(ctx, id, "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
		if err != nil {
			t.Fatal(err)
		}
		scanner.rows = append(scanner.rows, model.Transaction{Provider: o.Provider, Receiver: o.Receiver, Currency: o.Currency,
			Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed, EventID: id})
	}
	if err := st.BeginRecovery(ctx, "restore before late payment"); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	merchant := filepath.Join(root, "merchant.db")
	seedCanceledMerchant(t, merchant, gateway.URL, mgr.Get().BEpusdt.APIToken, [][2]string{{"restored", "restored"}})
	db, err := sql.Open("sqlite", merchant)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("UPDATE payments SET status='success',paid_at=?,exception_code='closed_order_payment_succeeded',updated_at=?", time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	bridge, journal := openTestBridge(t, merchant, filepath.Join(root, "bridge.db"), gateway)
	checkBridgeCycle(t, bridge, false)
	assertJournalValue(t, journal, "SELECT outcome FROM payment_anomalies", "awaiting_funds")

	if err := st.RequestHistoricalScan(ctx, "unrelated", "operator", "ordinary scan must wait"); err != nil {
		t.Fatal(err)
	}
	if err := poller.Scan(ctx, "binance"); err != nil || scanner.calls != 0 {
		t.Fatalf("ordinary scan during recovery: calls=%d err=%v", scanner.calls, err)
	}
	if err := st.RequestHistoricalScan(ctx, "restored", "operator", "check canceled payment"); err != nil {
		t.Fatal(err)
	}
	if err := poller.Scan(ctx, "binance"); err != nil {
		t.Fatal(err)
	}
	review, err := st.CancellationReviewByReference(ctx, "restored", "restored")
	if err != nil || review.Pending != 1 || scanner.calls != 1 {
		t.Fatalf("reconciliation still waiting for funds: review=%+v calls=%d err=%v", review, scanner.calls, err)
	}
	if o, err := st.GetByTradeNo(ctx, "unrelated"); err != nil || o.Status != model.Ready {
		t.Fatalf("unrelated payment processed before replay: %+v, %v", o, err)
	}
	for query, want := range map[string]int64{
		"SELECT count(*) FROM callbacks":                              0,
		"SELECT count(*) FROM transactions":                           1,
		"SELECT count(*) FROM history_coverages":                      0,
		"SELECT count(*) FROM historical_scans WHERE state='pending'": 1,
		"SELECT count(*) FROM scan_cursors":                           0,
	} {
		var got int64
		if err := st.DB().Raw(query).Scan(&got).Error; err != nil || got != want {
			t.Fatalf("%s got %d want %d: %v", query, got, want, err)
		}
	}
	if ready, err := st.PaymentOperationsReady(ctx); err != nil || ready {
		t.Fatal("recovery hold released before refund", ready, err)
	}
	if _, err := journal.Exec("UPDATE payment_anomalies SET next_at=0"); err != nil {
		t.Fatal(err)
	}
	checkBridgeCycle(t, bridge, false)
	assertJournalValue(t, journal, "SELECT outcome FROM payment_anomalies", "paid_conflict")
	if err := st.RecordCancellationRefund(ctx, "restored", "binance", "restored", "operator", "proof", "verified actual refund"); err != nil {
		t.Fatal(err)
	}
	if err := bridge.ReviewConflict(ctx, "restored", "reconciled original receipt and refund"); err != nil {
		t.Fatal(err)
	}
	// A failed heartbeat wins ties within the same second.
	h, err := st.IntegrationHealth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(time.Unix(h.ReportedAt+1, 0)))
	checkBridgeCycle(t, bridge, true)
	if ready, err := st.PaymentOperationsReady(ctx); err != nil || !ready {
		t.Fatal("refund review did not unblock recovery", ready, err)
	}
}
