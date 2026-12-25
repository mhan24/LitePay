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
