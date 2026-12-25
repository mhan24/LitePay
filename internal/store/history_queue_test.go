package store

import (
	"context"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"litepay/internal/model"
	"testing"
	"time"
)

func TestCancellationScanRechecksOrderAndJobBeforeSaving(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	o := readyOrder(t, s, "restore-hold")
	row := evidence(o, "deposit")
	if err := s.RequestHistoricalScan(ctx, o.TradeNo, "operator", "verify receipt"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NextCancellationScan(ctx, o.Provider); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("ready order selected during hold", err)
	}
	var job model.HistoricalScan
	if err := s.DB().Where("order_id=?", o.ID).First(&job).Error; err != nil {
		t.Fatal(err)
	}
	save := func(job model.HistoricalScan) error {
		after := job
		after.Cursor, after.State = job.To, "completed"
		return s.SaveCancellationScan(ctx, job, after, []model.Transaction{row})
	}
	if err := save(job); err == nil {
		t.Fatal("accepted a scan that could claim a ready order")
	}
	if err := s.Cancel(ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&job).Update("automatic", true).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.NextCancellationScan(ctx, o.Provider); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("automatic job selected during hold", err)
	}
	if err := save(job); err == nil {
		t.Fatal("accepted automatic cohort proof during hold")
	}
	var count int64
	if err := s.DB().Model(&model.Transaction{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("failed scan changed receipts", count, err)
	}
	if err := s.DB().Model(&job).Update("automatic", false).Error; err != nil {
		t.Fatal(err)
	}
	next, err := s.NextCancellationScan(ctx, o.Provider)
	if err != nil || next.ID != job.ID || !next.Cursor.Equal(job.Cursor) {
		t.Fatal("failed scan advanced checkpoint", next, err)
	}
	if err := save(next); err != nil {
		t.Fatal(err)
	}
	if err := save(next); err == nil {
		t.Fatal("stale checkpoint accepted")
	}
}

func TestSettlementCohortQueue(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "cohort")
	selected := time.Now().Add(-20 * time.Minute)
	expires := time.Now().Add(-10 * time.Minute)
	s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Updates(map[string]any{"selected_at": selected, "expires_at": expires})
	if err := s.QueueSettlementScan(context.Background(), "binance", "receiver", time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestRoutineScanOfOpenWindowHonorsRefreshInterval(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "open-window")
	now := time.Now()
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Updates(map[string]any{
		"selected_at": now.Add(-2 * time.Hour), "expires_at": now.Add(time.Hour), "settle_until": now.Add(49 * time.Hour),
	}).Error; err != nil {
		t.Fatal(err)
	}
	queue := func() {
		t.Helper()
		if err := s.QueueSettlementScan(ctx, "binance", "receiver", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	queue()
	job, err := s.NextHistoricalScan(ctx, "binance")
	if err != nil || job.Priority != 0 {
		t.Fatal(job, err)
	}
	after := job
	after.Cursor, after.State = job.To, "completed"
	if err := s.SaveHistoricalScan(ctx, job, after, nil); err != nil {
		t.Fatal(err)
	}
	queue()
	if _, err := s.NextHistoricalScan(ctx, "binance"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("open window was immediately requeued", err)
	}
	if err := s.DB().Model(&job).Update("coverage_after", now.Add(-SettlementRefresh-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	queue()
	if next, err := s.NextHistoricalScan(ctx, "binance"); err != nil || next.ID == job.ID {
		t.Fatal("stale coverage did not schedule a fresh pass", next.ID, err)
	}
}

func TestHistoricalCoverageIsSharedAndSkipsEmptyGaps(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now()
	var orders []model.Order
	start := now.Truncate(time.Hour).Add(-150 * time.Hour)
	for i := range 960 {
		selected := start.Add(time.Duration(i/20)*2*time.Hour + 5*time.Minute)
		expires := selected.Add(10 * time.Minute)
		orders = append(orders, model.Order{TradeNo: fmt.Sprint("history-", i), OutTradeNo: fmt.Sprint("history-", i), OriginUnits: 1000000, Status: model.Ready, Provider: "binance", Receiver: "receiver", Currency: "USDT", PayUnits: 1000000 + int64(i), Precision: 6, SelectedAt: &selected, ExpiresAt: expires, NextExpiryCheckAt: expires.Add(LateVisibilityWindow)})
	}
	if err := s.DB().CreateInBatches(&orders, 100).Error; err != nil {
		t.Fatal(err)
	}
	attempts := make([]model.PaymentAttempt, len(orders))
	for i, o := range orders {
		attempts[i] = model.PaymentAttempt{OrderID: o.ID, Provider: o.Provider, Receiver: o.Receiver, Currency: o.Currency, Units: o.PayUnits, SelectedAt: *o.SelectedAt, ExpiresAt: o.ExpiresAt, SettleUntil: o.ExpiresAt.Add(LateVisibilityWindow)}
	}
	if err := s.DB().CreateInBatches(&attempts, 100).Error; err != nil {
		t.Fatal(err)
	}
	for range 48 {
		if err := s.QueueSettlementScan(ctx, "binance", "receiver", time.Minute); err != nil {
			t.Fatal(err)
		}
		job, err := s.NextHistoricalScan(ctx, "binance")
		if err != nil {
			t.Fatal(err)
		}
		if job.Priority != 2 || job.To.Sub(job.From) > 15*time.Minute {
			t.Fatal("empty historical gap queried", job)
		}
		after := job
		after.Cursor = job.To
		after.State = "completed"
		if err = s.SaveHistoricalScan(ctx, job, after, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.QueueSettlementScan(ctx, "binance", "receiver", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NextHistoricalScan(ctx, "binance"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("completed coverage requeued", err)
	}
	s.ScanResult(ctx, "binance", now, nil)
	for range 10 {
		if err := s.Expire(ctx, 0); err != nil {
			t.Fatal(err)
		}
	}
	var ready int64
	s.DB().Model(&model.Order{}).Where("status=?", model.Ready).Count(&ready)
	if ready != 0 {
		t.Fatal("shared final coverage failed expiry", ready)
	}
	t.Log("960 orders across 48 occupied hourly cohorts: 48 shared final passes, no requests across empty gaps")
}

func TestHistoricalShrinkPreservesCoverageCheckpoint(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "shrink")
	var a model.PaymentAttempt
	s.DB().Where("order_id=?", o.ID).First(&a)
	job := model.HistoricalScan{OrderID: o.ID, AttemptID: a.ID, Provider: "binance", Receiver: "receiver", From: *o.SelectedAt, To: o.ExpiresAt, Cursor: *o.SelectedAt, State: "pending", Operator: "test", Reason: "dense window"}
	if err := s.DB().Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ShrinkHistoricalChunk(context.Background(), job, job.Cursor.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var next model.HistoricalScan
	s.DB().First(&next, job.ID)
	if !next.Cursor.Equal(job.Cursor) || next.ChunkMillis != 1800000 || next.State != "pending" {
		t.Fatal(next)
	}
}

func TestMinimumHistoricalWindowBacksOffBeforeRetry(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "minimum-window")
	if err := s.DB().Model(&model.Order{}).Where("id=?", o.ID).Update("status", model.Canceled).Error; err != nil {
		t.Fatal(err)
	}
	var a model.PaymentAttempt
	if err := s.DB().Where("order_id=?", o.ID).First(&a).Error; err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	job := model.HistoricalScan{OrderID: o.ID, AttemptID: a.ID, Provider: o.Provider, Receiver: o.Receiver,
		From: base, To: base.Add(time.Hour), Cursor: base, ChunkMillis: 1, State: "pending", Operator: "test", Reason: "dense floor"}
	if err := s.DB().Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ShrinkHistoricalChunk(t.Context(), job, base.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var saved model.HistoricalScan
	if err := s.DB().First(&saved, job.ID).Error; err != nil || saved.ChunkMillis != 1 || saved.State != "pending" || saved.LastError == "" {
		t.Fatalf("minimum window checkpoint not preserved: %+v err=%v", saved, err)
	}
	if canceled, err := s.NextCancellationScan(t.Context(), o.Provider); err != nil || canceled.ID != job.ID {
		t.Fatalf("first minimum window failure was not available for confirmation: %+v err=%v", canceled, err)
	}
	if err := s.ShrinkHistoricalChunk(t.Context(), saved, base.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().First(&saved, job.ID).Error; err != nil || saved.LastError != historicalFloorBackoff {
		t.Fatalf("consecutive minimum window overflow did not enter backoff: %+v err=%v", saved, err)
	}
	if _, err := s.NextHistoricalScan(t.Context(), o.Provider); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("minimum window retried without backoff: %v", err)
	}
	if _, err := s.NextCancellationScan(t.Context(), o.Provider); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("recovery minimum window retried without backoff: %v", err)
	}
	if err := s.DB().Model(&model.HistoricalScan{}).Where("id=?", job.ID).
		Update("updated_at", time.Now().Add(-historicalRetryBackoff-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	next, err := s.NextHistoricalScan(t.Context(), o.Provider)
	if err != nil || next.ID != job.ID {
		t.Fatalf("minimum window did not become eligible after backoff: %+v err=%v", next, err)
	}
	if canceled, err := s.NextCancellationScan(t.Context(), o.Provider); err != nil || canceled.ID != job.ID {
		t.Fatalf("recovery minimum window did not become eligible after backoff: %+v err=%v", canceled, err)
	}
}

func TestQueueWaitingMetrics(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "queue-age")
	if _, err := s.Process(ctx, evidence(o, "queue-age-event"), ""); err != nil {
		t.Fatal(err)
	}
	s.DB().Model(&model.Order{}).Where("id=?", o.ID).Update("paid_at", time.Now().Add(-3*time.Minute))
	stats, err := s.QueueStats(ctx)
	if err != nil || stats.CallbackWaiting != 1 || stats.OldestCallbackSeconds < 179 || stats.OldestCallbackSeconds > 182 {
		t.Fatal(stats, err)
	}
	// Older rows can contain Go's numeric offset and a zone name.
	now := time.Now().UTC()
	from := now.Add(-5 * time.Minute).String()
	cursor := now.Add(-4 * time.Minute).String()
	end := now.Add(-2 * time.Minute).String()
	if err := s.DB().Exec("UPDATE orders SET paid_at=? WHERE id=?", now.Add(-3*time.Minute).String(), o.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec(`INSERT INTO historical_scans(provider,receiver,state,"from",cursor,"to",operator,reason) VALUES('binance','receiver','pending',?,?,?,'test','queue age')`, from, cursor, end).Error; err != nil {
		t.Fatal(err)
	}
	stats, err = s.QueueStats(ctx)
	if err != nil || stats.OldestCallbackSeconds < 179 || stats.HistoricalPending != 1 ||
		stats.HistoricalRemainingSeconds < 119 || stats.HistoricalRemainingSeconds > 121 || stats.OldestHistoricalSeconds < 299 {
		t.Fatal(stats, err)
	}
	s.DB().Model(&model.Callback{}).Where("order_id=?", o.ID).Update("state", "merchant_review")
	stats, err = s.QueueStats(ctx)
	if err != nil || stats.CallbackWaiting != 0 || stats.CallbackReview != 1 {
		t.Fatal(stats, err)
	}
}

func TestRepeatFinalScanOnlyCoversUnprovenAttempts(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	hour := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	add := func(name string, selected, expires, deadline time.Time) {
		t.Helper()
		o := readyOrder(t, s, name)
		if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Updates(map[string]any{
			"selected_at": selected, "expires_at": expires, "settle_until": deadline,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	next := func() model.HistoricalScan {
		t.Helper()
		if err := s.QueueSettlementScan(ctx, "binance", "receiver", time.Minute); err != nil {
			t.Fatal(err)
		}
		job, err := s.NextHistoricalScan(ctx, "binance")
		if err != nil || job.Priority != 2 {
			t.Fatal(job, err)
		}
		return job
	}
	// An older order is still READY while waiting for the expiry worker.
	// Its long window has already been scanned after its own deadline.
	add("long-proof", hour.Add(time.Minute), hour.Add(2*time.Hour), hour.Add(50*time.Hour))
	first := next()
	if err := s.DB().Model(&first).Update("created_at", first.RequiredAfter).Error; err != nil {
		t.Fatal(err)
	}
	done := first
	done.Cursor, done.State = done.To, "completed"
	done.CoverageAfter = first.RequiredAfter
	if err := s.SaveHistoricalScan(ctx, first, done, nil); err != nil {
		t.Fatal(err)
	}
	// Simulate the next due group. Selection order can differ from the
	// order in which settlement deadlines fall.
	early := hour.Add(42*time.Minute + time.Millisecond)
	last := hour.Add(59 * time.Minute)
	deadline := hour.Add(52 * time.Hour)
	add("later-proof", hour.Add(50*time.Minute), last, deadline.Add(-time.Minute))
	add("earlier-start", early, last.Add(-time.Minute), deadline)
	job := next()
	if !job.From.Equal(early) || !job.Cursor.Equal(early) || !job.To.Equal(last) || !job.RequiredAfter.Equal(deadline) {
		t.Fatalf("repeated final range %v..%v, deadline %v", job.From, job.To, job.RequiredAfter)
	}
}

func TestFinalScanUsesRestoredDeadlineInsideLookback(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "short-restored")
	now := time.Now()
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Updates(map[string]any{
		"selected_at": now.Add(-2 * time.Minute), "expires_at": now.Add(-time.Minute), "settle_until": now.Add(-time.Second),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.QueueSettlementScan(t.Context(), o.Provider, o.Receiver, 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	if job, err := s.NextHistoricalScan(t.Context(), o.Provider); err != nil || job.Priority != 2 || job.OrderID != o.ID {
		t.Fatal("final proof delayed by the incremental lookback", job, err)
	}
}

func runCancellationScan(t *testing.T, s *Store, o *model.Order, rows ...model.Transaction) {
	t.Helper()
	ctx := t.Context()
	if err := s.RequestHistoricalScan(ctx, o.TradeNo, "ops", "verify canceled deposit"); err != nil {
		t.Fatal(err)
	}
	job, err := s.NextCancellationScan(ctx, o.Provider)
	if err != nil || job.OrderID != o.ID {
		t.Fatal("wrong cancellation scan", job, err)
	}
	after := job
	after.Cursor, after.State = job.To, "completed"
	if err := s.SaveCancellationScan(ctx, job, after, rows); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().First(&after, job.ID).Error; err != nil || after.State != "completed" {
		t.Fatal("checkpoint did not advance", after, err)
	}
}

func TestCancellationScanCannotActOnAnotherOrdersEvidence(t *testing.T) {
	for _, state := range []string{model.Confirmed, model.Unconfirmed, model.Ambiguous, "other-canceled"} {
		t.Run(state, func(t *testing.T) {
			ctx, s := t.Context(), testStore(t)
			c := readyOrder(t, s, "canceled")
			other := readyOrder(t, s, "other")
			if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", c.ID).
				Updates(map[string]any{"units": other.PayUnits, "recovered_from_event": "unsupported"}).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.Cancel(ctx, c.TradeNo); err != nil {
				t.Fatal(err)
			}
			row := evidence(other, "other-deposit")
			if state == "other-canceled" {
				if err := s.Cancel(ctx, other.TradeNo); err != nil {
					t.Fatal(err)
				}
			} else {
				row.State = state
			}
			runCancellationScan(t, s, c, row)
			for _, table := range []string{"transactions", "confirmation_tasks", "cancellation_reviews", "callbacks"} {
				var n int64
				if err := s.DB().Table(table).Count(&n).Error; err != nil || n != 0 {
					t.Fatalf("canceled scan modified another order via %s, rows=%d err=%v", table, n, err)
				}
			}
			if state == model.Confirmed {
				if result, err := s.Process(ctx, row, ""); err != nil || result != "paid" {
					t.Fatal("ordinary collection lost the valid deposit", result, err)
				}
			}
		})
	}
}

func TestCancellationScanRechecksCorrectedRejectWithinScope(t *testing.T) {
	for _, scenario := range []string{"corrected", "different receiver", "different amount", "other task"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, s := t.Context(), testStore(t)
			c := readyOrder(t, s, "canceled")
			other := readyOrder(t, s, "other")
			if err := s.Cancel(ctx, c.TradeNo); err != nil {
				t.Fatal(err)
			}
			row := evidence(c, "corrected-amount")
			failed := row
			failed.State, failed.Reason, failed.Units, failed.RawAmount = model.Rejected, "invalid_amount", 0, "10.00000001"
			switch scenario {
			case "different receiver":
				failed.Receiver = "previous-uid"
			case "different amount":
				failed.Reason, failed.Units, failed.RawAmount = "deposit_failed", other.PayUnits, ""
			}
			if err := s.ProcessScan(ctx, []model.Transaction{failed}); err != nil {
				t.Fatal(err)
			}
			if scenario == "other task" {
				task := model.ConfirmationTask{Provider: row.Provider, EventID: row.EventID, OrderID: &other.ID,
					OccurredAt: row.OccurredAt, Deadline: row.OccurredAt.Add(ConfirmationWait), State: "resolved"}
				if err := s.DB().Create(&task).Error; err != nil {
					t.Fatal(err)
				}
			}
			runCancellationScan(t, s, c, row)
			var got model.Transaction
			if err := s.DB().First(&got, "provider=? AND event_id=?", row.Provider, row.EventID).Error; err != nil {
				t.Fatal(err)
			}
			d, err := s.OrderDetail(ctx, c.TradeNo)
			if err != nil || len(d.Callbacks) != 0 || got.OrderID != nil || got.RawAmount != failed.RawAmount {
				t.Fatal("changed ownership, delivery or raw evidence", got, err)
			}
			if scenario == "corrected" {
				if got.State != model.Ambiguous || got.Units != row.Units || d.CancellationSummary.Uncovered != 1 || len(d.PendingDisputes) != 1 {
					t.Fatalf("correction skipped by completed scan: %s, uncovered=%d", got.State, d.CancellationSummary.Uncovered)
				}
			} else if got.State != model.Rejected || got.Units != failed.Units || got.Receiver != failed.Receiver || len(d.PendingDisputes) != 0 {
				t.Fatal("cancellation scan changed unrelated evidence", got)
			}
		})
	}
}

func TestCancellationScanPreservesForeignPendingEvidence(t *testing.T) {
	ctx, s := t.Context(), testStore(t)
	c := readyOrder(t, s, "canceled")
	other := readyOrder(t, s, "still-ready")
	pending := evidence(other, "pending-id")
	pending.State, pending.OccurredAt = model.Unconfirmed, *other.SelectedAt
	if _, err := s.Process(ctx, pending, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", other.ID).
		Update("recovered_from_event", pending.EventID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, c.TradeNo); err != nil {
		t.Fatal(err)
	}
	conflict := evidence(c, pending.EventID)
	conflict.OccurredAt = pending.OccurredAt
	valid := evidence(c, "real-canceled-deposit")
	runCancellationScan(t, s, c, conflict, valid)
	fresh, err := s.GetByTradeNo(ctx, other.TradeNo)
	if err != nil || fresh.PayUnits != other.PayUnits || fresh.Status != model.Ready {
		t.Fatal("unrelated instruction was withdrawn", fresh, err)
	}
	var task model.ConfirmationTask
	var tx model.Transaction
	if err := s.DB().First(&task, "event_id=?", pending.EventID).Error; err != nil || task.State != "pending" ||
		task.OrderID == nil || *task.OrderID != other.ID {
		t.Fatal("unrelated task was changed", task, err)
	}
	if err := s.DB().First(&tx, "event_id=?", pending.EventID).Error; err != nil || tx.State != model.Unconfirmed || tx.Units != other.PayUnits {
		t.Fatal("unrelated event was changed", tx, err)
	}
	if summary, err := s.CancellationReviewSummary(ctx, c.ID); err != nil || summary.Pending != 1 {
		t.Fatal("valid canceled deposit was not reviewed", summary, err)
	}
}

func TestCancellationScanDoesNotReopenForeignRefund(t *testing.T) {
	ctx, s := t.Context(), testStore(t)
	c := readyOrder(t, s, "canceled")
	other := readyOrder(t, s, "refunded")
	paid := evidence(other, "other-deposit")
	if result, err := s.Process(ctx, paid, ""); err != nil || result != "paid" {
		t.Fatal(result, err)
	}
	if _, err := s.CancelReference(ctx, other.TradeNo, other.OutTradeNo); err == nil {
		t.Fatal("canceled paid order")
	}
	if err := s.RecordCancellationRefund(ctx, other.TradeNo, paid.Provider, paid.EventID, "ops", "refund", "checked"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", c.ID).
		Update("recovered_from_event", "unsupported").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, c.TradeNo); err != nil {
		t.Fatal(err)
	}
	duplicate := evidence(c, "same-reference")
	duplicate.Reference = paid.Reference
	runCancellationScan(t, s, c, duplicate, evidence(c, "unverified"))
	d, err := s.OrderDetail(ctx, other.TradeNo)
	if err != nil || !d.CancellationSummary.Current() || len(d.Callbacks) != 1 || d.Callbacks[0].State != "canceled_refunded" {
		t.Fatal("canceled scan reopened another order's refund", d.CancellationSummary, d.Callbacks, err)
	}
	var manual model.ConfirmationTask
	if err := s.DB().First(&manual, "event_id='unverified'").Error; err != nil || manual.State != "manual_review" ||
		manual.OrderID == nil || *manual.OrderID != c.ID {
		t.Fatal("lost the canceled order's unverified evidence", manual, err)
	}
}

func TestCancellationScanRetainsSharedEvidenceAndRechecksSupportPerRow(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared-%t", shared), func(t *testing.T) {
			ctx, s := t.Context(), testStore(t)
			c := readyOrder(t, s, "canceled")
			other := readyOrder(t, s, "ready")
			updates := map[string]any{"units": other.PayUnits}
			var rows []model.Transaction
			if !shared {
				source := evidence(other, "cancel-source")
				source.OccurredAt, source.State = *c.SelectedAt, model.Unconfirmed
				if _, err := s.Process(ctx, source, ""); err != nil {
					t.Fatal(err)
				}
				updates["recovered_from_event"] = source.EventID
				source.State = model.Rejected
				rows = append(rows, source)
			}
			if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", c.ID).Updates(updates).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.Cancel(ctx, c.TradeNo); err != nil {
				t.Fatal(err)
			}
			row := evidence(other, "later-receipt")
			runCancellationScan(t, s, c, append(rows, row)...)
			fresh, err := s.GetByTradeNo(ctx, other.TradeNo)
			if err != nil || fresh.Status != model.Ready || fresh.PayUnits != other.PayUnits {
				t.Fatal("changed the ready order", fresh, err)
			}
			var candidates []model.DisputeCandidate
			if err := s.DB().Where("event_id=?", row.EventID).Find(&candidates).Error; err != nil {
				t.Fatal(err)
			}
			if shared && len(candidates) != 2 || !shared && len(candidates) != 0 {
				t.Fatal("wrong shared candidates", candidates)
			}
			var saved model.Transaction
			err = s.DB().First(&saved, "event_id=?", row.EventID).Error
			if shared && (err != nil || saved.Reason != "multiple_orders") || !shared && !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatal("did not isolate the ready order's receipt", saved, err)
			}
		})
	}
}

func TestCancellationScanCannotInvalidateAnotherActiveInstruction(t *testing.T) {
	for _, newState := range []string{model.Rejected, model.Ambiguous, model.Confirmed, "canceled", "switched"} {
		t.Run(newState, func(t *testing.T) {
			ctx, s := t.Context(), testStore(t)
			c := readyOrder(t, s, "canceled")
			other := readyOrder(t, s, "recovered")
			if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", c.ID).
				Update("units", other.PayUnits).Error; err != nil {
				t.Fatal(err)
			}
			pending := evidence(other, "payment-source")
			pending.State, pending.OccurredAt = model.Unconfirmed, *other.SelectedAt
			if result, err := s.Process(ctx, pending, ""); err != nil || result != model.Unconfirmed {
				t.Fatal(result, err)
			}
			var q model.ConfirmationTask
			if err := s.DB().First(&q, "event_id=?", pending.EventID).Error; err != nil || q.OrderID != nil {
				t.Fatal("expected an unassigned receipt", q, err)
			}
			if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", other.ID).
				Update("recovered_from_event", pending.EventID).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.Cancel(ctx, c.TradeNo); err != nil {
				t.Fatal(err)
			}
			row := pending
			row.State = newState
			if newState == "canceled" {
				row.State = model.Rejected
				if err := s.Cancel(ctx, other.TradeNo); err != nil {
					t.Fatal(err)
				}
			} else if newState == "switched" {
				row.State = model.Rejected
				allowSelectionFixture(t, s, other.TradeNo)
				if _, err := s.Select(ctx, other.TradeNo, "okx", "USDC", "second-receiver", 2, 10000, 10000, 99, 120); err != nil {
					t.Fatal(err)
				}
			}
			before, err := s.GetByTradeNo(ctx, other.TradeNo)
			if err != nil {
				t.Fatal(err)
			}
			runCancellationScan(t, s, c, row)
			fresh, err := s.GetByTradeNo(ctx, other.TradeNo)
			if err != nil || fresh.PayUnits != before.PayUnits {
				t.Fatal("withdrew a different order's recovered instruction", fresh, err)
			}
			var saved model.Transaction
			if err := s.DB().First(&saved, "event_id=?", row.EventID).Error; err != nil || saved.State != model.Unconfirmed {
				t.Fatal("overwrote another instruction's supporting receipt", saved, err)
			}
			if _, err := s.Process(ctx, row, ""); err != nil {
				t.Fatal(err)
			}
			fresh, err = s.GetByTradeNo(ctx, other.TradeNo)
			if err != nil || newState != "canceled" && newState != "switched" && fresh.PayUnits != 0 {
				t.Fatal("ordinary collection did not withhold the invalid instruction", fresh, err)
			}
		})
	}
}
