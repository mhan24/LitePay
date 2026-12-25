package worker

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/store"
)

type recoveryDuringIncrementalSource struct {
	uid   string
	once  bool
	enter func()
	rows  []model.Transaction
}

func (s *recoveryDuringIncrementalSource) AccountUID(context.Context) (string, error) {
	return s.uid, nil
}

func (s *recoveryDuringIncrementalSource) History(_ context.Context, from, to time.Time) ([]model.Transaction, error) {
	if !s.once {
		s.once = true
		s.enter()
		return nil, nil
	}
	var rows []model.Transaction
	for _, row := range s.rows {
		if !row.OccurredAt.Before(from) && !row.OccurredAt.After(to) {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func TestIncrementalScanDoesNotStartOrdinaryHistoryAfterRecoveryBegins(t *testing.T) {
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
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	recovery, err := st.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	health := model.IntegrationHealth{
		Name: "dujiao_cancel_sync", Generation: recovery.Generation, Source: "sqlite",
		Healthy: true, ReportedAt: time.Now().Unix(),
	}
	if err = st.AcknowledgeRecovery(ctx, recovery.Generation, true, health); err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create(ctx, model.Order{
		TradeNo: "recovery-history", OutTradeNo: "recovery-history",
		OriginUnits: 10_000_000, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "recovery-history", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	selected := time.Now().Add(-4 * time.Hour)
	job := model.HistoricalScan{
		Provider: "binance", Receiver: "receiver", From: selected, To: selected.Add(time.Minute),
		Cursor: selected, State: "pending", UpdatedAt: selected, Operator: "operator",
	}
	if err = st.DB().Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	source := &recoveryDuringIncrementalSource{
		uid: "receiver",
		enter: func() {
			if err := st.BeginRecovery(ctx, "restore began during incremental scan"); err != nil {
				t.Error(err)
			}
		},
		rows: []model.Transaction{{
			Provider: "binance", EventID: "recovery-window-deposit", Reference: "recovery-window-deposit",
			Receiver: "receiver", Currency: "USDT", Units: o.PayUnits,
			OccurredAt: selected.Add(time.Second), State: model.Confirmed,
		}},
	}
	// Prime a successful cursor so ScanDue is false and the initial credential
	// check does not consume the source's recovery-triggering call.
	if err = st.ScanResult(ctx, "binance", time.Now().Add(-time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	p := NewPoller(mgr, st)
	p.UseTestSource("binance", source)
	if err = p.Scan(ctx, "binance"); err != nil {
		t.Fatal(err)
	}
	fresh, err := st.GetByTradeNo(ctx, o.TradeNo)
	if err != nil || fresh.Status != model.Ready {
		t.Fatalf("ordinary historical scan paid during recovery: %+v, %v", fresh, err)
	}
	var counts struct{ Transactions, Callbacks, Pending int64 }
	if err = st.DB().Raw(`SELECT
		(SELECT count(*) FROM transactions WHERE event_id='recovery-window-deposit'),
		(SELECT count(*) FROM callbacks WHERE order_id=?),
		(SELECT count(*) FROM historical_scans WHERE state='pending') AS pending`, o.ID).
		Scan(&counts).Error; err != nil {
		t.Fatal(err)
	}
	if counts.Transactions != 0 || counts.Callbacks != 0 || counts.Pending != 1 {
		t.Fatalf("ordinary history ran while recovery was pending: %+v", counts)
	}
}

func TestPausedDeliveryStillReapsExpiredCancellationLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		st, err := store.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		cfg := config.Default()
		cfg.Server.Production, cfg.Server.CancelSyncRequired = false, true
		mgr := settings.New(cfg, st)
		if err := mgr.Load(ctx); err != nil {
			t.Fatal(err)
		}
		p := NewPoller(mgr, st)
		for _, id := range []string{"held", "unheld"} {
			if _, err := st.Create(ctx, model.Order{TradeNo: id, OutTradeNo: id, OriginUnits: 1_000_000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			o, err := st.Select(ctx, id, "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
			if err != nil {
				t.Fatal(err)
			}
			row := model.Transaction{Provider: o.Provider, Receiver: o.Receiver, Currency: o.Currency,
				Units: o.PayUnits, EventID: id, State: model.Confirmed, OccurredAt: time.Now()}
			if _, err := st.Process(ctx, row, ""); err != nil {
				t.Fatal(err)
			}
			if _, _, err := st.ReserveCallback(ctx, 1, 10); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := st.CancelReference(ctx, "held", "held"); err == nil {
			t.Fatal("paid order canceled")
		}
		if err := st.BeginRecovery(ctx, "restore"); err != nil {
			t.Fatal(err)
		}
		// The notifier cannot reserve anything during recovery. Only the
		// canceled lease may be moved to review by the maintenance tick.
		time.Sleep(time.Minute)
		if err := p.expireOnceSafe(ctx); err != nil {
			t.Fatal(err)
		}
		for id, want := range map[string]string{"held": "merchant_review", "unheld": "in_flight"} {
			detail, err := st.OrderDetail(ctx, id)
			if err != nil || len(detail.Callbacks) != 1 || detail.Callbacks[0].State != want {
				t.Fatalf("%s: want %s, got %+v, %v", id, want, detail, err)
			}
		}
	})
}

func TestRuntimeCancellationOutageCollectsDepositsWithoutDelivery(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var delivered atomic.Int64
	merchant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { delivered.Add(1); fmt.Fprint(w, "success") }))
	defer merchant.Close()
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
	r, _ := st.Recovery(ctx)
	health := model.IntegrationHealth{Name: "dujiao_cancel_sync", Generation: r.Generation, Source: "sqlite", Healthy: true, ReportedAt: time.Now().Unix()}
	if err = st.AcknowledgeRecovery(ctx, r.Generation, true, health); err != nil {
		t.Fatal(err)
	}
	_, err = st.Create(ctx, model.Order{TradeNo: "runtime-deposit", OutTradeNo: "runtime-deposit", OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Hour), NotifyURL: merchant.URL})
	if err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "runtime-deposit", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	// The generation is already acknowledged when the bridge disappears.
	if err = st.DB().Model(&model.IntegrationHealth{}).Where("name=?", health.Name).Update("received_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	event := model.Transaction{Provider: "binance", EventID: "outage-deposit", Reference: "outage-deposit", Receiver: "receiver", Currency: "USDT", Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}
	p := NewPoller(mgr, st)
	p.clients["binance"] = &connection{config: *mgr.Get(), source: &fixture{rows: []model.Transaction{event}}}
	if err = p.Scan(ctx, "binance"); err != nil {
		t.Fatal(err)
	}
	var evidence model.Transaction
	if err = st.DB().First(&evidence, "event_id=?", event.EventID).Error; err != nil || evidence.State != model.Confirmed || evidence.OrderID == nil || *evidence.OrderID != o.ID {
		t.Fatal(evidence, err)
	}
	cursor, err := st.Cursor(ctx, "binance")
	if err != nil || cursor.ScannedUntil.Before(event.OccurredAt) {
		t.Fatal(cursor, err)
	}
	n := NewNotifier(mgr, st)
	n.UseTestTransport()
	assertHeld := func() {
		t.Helper()
		if did, e := n.Deliver(ctx); did || e != nil {
			t.Fatal("unsafe delivery", did, e)
		}
		var cb model.Callback
		if e := st.DB().First(&cb, "order_id=?", o.ID).Error; e != nil || cb.Attempts != 0 || cb.DeliveredAt != nil {
			t.Fatal(cb, e)
		}
		if delivered.Load() != 0 {
			t.Fatal("merchant received paused callback")
		}
	}
	assertHeld()
	// A live source cannot release delivery until its reconciliation is complete.
	health.ReportedAt++
	if err = st.AcknowledgeRecovery(ctx, r.Generation, false, health); err != nil {
		t.Fatal(err)
	}
	assertHeld()
	// Conflicts also block delivery, even if a buggy signed sender claims to be healthy.
	health.ReportedAt++
	health.Conflicts = 1
	if err = st.AcknowledgeRecovery(ctx, r.Generation, true, health); err != nil {
		t.Fatal(err)
	}
	assertHeld()
	health.ReportedAt++
	health.Conflicts = 0
	if err = st.AcknowledgeRecovery(ctx, r.Generation, true, health); err != nil {
		t.Fatal(err)
	}
	// Lose health after the callback lease was taken but before its HTTP request.
	hook := "test:bridge_fails_during_signing"
	if err = st.DB().Callback().Query().After("gorm:query").Register(hook, func(db *gorm.DB) {
		if db.Statement.Table == "signing_keys" {
			if e := st.DB().Model(&model.IntegrationHealth{}).Where("name=?", health.Name).Update("healthy", false).Error; e != nil {
				t.Error(e)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	assertHeld()
	if err = st.DB().Callback().Query().Remove(hook); err != nil {
		t.Fatal(err)
	}
	health.ReportedAt++
	if err = st.AcknowledgeRecovery(ctx, r.Generation, true, health); err != nil {
		t.Fatal(err)
	}
	if did, e := n.Deliver(ctx); !did || e != nil {
		t.Fatal(did, e)
	}
	if delivered.Load() != 1 {
		t.Fatal(delivered.Load())
	}
	if did, e := n.Deliver(ctx); did || e != nil {
		t.Fatal("duplicate delivery", did, e)
	}
}
