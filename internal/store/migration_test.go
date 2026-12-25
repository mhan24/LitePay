package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"litepay/internal/model"
)

func TestOpenRejectsUnrelatedDatabaseWithSupportedVersion(t *testing.T) {
	for _, tc := range []struct {
		name, journal, schema string
		version               int
	}{
		{"commerce", "delete", "CREATE TABLE orders (id INTEGER PRIMARY KEY); PRAGMA user_version=10", 10},
		{"active_wal", "wal", "CREATE TABLE orders (id INTEGER PRIMARY KEY); PRAGMA user_version=10", 10},
		{"metadata_only", "delete", "PRAGMA application_id=12341234", 0},
		{"view_only", "delete", "CREATE VIEW sqliteXorders AS SELECT 1", 0},
		{"reporting_views", "delete", "CREATE VIEW orders AS SELECT 1 trade_no, 2 out_trade_no, 3 origin_units; CREATE VIEW transactions AS SELECT 1 provider, 2 event_id; PRAGMA user_version=17", 17},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "other.db")
			other, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			other.SetMaxOpenConns(1)
			if _, err := other.Exec("PRAGMA journal_mode=" + tc.journal + "; PRAGMA wal_autocheckpoint=0"); err != nil {
				t.Fatal(err)
			}
			if _, err := other.Exec(tc.schema); err != nil {
				t.Fatal(err)
			}
			var before int
			if err := other.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&before); err != nil {
				t.Fatal(err)
			}
			files := []string{path}
			if tc.journal == "wal" {
				// The latest schema is still in the writer's WAL.
				files = append(files, path+"-wal", path+"-shm")
			}
			for _, file := range files {
				if err := os.Chmod(file, 0644); err != nil {
					t.Fatal(err)
				}
			}
			for _, open := range []func(string) (*Store, error){OpenExisting, Open} {
				if s, err := open(path); err == nil {
					s.Close()
					t.Fatal("unrelated database accepted for migration")
				}
				for _, file := range files {
					if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0644 {
						t.Fatalf("permissions changed for %s: %v, %v", filepath.Base(file), info, err)
					}
				}
			}
			if err := other.Close(); err != nil {
				t.Fatal(err)
			}
			fresh, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer fresh.Close()
			var version, objects int
			var journal string
			if err := fresh.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != tc.version {
				t.Fatalf("version=%d err=%v", version, err)
			}
			if err := fresh.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&objects); err != nil || objects != before {
				t.Fatalf("objects=%d err=%v", objects, err)
			}
			if err := fresh.QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil || journal != tc.journal {
				t.Fatalf("journal mode=%q err=%v", journal, err)
			}
		})
	}
}

func TestOpenExistingRecoversHotRollbackJournal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode=DELETE; PRAGMA cache_size=8;
		CREATE TABLE fixture(id INTEGER PRIMARY KEY, value INTEGER, body BLOB);
		WITH RECURSIVE ids(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM ids WHERE n<120)
		INSERT INTO fixture SELECT n,1,zeroblob(8192) FROM ids`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE fixture SET value=2,body=randomblob(8192)"); err != nil {
		t.Fatal(err)
	}
	// Copy the quiescent, uncommitted files to reproduce the on-disk state after a crash.
	crashed := filepath.Join(dir, "crashed.db")
	for _, suffix := range []string{"", "-journal"} {
		data, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(crashed+suffix, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	recovered, err := OpenExisting(crashed)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	var count int
	if err := recovered.DB().Raw("SELECT count(*) FROM fixture WHERE value=1").Scan(&count).Error; err != nil || count != 120 {
		t.Fatalf("committed rows after recovery=%d, err=%v", count, err)
	}
}

func TestVersion8CallbacksAndEvidenceMigrateWithoutLosingRetryBudget(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o := readyOrder(t, s, "old-paid")
	if _, err = s.Process(ctx, evidence(o, "old-evidence"), ""); err != nil {
		t.Fatal(err)
	}
	// Recreate exactly the previous callback table; new fields must migrate as non-NULL defaults.
	if err = s.DB().Exec("DROP TABLE callbacks").Error; err != nil {
		t.Fatal(err)
	}
	if err = s.DB().Exec("CREATE TABLE callbacks (order_id integer PRIMARY KEY, attempts integer, next_at datetime, delivered_at datetime, last_error text, updated_at datetime)").Error; err != nil {
		t.Fatal(err)
	}
	if err = s.DB().Exec("INSERT INTO callbacks (order_id, attempts, next_at, last_error) VALUES (?,5,?,?)", o.ID, time.Now().Add(-time.Hour), "old-failure").Error; err != nil {
		t.Fatal(err)
	}
	s.DB().Exec("PRAGMA user_version=8")
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var task model.Callback
	if err = s.DB().First(&task).Error; err != nil || task.AttemptBase != 0 || task.Attempts != 5 || task.State != "queued" {
		t.Fatal(task, err)
	}
	if _, _, err = s.ReserveCallback(ctx, 5, 10); err == nil {
		t.Fatal("exhausted legacy callback retried without authorization")
	}
	if err = s.DB().First(&task).Error; err != nil || task.State != "exhausted" {
		t.Fatal("legacy terminal state not persisted", task, err)
	}
	if err = s.RetryCallback(ctx, o.TradeNo, "operator", "legacy failure verified", 5); err != nil {
		t.Fatal(err)
	}
	next, _, err := s.ReserveCallback(ctx, 5, 10)
	if err != nil || next.Attempts != 6 || next.AttemptLimit != 10 {
		t.Fatal(next, err)
	}
}

func TestMigrationRecoversPreexistingTaskSelectionWithoutGuessing(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "reselect.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	old := readyOrder(t, s, "legacy-reselect")
	event := evidence(old, "old-linked")
	event.State = model.Unconfirmed
	if _, err = s.Process(ctx, event, ""); err != nil {
		t.Fatal(err)
	}
	allowSelectionFixture(t, s, old.TradeNo)
	if _, err = s.Select(ctx, old.TradeNo, "okx", "USDC", "new-receiver", 2, 10000, 10000, 99, 120); err != nil {
		t.Fatal(err)
	}
	// Simulate schema 9, which had the task association but no immutable instruction table.
	if err = s.DB().Exec("DELETE FROM payment_attempts").Error; err != nil {
		t.Fatal(err)
	}
	s.DB().Exec("PRAGMA user_version=9")
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var recovered model.PaymentAttempt
	if err = s.DB().Where("recovered_from_event = ?", event.EventID).First(&recovered).Error; err != nil {
		t.Fatal(err)
	}
	event.State = model.Confirmed
	if result, err := s.Process(ctx, event, ""); err != nil || result != "paid" {
		t.Fatal(result, err)
	}
	fresh, _ := s.GetByTradeNo(ctx, old.TradeNo)
	if fresh.Provider != old.Provider {
		t.Fatal("legacy task instruction lost")
	}
}

func TestRestartRetainsLegacyAmountUntilSettlementEnds(t *testing.T) {
	for _, version := range []string{"9", "17"} {
		t.Run(version, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy-slot.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			o := readyOrder(t, s, "closed")
			expired := time.Now().Add(-time.Hour)
			selected := expired.Add(-time.Minute)
			if err := s.DB().Model(o).Updates(map[string]any{"selected_at": selected, "expires_at": expired}).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.Cancel(t.Context(), o.TradeNo); err != nil {
				t.Fatal(err)
			}
			if version == "9" {
				for _, stmt := range []string{"DROP TABLE payment_attempts", "DELETE FROM slots", "PRAGMA user_version=9"} {
					if err := s.DB().Exec(stmt).Error; err != nil {
						t.Fatal(err)
					}
				}
			} else {
				if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Updates(map[string]any{"selected_at": selected, "expires_at": expired, "settle_until": expired.Add(LateVisibilityWindow)}).Error; err != nil {
					t.Fatal(err)
				}
				if err := s.DB().Model(&model.Slot{}).Where("units=?", o.PayUnits).Update("expires_at", expired.Add(2*time.Minute)).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = OpenExisting(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			fresh := readyOrder(t, s, "new")
			if fresh.PayUnits == o.PayUnits {
				t.Fatal("reissued a legacy amount during its settlement window", fresh.PayAmount())
			}
			var hold model.Slot
			if err := s.DB().First(&hold, "provider=? AND currency=? AND units=?", o.Provider, o.Currency, o.PayUnits).Error; err != nil || hold.OrderID != nil || !hold.ExpiresAt.Equal(expired.Add(LateVisibilityWindow)) {
				t.Fatal(hold, err)
			}
			if err := s.DB().Model(&model.Slot{}).Where("order_id=?", fresh.ID).Update("expires_at", expired).Error; err != nil {
				t.Fatal(err)
			}
			if err := migratePaymentAttempts(s.DB()); err != nil {
				t.Fatal(err)
			}
			var active model.Slot
			if err := s.DB().First(&active, "order_id=?", fresh.ID).Error; err != nil || active.Units != fresh.PayUnits || !active.ExpiresAt.Equal(fresh.ExpiresAt.Add(LateVisibilityWindow)) {
				t.Fatal("existing reservation changed owner or lost its deadline", active, err)
			}
		})
	}
}

func TestVersion8ConfirmationUsesOriginalOrderDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old-confirmation.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o := readyOrder(t, s, "old-confirmation")
	event := evidence(o, "old-unconfirmed")
	event.State = model.Unconfirmed
	if err := s.DB().Create(&event).Error; err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{"DROP TABLE payment_attempts", "DROP TABLE confirmation_tasks", "PRAGMA user_version=8"} {
		if err := s.DB().Exec(sql).Error; err != nil {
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
	checkTask := func() {
		t.Helper()
		var q model.ConfirmationTask
		if err := s.DB().Where("provider=? AND event_id=?", event.Provider, event.EventID).First(&q).Error; err != nil {
			t.Fatal(err)
		}
		if q.OrderID == nil || *q.OrderID != o.ID || q.State != "pending" || !q.Deadline.Equal(o.ExpiresAt.Add(LateVisibilityWindow)) {
			t.Fatalf("unconfirmed receipt lost its order or settlement deadline: %+v", q)
		}
	}
	checkTask()
	// A database upgraded by an earlier binary already contains the short, unlinked task.
	if err := s.DB().Model(&model.ConfirmationTask{}).Where("provider=? AND event_id=?", event.Provider, event.EventID).Updates(map[string]any{"order_id": nil, "deadline": event.OccurredAt.Add(ConfirmationWait)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	checkTask()
}

func TestVersion10ExpiryScheduleAndSelectionLimitsSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema10.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o := readyOrder(t, s, "v10-ready")
	// Remove new columns to exercise the actual additive migration.
	for _, column := range []string{"selection_changes", "last_selection_at", "next_expiry_check_at"} {
		if column == "next_expiry_check_at" {
			s.DB().Exec("DROP INDEX idx_order_expiry_due")
		}
		if err = s.DB().Migrator().DropColumn(&model.Order{}, column); err != nil {
			t.Fatal(err)
		}
	}
	s.DB().Exec("PRAGMA user_version=10")
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := s.GetByTradeNo(context.Background(), o.TradeNo)
	if err != nil || fresh.SelectionChanges != 1 || fresh.LastSelectionAt == nil || fresh.NextExpiryCheckAt.Before(o.ExpiresAt.Add(LateVisibilityWindow-time.Second)) {
		t.Fatal(fresh, err)
	}
	if _, err = s.Select(context.Background(), o.TradeNo, "okx", "USDC", "other", 2, 10000, 10000, 99, 120); err != ErrSelectionThrottled {
		t.Fatal("migration lost last selection", err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fresh, err = s.GetByTradeNo(context.Background(), o.TradeNo)
	if err != nil || fresh.SelectionChanges != 1 {
		t.Fatal(fresh, err)
	}
}

func TestVersion11HistoricalCheckpointMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema11.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o := readyOrder(t, s, "v11-history")
	var a model.PaymentAttempt
	s.DB().Where("order_id=?", o.ID).First(&a)
	job := model.HistoricalScan{Automatic: true, OrderID: o.ID, AttemptID: a.ID, Provider: a.Provider, Receiver: a.Receiver, From: a.SelectedAt, To: a.ExpiresAt, Cursor: a.SelectedAt, State: "pending", Operator: "system", Reason: "old range", Pages: 1, LT: "checkpoint"}
	s.DB().Create(&job)
	manual := job
	manual.ID = 0
	manual.Automatic = false
	s.DB().Create(&manual)
	if err = s.DB().Exec("DROP INDEX IF EXISTS idx_hist_dispatch; DROP INDEX IF EXISTS idx_hist_dispatch_stamp").Error; err != nil {
		t.Fatal(err)
	}
	for _, col := range []string{"priority", "chunk_millis"} {
		if err = s.DB().Migrator().DropColumn(&model.HistoricalScan{}, col); err != nil {
			t.Fatal(err)
		}
	}
	s.DB().Migrator().DropTable(&model.IntegrationHealth{})
	s.DB().Exec("PRAGMA user_version=11")
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var automatic, retained model.HistoricalScan
	s.DB().First(&automatic, job.ID)
	s.DB().First(&retained, manual.ID)
	if automatic.State != "superseded" || automatic.LT != "checkpoint" || automatic.Pages != 1 || retained.State != "pending" || retained.Priority != 1 || retained.LT != "checkpoint" || !retained.Cursor.Equal(job.Cursor) {
		t.Fatal(automatic, retained)
	}
}

func TestVersion12FairSchedulingIsAdditive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema12.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.DB().Create(&model.ScanCursor{Provider: "binance", ScannedUntil: now, LastSuccess: now, LastError: "retained"})
	if err = s.DB().Migrator().DropColumn(&model.ScanCursor{}, "historical_turn"); err != nil {
		t.Fatal(err)
	}
	s.DB().Exec("PRAGMA user_version=12")
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cursor, err := s.Cursor(context.Background(), "binance")
	if err != nil || cursor.HistoricalTurn != 0 || !cursor.ScannedUntil.Equal(now) || cursor.LastError != "retained" {
		t.Fatal(cursor, err)
	}
}

func TestVersion13RecoveryMigrationPreservesClaimsAndRequiresHandshake(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema13.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o := readyOrder(t, s, "v13-evidence")
	if _, err = s.Process(ctx, evidence(o, "v13-confirmed"), ""); err != nil {
		t.Fatal(err)
	}
	if err = s.DB().Create(&model.IntegrationHealth{Name: "dujiao_cancel_sync", Healthy: true, Source: "sqlite", ReportedAt: time.Now().Unix(), ReceivedAt: time.Now(), LastSuccessAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"generation", "missing"} {
		if err = s.DB().Migrator().DropColumn(&model.IntegrationHealth{}, column); err != nil {
			t.Fatal(err)
		}
	}
	s.DB().Migrator().DropTable(&model.GatewayRecovery{}, &model.CancellationIntent{})
	s.DB().Exec("PRAGMA user_version=13")
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fresh, err := s.GetByTradeNo(ctx, o.TradeNo)
	if err != nil || fresh.Status != model.Paid {
		t.Fatal(fresh, err)
	}
	var transactions, callbacks int64
	s.DB().Model(&model.Transaction{}).Where("order_id=?", o.ID).Count(&transactions)
	s.DB().Model(&model.Callback{}).Where("order_id=?", o.ID).Count(&callbacks)
	if transactions != 1 || callbacks != 1 {
		t.Fatal("migration lost payment ownership", transactions, callbacks)
	}
	r, err := s.Recovery(ctx)
	if err != nil || r.Acknowledged || len(r.Generation) != 32 {
		t.Fatal(r, err)
	}
	health, err := s.IntegrationHealth(ctx)
	if err != nil || health.Generation != "" || health.Missing != 0 {
		t.Fatal(health, err)
	}
}

func TestSchema14AddsDiscoveryHealthAndInvalidatesUnprovenHeartbeat(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema14.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o := readyOrder(t, s, "v14-payment")
	if _, err = s.Process(ctx, evidence(o, "v14-event"), ""); err != nil {
		t.Fatal(err)
	}
	r, _ := s.Recovery(ctx)
	health := model.IntegrationHealth{Name: "dujiao_cancel_sync", Generation: r.Generation, Healthy: true, ReportedAt: time.Now().Unix()}
	if err = s.AcknowledgeRecovery(ctx, r.Generation, true, health); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"discovery_pending", "discovery_lag_seconds"} {
		if err = s.DB().Migrator().DropColumn(&model.IntegrationHealth{}, name); err != nil {
			t.Fatal(err)
		}
	}
	s.DB().Exec("PRAGMA user_version=14")
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fresh, err := s.GetByTradeNo(ctx, o.TradeNo)
	if err != nil || fresh.Status != model.Paid {
		t.Fatal(fresh, err)
	}
	after, _ := s.Recovery(ctx)
	if after.Generation != r.Generation || !after.Acknowledged {
		t.Fatal("migration changed recovery identity", after)
	}
	current, err := s.IntegrationHealth(ctx)
	if err != nil || current.Healthy || current.DiscoveryPending != 0 || current.DiscoveryLagSeconds != 0 {
		t.Fatal(current, err)
	}
	if ready, e := s.PaymentOperationsReady(ctx); e != nil || ready {
		t.Fatal("pre-probe heartbeat released admission", ready, e)
	}
	health.ReportedAt++
	if err = s.AcknowledgeRecovery(ctx, r.Generation, true, health); err != nil {
		t.Fatal(err)
	}
	if ready, e := s.PaymentOperationsReady(ctx); e != nil || !ready {
		t.Fatal(ready, e)
	}
	var version int
	s.DB().Raw("PRAGMA user_version").Scan(&version)
	if version != currentSchemaVersion {
		t.Fatal(version)
	}
	var count int64
	s.DB().Model(&model.Callback{}).Where("order_id=?", o.ID).Count(&count)
	if count != 1 {
		t.Fatal(count)
	}
}

func TestSchema15BackfillsCanceledReceiptReviewWithoutClaimingFunds(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema15.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o := readyOrder(t, s, "v15-canceled-money")
	if err = s.Cancel(ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	event := evidence(o, "v15-canceled-event")
	if _, err = s.Process(ctx, event, ""); err != nil {
		t.Fatal(err)
	}
	recovery, _ := s.Recovery(ctx)
	s.DB().Migrator().DropTable(&model.CancellationReviewAudit{}, &model.CancellationReview{})
	s.DB().Exec("PRAGMA user_version=15")
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var review model.CancellationReview
	if err = s.DB().First(&review).Error; err != nil || review.OrderID != o.ID || review.State != "open" {
		t.Fatal(review, err)
	}
	var tx model.Transaction
	s.DB().First(&tx, "event_id=?", event.EventID)
	if tx.OrderID != nil || tx.AttemptID == nil || tx.State != model.Confirmed {
		t.Fatal(tx)
	}
	after, _ := s.Recovery(ctx)
	if after.Generation != recovery.Generation {
		t.Fatal("migration rotated recovery generation")
	}
	var callbacks int64
	s.DB().Model(&model.Callback{}).Count(&callbacks)
	if callbacks != 0 {
		t.Fatal("migration manufactured delivery")
	}
}

func TestSchema16BackfillsAdditionalCancellationReceiptAndPreservesRefundAudit(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema16.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o := readyOrder(t, s, "v16-extra-cancel")
	first, second := evidence(o, "v16-A"), evidence(o, "v16-B")
	for _, e := range []model.Transaction{first, second} {
		if _, err = s.Process(ctx, e, ""); err != nil {
			t.Fatal(err)
		}
	}
	s.CancelReference(ctx, o.TradeNo, o.OutTradeNo)
	if err = s.RecordCancellationRefund(ctx, o.TradeNo, first.Provider, first.EventID, "operator", "existing-refund-A", "original actual refund"); err != nil {
		t.Fatal(err)
	}
	// Reproduce schema 16's omission and premature terminal callback.
	if err = s.DB().Where("event_id=?", second.EventID).Delete(&model.CancellationReview{}).Error; err != nil {
		t.Fatal(err)
	}
	s.DB().Model(&model.Callback{}).Where("order_id=?", o.ID).Update("state", "canceled_refunded")
	recovery, _ := s.Recovery(ctx)
	s.DB().Exec("PRAGMA user_version=16")
	s.Close()
	for i := 0; i < 2; i++ {
		s, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		summary, e := s.CancellationReviewSummary(ctx, o.ID)
		if e != nil || summary.Total != 2 || summary.Pending != 1 || summary.Current() || summary.Generation != recovery.Generation {
			t.Fatal(summary, e)
		}
		var audits int64
		s.DB().Model(&model.CancellationReviewAudit{}).Count(&audits)
		if audits != 1 {
			t.Fatal("migration changed actual refund audit", audits)
		}
		var cb model.Callback
		s.DB().First(&cb, "order_id=?", o.ID)
		if cb.State != "merchant_review" {
			t.Fatal(cb)
		}
		var claim model.Transaction
		s.DB().First(&claim, "provider=? AND event_id=?", first.Provider, first.EventID)
		if claim.OrderID == nil || *claim.OrderID != o.ID {
			t.Fatal("original unique claim lost", claim)
		}
		var version int
		s.DB().Raw("PRAGMA user_version").Scan(&version)
		if version != currentSchemaVersion {
			t.Fatal(version)
		}
		s.Close()
	}
}

func TestFutureSchemaVersionRejectedAndTransactionalStepRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "future.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("PRAGMA user_version=99").Error; err != nil {
		t.Fatal(err)
	}
	s.Close()

	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "高于当前程序支持的最大版本") {
		t.Fatalf("expected future schema version rejection, got: %v", err)
	}

	// Verify table-driven migration executes each step in a transaction and rolls back on failure.
	txPath := filepath.Join(t.TempDir(), "tx-step.db")
	s, err = Open(txPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.DB().Exec("PRAGMA user_version=15").Error; err != nil {
		t.Fatal(err)
	}
	steps := []schemaMigration{
		{
			version: 16,
			apply: func(db *gorm.DB) error {
				return db.Create(&model.Credential{Name: "step16_ok", Value: "1"}).Error
			},
		},
		{
			version: 17,
			apply: func(db *gorm.DB) error {
				if err := db.Create(&model.Credential{Name: "step17_rolled_back", Value: "1"}).Error; err != nil {
					return err
				}
				return errors.New("simulated step 17 failure")
			},
		},
	}
	if err := runSchemaMigrations(s.DB(), 15, steps); err == nil {
		t.Fatal("expected failing step 17 to return error")
	}
	var version int
	s.DB().Raw("PRAGMA user_version").Scan(&version)
	if version != 16 {
		t.Fatalf("expected user_version to remain at committed step 16 after step 17 rollback, got %d", version)
	}
	var rolledBackCount int64
	s.DB().Model(&model.Credential{}).Where("name = ?", "step17_rolled_back").Count(&rolledBackCount)
	if rolledBackCount != 0 {
		t.Fatal("failed migration step was not rolled back")
	}
}

func TestCurrentSchemaRestartRepairsMissingConfirmationAndPaymentState(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "repair.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o := readyOrder(t, s, "restart-unconfirmed")
	event := evidence(o, "missing-confirmation")
	event.State = model.Unconfirmed
	if _, err := s.Process(ctx, event, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Where("provider = ? AND event_id = ?", event.Provider, event.EventID).Delete(&model.ConfirmationTask{}).Error; err != nil {
		t.Fatal(err)
	}
	// Simulate partially restored instructions and expiry metadata at the current schema version.
	if err := s.DB().Where("order_id = ?", o.ID).Delete(&model.PaymentAttempt{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.Order{}).Where("id = ?", o.ID).Updates(map[string]any{"selection_changes": 0, "last_selection_at": nil, "next_expiry_check_at": nil}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var deadline time.Time
	for i := 0; i < 2; i++ {
		s, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var version int
		if err := s.DB().Raw("PRAGMA user_version").Scan(&version).Error; err != nil || version != currentSchemaVersion {
			t.Fatal(version, err)
		}
		var task model.ConfirmationTask
		if err := s.DB().Where("provider = ? AND event_id = ?", event.Provider, event.EventID).First(&task).Error; err != nil {
			t.Fatal(err)
		}
		if task.OrderID == nil || *task.OrderID != o.ID || task.State != "pending" {
			t.Fatal("task association not repaired", task)
		}
		if i == 0 {
			deadline = task.Deadline
		} else if !deadline.Equal(task.Deadline) {
			t.Fatal("restart extended confirmation deadline")
		}
		fresh, err := s.GetByTradeNo(ctx, o.TradeNo)
		if err != nil || fresh.SelectionChanges != 1 || fresh.LastSelectionAt == nil || fresh.NextExpiryCheckAt.Before(o.ExpiresAt.Add(LateVisibilityWindow-time.Second)) {
			t.Fatal(fresh, err)
		}
		for _, table := range []any{&model.ConfirmationTask{}, &model.PaymentAttempt{}} {
			var count int64
			if err := s.DB().Model(table).Count(&count).Error; err != nil || count != 1 {
				t.Fatal("repair duplicated records", count, err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRestartRestoresCurrentSelectionBesideOlderAttempts(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "partial-restore.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o := readyOrder(t, s, "two-attempts")
	allowSelectionFixture(t, s, o.TradeNo)
	current, err := s.Select(ctx, o.TradeNo, "okx", "USDC", "second-account", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Where("order_id=? AND provider=?", o.ID, current.Provider).Delete(&model.PaymentAttempt{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if result, err := s.Process(ctx, evidence(current, "current-deposit"), ""); err != nil || result != "paid" {
		t.Fatal(result, err)
	}
	var count int64
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Count(&count).Error; err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestRestartDoesNotCreateInstructionsFromConflictingEvidence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conflicting-evidence.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	o := readyOrder(t, s, "conflicting-evidence")
	tx := evidence(o, "pending")
	tx.State = model.Unconfirmed
	if result, err := s.Process(ctx, tx, ""); err != nil || result != model.Unconfirmed {
		t.Fatal(result, err)
	}
	tx.Currency = "USDC"
	tx.Units++
	tx.State = model.Confirmed
	if result, err := s.Process(ctx, tx, ""); err != nil || result != model.Ambiguous {
		t.Fatal(result, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var count int64
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("restart recovered an unsupported instruction, count=%d err=%v", count, err)
	}
	tx.EventID, tx.Reference = "new-payment", "new-reference"
	if result, err := s.Process(ctx, tx, ""); err != nil || result != "no_match" {
		t.Fatal(result, err)
	}
	// Simulate an instruction already persisted by an older repair.
	a := model.PaymentAttempt{OrderID: o.ID, Provider: tx.Provider, Receiver: tx.Receiver,
		Currency: tx.Currency, Units: tx.Units, SelectedAt: tx.OccurredAt, ExpiresAt: o.ExpiresAt,
		SettleUntil: o.ExpiresAt.Add(LateVisibilityWindow), RecoveredFromEvent: "pending"}
	if err := s.DB().Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	if result, err := s.Process(ctx, tx, ""); err != nil || result != "unverified_attempt" {
		t.Fatal(result, err)
	}
	if err := s.ReconcilePayment(ctx, o.TradeNo, tx.Provider, tx.EventID, "operator", "checked"); err == nil {
		t.Fatal("manual recovery accepted the unverified instruction")
	}
	allowSelectionFixture(t, s, o.TradeNo)
	if _, err := s.Select(ctx, o.TradeNo, a.Provider, a.Currency, a.Receiver, 6, 1, 100, 99, 120); err == nil {
		t.Fatal("buyer could reselect an unsupported instruction")
	}
	// An old binary could already have exposed this instruction before the upgrade.
	selected := *o
	applyAttempt(&selected, a)
	if err := s.DB().Save(&selected).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := s.GetByTradeNo(ctx, o.TradeNo)
	if err != nil || fresh.Status != model.Ready || fresh.PayUnits != 0 {
		t.Fatal(fresh, err)
	}
	if _, err := s.Select(ctx, o.TradeNo, a.Provider, a.Currency, a.Receiver, 6, 1, 100, 99, 120); err == nil {
		t.Fatal("buyer could confirm the unsupported current instruction")
	}
	if result, err := s.Process(ctx, evidence(o, "original-instruction"), ""); err != nil || result != "paid" {
		t.Fatal(result, err)
	}
}

func TestConflictingRecoveredSelectionWithIndependentSupport(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "recovered-selection")
	source := evidence(o, "source")
	source.Currency, source.State = "USDC", model.Unconfirmed
	if _, err := s.Process(ctx, source, ""); err != nil {
		t.Fatal(err)
	}
	a := model.PaymentAttempt{OrderID: o.ID, Provider: source.Provider, Receiver: source.Receiver,
		Currency: source.Currency, Units: source.Units, SelectedAt: source.OccurredAt,
		ExpiresAt: o.ExpiresAt, SettleUntil: o.ExpiresAt.Add(LateVisibilityWindow), RecoveredFromEvent: "missing-source"}
	if err := s.DB().Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	a.ID, a.RecoveredFromEvent = 0, source.EventID
	if err := s.DB().Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	allowSelectionFixture(t, s, o.TradeNo)
	selected, err := s.Select(ctx, o.TradeNo, a.Provider, a.Currency, a.Receiver, 6, 1, 100, 99, 120)
	if err != nil || selected.PayUnits != a.Units {
		t.Fatal(selected, err)
	}
	source.Units++
	if result, err := s.Process(ctx, source, ""); err != nil || result != model.Ambiguous {
		t.Fatal(result, err)
	}
	fresh, err := s.GetByTradeNo(ctx, o.TradeNo)
	if err != nil || fresh.Status != model.Ready || fresh.PayUnits != 0 {
		t.Fatal(fresh, err)
	}
}

func TestConfirmationRepairRequiresSupportedInstruction(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "repair-pending")
	receipt := evidence(o, "pending-transfer")
	receipt.Currency, receipt.State = "USDC", model.Unconfirmed
	a := model.PaymentAttempt{OrderID: o.ID, Provider: receipt.Provider, Receiver: receipt.Receiver,
		Currency: receipt.Currency, Units: receipt.Units, SelectedAt: receipt.OccurredAt,
		ExpiresAt: o.ExpiresAt, SettleUntil: o.ExpiresAt.Add(LateVisibilityWindow), RecoveredFromEvent: "disputed-source"}
	if err := s.DB().Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.Process(t.Context(), receipt, ""); err != nil {
		t.Fatal(err)
	}
	if err := backfillConfirmationTasks(s.DB()); err != nil {
		t.Fatal(err)
	}
	var q model.ConfirmationTask
	if err := s.DB().First(&q, "provider=? AND event_id=?", receipt.Provider, receipt.EventID).Error; err != nil || q.OrderID != nil {
		t.Fatalf("repaired task=%+v err=%v", q, err)
	}
}

// Older databases could mark a disputed confirmation resolved and leave a
// canceled callback sending forever if the worker died during the lease.
func TestRestartRepairsDisputedConfirmationAndCanceledLease(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lost-worker.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	paid := readyOrder(t, s, "held")
	if _, err := s.Process(ctx, evidence(paid, "paid"), ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReserveCallback(ctx, 1, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelReference(ctx, paid.TradeNo, paid.OutTradeNo); err == nil {
		t.Fatal("paid order canceled")
	}
	past := time.Now().Add(-time.Hour)
	if err := s.DB().Exec("UPDATE callbacks SET lease_until=?,next_at=? WHERE order_id=?", past, past, paid.ID).Error; err != nil {
		t.Fatal(err)
	}
	dispute := readyOrder(t, s, "dispute")
	row := evidence(dispute, "conflict")
	row.State = model.Unconfirmed
	if _, err := s.Process(ctx, row, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE transactions SET state='ambiguous',reason='conflicting_evidence' WHERE event_id=?", row.EventID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE confirmation_tasks SET state='resolved' WHERE event_id=?", row.EventID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	var cb model.Callback
	if err := s.DB().First(&cb, "order_id=?", paid.ID).Error; err != nil || cb.State != "merchant_review" ||
		!cb.LeaseUntil.IsZero() || cb.DeliveredAt != nil || cb.Attempts != 1 {
		t.Fatal("lost callback still in flight", cb, err)
	}
	var q model.ConfirmationTask
	if err := s.DB().First(&q, "event_id=?", row.EventID).Error; err != nil || q.State != "manual_review" ||
		q.OrderID == nil || *q.OrderID != dispute.ID {
		t.Fatal("disputed task still resolved", q, err)
	}
}

func TestVersion17RestoresReviewPathForUncoveredReceipts(t *testing.T) {
	for _, overlap := range []bool{true, false} {
		t.Run(fmt.Sprint("overlap=", overlap), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if s != nil {
					_ = s.Close()
				}
			}()
			ctx := t.Context()
			o := readyOrder(t, s, "legacy-refund")
			for _, id := range []string{"main", "extra"} {
				if _, err := s.Process(ctx, evidence(o, id), ""); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
				t.Fatal("expected paid conflict")
			}
			if overlap {
				other := readyOrder(t, s, "legacy-overlap")
				var a model.PaymentAttempt
				if err := s.DB().First(&a, "order_id=?", o.ID).Error; err != nil {
					t.Fatal(err)
				}
				a.ID, a.OrderID = 0, other.ID
				if err := s.DB().Create(&a).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := s.DB().Exec("DELETE FROM cancellation_reviews WHERE event_id='extra'; PRAGMA user_version=17").Error; err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				s, err = Open(path)
				if err != nil {
					t.Fatal(err)
				}
				d, err := s.OrderDetail(ctx, o.TradeNo)
				if err != nil {
					t.Fatal(err)
				}
				if overlap {
					if len(d.PendingDisputes) != 1 || d.PendingDisputes[0].EventID != "extra" || len(d.CancellationReviews) != 1 {
						t.Fatal(d)
					}
				} else if len(d.CancellationReviews) != 2 || d.CancellationSummary.Uncovered != 0 || len(d.PendingDisputes) != 0 {
					t.Fatal(d)
				}
			}
		})
	}
}

func TestRestartPreservesPartialSecondConfirmationWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bybit-confirmations.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	ctx := t.Context()
	o := readyOrder(t, s, "bybit-window")
	at := time.Now().Truncate(time.Second)
	a := model.PaymentAttempt{OrderID: o.ID, Provider: "bybit", Receiver: o.Receiver, Currency: o.Currency,
		Units: o.PayUnits, SelectedAt: at.Add(500 * time.Millisecond), ExpiresAt: at.Add(10500 * time.Millisecond),
		SettleUntil: at.Add(10500*time.Millisecond + LateVisibilityWindow)}
	if err := s.DB().Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		for _, second := range []int{0, 1, 10} {
			var q model.ConfirmationTask
			if err := s.DB().First(&q, "event_id=?", fmt.Sprint(second)).Error; err != nil {
				t.Fatal(err)
			}
			want := at.Add(time.Duration(second)*time.Second + ConfirmationWait)
			if second == 1 {
				want = a.SettleUntil
			}
			if (second == 1) != (q.OrderID != nil) || !q.Deadline.Equal(want) {
				t.Errorf("second %d: order=%v deadline=%v want %v", second, q.OrderID, q.Deadline, want)
			}
		}
	}
	for _, second := range []int{0, 1, 10} {
		row := evidence(o, fmt.Sprint(second))
		row.Provider, row.State, row.SecondPrecision = "bybit", model.Unconfirmed, true
		row.OccurredAt = at.Add(time.Duration(second) * time.Second)
		if _, err := s.Process(ctx, row, ""); err != nil {
			t.Fatal(err)
		}
	}
	check()
	if err := s.DB().Exec("UPDATE confirmation_tasks SET order_id=NULL,deadline=? WHERE event_id='1'", at.Add(time.Second+ConfirmationWait)).Error; err != nil {
		t.Fatal(err)
	}
	for restart := range 3 {
		if restart == 1 {
			// Emulate the links and extended deadlines saved by an older repair.
			if err := s.DB().Exec("UPDATE confirmation_tasks SET order_id=?,deadline=? WHERE event_id IN ('0','10')", o.ID, a.SettleUntil).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s, err = OpenExisting(path)
		if err != nil {
			t.Fatal(err)
		}
		check()
	}
}

func TestMigrationRetainsIndependentPendingSources(t *testing.T) {
	for _, mode := range []string{"source rejected", "already migrated", "different deadlines", "later live task", "repaired owner",
		"already confirmed", "already confirmed after migration", "already migrated whole second", "old inferred owner", "held task"} {
		t.Run(mode, func(t *testing.T) {
			s := testStore(t)
			o := readyOrder(t, s, "legacy-sources")
			ctx := t.Context()
			now := time.Now()
			first := evidence(o, "first")
			first.Receiver, first.State, first.OccurredAt = "old-receiver", model.Unconfirmed, now.Add(-10*time.Minute)
			if mode == "already migrated whole second" {
				first.Provider, first.SecondPrecision, first.OccurredAt = "bybit", true, first.OccurredAt.Truncate(time.Second)
			}
			second := first
			second.EventID, second.Reference, second.OccurredAt = "second", "second", first.OccurredAt.Add(5*time.Minute)
			addTask := func(row model.Transaction, deadline time.Time) {
				t.Helper()
				q := model.ConfirmationTask{Provider: row.Provider, EventID: row.EventID, OrderID: &o.ID,
					OccurredAt: row.OccurredAt, Deadline: deadline, State: "pending", UpdatedAt: row.OccurredAt}
				if err := s.DB().Create(&row).Error; err != nil {
					t.Fatal(err)
				}
				if err := s.DB().Create(&q).Error; err != nil {
					t.Fatal(err)
				}
			}
			deadline := now.Add(2 * time.Hour)
			addTask(first, deadline)
			if strings.HasPrefix(mode, "already migrated") || mode == "later live task" || mode == "already confirmed after migration" || mode == "old inferred owner" {
				if err := migratePaymentAttempts(s.DB()); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "later live task" {
				if _, err := s.Process(ctx, second, ""); err != nil {
					t.Fatal(err)
				}
			} else {
				addTask(second, deadline.Add(time.Hour))
			}
			switch mode {
			case "already confirmed", "already confirmed after migration":
				if err := s.DB().Exec(`UPDATE transactions SET state='confirmed' WHERE event_id='second';
					UPDATE confirmation_tasks SET state='resolved' WHERE event_id='second'`).Error; err != nil {
					t.Fatal(err)
				}
			case "held task":
				if err := s.DB().Exec("UPDATE confirmation_tasks SET state='manual_review' WHERE event_id='second'").Error; err != nil {
					t.Fatal(err)
				}
			case "old inferred owner":
				// A former backfill copied its deadline without updating updated_at.
				if err := s.DB().Exec("UPDATE confirmation_tasks SET deadline=? WHERE event_id='second'", deadline).Error; err != nil {
					t.Fatal(err)
				}
			case "repaired owner":
				if err := s.DB().Exec("UPDATE confirmation_tasks SET order_id=NULL,deadline=? WHERE event_id='second'", deadline).Error; err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := migratePaymentAttempts(s.DB()); err != nil {
					t.Fatal(err)
				}
				if err := backfillConfirmationTasks(s.DB()); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "different deadlines" {
				second.State = model.Confirmed
				a, _, reason, err := matchAttemptAt(s.DB(), second, false, deadline.Add(time.Minute))
				if err != nil || reason != "" || a.RecoveredFromEvent != second.EventID {
					t.Fatal("earlier deadline truncated the second task", a, reason, err)
				}
				return
			}
			first.State = model.Rejected
			if _, err := s.Process(ctx, first, ""); err != nil {
				t.Fatal(err)
			}
			want := "paid"
			if mode == "later live task" || mode == "repaired owner" || mode == "old inferred owner" {
				want = "unverified_attempt"
			} else if mode == "held task" {
				want = "confirmation_review_required"
			}
			second.State = model.Confirmed
			if got, err := s.Process(ctx, second, ""); err != nil || got != want {
				t.Fatalf("second confirmation after first source rejection: got %q, want %q err=%v", got, want, err)
			}
		})
	}
}
