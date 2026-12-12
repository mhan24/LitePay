package store

import (
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
)

func TestProcessScanReplayAndMixedEvidence(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	paid := readyOrder(t, s, "paid")
	next := readyOrder(t, s, "pending")
	receipt := evidence(paid, "same-id")
	if got, err := s.Process(ctx, receipt, ""); err != nil || got != "paid" {
		t.Fatal(got, err)
	}
	batch := make([]model.Transaction, 257)
	for i := range batch {
		batch[i] = receipt
	}
	gen := s.WriteGen()
	if err := s.ProcessScan(ctx, batch); err != nil || gen == 0 || s.WriteGen() != gen {
		t.Fatal("replay invalidated cache", gen, s.WriteGen(), err)
	}
	for _, bad := range []model.Transaction{
		{Provider: receipt.Provider, EventID: receipt.EventID, OccurredAt: time.Now()},
		{Provider: receipt.Provider, EventID: receipt.EventID, State: model.Confirmed},
	} {
		batch[256] = bad
		if err := s.ProcessScan(ctx, batch); err == nil {
			t.Fatal("accepted invalid evidence on replay")
		}
	}
	other := receipt
	other.Provider, other.OrderID = "okx", &paid.ID
	pending := evidence(next, "confirm")
	pending.State = model.Unconfirmed
	confirmed := pending
	confirmed.State = model.Confirmed
	if err := s.ProcessScan(ctx, []model.Transaction{receipt, other, pending, confirmed}); err != nil {
		t.Fatal(err)
	}
	var stored model.Transaction
	if err := s.DB().First(&stored, "provider=? AND event_id=?", other.Provider, other.EventID).Error; err != nil || stored.OrderID != nil || stored.Reason != "no_match" {
		t.Fatal(stored, err)
	}
	for _, tc := range []struct {
		event model.Transaction
		trade string
	}{{receipt, paid.TradeNo}, {confirmed, next.TradeNo}} {
		if got, err := s.Process(ctx, tc.event, tc.trade); err != nil || got != "already_claimed" {
			t.Fatal(got, err)
		}
	}
	var count int64
	if err := s.DB().Model(&model.Callback{}).Count(&count).Error; err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestHistoricalReplayRollsBackWholePage(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "historic")
	receipt := evidence(o, "claimed")
	if got, err := s.Process(ctx, receipt, ""); err != nil || got != "paid" {
		t.Fatal(got, err)
	}
	if err := s.RequestHistoricalScan(ctx, o.TradeNo, "operator", "check"); err != nil {
		t.Fatal(err)
	}
	job, err := s.NextHistoricalScan(ctx, o.Provider)
	if err != nil {
		t.Fatal(err)
	}
	done := job
	done.State, done.Cursor = "completed", job.To
	newEvent := receipt
	newEvent.EventID, newEvent.Reference = "second", "second"
	bad := receipt
	bad.State = "invalid"
	outside := receipt
	outside.OccurredAt = job.To.Add(time.Nanosecond)
	for _, invalid := range []model.Transaction{bad, outside} {
		if err := s.SaveHistoricalScan(ctx, job, done, []model.Transaction{receipt, newEvent, invalid}); err == nil {
			t.Fatal("invalid page accepted")
		}
		var count int64
		if err := s.DB().Model(&model.Transaction{}).Count(&count).Error; err != nil || count != 1 {
			t.Fatal("partial commit", count, err)
		}
	}
	if err := s.SaveHistoricalScan(ctx, job, done, []model.Transaction{receipt, newEvent}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NextHistoricalScan(ctx, o.Provider); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("checkpoint not committed", err)
	}
}

func TestMigrationRecoversOnlyUncoveredTaskWindows(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "legacy")
	base := o.ExpiresAt.Add(-time.Minute).In(time.FixedZone("west", -7*3600))
	deadline := o.ExpiresAt.Add(time.Hour)
	for i, delta := range []time.Duration{0, time.Second, -time.Second, 0, 2 * time.Minute} {
		tx := evidence(o, string(rune('a'+i)))
		tx.Receiver, tx.OccurredAt = "old", base.Add(delta)
		q := model.ConfirmationTask{Provider: tx.Provider, EventID: tx.EventID, OrderID: &o.ID, Deadline: deadline, State: "pending"}
		if i == 2 {
			q.Deadline = base
		}
		if err := s.DB().Create(&tx).Error; err != nil {
			t.Fatal(err)
		}
		if err := s.DB().Create(&q).Error; err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := migratePaymentAttempts(s.DB()); err != nil {
			t.Fatal(err)
		}
		var rows []model.PaymentAttempt
		if err := s.DB().Where("receiver=?", "old").Order("id").Find(&rows).Error; err != nil || len(rows) != 2 {
			t.Fatal(rows, err)
		}
		if rows[0].RecoveredFromEvent != "a" || !rows[0].SelectedAt.Equal(base) || !rows[0].SettleUntil.Equal(deadline) ||
			rows[1].RecoveredFromEvent != "c" || !rows[1].SelectedAt.Equal(base.Add(-time.Second)) || !rows[1].SettleUntil.Equal(o.ExpiresAt.Add(LateVisibilityWindow)) {
			t.Fatal(rows)
		}
	}
	if err := s.DB().Exec("DELETE FROM payment_attempts").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE confirmation_tasks SET order_id=999 WHERE event_id='b'").Error; err != nil {
		t.Fatal(err)
	}
	if err := migratePaymentAttempts(s.DB()); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("missing order", err)
	}
	var count int64
	if err := s.DB().Model(&model.PaymentAttempt{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("partial repair", count, err)
	}
}
