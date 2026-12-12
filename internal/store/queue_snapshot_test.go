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
