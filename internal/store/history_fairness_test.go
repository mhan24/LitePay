package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
)

func TestHistoricalSchedulingOrdersByInstant(t *testing.T) {
	for _, priority := range []int{1, 2} {
		t.Run(fmt.Sprint(priority), func(t *testing.T) {
			s := testStore(t)
			for id, stamp := range []string{
				"2026-11-30 00:10:00Z",
				"2026-11-30 08:00:00.000000002+08:00",
				"2026-11-30 08:00:00.000000001 +0800 CST",
				"2026-11-30 00:00:00 -0500 EST",
			} {
				if err := s.DB().Exec("INSERT INTO historical_scans(id,provider,state,priority,updated_at) VALUES(?,'okx','pending',?,?)", id+1, priority, stamp).Error; err != nil {
					t.Fatal(err)
				}
			}
			for _, want := range []uint{3, 2, 1, 4} {
				job, err := s.NextHistoricalScan(t.Context(), "okx")
				if err != nil || job.ID != want {
					t.Fatalf("next job %d, want %d, err %v", job.ID, want, err)
				}
				if err := s.DB().Model(&job).Update("state", "completed").Error; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestHistoricalSchedulingBoundsAllQueuesAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fair.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	insert := func(provider string, priority int) model.HistoricalScan {
		q := model.HistoricalScan{Provider: provider, Receiver: "receiver", Priority: priority, Automatic: priority != 1, From: now.Add(-time.Hour), To: now, Cursor: now.Add(-time.Hour), State: "pending", Operator: "test", Reason: "fairness", UpdatedAt: now}
		if err := s.DB().Create(&q).Error; err != nil {
			t.Fatal(err)
		}
		return q
	}
	manual := insert("binance", 1)
	routine := insert("binance", 0)
	manualSteps := 0
	routineSteps := 0
	sequence := []int{}
	for step := range 16 {
		insert("binance", 2) // Continuous replenishment, even after all final tasks complete.
		q, e := s.NextHistoricalScan(ctx, "binance")
		if e != nil {
			t.Fatal(e)
		}
		sequence = append(sequence, q.Priority)
		if q.ID == manual.ID {
			manualSteps++
			if step%8 != 3 {
				t.Fatal("manual slot missed", step)
			}
		}
		if q.ID == routine.ID {
			routineSteps++
			if step%8 != 7 {
				t.Fatal("routine slot missed", step)
			}
		}
		// A manual scan takes two pages; continued final arrivals cannot prevent completion.
		if q.ID == manual.ID && manualSteps == 2 || q.ID == routine.ID && routineSteps == 2 || q.Priority == 2 {
			s.DB().Model(&q).Update("state", "completed")
		} else {
			s.DB().Model(&q).Update("updated_at", time.Now())
		}
		// Do not allow restarting the service to reset final-task preference.
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		s, e = Open(path)
		if e != nil {
			t.Fatal(e)
		}
	}
	defer s.Close()
	if manualSteps != 2 || routineSteps != 2 {
		t.Fatal(sequence)
	}
	other := insert("okx", 2)
	q, err := s.NextHistoricalScan(ctx, "okx")
	if err != nil || q.ID != other.ID {
		t.Fatal(q, err)
	}
	t.Log(fmt.Sprint("dispatch priorities: ", sequence, "; manual completes within 12 dispatches under continuous final work"))
}

func TestHistoricalSchedulingRejectsInvalidTurn(t *testing.T) {
	s := testStore(t)
	for _, turn := range []int{-1, 8} {
		cursor := model.ScanCursor{Provider: "okx", HistoricalTurn: turn}
		if err := s.DB().Save(&cursor).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := s.NextHistoricalScan(t.Context(), cursor.Provider); err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("turn %d: %v", turn, err)
		}
	}
}

func TestHistoricalDispatchMixedOffsetsAndIdenticalStamps(t *testing.T) {
	s := testStore(t)
	for i, stamp := range []string{
		"2026-11-10T01:00:00.000000002-04:00",
		"2026-11-10T13:00:00.000000001+08:00",
		"2026-11-10T13:00:00.000000001+08:00",
		"2026-11-10T05:00:00.000000001Z",
	} {
		if err := s.DB().Exec("INSERT INTO historical_scans(id,provider,state,priority,updated_at) VALUES(?,'okx','pending',1,?)", i+1, stamp).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []uint{2, 3, 4, 1} {
		job, err := s.NextHistoricalScan(t.Context(), "okx")
		if err != nil || job.ID != want {
			t.Fatal(job, want, err)
		}
		if err := s.DB().Model(&job).Update("state", "completed").Error; err != nil {
			t.Fatal(err)
		}
	}
}

func TestManualScanWindowsAndCheckpoint(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "manual")
	base := time.Now().Add(-time.Hour).In(time.FixedZone("east", 10*3600))
	expiry := base.Add(30*time.Minute + time.Nanosecond)
	if err := s.DB().Exec("UPDATE payment_attempts SET selected_at=?, expires_at=? WHERE order_id=?", base.String(), expiry.Format(time.RFC3339Nano), o.ID).Error; err != nil {
		t.Fatal(err)
	}
	next := time.Now().Add(time.Hour)
	extra := model.PaymentAttempt{OrderID: o.ID, Provider: o.Provider, Receiver: o.Receiver, SelectedAt: next, ExpiresAt: next.Add(time.Hour)}
	if err := s.DB().Create(&extra).Error; err != nil {
		t.Fatal(err)
	}
	for _, reason := range []string{"original", "duplicate"} {
		if err := s.RequestHistoricalScan(ctx, o.TradeNo, "operator", reason); err != nil {
			t.Fatal(err)
		}
	}
	var jobs []model.HistoricalScan
	if err := s.DB().Order("attempt_id").Find(&jobs).Error; err != nil || len(jobs) != 2 {
		t.Fatal(jobs, err)
	}
	if !jobs[0].From.Equal(base) || !jobs[0].To.Equal(expiry) || !jobs[1].To.Equal(next) || !jobs[1].From.Equal(next) {
		t.Fatal(jobs)
	}
	for _, job := range jobs {
		if job.Reason != "original" || job.ChunkMillis != 3600000 || !job.Cursor.Equal(job.From) || job.Priority != 1 {
			t.Fatal(job)
		}
		done := job
		done.State, done.Cursor, done.Pages, done.Reason = "completed", job.To, 1, "changed"
		if err := s.SaveHistoricalScan(ctx, job, done, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveHistoricalScan(ctx, job, done, nil); err == nil {
			t.Fatal("stale checkpoint saved")
		}
		var got model.HistoricalScan
		if err := s.DB().First(&got, job.ID).Error; err != nil || got.Reason != "original" || got.Pages != 1 || !got.Cursor.Equal(job.To) || got.State != "completed" {
			t.Fatal(got, err)
		}
	}
}
