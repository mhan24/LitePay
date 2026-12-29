package store

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"litepay/internal/model"
)

func TestBeginRecoveryReportsMissingGenerationRow(t *testing.T) {
	s := testStore(t)
	if err := s.DB().Exec("DELETE FROM gateway_recoveries WHERE id=1").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.BeginRecovery(t.Context(), "restore test"); err == nil {
		t.Fatal("reported a successful rotation without a recovery record")
	}
}

func TestLegacyHeartbeatTimesGatePayment(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	r, err := s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Second).In(time.FixedZone("historic-east", 19800))
	h := model.IntegrationHealth{Name: "dujiao_cancel_sync", Generation: r.Generation, ReportedAt: at.Unix(), Healthy: true}
	if err := s.AcknowledgeRecovery(ctx, r.Generation, true, h); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE gateway_recoveries SET created_at=? WHERE id=1", at.String()).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE integration_healths SET received_at=?,last_success_at=? WHERE name=?", at.String(), at.String(), h.Name).Error; err != nil {
		t.Fatal(err)
	}
	if ready, err := s.PaymentOperationsReady(ctx); err != nil || !ready {
		t.Errorf("fresh heartbeat: %v, %v", ready, err)
	}
	if err := s.DB().Exec("UPDATE integration_healths SET last_success_at=? WHERE name=?", at.Add(-time.Minute).String(), h.Name).Error; err != nil {
		t.Fatal(err)
	}
	if ready, err := s.PaymentOperationsReady(ctx); err != nil || ready {
		t.Errorf("stale heartbeat: %v, %v", ready, err)
	}
	h.ReportedAt++
	if err := s.AcknowledgeRecovery(ctx, r.Generation, true, h); err != nil {
		t.Fatal("renew heartbeat", err)
	}
	if ready, err := s.PaymentOperationsReady(ctx); err != nil || !ready {
		t.Fatalf("renewed heartbeat: %v, %v", ready, err)
	}
}

func TestRecoveryGenerationStableOnRestartAndRotatesOnRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recovery.db")
	ctx := context.Background()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := s.Recovery(ctx)
	if first.Acknowledged {
		t.Fatal(first)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	second, _ := s.Recovery(ctx)
	if first.Generation != second.Generation {
		t.Fatal("restart forced full replay")
	}
	if err = s.BeginRecovery(ctx, "restore test"); err != nil {
		t.Fatal(err)
	}
	restored, _ := s.Recovery(ctx)
	if restored.Generation == first.Generation || restored.Acknowledged {
		t.Fatal(restored)
	}
	old := model.IntegrationHealth{Name: "dujiao_cancel_sync", Generation: first.Generation, Healthy: true, ReportedAt: time.Now().Unix()}
	if err = s.AcknowledgeRecovery(ctx, first.Generation, true, old); err == nil {
		t.Fatal("old heartbeat acknowledged recovered DB")
	}
	// A restored snapshot may contain an old generation whose clock ran ahead.
	if err := s.DB().Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	fresh := old
	fresh.Generation = restored.Generation
	fresh.ReportedAt--
	if err := s.AcknowledgeRecovery(ctx, fresh.Generation, true, fresh); err != nil {
		t.Fatal(err)
	}
	if ready, err := s.PaymentOperationsReady(ctx); err != nil || !ready {
		t.Fatal("old generation timestamp blocked a fresh replay", ready, err)
	}
}

func TestUnknownNegativeHeartbeatImmediatelyRevokesRecoveryAcknowledgement(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	r, err := s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	healthy := model.IntegrationHealth{Name: "dujiao_cancel_sync", Generation: r.Generation, Source: "sqlite", Healthy: true, ReportedAt: time.Now().Unix()}
	if err := s.AcknowledgeRecovery(ctx, r.Generation, true, healthy); err != nil {
		t.Fatal(err)
	}
	if ready, err := s.PaymentOperationsReady(ctx); err != nil || !ready {
		t.Fatalf("setup not ready: %v %v", ready, err)
	}
	unknown := model.IntegrationHealth{Name: "dujiao_cancel_sync", Source: "sqlite", Healthy: false, DiscoveryPending: 1, ReportedAt: healthy.ReportedAt + 1}
	if err := s.AcknowledgeRecovery(ctx, "", false, unknown); err != nil {
		t.Fatal(err)
	}
	saved, err := s.Recovery(ctx)
	if err != nil || saved.Acknowledged {
		t.Fatalf("unknown negative heartbeat did not revoke acknowledgement: %+v err=%v", saved, err)
	}
	if ready, err := s.PaymentOperationsReady(ctx); err != nil || ready {
		t.Fatalf("unknown negative heartbeat left payments ready: %v %v", ready, err)
	}
	health, err := s.IntegrationHealth(ctx)
	if err != nil || health.Healthy || health.Generation != r.Generation || health.DiscoveryPending != 1 {
		t.Fatalf("negative health was not bound to the current generation: %+v err=%v", health, err)
	}
}
func TestCancellationBeforeCreationIsDurableAndChecksBothIdentities(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "cancel-intent.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o, err := s.CancelReference(ctx, "future-gateway", "future-merchant")
	if err != nil || o.Status != model.Canceled {
		t.Fatal(o, err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.CancelReference(ctx, "future-gateway", "future-merchant"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.CancellationIntent{}).Where("out_trade_no = ?", "future-merchant").Update("created_at", time.Now().Add(-31*24*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Expire(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Create(ctx, model.Order{TradeNo: "new-generated", OutTradeNo: "future-merchant", OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Hour)}); err == nil {
		t.Fatal("late create bypassed cancellation")
	}
	if _, err = s.CancelReference(ctx, "different-gateway", "future-merchant"); err == nil {
		t.Fatal("mismatched IDs accepted")
	}
	real := readyOrder(t, s, "real-order")
	if _, err = s.CancelReference(ctx, "fake", real.OutTradeNo); err == nil {
		t.Fatal("real order overwritten by intent")
	}
	var count int64
	s.DB().Model(&model.CancellationIntent{}).Count(&count)
	if count != 1 {
		t.Fatal(count)
	}
}

func TestSignedCancellationMakesExpiredOrderIneligibleForManualRecovery(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "expired-cancel")
	s.DB().Model(o).Update("status", model.Expired)
	canceled, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo)
	if err != nil || canceled.Status != model.Canceled {
		t.Fatal(canceled, err)
	}
	event := evidence(o, "canceled-expired-event")
	if result, err := s.Process(ctx, event, ""); err != nil || result != "order_closed" {
		t.Fatal(result, err)
	}
	if err = s.ReconcilePayment(ctx, o.TradeNo, event.Provider, event.EventID, "operator", "test merchant approval"); err == nil {
		t.Fatal("explicit merchant cancellation was reopened")
	}
}

func TestPaymentOperationsRequireFreshCompleteCurrentGenerationHealth(t *testing.T) {
	for _, failure := range []string{"source", "pending", "retry", "missing", "conflict", "discovery", "heartbeat", "last_success", "future_heartbeat", "future_last_success", "generation", "incomplete", "unknown_pending", "unknown_failures", "unknown_conflicts"} {
		t.Run(failure, func(t *testing.T) {
			s := testStore(t)
			ctx := context.Background()
			h := acknowledgeHeartbeat(t, s)
			if ready, e := s.PaymentOperationsReady(ctx); e != nil || !ready {
				t.Fatal(ready, e)
			}
			h.ReportedAt++
			complete := true
			switch failure {
			case "source":
				h.Healthy = false
			case "pending":
				h.Pending = 1
			case "retry":
				h.Failures = 1
			case "missing":
				h.Missing = 1
			case "conflict":
				h.Conflicts = 1
			case "discovery":
				h.DiscoveryPending = 1
			case "incomplete":
				complete = false
			}
			if err := s.AcknowledgeRecovery(ctx, h.Generation, complete, h); err != nil {
				t.Fatal(err)
			}
			var update map[string]any
			switch failure {
			case "heartbeat":
				update = map[string]any{"received_at": time.Now().Add(-46 * time.Second)}
			case "last_success":
				update = map[string]any{"last_success_at": time.Now().Add(-61 * time.Second)}
			case "future_heartbeat":
				update = map[string]any{"received_at": time.Now().Add(time.Hour)}
			case "future_last_success":
				update = map[string]any{"last_success_at": time.Now().Add(time.Hour)}
			case "generation":
				update = map[string]any{"generation": "different"}
			case "unknown_pending":
				update = map[string]any{"pending": nil}
			case "unknown_failures":
				update = map[string]any{"failures": nil}
			case "unknown_conflicts":
				update = map[string]any{"conflicts": nil}
			}
			if update != nil {
				if e := s.DB().Model(&model.IntegrationHealth{}).Where("name=?", h.Name).Updates(update).Error; e != nil {
					t.Fatal(e)
				}
			}
			if ready, e := s.PaymentOperationsReady(ctx); e != nil || ready {
				t.Fatal("unsafe payment operations", ready, e)
			}
			if ready, e := s.RecoveryReady(ctx); e != nil || !ready {
				t.Fatal("runtime health stopped evidence collection", ready, e)
			}
		})
	}
}

func TestReplayedReportCannotAcknowledgeRecovery(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	r, _ := s.Recovery(ctx)
	h := model.IntegrationHealth{Name: "dujiao_cancel_sync", Generation: r.Generation, Healthy: true, ReportedAt: time.Now().Unix()}
	if err := s.AcknowledgeRecovery(ctx, r.Generation, false, h); err != nil {
		t.Fatal(err)
	}
	if err := s.AcknowledgeRecovery(ctx, r.Generation, true, h); err != nil {
		t.Fatal(err)
	}
	if ready, e := s.RecoveryReady(ctx); e != nil || ready {
		t.Fatal("replayed flag acknowledged recovery", ready, e)
	}
}

func TestSameSecondCancellationConflictPausesDelivery(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	r, err := s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h := model.IntegrationHealth{Name: "dujiao_cancel_sync", Generation: r.Generation, Healthy: true, ReportedAt: time.Now().Unix()}
	report := func(wantReady bool) {
		t.Helper()
		if err := s.AcknowledgeRecovery(ctx, r.Generation, true, h); err != nil {
			t.Fatal(err)
		}
		if ready, err := s.PaymentOperationsReady(ctx); err != nil || ready != wantReady {
			t.Fatalf("readiness after report %+v = %v, want %v: %v", h, ready, wantReady, err)
		}
	}
	report(true)
	h.Conflicts = 1
	report(false)
	h.Conflicts = 0
	report(false)
	h.ReportedAt++
	report(true)
}

func TestDelayedHeartbeatPreservesSourceSuccessTime(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	r, err := s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-50 * time.Second).Unix()
	h := model.IntegrationHealth{Name: "dujiao_cancel_sync", Generation: r.Generation, Healthy: true, ReportedAt: stamp}
	if err := s.AcknowledgeRecovery(ctx, r.Generation, true, h); err != nil {
		t.Fatal(err)
	}
	saved, err := s.IntegrationHealth(ctx)
	if err != nil || saved.LastSuccessAt.Unix() != stamp || !saved.ReceivedAt.After(saved.LastSuccessAt) {
		t.Fatalf("delayed heartbeat success %v, received %v: %v", saved.LastSuccessAt, saved.ReceivedAt, err)
	}
}

func TestUnsentCallbackReleasePreservesBudgetAndFencesOldLease(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "held-callback")
	if _, err := s.Process(ctx, evidence(o, "held-event"), ""); err != nil {
		t.Fatal(err)
	}
	first, _, err := s.ReserveCallback(ctx, 5, 15)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ReleaseCallbackAt(ctx, *first, time.Now()); err != nil {
		t.Fatal(err)
	}
	second, _, err := s.ReserveCallback(ctx, 5, 15)
	if err != nil {
		t.Fatal(err)
	}
	if second.Attempts != 1 {
		t.Fatal("pause consumed retry budget", second)
	}
	if err = s.ReleaseCallbackAt(ctx, *first, time.Now()); err != nil {
		t.Fatal(err)
	}
	var stored model.Callback
	if err = s.DB().First(&stored, "order_id=?", o.ID).Error; err != nil || stored.State != "in_flight" || !stored.LeaseUntil.Equal(second.LeaseUntil) {
		t.Fatal("old worker released new lease", stored, err)
	}
	if err = s.FinishCallback(ctx, *first, 200, true, "", 0); err != nil {
		t.Fatal(err)
	}
	if err = s.DB().First(&stored, "order_id=?", o.ID).Error; err != nil || stored.DeliveredAt != nil {
		t.Fatal("old worker completed new lease", stored, err)
	}
	if err = s.InterruptCallback(ctx, *first, 0); err != nil {
		t.Fatal(err)
	}
	if err = s.DB().Exec("CREATE TRIGGER fail_log BEFORE INSERT ON notify_logs BEGIN SELECT RAISE(ABORT, 'log failed'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err = s.InterruptCallback(ctx, *second, 200); err == nil {
		t.Fatal("interrupted delivery released without saving its log")
	}
	if err = s.DB().Exec("DROP TRIGGER fail_log").Error; err != nil {
		t.Fatal(err)
	}
	if err = s.InterruptCallback(ctx, *second, 200); err != nil {
		t.Fatal(err)
	}
	var logs []model.NotifyLog
	if err = s.DB().Where("order_id=?", o.ID).Find(&logs).Error; err != nil || len(logs) != 1 ||
		logs[0].StatusCode != 200 || logs[0].Success || logs[0].Error != "callback_interrupted" {
		t.Fatal("stale lease or failed transaction affected interruption logs", logs, err)
	}
	third, _, err := s.ReserveCallback(ctx, 1, 15)
	if err != nil || third.Attempts != 1 || third.AttemptLimit != 5 {
		t.Fatal("interrupted delivery changed the reserved batch", third, err)
	}
}

func TestUnknownHeartbeatRevokesRecoveryAfterSameSecondFailure(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	r, err := s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h := model.IntegrationHealth{Name: "dujiao_cancel_sync", Generation: r.Generation, Healthy: true, ReportedAt: time.Now().Unix() - 1}
	if err := s.AcknowledgeRecovery(ctx, r.Generation, true, h); err != nil {
		t.Fatal(err)
	}
	h.ReportedAt++
	h.Healthy, h.Conflicts = false, 2
	if err := s.AcknowledgeRecovery(ctx, r.Generation, false, h); err != nil {
		t.Fatal(err)
	}
	h.Generation, h.Conflicts = "", 0
	if err := s.AcknowledgeRecovery(ctx, "", false, h); err != nil {
		t.Fatal(err)
	}
	if ready, err := s.RecoveryReady(ctx); err != nil || ready {
		t.Errorf("unknown state did not revoke recovery: %v %v", ready, err)
	}
	if previous, err := s.IntegrationHealth(ctx); err != nil || previous.Conflicts != 2 {
		t.Errorf("lost same-second conflicts: %+v err=%v", previous, err)
	}
}

func TestPaymentHeartbeatExpiresWithoutWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testStore(t)
		ctx := t.Context()
		acknowledgeHeartbeat(t, s)
		check := func(want bool) {
			t.Helper()
			if ready, err := s.PaymentOperationsReady(ctx); err != nil || ready != want {
				t.Fatalf("ready=%v, want %v, err=%v", ready, want, err)
			}
		}
		check(true)
		time.Sleep(45 * time.Second)
		check(true)
		time.Sleep(time.Nanosecond)
		check(false)
	})
}

func acknowledgeHeartbeat(t testing.TB, s *Store) model.IntegrationHealth {
	t.Helper()
	ctx := t.Context()
	r, err := s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h := model.IntegrationHealth{Name: "dujiao_cancel_sync", Generation: r.Generation, Healthy: true, ReportedAt: time.Now().Unix()}
	if err := s.AcknowledgeRecovery(ctx, r.Generation, true, h); err != nil {
		t.Fatal(err)
	}
	return h
}

func BenchmarkPaymentOperationsReady(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "health.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	ctx := b.Context()
	acknowledgeHeartbeat(b, s)
	for b.Loop() {
		if ready, err := s.PaymentOperationsReady(ctx); err != nil || !ready {
			b.Fatal(ready, err)
		}
	}
}
