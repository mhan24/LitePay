package store

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
)

func TestRestoredCallbackClockAndLease(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "restored-callback")
	if _, err := s.Process(ctx, evidence(o, "restored-callback"), ""); err != nil {
		t.Fatal(err)
	}
	west, east := time.FixedZone("west", -12*3600), time.FixedZone("LINT", 14*3600)
	now := time.Now()
	past := now.Add(-time.Minute).In(east)
	next := func(values map[string]any) {
		t.Helper()
		if err := s.DB().Model(&model.Callback{}).Where("order_id=?", o.ID).Updates(values).Error; err != nil {
			t.Fatal(err)
		}
	}
	none := func() {
		t.Helper()
		if _, _, err := s.ReserveCallback(ctx, 1, 120); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("unexpected callback reservation: %v", err)
		}
	}
	next(map[string]any{"next_at": now.Add(time.Minute).In(west).Format(time.RFC3339Nano)})
	none()
	next(map[string]any{"next_at": past.Format(time.RFC3339Nano)})
	first, _, err := s.ReserveCallback(ctx, 1, 120)
	if err != nil {
		t.Fatal(err)
	}
	// A next_at left in the past cannot allow a live lease to be exhausted or reassigned.
	next(map[string]any{"lease_until": first.LeaseUntil.In(west).Format(time.RFC3339Nano), "next_at": past.Format(time.RFC3339Nano)})
	none()
	if stats, err := s.QueueStats(ctx); err != nil || stats.CallbackInFlight != 1 {
		t.Fatal(stats, err)
	}
	if allowed, err := s.CallbackCanSend(ctx, *first); err != nil || !allowed {
		t.Fatal("valid lease", allowed, err)
	}
	stale := *first
	stale.LeaseUntil = stale.LeaseUntil.Add(time.Nanosecond)
	if err = s.FinishCallback(ctx, stale, 200, true, "", 0); err != nil {
		t.Fatal(err)
	}
	if err = s.ReleaseCallbackAt(ctx, stale, time.Now()); err != nil {
		t.Fatal(err)
	}
	if allowed, err := s.CallbackCanSend(ctx, stale); err != nil || allowed {
		t.Fatal("stale lease", allowed, err)
	}
	if err = s.ReleaseCallbackAt(ctx, *first, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Earlier Go SQLite drivers stored time.Time.String(), which julianday cannot parse.
	next(map[string]any{"next_at": past.In(time.FixedZone("east", 14*3600)).String()})
	var wg sync.WaitGroup
	type reservation struct {
		task *model.Callback
		err  error
	}
	results := make(chan reservation, 4)
	for range cap(results) {
		wg.Go(func() { task, _, err := s.ReserveCallback(ctx, 1, 120); results <- reservation{task, err} })
	}
	wg.Wait()
	close(results)
	var winner *model.Callback
	for r := range results {
		if errors.Is(r.err, gorm.ErrRecordNotFound) {
			continue
		}
		if r.err != nil || winner != nil {
			t.Fatal("duplicate or failed reservation", r.err)
		}
		winner = r.task
	}
	if winner == nil || winner.Attempts != 1 {
		t.Fatal("missing reservation", winner)
	}
	next(map[string]any{"lease_until": winner.LeaseUntil.In(east).Format(time.RFC3339Nano)})
	if err = s.FinishCallback(ctx, *winner, 200, true, "", 0); err != nil {
		t.Fatal(err)
	}
	var cb model.Callback
	if err = s.DB().First(&cb, "order_id=?", o.ID).Error; err != nil || cb.DeliveredAt == nil {
		t.Fatal("delivery not persisted", cb, err)
	}
	none()
}

func TestRetryRestoredCallbackHonorsLease(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "retry-restored")
	if _, err := s.Process(ctx, evidence(o, "retry-deposit"), ""); err != nil {
		t.Fatal(err)
	}
	zone := time.FixedZone("historic-east", 11*3600)
	now := time.Now().In(zone)
	if err := s.DB().Exec("UPDATE callbacks SET state='exhausted', attempts=1, next_at=?, lease_until=? WHERE order_id=?", now.String(), now.Add(time.Hour).String(), o.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RetryCallback(ctx, o.TradeNo, "operator", "checked", 1); err == nil || !strings.Contains(err.Error(), "通知仍在发送") {
		t.Errorf("active lease: %v", err)
	}
	if err := s.DB().Exec("UPDATE callbacks SET lease_until=? WHERE order_id=?", now.Add(-time.Hour).String(), o.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RetryCallback(ctx, o.TradeNo, "operator", "checked", 1); err != nil {
		t.Fatal(err)
	}
	task, _, err := s.ReserveCallback(ctx, 1, 10)
	if err != nil || task.Attempts != 2 || task.AttemptBase != 1 {
		t.Fatalf("new retry budget: %v, %v", task, err)
	}
}

func TestRetryCallbackAcceptsHistoricalNullLease(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "retry-null-lease")
	if _, err := s.Process(ctx, evidence(o, "retry-null-lease-deposit"), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec(`UPDATE callbacks SET state='exhausted',attempts=1,lease_until=NULL,next_at=?
		WHERE order_id=?`, time.Now().Add(-time.Minute), o.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RetryCallback(ctx, o.TradeNo, "operator", "checked restored callback", 1); err != nil {
		t.Fatal(err)
	}
	var callback model.Callback
	if err := s.DB().First(&callback, "order_id=?", o.ID).Error; err != nil ||
		callback.State != "queued" || callback.AttemptLimit != 2 {
		t.Fatalf("callback=%+v err=%v", callback, err)
	}
}

func TestRestoredCallbackRefundLease(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "restored-refund")
	ev := evidence(o, "restored-refund")
	if _, err := s.Process(ctx, ev, ""); err != nil {
		t.Fatal(err)
	}
	task, _, err := s.ReserveCallback(ctx, 5, 120)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("paid order canceled")
	}
	set := func(until time.Time) {
		t.Helper()
		if err := s.DB().Model(task).Update("lease_until", until.Format(time.RFC3339Nano)).Error; err != nil {
			t.Fatal(err)
		}
	}
	refund := func() error {
		return s.RecordCancellationRefund(ctx, o.TradeNo, ev.Provider, ev.EventID, "operator", "proof", "confirmed")
	}
	set(task.LeaseUntil.In(time.FixedZone("west", -12*3600)))
	if err = refund(); err == nil {
		t.Fatal("active callback allowed a refund")
	}
	set(time.Now().Add(-time.Minute).In(time.FixedZone("LINT", 14*3600)))
	if err = refund(); err != nil {
		t.Fatal("expired callback blocked a refund", err)
	}
	var cb model.Callback
	if err = s.DB().First(&cb, "order_id=?", o.ID).Error; err != nil || cb.State != "canceled_refunded" {
		t.Fatal(cb, err)
	}
}

func TestCallbackDueIndexAndNanosecondCutoff(t *testing.T) {
	s := testStore(t)
	now := time.Date(2026, 11, 10, 18, 0, 0, 123456789, time.UTC)
	query := " FROM callbacks WHERE " + callbackDueSQL + " AND attempts < " + callbackAttemptLimitSQL
	for _, statement := range []struct {
		sql, index string
		args       []any
	}{
		{firstCallbackSQL, "idx_callbacks_due_stamp", []any{now, now, now, 3}},
		{exactCallbackSQL, "idx_callbacks_due_stamp", []any{now, now, now, 3}},
		{dueRetriesSQL, "idx_callbacks_retry_day", []any{now}},
		{expireCallbacksSQL, "idx_callbacks_retry_day", []any{time.Time{}, now, 3, now, now, now}},
	} {
		var plan []struct{ Detail string }
		if err := s.DB().Raw("EXPLAIN QUERY PLAN "+statement.sql, statement.args...).Scan(&plan).Error; err != nil {
			t.Fatal(err)
		}
		used := false
		for _, row := range plan {
			if statement.sql == firstCallbackSQL && strings.Contains(row.Detail, "TEMP B-TREE") {
				t.Fatalf("indexed reservation sorted the backlog: %+v", plan)
			}
			if strings.Contains(row.Detail, "SEARCH callbacks USING INDEX "+statement.index+" (<expr><?)") {
				used = true
			}
		}
		if !used {
			t.Fatalf("missing range scan: %+v", plan)
		}
	}
	for i, d := range []time.Duration{-1, 0, 1} {
		if err := s.DB().Create(&model.Callback{OrderID: uint(i + 1), NextAt: now.Add(d), State: "queued"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	var ids []uint
	if err := s.DB().Raw("SELECT order_id"+query+" ORDER BY order_id", now, now, now, 3).Scan(&ids).Error; err != nil || len(ids) != 2 || ids[0] != 1 || ids[1] != 2 {
		t.Fatal(ids, err)
	}
}

func TestCallbackMixedTimestampOrder(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	later, earlier := readyOrder(t, s, "west"), readyOrder(t, s, "east")
	for _, o := range []*model.Order{later, earlier} {
		if result, err := s.Process(ctx, evidence(o, o.TradeNo), ""); err != nil || result != "paid" {
			t.Fatal(result, err)
		}
	}
	// The lower order ID and the lexically smaller timestamp both come last.
	base := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	west := base.Add(time.Nanosecond).In(time.FixedZone("west", -12*3600))
	east := base.In(time.FixedZone("east", 14*3600))
	if err := s.DB().Exec("UPDATE callbacks SET next_at=?,signing_key_id=7,attempts=2,last_error='retry' WHERE order_id=?", west.Format(time.RFC3339Nano), later.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE callbacks SET next_at=?,signing_key_id=9,last_error=NULL WHERE order_id=?", east.Format(time.RFC3339Nano), earlier.ID).Error; err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		order     *model.Order
		key       uint
		attempt   int
		lastError string
	}{{earlier, 9, 1, ""}, {later, 7, 3, "retry"}} {
		task, o, err := s.ReserveCallback(ctx, 5, 10)
		if err != nil || o.ID != want.order.ID || o.TradeNo != want.order.TradeNo || o.Status != model.Paid ||
			task.OrderID != o.ID || task.SigningKeyID != want.key || task.Attempts != want.attempt || task.LastError != want.lastError {
			t.Fatal(task, o, err)
		}
	}
}
