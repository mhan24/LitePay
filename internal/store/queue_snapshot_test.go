package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
)

func TestPendingCallbackCountFollowsAutomaticQueue(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	o := readyOrder(t, s, "callback-count")
	if result, err := s.Process(ctx, evidence(o, "count"), ""); err != nil || result != "paid" {
		t.Fatal(result, err)
	}
	check := func(want int64) {
		t.Helper()
		q, err := s.QueueStats(ctx)
		if err != nil || q.CallbackWaiting != want {
			t.Fatalf("automatic queue: %+v %v", q, err)
		}
		n, err := s.PendingCallbackCount(ctx)
		if err != nil || n != q.CallbackWaiting {
			t.Errorf("integration shows %d pending callbacks, dashboard shows %d: %v", n, q.CallbackWaiting, err)
		}
	}
	check(1)
	task, _, err := s.ReserveCallback(ctx, 1, 10)
	if err != nil || task == nil {
		t.Fatal(task, err)
	}
	check(1)
	if err := s.FinishCallback(ctx, *task, 500, false, "failure", 0); err != nil {
		t.Fatal(err)
	}
	check(0)
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("expected a paid cancellation conflict")
	}
	check(0)
}

func TestQueueSnapshotTimeBoundaries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testStore(t)
		ctx := t.Context()
		paid := readyOrder(t, s, "paid")
		if result, err := s.Process(ctx, evidence(paid, "payment"), ""); err != nil || result != "paid" {
			t.Fatal(result, err)
		}
		task, _, err := s.ReserveCallback(ctx, 5, 10)
		if err != nil {
			t.Fatal(err)
		}
		ready := readyOrder(t, s, "ready")
		settle := ready.ExpiresAt.Add(LateVisibilityWindow)
		check := func(inFlight, final int64) {
			t.Helper()
			q, err := s.QueueStats(ctx)
			if err != nil || q.CallbackInFlight != inFlight || q.FinalReviewWaiting != final ||
				q.OldestCallbackSeconds != int64(time.Since(*paid.SelectedAt)/time.Second) {
				t.Fatalf("queues at %v: %+v, %v", time.Now(), q, err)
			}
			d, err := s.DashboardSnapshot(ctx)
			if err != nil || d.Queues != q {
				t.Fatalf("dashboard %+v, queues %+v: %v", d, q, err)
			}
		}
		check(1, 0)
		time.Sleep(time.Until(task.LeaseUntil) - time.Nanosecond)
		check(1, 0)
		time.Sleep(time.Nanosecond)
		check(0, 0)
		time.Sleep(time.Until(settle) - time.Nanosecond)
		check(0, 0)
		time.Sleep(time.Nanosecond)
		check(0, 1)
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := s.QueueStats(canceled); !errors.Is(err, context.Canceled) {
			t.Fatal("cached queues ignored cancellation", err)
		}
	})
}

func TestFinalReviewQueueCountsEachOrderOnceAcrossAttempts(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "multi-attempt-final")
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	expires := base.Add(30 * time.Minute)
	settle := base.Add(time.Hour)
	if err := s.DB().Model(&model.Order{}).Where("id=?", o.ID).Updates(map[string]any{
		"created_at": base.Add(-time.Minute), "selected_at": base, "expires_at": expires, "next_expiry_check_at": settle,
	}).Error; err != nil {
		t.Fatal(err)
	}
	var first model.PaymentAttempt
	if err := s.DB().First(&first, "order_id=?", o.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&first).Updates(map[string]any{
		"selected_at": base, "expires_at": expires, "settle_until": settle,
	}).Error; err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID = 0
	second.SelectedAt = base.Add(5 * time.Minute)
	second.ExpiresAt = expires
	second.SettleUntil = settle.Add(10 * time.Minute)
	if err := s.DB().Create(&second).Error; err != nil {
		t.Fatal(err)
	}
	stats, err := s.QueueStats(ctx)
	if err != nil || stats.FinalReviewWaiting != 1 {
		t.Fatalf("one order with two unproved attempts counted as %d: %v", stats.FinalReviewWaiting, err)
	}
	if stats.OldestFinalWindowSeconds < 10799 {
		t.Fatalf("oldest waiting window did not use the earliest attempt: %+v", stats)
	}
}

func TestReviewQueueLimitAndOrderIsolation(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "one")
	other := readyOrder(t, s, "other")
	for i := 11; i >= 0; i-- {
		r := model.CancellationReview{OrderID: o.ID, Provider: o.Provider, EventID: fmt.Sprintf("ev-%02d", i)}
		if err := s.DB().Create(&r).Error; err != nil {
			t.Fatal(err)
		}
	}
	d, err := s.DashboardSnapshot(ctx)
	if err != nil || d.Queues.CancellationReviewWaiting != 12 || len(d.CancellationReviewQueue) != 10 || d.CancellationReviewQueue[9].EventID != "ev-09" {
		t.Fatal(d, err)
	}
	d.CancellationReviewQueue[0].EventID = "changed"
	d, err = s.DashboardSnapshot(ctx)
	if err != nil || d.CancellationReviewQueue[0].EventID != "ev-00" {
		t.Fatal("caller changed cached queue", d, err)
	}
	for _, tc := range []struct {
		id   uint
		want int64
	}{{o.ID, 12}, {other.ID, 0}} {
		summary, err := s.CancellationReviewSummary(ctx, tc.id)
		if err != nil || summary.Total != tc.want || summary.Pending != tc.want || summary.Generation == "" {
			t.Fatal(summary, err)
		}
	}
	if _, err := s.CancellationReviewSummary(ctx, other.ID+1); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("missing order returned an empty summary", err)
	}
	if err := s.DB().Exec("DELETE FROM cancellation_reviews").Error; err != nil {
		t.Fatal(err)
	}
	if q, err := s.QueueStats(ctx); err != nil || q.CancellationReviewWaiting != 0 {
		t.Fatal("write did not invalidate queue", q, err)
	}
}

func TestReviewLookupSeeksByOrder(t *testing.T) {
	s := testStore(t)
	for _, tc := range []struct {
		sql  string
		args []any
	}{
		{reviewByIDSQL, []any{1}},
		{reviewByReferenceSQL, []any{"trade", "out"}},
	} {
		var plan []struct{ Detail string }
		if err := s.DB().Raw("EXPLAIN QUERY PLAN "+tc.sql, tc.args...).Scan(&plan).Error; err != nil {
			t.Fatal(err)
		}
		found := false
		for _, step := range plan {
			if strings.HasPrefix(step.Detail, "SEARCH r ") && strings.Contains(step.Detail, "order_id=?") {
				found = true
			}
			if strings.HasPrefix(step.Detail, "SCAN confirmation_tasks") || strings.HasPrefix(step.Detail, "SCAN dispute_candidates") || strings.HasPrefix(step.Detail, "SCAN q") {
				t.Fatalf("single-order lookup scans unrelated events: %s", step.Detail)
			}
		}
		if !found {
			t.Fatalf("refund lookup must only check this order's reviews: %v", plan)
		}
	}
}

func TestUnclaimedReceiptLookupUsesPaymentDetails(t *testing.T) {
	s := testStore(t)
	for _, analyze := range []bool{false, true} {
		if analyze {
			if err := s.DB().Exec("ANALYZE").Error; err != nil {
				t.Fatal(err)
			}
		}
		var plan []struct{ Detail string }
		if err := s.DB().Raw("EXPLAIN QUERY PLAN "+unclaimedReceiptsSQL, 1).Scan(&plan).Error; err != nil {
			t.Fatal(err)
		}
		var attempts, receipts bool
		for _, step := range plan {
			attempts = attempts || strings.HasPrefix(step.Detail, "SEARCH a ") && strings.Contains(step.Detail, "order_id=?")
			receipts = receipts || strings.HasPrefix(step.Detail, "SEARCH t ") && strings.Contains(step.Detail, "provider=? AND receiver=? AND currency=? AND units=?")
		}
		if !attempts || !receipts {
			t.Fatalf("expected indexed searches for both attempts and receipts: %v", plan)
		}
	}
}

func TestQueueSnapshotRollbackAndDirectInsert(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	check := func(want int64) {
		t.Helper()
		q, err := s.QueueStats(ctx)
		if err != nil || q.CancellationReviewWaiting != want || s.WriteGen() == 0 {
			t.Fatal(q, err, s.WriteGen())
		}
	}
	o := readyOrder(t, s, "rollback")
	row := model.CancellationReview{OrderID: o.ID, Provider: o.Provider, EventID: "ev"}
	check(0)
	stop := errors.New("roll back")
	err := s.DB().Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		if s.WriteGen() != 0 {
			t.Fatal("cache active during transaction")
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	check(0)
	if err := s.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	check(1)
}

func TestScanResultWaitsForWriterBeforeCheckingClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testStore(t)
		ctx := t.Context()
		earlier := time.Now()
		done := make(chan error, 1)
		err := s.DB().Transaction(func(tx *gorm.DB) error {
			go func() { done <- s.ScanResult(ctx, "okx", earlier, nil) }()
			synctest.Wait()
			time.Sleep(time.Second)
			return tx.Create(&model.ScanCursor{Provider: "okx", ScannedUntil: time.Now()}).Error
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		c, err := s.Cursor(ctx, "okx")
		if err != nil || !c.ScannedUntil.Equal(earlier.Add(time.Second)) || c.LastSuccess.Before(c.ScannedUntil) {
			t.Fatal("waiting scan lost newer coverage", c, err)
		}
	})
}

func TestIdleCallbackPollPreservesReportsAndWakesOnTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testStore(t)
		ctx := t.Context()
		idle := func() {
			t.Helper()
			if _, err := s.QueueStats(ctx); err != nil {
				t.Fatal(err)
			}
			gen := s.WriteGen()
			if _, _, err := s.ReserveCallback(ctx, 5, 10); !errors.Is(err, gorm.ErrRecordNotFound) || s.WriteGen() != gen {
				t.Fatal("idle poll changed generation or reserved early", gen, s.WriteGen(), err)
			}
		}
		idle()
		o := readyOrder(t, s, "wake")
		if _, err := s.Process(ctx, evidence(o, "wake"), ""); err != nil {
			t.Fatal(err)
		}
		task, _, err := s.ReserveCallback(ctx, 5, 10)
		if err != nil || task.OrderID != o.ID {
			t.Fatal(task, err)
		}
		if err := s.FinishCallback(ctx, *task, 503, false, "retry", time.Minute); err != nil {
			t.Fatal(err)
		}
		idle()
		time.Sleep(time.Minute - time.Nanosecond)
		idle()
		time.Sleep(time.Nanosecond)
		if retry, _, err := s.ReserveCallback(ctx, 5, 10); err != nil || retry.Attempts != 2 {
			t.Fatal(retry, err)
		}
	})
}

func TestExpiredCanceledCallbackLeaseIsHeldWithoutIdleWrites(t *testing.T) {
	for _, limit := range []int{1, 3} {
		for _, cancelDuringLease := range []bool{true, false} {
			t.Run(fmt.Sprintf("limit=%d/during=%t", limit, cancelDuringLease), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := testStore(t)
					ctx := t.Context()
					o := readyOrder(t, s, "lost-lease")
					if _, err := s.Process(ctx, evidence(o, "paid"), ""); err != nil {
						t.Fatal(err)
					}
					task, _, err := s.ReserveCallback(ctx, limit, 10)
					if err != nil {
						t.Fatal(err)
					}
					var cb model.Callback
					check := func(state string, until time.Time) {
						t.Helper()
						if err := s.DB().First(&cb, "order_id=?", o.ID).Error; err != nil || cb.State != state ||
							!cb.LeaseUntil.Equal(until) || cb.Attempts != 1 || cb.DeliveredAt != nil {
							t.Fatalf("want %s until %v, got %+v, err=%v", state, until, cb, err)
						}
					}
					noReservation := func() {
						t.Helper()
						if _, _, err := s.ReserveCallback(ctx, limit, 10); !errors.Is(err, gorm.ErrRecordNotFound) {
							t.Fatal("held callback reserved", err)
						}
					}
					if !cancelDuringLease {
						time.Sleep(time.Until(task.LeaseUntil))
					}
					if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
						t.Fatal("paid order canceled")
					}
					if cancelDuringLease {
						noReservation()
						check("in_flight", task.LeaseUntil)
						time.Sleep(time.Until(task.LeaseUntil))
					} else {
						check("merchant_review", time.Time{})
					}
					noReservation()
					check("merchant_review", time.Time{})
					gen := s.WriteGen()
					for range 3 {
						noReservation()
					}
					if gen == 0 || s.WriteGen() != gen {
						t.Fatal("idle poll invalidated reports", gen, s.WriteGen())
					}
					if err := s.FinishCallback(ctx, *task, 200, true, "", 0); err != nil {
						t.Fatal(err)
					}
					check("merchant_review", time.Time{})
				})
			})
		}
	}
}

// Expiry may run before the next exchange observation. A definitive rejection
// or an audited refund must retire only that event's outstanding task.
func TestTerminalEvidenceClearsExpiredConfirmation(t *testing.T) {
	for _, outcome := range []string{"rejected", "refunded"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				s := testStore(t)
				o := readyOrder(t, s, outcome)
				row := evidence(o, "terminal")
				row.State = model.Unconfirmed
				other := evidence(o, "unresolved")
				other.State = model.Unconfirmed
				for _, tx := range []model.Transaction{row, other} {
					if _, err := s.Process(ctx, tx, ""); err != nil {
						t.Fatal(err)
					}
				}
				if outcome == "refunded" {
					if err := s.Cancel(ctx, o.TradeNo); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(time.Until(o.ExpiresAt.Add(LateVisibilityWindow)))
				if err := s.Expire(ctx, 0); err != nil {
					t.Fatal(err)
				}
				if snap, err := s.DashboardSnapshot(ctx); err != nil || snap.ReviewConfirmations != 2 {
					t.Fatal(snap, err)
				}
				row.State = model.Confirmed
				if outcome == "rejected" {
					row.State, row.Reason = model.Rejected, "deposit_failed"
				}
				if _, err := s.Process(ctx, row, ""); err != nil {
					t.Fatal(err)
				}
				if outcome == "refunded" {
					if err := s.RecordCancellationRefund(ctx, o.TradeNo, row.Provider, row.EventID, "operator", "proof", "verified refund"); err != nil {
						t.Fatal(err)
					}
				}
				check := func() {
					t.Helper()
					snap, err := s.DashboardSnapshot(ctx)
					if err != nil || snap.ReviewConfirmations != 1 || len(snap.ConfirmationReviews) != 1 ||
						snap.ConfirmationReviews[0].EventID != other.EventID || snap.Queues.CancellationReviewWaiting != 0 {
						t.Fatalf("review queue after %s: %+v, %v", outcome, snap, err)
					}
					detail, err := s.OrderDetail(ctx, o.TradeNo)
					if err != nil || len(detail.Transactions) != 2 || len(detail.Confirmations) != 2 || len(detail.Callbacks) != 0 {
						t.Fatalf("missing history after %s: %+v, %v", outcome, detail, err)
					}
					for _, task := range detail.Confirmations {
						if task.EventID == row.EventID && task.State != "resolved" {
							t.Fatalf("terminal confirmation: %+v", task)
						}
					}
				}
				check()
				// A database written before the fix may still contain the obsolete alert.
				if err := s.DB().Exec("UPDATE confirmation_tasks SET state='manual_review' WHERE event_id=?", row.EventID).Error; err != nil {
					t.Fatal(err)
				}
				if err := backfillConfirmationTasks(s.DB()); err != nil {
					t.Fatal(err)
				}
				check()
				if outcome == "refunded" {
					if err := s.BeginRecovery(ctx, "earlier snapshot"); err != nil {
						t.Fatal(err)
					}
					if err := s.DB().Exec("UPDATE confirmation_tasks SET state='manual_review' WHERE event_id=?", row.EventID).Error; err != nil {
						t.Fatal(err)
					}
					if err := backfillConfirmationTasks(s.DB()); err != nil {
						t.Fatal(err)
					}
					if snap, err := s.DashboardSnapshot(ctx); err != nil || snap.ReviewConfirmations != 2 || snap.Queues.CancellationReviewWaiting != 1 {
						t.Fatal("stale refund suppressed review", snap, err)
					}
				}
			})
		})
	}
}
