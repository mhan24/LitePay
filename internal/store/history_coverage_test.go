package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
)

func TestSharedCoverageSkipsOverlapWithoutRefreshingEvidence(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "proof")
	from := time.Now().Add(-30 * time.Hour)
	to := from.Add(24 * time.Hour)
	observed := time.Now().Add(-time.Minute)
	var attempt model.PaymentAttempt
	if err := s.DB().First(&attempt, "order_id=?", o.ID).Error; err != nil {
		t.Fatal(err)
	}
	proofJob := model.HistoricalScan{Automatic: true, OrderID: o.ID, AttemptID: attempt.ID, Provider: "binance", Receiver: "receiver", From: from, To: to, Cursor: from, CreatedAt: observed, State: "pending", Operator: "system", Reason: "proof"}
	if err := s.DB().Create(&proofJob).Error; err != nil {
		t.Fatal(err)
	}
	done := proofJob
	done.Cursor = to
	done.State = "completed"
	if err := s.SaveHistoricalScan(ctx, proofJob, done, nil); err != nil {
		t.Fatal(err)
	}
	next := model.HistoricalScan{Automatic: true, OrderID: o.ID, Provider: proofJob.Provider, Receiver: proofJob.Receiver, From: from.Add(time.Hour), To: to.Add(time.Hour), Cursor: from.Add(time.Hour), CoverageAfter: time.Now(), RequiredAfter: observed.Add(-time.Minute), State: "pending", Operator: "system", Reason: "overlap"}
	s.DB().Create(&next)
	reused, err := s.ReuseHistoricalCoverage(ctx, next)
	if err != nil || !reused.Cursor.Equal(to) || reused.State != "pending" || !reused.CoverageAfter.Equal(observed) {
		t.Fatal(reused, err)
	}
	var proofs int64
	s.DB().Model(&model.HistoryCoverage{}).Count(&proofs)
	if proofs != 1 {
		t.Fatal("reuse manufactured fresh proof", proofs)
	}
	newer := next
	newer.ID = 0
	newer.Cursor = next.From
	newer.RequiredAfter = observed.Add(time.Second)
	s.DB().Create(&newer)
	unchanged, err := s.ReuseHistoricalCoverage(ctx, newer)
	if err != nil || !unchanged.Cursor.Equal(newer.Cursor) {
		t.Fatal("pre-bound evidence reused", unchanged, err)
	}
	gapEnd, err := s.UncoveredChunkEnd(ctx, next, next.From.Add(time.Hour))
	if err != nil || !gapEnd.Equal(next.From.Add(time.Hour)) {
		t.Fatal(gapEnd, err)
	}
	// Restored coverage must still belong to the issuing attempt's account.
	if err := s.DB().Model(&attempt).Update("receiver", "another-account").Error; err != nil {
		t.Fatal(err)
	}
	fresh := next
	fresh.ID = 0
	fresh.From, fresh.Cursor = from.Add(-time.Minute), from.Add(-time.Minute)
	if err := s.DB().Create(&fresh).Error; err != nil {
		t.Fatal(err)
	}
	if end, err := s.UncoveredChunkEnd(ctx, fresh, to); err != nil || !end.Equal(to) {
		t.Fatal("used a different account's range to truncate the fetch", end, err)
	}
	fresh.From, fresh.Cursor = from, from
	if err := s.DB().Model(&fresh).Updates(map[string]any{"from": from, "cursor": from}).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReuseHistoricalCoverage(ctx, fresh); err != nil || !got.Cursor.Equal(from) {
		t.Fatal("credited a different account's history", got.Cursor, err)
	}
}

func TestCompletedReuseCannotPretendToBeANewerFinalPass(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "proof-expiry")
	selected := time.Now().Add(-50 * time.Hour)
	expires := selected.Add(time.Hour)
	bound := expires.Add(LateVisibilityWindow)
	s.DB().Model(o).Updates(map[string]any{"selected_at": selected, "expires_at": expires, "next_expiry_check_at": bound})
	s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Updates(map[string]any{"selected_at": selected, "expires_at": expires, "settle_until": bound})
	var a model.PaymentAttempt
	s.DB().Where("order_id=?", o.ID).First(&a)
	s.DB().Create(&model.HistoricalScan{Automatic: true, OrderID: o.ID, AttemptID: a.ID, Provider: a.Provider, Receiver: a.Receiver, From: selected, To: expires, Cursor: expires, State: "completed", CoverageAfter: bound.Add(-time.Minute), CreatedAt: time.Now(), Operator: "system", Reason: "reused old proof"})
	s.ScanResult(ctx, a.Provider, time.Now(), nil)
	if err := s.Expire(ctx, 0); err != nil {
		t.Fatal(err)
	}
	current, _ := s.GetByTradeNo(ctx, o.TradeNo)
	if current.Status != model.Ready {
		t.Fatal("old proof refreshed by job completion", current.Status)
	}
	completedSettlementFixture(t, s, o.ID)
	if err := s.Expire(ctx, 0); err != nil {
		t.Fatal(err)
	}
	current, _ = s.GetByTradeNo(ctx, o.TradeNo)
	if current.Status != model.Expired {
		t.Fatal(current.Status)
	}
}

func TestRestoredHistoryUsesAbsoluteProofRangesAndCheckpoints(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "restored-coverage")
	east, west := time.FixedZone("east", 12*3600), time.FixedZone("west", -10*3600)
	from := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	end, required := from.Add(time.Hour), from.Add(2*time.Hour)
	var attempt model.PaymentAttempt
	if err := s.DB().First(&attempt, "order_id=?", o.ID).Error; err != nil {
		t.Fatal(err)
	}
	job := model.HistoricalScan{Automatic: true, OrderID: o.ID, AttemptID: attempt.ID, Provider: o.Provider, Receiver: o.Receiver,
		From: from.In(west), Cursor: from.In(west), To: end.In(west), RequiredAfter: required, State: "pending"}
	if err := s.DB().Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	// Restored checkpoints can retain the numeric offset and Go's zone label.
	if err := s.DB().Exec("UPDATE historical_scans SET cursor=? WHERE id=?", job.Cursor.String(), job.ID).Error; err != nil {
		t.Fatal(err)
	}
	proof := func(provider, receiver string, start, stop, observed time.Time) {
		t.Helper()
		if err := s.DB().Exec(`INSERT INTO history_coverages(provider,receiver,"from","to",observed_at,scan_id) VALUES(?,?,?,?,?,?)`,
			provider, receiver, start.String(), stop.String(), observed.String(), job.ID).Error; err != nil {
			t.Fatal(err)
		}
	}
	proof(o.Provider, "another", from.In(west), end.In(east), required.In(east))
	proof("okx", o.Receiver, from.In(west), end.In(east), required.In(east))
	proof(o.Provider, o.Receiver, from.In(west), end.In(east), required.Add(-time.Nanosecond).In(east))
	gap := from.Add(time.Nanosecond)
	proof(o.Provider, o.Receiver, gap.In(west), end.In(east), required.In(east))
	next, err := s.ReuseHistoricalCoverage(t.Context(), job)
	if err != nil || !next.Cursor.Equal(from) {
		t.Fatalf("skipped an unverified nanosecond: %v, %v", next.Cursor, err)
	}
	clipped, err := s.UncoveredChunkEnd(t.Context(), job, end)
	if err != nil || !clipped.Equal(gap) {
		t.Fatalf("next covered interval starts at %v, got %v (%v)", gap, clipped, err)
	}
	if err := s.ShrinkHistoricalChunk(t.Context(), job, end); err != nil {
		t.Fatal(err)
	}
	var saved model.HistoricalScan
	if err := s.DB().First(&saved, job.ID).Error; err != nil || saved.ChunkMillis != 1_800_000 {
		t.Fatalf("durable resize failed: %d (%v)", saved.ChunkMillis, err)
	}
	proof(o.Provider, o.Receiver, from.In(east), gap.In(west), required.In(west))
	next, err = s.ReuseHistoricalCoverage(t.Context(), saved)
	if err != nil || !next.Cursor.Equal(end) || next.State != "completed" || !next.CoverageAfter.Equal(required) {
		t.Fatalf("valid adjacent proofs not consumed: %+v, %v", next, err)
	}
}

func TestFinalScanQueueRepairsRestoredCoverageGap(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "final-gap")
	now := time.Now()
	east, west := time.FixedZone("east", 12*3600), time.FixedZone("west", -10*3600)
	selected := now.Add(-52 * time.Hour).Truncate(time.Hour).Add(5 * time.Minute).In(east)
	expires := selected.Add(10 * time.Minute).In(west)
	bound := expires.Add(LateVisibilityWindow).In(east)
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).
		Updates(map[string]any{"selected_at": selected, "expires_at": expires, "settle_until": bound}).Error; err != nil {
		t.Fatal(err)
	}
	incomplete := model.HistoricalScan{Provider: o.Provider, Receiver: o.Receiver, Automatic: true, State: "completed",
		From: selected.In(west), To: expires.Add(-time.Nanosecond).In(east), CoverageAfter: bound.In(east)}
	if err := s.DB().Create(&incomplete).Error; err != nil {
		t.Fatal(err)
	}
	// An unrelated account's attempt cannot establish completion even with an exact time range.
	other := readyOrder(t, s, "other-proof-account")
	var anchor model.PaymentAttempt
	if err := s.DB().First(&anchor, "order_id=?", other.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&anchor).Update("receiver", "other-account").Error; err != nil {
		t.Fatal(err)
	}
	unrelated := incomplete
	unrelated.ID, unrelated.OrderID, unrelated.AttemptID = 0, other.ID, anchor.ID
	unrelated.Cursor, unrelated.To = expires, expires
	if err := s.DB().Create(&unrelated).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.QueueSettlementScan(t.Context(), o.Provider, o.Receiver, time.Hour); err != nil {
		t.Fatal(err)
	}
	job, err := s.NextHistoricalScan(t.Context(), o.Provider)
	if err != nil || job.Priority != 2 || !job.From.Equal(selected.Truncate(time.Hour)) || !job.To.Equal(expires) || !job.RequiredAfter.Equal(bound) {
		t.Fatalf("final range or evidence deadline incorrect: %+v (%v)", job, err)
	}
	done := job
	done.Cursor, done.State = done.To, "completed"
	if err = s.SaveHistoricalScan(t.Context(), job, done, nil); err != nil {
		t.Fatal(err)
	}
	if err = s.DB().Model(&done).Updates(map[string]any{"from": done.From.In(east), "to": expires.In(west), "coverage_after": bound.In(west)}).Error; err != nil {
		t.Fatal(err)
	}
	if err = s.QueueSettlementScan(t.Context(), o.Provider, o.Receiver, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NextHistoricalScan(t.Context(), o.Provider); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("valid final coverage did not retire queue work: %v", err)
	}
}

func TestSettlementProofSeeksPastArchivedScans(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "after-archive")
	const history = 100_000
	if err := s.DB().Exec(`WITH RECURSIVE n(i) AS(SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
 INSERT INTO historical_scans(provider,receiver,automatic,state,"from","to",coverage_after)
 SELECT ?,?,1,'completed','2020-01-01','2020-01-02','2020-01-03' FROM n`, history, o.Provider, o.Receiver).Error; err != nil {
		t.Fatal(err)
	}
	for _, analyzed := range []bool{false, true} {
		if analyzed {
			if err := s.DB().Exec("ANALYZE").Error; err != nil {
				t.Fatal(err)
			}
		}
		var plan []struct{ Detail string }
		if err := s.DB().Raw(`EXPLAIN QUERY PLAN SELECT a.id FROM orders o `+settlementAttemptJoin+`
 WHERE o.status='READY' AND a.provider=? AND a.receiver=? AND NOT `+finalSettlementProofSQL, o.Provider, o.Receiver).Scan(&plan).Error; err != nil {
			t.Fatal(err)
		}
		seek, byOrder := false, false
		for _, step := range plan {
			if strings.Contains(step.Detail, "idx_completed_scan_end") && strings.Contains(step.Detail, "<expr>>") {
				seek = true
			}
			if strings.Contains(step.Detail, "idx_payment_attempts_order_id (order_id=?)") {
				byOrder = true
			}
		}
		if !seek || !byOrder {
			t.Fatalf("archived proofs must be skipped by end time (analyzed=%v): %v", analyzed, plan)
		}
	}
}
