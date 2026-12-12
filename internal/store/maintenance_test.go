package store

import (
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"litepay/internal/model"
)

func BenchmarkPendingPage(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<100000)
		INSERT INTO transactions(provider,event_id,occurred_at,state)
		SELECT 'okx', 'event-'||i,datetime('2024-01-01','+'||i||' seconds'),'pending' FROM seq`,
		`INSERT INTO confirmation_tasks(provider,event_id,occurred_at,state,deadline)
		SELECT provider,event_id,occurred_at,state,datetime('now','+1 day') FROM transactions`,
	} {
		if err := s.DB().Exec(q).Error; err != nil {
			b.Fatal(err)
		}
	}
	for _, offset := range []int{0, 10000, 99990} {
		b.Run(fmt.Sprint(offset), func(b *testing.B) {
			want := time.Date(2024, 1, 1, 0, 0, offset+1, 0, time.UTC)
			after := ""
			if offset > 0 {
				after = want.Add(-time.Second).Format(time.DateTime)
			}
			b.ReportAllocs()
			for b.Loop() {
				page, err := s.PendingTimes(b.Context(), "okx", after, 10)
				if err != nil || len(page) != 10 || !page[0].Equal(want) || !page[9].Equal(want.Add(9*time.Second)) {
					b.Fatal(page, err)
				}
			}
		})
	}
}

func BenchmarkIdleMaintenance(b *testing.B) {
	for _, job := range []string{"expiry", "settlement", "dispatch"} {
		b.Run(job, func(b *testing.B) {
			s := setupReviewedOrders(b, 10000)
			ctx := b.Context()
			if _, err := s.QueueStats(ctx); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				switch job {
				case "expiry":
					if err := s.Expire(ctx, 120); err != nil {
						b.Fatal(err)
					}
				case "settlement":
					if err := s.QueueSettlementScan(ctx, "okx", "receiver", time.Minute); err != nil {
						b.Fatal(err)
					}
				case "dispatch":
					if _, err := s.NextHistoricalScan(ctx, "okx"); err == nil {
						b.Fatal("unexpected scan")
					}
				}
				if q, err := s.QueueStats(ctx); err != nil || q.CancellationReviewWaiting != 0 {
					b.Fatal(q, err)
				}
			}
		})
	}
}

func BenchmarkBackfillConfirmations(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	if err := s.DB().Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<1000)
		INSERT INTO transactions(provider,event_id,occurred_at,state,receiver,currency,units)
		SELECT 'okx','event-'||i,datetime('now','-1 hour'),'pending','receiver','USDT',10000000+i FROM seq`).Error; err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		if err := s.DB().Exec("DELETE FROM confirmation_tasks").Error; err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := backfillConfirmationTasks(s.DB()); err != nil {
			b.Fatal(err)
		}
	}
	var n int64
	if err := s.DB().Model(&model.ConfirmationTask{}).Where("state='pending' AND order_id IS NULL").Count(&n).Error; err != nil || n != 1000 {
		b.Fatal(n, err)
	}
}

func BenchmarkCheckMissingConfirmations(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	if err := s.DB().Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<100000)
		INSERT INTO transactions(provider,event_id,occurred_at,state,receiver,currency,units,order_id)
		SELECT 'okx','event-'||i,datetime('now','-1 hour'),'confirmed','receiver','USDT',10000000+i,i FROM seq`).Error; err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := backfillConfirmationTasks(s.DB()); err != nil {
			b.Fatal(err)
		}
	}
}

func TestPendingPageKeepsOriginalKeyAfterResolution(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	const first = "2026-01-01 01:00:00.000000001 +0800 legacy"
	const second = "2026-01-01 01:00:00.000000002 +0800 legacy"
	const third = "2026-01-01T02:00:00+09:00"
	for i, raw := range []string{first, first, second, third} {
		id := fmt.Sprint("event-", i)
		if err := s.DB().Exec("INSERT INTO transactions(provider,event_id,state,occurred_at) VALUES('okx',?,'pending',?)", id, raw).Error; err != nil {
			t.Fatal(err)
		}
		if err := s.DB().Exec("INSERT INTO confirmation_tasks(provider,event_id,state,occurred_at,deadline) VALUES('okx',?,'pending',?,?)", id, raw, time.Now().Add(time.Hour)).Error; err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.PendingTimes(ctx, "okx", "", 1)
	if err != nil || len(page) != 1 || page[0].Key != first {
		t.Fatal(page, err)
	}
	if err := s.DB().Exec("UPDATE confirmation_tasks SET state='resolved' WHERE occurred_at=?", first).Error; err != nil {
		t.Fatal(err)
	}
	next, err := s.PendingTimes(ctx, "okx", page[0].Key, 10)
	if err != nil || len(next) != 2 || next[0].Key != second || next[1].Key != third || next[0].Sub(page[0].Time) != time.Nanosecond {
		t.Fatal(next, err)
	}
}

func TestIdleMaintenanceWakesAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testStore(t)
		ctx := t.Context()
		now := time.Now()
		until := now.Add(time.Minute)
		for _, q := range []struct {
			sql   string
			stamp time.Time
		}{
			{"INSERT INTO confirmation_tasks(provider,event_id,state,deadline) VALUES('okx','event','pending',?)", until},
			{"INSERT INTO slots(provider,currency,units,expires_at) VALUES('okx','USDT',123,?)", until},
			{"INSERT INTO history_coverages(provider,observed_at) VALUES('okx',?)", until.Add(-96 * time.Hour)},
		} {
			if err := s.DB().Exec(q.sql, q.stamp).Error; err != nil {
				t.Fatal(err)
			}
		}
		gen := s.WriteGen()
		if err := s.Expire(ctx, 0); err != nil || s.WriteGen() != gen {
			t.Fatal("idle expiry invalidated reports", err)
		}
		if err := s.QueueSettlementScan(ctx, "okx", "receiver", time.Minute); err != nil || s.WriteGen() != gen {
			t.Fatal("idle scan invalidated reports", err)
		}
		time.Sleep(time.Minute)
		for _, count := range []int{1, 0} {
			if err := s.Expire(ctx, 0); err != nil || s.WriteGen() == gen {
				t.Fatal("deadline ignored", err)
			}
			var state string
			var slots, proofs int
			if err := s.DB().Raw("SELECT state,(SELECT count(*) FROM slots),(SELECT count(*) FROM history_coverages) FROM confirmation_tasks").Row().Scan(&state, &slots, &proofs); err != nil || state != "manual_review" || slots != count || proofs != count {
				t.Fatal(state, slots, proofs, err)
			}
			time.Sleep(time.Nanosecond)
		}
	})
}

func TestBackfillConfirmationBatchKeepsDeadlinesAndOwnership(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "linked")
	existing := evidence(o, "existing")
	existing.State = model.Unconfirmed
	if _, err := s.Process(t.Context(), existing, ""); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := s.DB().Exec("UPDATE confirmation_tasks SET state='manual_review',deadline=?", old).Error; err != nil {
		t.Fatal(err)
	}
	batch := make([]model.Transaction, 131)
	for i := range batch {
		tx := evidence(o, fmt.Sprint("missing-", i))
		tx.State = model.Unconfirmed
		if i != 130 {
			tx.Units++
		}
		batch[i] = tx
	}
	batch[129].OccurredAt = old.Add(-ConfirmationWait)
	if err := s.DB().CreateInBatches(&batch, 60).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := backfillConfirmationTasks(s.DB()); err != nil {
			t.Fatal(err)
		}
		var tasks []model.ConfirmationTask
		if err := s.DB().Find(&tasks).Error; err != nil || len(tasks) != 132 {
			t.Fatal(len(tasks), err)
		}
		for _, task := range tasks {
			switch task.EventID {
			case existing.EventID, batch[129].EventID:
				if task.State != "manual_review" || !task.Deadline.Equal(old) {
					t.Fatal(task)
				}
			case batch[130].EventID:
				if task.State != "pending" || task.OrderID == nil || *task.OrderID != o.ID || !task.Deadline.Equal(o.ExpiresAt.Add(LateVisibilityWindow)) {
					t.Fatal(task)
				}
			default:
				if task.OrderID != nil || task.State != "pending" || !task.Deadline.Equal(task.OccurredAt.Add(ConfirmationWait)) {
					t.Fatal(task)
				}
			}
		}
	}
}

// Time the schema checks for a partially restored database with current
// tables but an older version marker. All version-specific repairs still run.
func BenchmarkUpgradeSchema(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		if err := s.DB().Exec("PRAGMA user_version=8").Error; err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := runSchemaMigrations(s.DB(), 8, schemaMigrations); err != nil {
			b.Fatal(err)
		}
	}
	var version int
	if err := s.DB().Raw("PRAGMA user_version").Scan(&version).Error; err != nil || version != currentSchemaVersion {
		b.Fatal(version, err)
	}
}
