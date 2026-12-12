package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"litepay/internal/model"
)

func TestRestoredScanCursor(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	at := time.Now().Add(-time.Hour).In(time.FixedZone("historic-east", 19800))
	if err := s.DB().Exec("INSERT INTO scan_cursors(provider,scanned_until,last_success,pending_at) VALUES(?,?,?,?)",
		"okx", at.String(), at.Add(time.Nanosecond).String(), at.Add(-time.Nanosecond).String()).Error; err != nil {
		t.Fatal(err)
	}
	c, err := s.Cursor(ctx, "okx")
	if err != nil || !c.ScannedUntil.Equal(at) || !c.LastSuccess.Equal(at.Add(time.Nanosecond)) || !c.PendingAt.Equal(at.Add(-time.Nanosecond)) {
		t.Fatalf("restored cursor: %+v, %v", c, err)
	}
	if due, err := s.ScanDue(ctx, "okx"); err != nil || !due {
		t.Fatal("overdue scan", due, err)
	}
	next := at.Add(time.Nanosecond)
	if err := s.ScanResult(ctx, "okx", next, nil); err != nil {
		t.Fatal(err)
	}
	if c, err = s.Cursor(ctx, "okx"); err != nil || !c.ScannedUntil.Equal(next) {
		t.Fatal("cursor did not advance", c, err)
	}
	if err := s.DB().Exec("UPDATE scan_cursors SET scanned_until='invalid' WHERE provider='okx'").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ScanResult(ctx, "okx", next, nil); err == nil {
		t.Fatal("overwrote unreadable coverage")
	}
}

func TestClockRollbackRescansAndReplacesFutureCursor(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	now := time.Now()
	future := now.Add(time.Hour)
	if err := s.DB().Create(&model.ScanCursor{Provider: "binance", LastSuccess: future, ScannedUntil: future}).Error; err != nil {
		t.Fatal(err)
	}
	if due, err := s.ScanDue(ctx, "binance"); err != nil || !due {
		t.Fatal("clock rollback suppressed idle scan", due, err)
	}
	if err := s.ScanResult(ctx, "binance", future, nil); err == nil {
		t.Fatal("accepted scan coverage beyond current time")
	}
	for _, end := range []time.Time{now, now.Add(-time.Minute)} {
		if err := s.ScanResult(ctx, "binance", end, nil); err != nil {
			t.Fatal(err)
		}
		cursor, err := s.Cursor(ctx, "binance")
		if err != nil || !cursor.ScannedUntil.Equal(now) {
			t.Fatal("rescan lost its current coverage", cursor, err)
		}
	}
}

func TestDatabaseSingleInstanceLockAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "payments.db")
	one, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if two, err := Open(path); err == nil {
		two.Close()
		t.Fatal("second payment instance obtained same DB")
	}
	if err = one.Close(); err != nil {
		t.Fatal(err)
	}
	two, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	two.Close()
}

func TestGatewayRejectsInvalidLockBeforeOpeningDatabase(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "payments.db")
			lock, other := path+".lock", filepath.Join(dir, "other")
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(other, lock)
			case "hardlink":
				if err = os.WriteFile(other, nil, 0600); err == nil {
					err = os.Link(other, lock)
				}
			case "fifo":
				err = syscall.Mkfifo(lock, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if s, err := Open(path); err == nil {
				s.Close()
				t.Error("gateway accepted invalid lock")
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Error("gateway created a database")
			}
			if kind == "symlink" {
				if _, err := os.Lstat(other); !errors.Is(err, os.ErrNotExist) {
					t.Error("gateway created the symlink target")
				}
			}
		})
	}
}

func TestConfirmationRechecksAcrossTimeZones(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	now := time.Now()
	if err := s.ScanResult(ctx, "okx", now, nil); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-time.Hour)
	tx := model.Transaction{Provider: "okx", EventID: "pending", State: model.Unconfirmed, OccurredAt: at}
	if _, err := s.Process(ctx, tx, ""); err != nil {
		t.Fatal(err)
	}
	_, zone := now.Zone()
	for _, tc := range []struct {
		remaining time.Duration
		offset    int
		want      bool
	}{{time.Hour, zone - 4*3600, true}, {-time.Hour, zone + 4*3600, false}} {
		deadline := now.Add(tc.remaining).In(time.FixedZone("previous", tc.offset))
		if err := s.DB().Exec("UPDATE confirmation_tasks SET deadline=? WHERE provider=? AND event_id=?", deadline, tx.Provider, tx.EventID).Error; err != nil {
			t.Fatal(err)
		}
		if due, err := s.ScanDue(ctx, tx.Provider); err != nil || due != tc.want {
			t.Errorf("deadline %v: scan due %t, %v", deadline, due, err)
		}
		times, err := s.PendingTimes(ctx, tx.Provider, "", 10)
		if err != nil || tc.want && (len(times) != 1 || !times[0].Equal(at)) || !tc.want && len(times) != 0 {
			t.Errorf("deadline %v: recheck times %v, %v", deadline, times, err)
		}
	}
}

func TestPendingTimePageUsesOrderedIndex(t *testing.T) {
	s := testStore(t)
	for _, seek := range []bool{false, true} {
		query, args := pendingTimesSQL, []any{"okx", time.Now()}
		if seek {
			query += " AND occurred_at>?"
			args = append(args, "2024-01-01")
		}
		var plan []struct{ Detail string }
		if err := s.DB().Raw("EXPLAIN QUERY PLAN "+query+pendingTimeOrder, append(args, 10)...).Scan(&plan).Error; err != nil {
			t.Fatal(err)
		}
		if len(plan) == 0 || !strings.Contains(plan[0].Detail, "idx_confirmation_pending_time") ||
			seek && !strings.Contains(plan[0].Detail, "occurred_at>?") {
			t.Fatal(plan)
		}
		for _, step := range plan {
			if strings.Contains(step.Detail, "TEMP B-TREE") {
				t.Fatal(plan)
			}
		}
	}
}

func TestConfirmationDeadlineDoesNotSlideOrPermitLateClaim(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "deadline")
	tx := evidence(o, "pending")
	tx.State = model.Unconfirmed
	if _, err := s.Process(ctx, tx, ""); err != nil {
		t.Fatal(err)
	}
	var before, after model.ConfirmationTask
	s.DB().First(&before)
	if _, err := s.Process(ctx, tx, ""); err != nil {
		t.Fatal(err)
	}
	s.DB().First(&after)
	if !after.Deadline.Equal(before.Deadline) {
		t.Fatal("deadline slides on duplicate scans")
	}
	s.DB().Model(&model.ConfirmationTask{}).Where("event_id = ?", tx.EventID).Update("deadline", time.Now().Add(-time.Second))
	tx.State = model.Confirmed
	result, err := s.Process(ctx, tx, "")
	if err != nil || result != "confirmation_review_required" {
		t.Fatal(result, err)
	}
	fresh, _ := s.GetByTradeNo(ctx, o.TradeNo)
	if fresh.Status != model.Ready {
		t.Fatal("late confirmation automatically claimed")
	}
}

func TestCallbackBudgetSurvivesSettingsChanges(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "fixed-budget")
	if _, err := s.Process(ctx, evidence(o, "budget-event"), ""); err != nil {
		t.Fatal(err)
	}
	send := func(configuredLimit, wantLimit int) {
		t.Helper()
		task, _, err := s.ReserveCallback(ctx, configuredLimit, 10)
		if err != nil || task.AttemptLimit != wantLimit {
			t.Fatalf("reservation with configured limit %d: %+v, %v", configuredLimit, task, err)
		}
		if err := s.FinishCallback(ctx, *task, 503, false, "temporary", 0); err != nil {
			t.Fatal(err)
		}
	}
	send(2, 2)
	if err := s.RetryCallback(ctx, o.TradeNo, "operator", "attempt still pending", 1); err == nil {
		t.Fatal("lower global limit prematurely reopened the retry budget")
	}
	send(1, 2)
	if err := s.RetryCallback(ctx, o.TradeNo, "operator", "verified delivery", 1); err != nil {
		t.Fatal(err)
	}
	send(10, 3)
	if _, _, err := s.ReserveCallback(ctx, 10, 10); err == nil {
		t.Fatal("higher global limit extended the manually authorized batch")
	}
}

func TestCallbackExhaustionAuditedRecoveryAndIdempotency(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	o := readyOrder(t, s, "callback-recovery")
	if _, err := s.Process(ctx, evidence(o, "recovery-deposit"), ""); err != nil {
		t.Fatal(err)
	}
	task, _, err := s.ReserveCallback(ctx, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RetryCallback(ctx, o.TradeNo, "operator", "verified no delivery", 1); err == nil {
		t.Fatal("in-flight recovery allowed")
	}
	if err = s.FinishCallback(ctx, *task, 503, false, "temporary", 0); err != nil {
		t.Fatal(err)
	}
	var state model.Callback
	s.DB().First(&state)
	if state.State != "exhausted" {
		t.Fatal(state.State)
	}
	if err = s.RetryCallback(ctx, o.TradeNo, "operator", "", 1); err == nil {
		t.Fatal("unaudited retry allowed")
	}
	if err = s.RetryCallback(ctx, o.TradeNo, "operator", "verified no delivery", 1); err != nil {
		t.Fatal(err)
	}
	if err = s.RetryCallback(ctx, o.TradeNo, "operator", "duplicate click", 1); err == nil {
		t.Fatal("recovery click duplicated budget")
	}
	next, order, err := s.ReserveCallback(ctx, 1, 10)
	if err != nil || next.Attempts != 2 || order.TradeNo != o.TradeNo {
		t.Fatal(next, err)
	}
	// A delayed completion from the old attempt cannot acknowledge the new reservation.
	s.FinishCallback(ctx, *task, 200, true, "", 0)
	s.DB().First(&state)
	if state.DeliveredAt != nil {
		t.Fatal("stale callback acknowledged new lease")
	}
	if err = s.FinishCallback(ctx, *next, 200, true, "", 0); err != nil {
		t.Fatal(err)
	}
	if err = s.RetryCallback(ctx, o.TradeNo, "operator", "already delivered", 1); err == nil {
		t.Fatal("acknowledged task requeued")
	}
	var logs, audits, claims int64
	s.DB().Model(&model.NotifyLog{}).Count(&logs)
	s.DB().Model(&model.CallbackRecovery{}).Count(&audits)
	s.DB().Model(&model.Transaction{}).Where("order_id = ?", o.ID).Count(&claims)
	if logs != 2 || audits != 1 || claims != 1 {
		t.Fatal(logs, audits, claims)
	}
}

func TestFilePragmasSurviveConnectionReplacementAndEscapedPaths(t *testing.T) {
	for _, filename := range []string{"payments.db", "支付 ?#%&+; file.db"} {
		t.Run(filename, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), filename)
			st, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			db, err := st.DB().DB()
			if err != nil {
				t.Fatal(err)
			}
			if db.Stats().MaxOpenConnections != 1 {
				t.Fatal("connection limit changed")
			}
			if err := st.DB().Create(&model.Credential{Name: "connection-fixture", Value: "retained"}).Error; err != nil {
				t.Fatal(err)
			}
			for range 2 {
				conn, err := db.Conn(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				for _, query := range []string{"PRAGMA foreign_keys=OFF", "PRAGMA secure_delete=OFF", "PRAGMA busy_timeout=37", "PRAGMA journal_mode=DELETE"} {
					if _, err := conn.ExecContext(context.Background(), query); err != nil {
						t.Fatal(err)
					}
				}
				if err := conn.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(err, driver.ErrBadConn) {
					t.Fatal("connection was not discarded", err)
				}
				if err := conn.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
					t.Fatal(err)
				}
				for _, check := range []struct {
					query string
					want  int
				}{{"PRAGMA foreign_keys", 1}, {"PRAGMA secure_delete", 1}, {"PRAGMA busy_timeout", 5000}} {
					var got int
					if err := db.QueryRow(check.query).Scan(&got); err != nil || got != check.want {
						t.Fatalf("replacement connection %s=%d, want %d: %v", check.query, got, check.want, err)
					}
				}
				var mode string
				if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
					t.Fatal("WAL not restored", mode, err)
				}
				var value string
				if err := db.QueryRow("SELECT value FROM credentials WHERE name = ?", "connection-fixture").Scan(&value); err != nil || value != "retained" {
					t.Fatal("replacement opened a different database", value, err)
				}
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal("escaped database path was changed", err)
			}
			if _, err := db.Exec("CREATE TABLE pragma_parent (id INTEGER PRIMARY KEY)"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("CREATE TABLE pragma_child (parent_id INTEGER REFERENCES pragma_parent(id))"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("INSERT INTO pragma_child(parent_id) VALUES (42)"); err == nil {
				t.Fatal("replacement connection ignored foreign key constraint")
			}
		})
	}
}

func TestOpenRestrictsDatabaseAndJournalPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0600 {
			t.Errorf("%s permissions %o, want 600", filepath.Base(file), perm)
		}
	}
}

func TestExpiredCallbackLeaseCannotStartDelivery(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	o := readyOrder(t, s, "expired-lease")
	if _, err := s.Process(ctx, evidence(o, "lease-payment"), ""); err != nil {
		t.Fatal(err)
	}
	task, _, err := s.ReserveCallback(ctx, 5, 10)
	if err != nil {
		t.Fatal(err)
	}
	if stats, err := s.QueueStats(ctx); err != nil || stats.CallbackInFlight != 1 {
		t.Fatalf("live lease not counted as in flight: %+v, %v", stats, err)
	}
	task.LeaseUntil = time.Now().Add(-time.Second)
	if err := s.DB().Model(task).Update("lease_until", task.LeaseUntil).Error; err != nil {
		t.Fatal(err)
	}
	if stats, err := s.QueueStats(ctx); err != nil || stats.CallbackInFlight != 0 {
		t.Fatalf("expired lease still counted as in flight: %+v, %v", stats, err)
	}
	if allowed, err := s.CallbackCanSend(ctx, *task); err != nil || allowed {
		t.Fatalf("send with expired lease allowed=%v err=%v", allowed, err)
	}
}

func TestReopenReplacesFullCallbackDueIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "callbacks.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"DROP INDEX IF EXISTS idx_callbacks_pending",
		"CREATE INDEX IF NOT EXISTS idx_callbacks_next_at ON callbacks(next_at)",
	} {
		if err := s.DB().Exec(statement).Error; err != nil {
			s.Close()
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var partial, obsolete int
	if err := s.DB().Raw("SELECT count(*) FROM pragma_index_list('callbacks') WHERE name='idx_callbacks_pending' AND partial=1").Scan(&partial).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Raw("SELECT count(*) FROM pragma_index_list('callbacks') WHERE name='idx_callbacks_next_at'").Scan(&obsolete).Error; err != nil {
		t.Fatal(err)
	}
	if partial != 1 || obsolete != 0 {
		t.Fatalf("pending indexes=%d, obsolete indexes=%d", partial, obsolete)
	}
}
