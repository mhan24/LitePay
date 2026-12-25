package worker

import (
	"context"
	"errors"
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

type recoveryWhileReading struct {
	fixture
	trigger func()
}

func (s *recoveryWhileReading) History(ctx context.Context, start, end time.Time) ([]model.Transaction, error) {
	if s.calls == 0 {
		s.trigger()
	}
	return s.fixture.History(ctx, start, end)
}

func TestRecoveryFencesInFlightCollection(t *testing.T) {
	for _, phase := range []string{"incremental", "unidentified heartbeat", "restored and acknowledged", "cancellation fallback", "history", "history split", "pending", "pending batch"} {
		t.Run(phase, func(t *testing.T) {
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
			report := func(known bool) {
				t.Helper()
				rec, err := st.Recovery(ctx)
				if err != nil {
					t.Fatal(err)
				}
				h := model.IntegrationHealth{Name: "dujiao_cancel_sync", Source: "sqlite", Healthy: known, ReportedAt: time.Now().Unix()}
				if known {
					h.Generation = rec.Generation
				}
				if err := st.AcknowledgeRecovery(ctx, h.Generation, known, h); err != nil {
					t.Fatal(err)
				}
			}
			report(true)
			if _, err := st.Create(ctx, model.Order{TradeNo: "in-flight", OutTradeNo: "in-flight",
				OriginUnits: 10_000_000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			o, err := st.Select(ctx, "in-flight", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
			if err != nil {
				t.Fatal(err)
			}
			row := model.Transaction{Provider: o.Provider, EventID: "deposit", Reference: "deposit", Receiver: o.Receiver,
				Currency: o.Currency, Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}
			src := &recoveryWhileReading{fixture: fixture{rows: []model.Transaction{row}}, trigger: func() {
				if phase == "unidentified heartbeat" {
					report(false)
				} else if err := st.BeginRecovery(ctx, "restore during request"); err != nil {
					t.Fatal(err)
				} else if phase == "restored and acknowledged" {
					report(true)
				}
			}}
			p := NewPoller(mgr, st)
			p.UseTestSource(o.Provider, src)
			start := time.Now().Add(-time.Minute)
			if err := st.ScanResult(ctx, o.Provider, start, nil); err != nil {
				t.Fatal(err)
			}
			var canceled *model.Order
			if phase == "cancellation fallback" {
				if _, err := st.Create(ctx, model.Order{TradeNo: "late", OutTradeNo: "late",
					OriginUnits: 20_000_000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
					t.Fatal(err)
				}
				canceled, err = st.Select(ctx, "late", o.Provider, o.Currency, o.Receiver, 2, 10000, 10000, 99, 120)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.Cancel(ctx, canceled.TradeNo); err != nil {
					t.Fatal(err)
				}
				late := row
				late.EventID, late.Reference, late.OccurredAt, late.Units = "late", "late", time.Now(), canceled.PayUnits
				src.rows = append(src.rows, late)
				if err := st.RequestHistoricalScan(ctx, canceled.TradeNo, "ops", "reconcile"); err != nil {
					t.Fatal(err)
				}
			}
			switch phase {
			case "history", "history split":
				from := row.OccurredAt.Add(-time.Second)
				if phase == "history split" {
					from = row.OccurredAt.Add(-time.Millisecond)
				}
				job := model.HistoricalScan{Provider: o.Provider, Receiver: o.Receiver, From: from,
					Cursor: from, To: row.OccurredAt, State: "pending", Automatic: true, Priority: 2}
				if err := st.DB().Create(&job).Error; err != nil {
					t.Fatal(err)
				}
				if err := p.scanHistorical(ctx, mgr.Get(), o.Provider); !errors.Is(err, store.ErrScanPaused) {
					t.Fatal("unfenced history", err)
				}
				var saved model.HistoricalScan
				var proofs int64
				if err := st.DB().First(&saved, job.ID).Error; err != nil || saved.State != "pending" || saved.Pages != 0 || !saved.Cursor.Equal(job.Cursor) {
					t.Fatal("invalid history checkpoint", saved, err)
				}
				if err := st.DB().Model(&model.HistoryCoverage{}).Count(&proofs).Error; err != nil || proofs != 0 {
					t.Fatal("recorded coverage during recovery", proofs, err)
				}
			case "pending", "pending batch":
				pending := row
				pending.State = model.Unconfirmed
				if _, err := st.Process(ctx, pending, ""); err != nil {
					t.Fatal(err)
				}
				if phase == "pending batch" {
					pending.EventID, pending.Reference, pending.OccurredAt = "older", "older", row.OccurredAt.Add(-5*time.Hour)
					if _, err := st.Process(ctx, pending, ""); err != nil {
						t.Fatal(err)
					}
				}
				if err := p.recheckPending(ctx, mgr.Get(), o.Provider, src, time.Time{}, time.Time{}); !errors.Is(err, store.ErrScanPaused) {
					t.Fatal("unfenced pending query", err)
				}
				if p.scans[o.Provider].pendingAfter != "" {
					t.Fatal("advanced the pending cursor over paused work")
				}
			default:
				if err := p.Scan(ctx, o.Provider); err != nil {
					t.Fatal(err)
				}
			}
			if canceled != nil {
				summary, err := st.CancellationReviewSummary(ctx, canceled.ID)
				if err != nil || summary.Pending != 1 || src.calls < 2 {
					t.Fatal("the retired ordinary pass blocked a requested cancellation scan", summary, src.calls, err)
				}
			} else if src.calls != 1 {
				t.Fatal("unexpected history calls", src.calls)
			}
			fresh, err := st.GetByTradeNo(ctx, o.TradeNo)
			if err != nil || fresh.Status != model.Ready {
				t.Fatal("claimed a payment during recovery", fresh, err)
			}
			cursor, err := st.Cursor(ctx, o.Provider)
			if err != nil || !cursor.ScannedUntil.Equal(start) {
				t.Fatal("advanced incremental scan over paused work", cursor, err)
			}
			var n int64
			if err := st.DB().Model(&model.Callback{}).Count(&n).Error; err != nil || n != 0 {
				t.Fatal("created callback during recovery", n, err)
			}
		})
	}
}
