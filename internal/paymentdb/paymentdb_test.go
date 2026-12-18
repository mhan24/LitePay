package paymentdb

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"litepay/internal/store"
)

//go:embed testdata/legacy.sql
var legacyFixtures string

func fixture(t *testing.T, schema int) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gateway ?#%.db")
	db, err := sql.Open("sqlite", uri(path, "rwc", false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	for i, block := range strings.Split(legacyFixtures, "\n\n") {
		if i+9 > max(schema, 9) {
			break
		}
		exec(t, db, block)
	}
	exec(t, db, fmt.Sprintf("PRAGMA user_version=%d", schema))
	exec(t, db, "PRAGMA wal_autocheckpoint=0")
	return path, db
}

func exec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}
func assertNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected file at %s: %v", path, err)
	}
}
func backup(t *testing.T, source, target string) Result {
	t.Helper()
	result, err := Snapshot(t.Context(), source, target)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestLegacyBackupRestoreAndDrill(t *testing.T) {
	for schema := 8; schema <= 17; schema++ {
		t.Run(fmt.Sprint(schema), func(t *testing.T) {
			path, db := fixture(t, schema)
			if schema >= 11 {
				// Before explicit callback states, delivered_at alone recorded the acknowledgement.
				exec(t, db, "UPDATE callbacks SET state='queued',delivered_at='2026-11-11'")
			}
			if schema >= 12 {
				// The v12 migration retired existing automatic scans in place.
				exec(t, db, `INSERT INTO historical_scans(order_id,attempt_id,cursor,"from","to",operator,reason,state,automatic) VALUES(1,1,'2026-11-10','2026-11-10','2026-11-11','system','recheck','superseded',1)`)
			}
			for _, id := range []int{10, 100} {
				exec(t, db, "INSERT INTO notify_logs(rowid,id) VALUES(?,?)", id, id)
			}
			// Keep a write transaction open. The archive must include committed WAL pages only.
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err = tx.Exec("INSERT INTO notify_logs VALUES(999)"); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "snapshot.db")
			result := backup(t, path, target)
			if result.Schema != schema || result.Integrity != "ok" || result.Counts["notify_logs"] != 2 || len(result.SHA256) != 64 {
				t.Fatal(result)
			}
			for _, file := range []string{target, target + ".json"} {
				fi, err := os.Stat(file)
				if err != nil || fi.Mode().Perm() != 0600 {
					t.Fatalf("backup permissions: %v %v", fi, err)
				}
			}
			check, err := Check(t.Context(), target)
			if err != nil || check.Counts["orders"] != 1 {
				t.Fatal(check, err)
			}
			restored := filepath.Join(t.TempDir(), "restored.db")
			if _, err = Restore(t.Context(), target, restored); err != nil {
				t.Fatal(err)
			}
			r, err := sql.Open("sqlite", uri(restored, "ro", false))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			var ids string
			if err = r.QueryRow("SELECT group_concat(rowid, ',') FROM notify_logs").Scan(&ids); err != nil || ids != "10,100" {
				t.Fatal(ids, err)
			}
			if schema >= 14 {
				var gen string
				var ack int
				if err = r.QueryRow("SELECT generation,acknowledged FROM gateway_recoveries").Scan(&gen, &ack); err != nil || gen == strings.Repeat("a", 32) || len(gen) != 32 || ack != 0 {
					t.Fatal(gen, ack, err)
				}
			}
			drill, err := Drill(t.Context(), path)
			if err != nil || drill.Drill != "passed" {
				t.Fatal(drill, err)
			}
		})
	}
}

func TestLiveCheckAndBackupRejectHardLinkedDatabase(t *testing.T) {
	path, db := fixture(t, 17)
	exec(t, db, "PRAGMA wal_checkpoint(TRUNCATE)")
	exec(t, db, "INSERT INTO notify_logs VALUES(42)")
	alias := filepath.Join(t.TempDir(), "other.db")
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	if result, err := Check(t.Context(), alias); err == nil {
		t.Errorf("check accepted an alias without the committed WAL: %v", result.Counts)
	}
	out := filepath.Join(t.TempDir(), "backup.db")
	if _, err := Snapshot(t.Context(), alias, out); err == nil {
		t.Error("published a backup through a hard link")
	}
	for _, file := range []string{alias + "-wal", alias + "-shm", out, out + ".json"} {
		assertNoFile(t, file)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if result := backup(t, path, out); result.Counts["notify_logs"] != 1 {
		t.Fatal("missing committed WAL row", result.Counts)
	}
}

func TestInvalidBusinessEvidence(t *testing.T) {
	cases := []struct {
		name   string
		schema int
		setup  string
	}{
		{"required ledger replaced by a reporting view", 17, "ALTER TABLE notify_logs RENAME TO old_notify_logs; CREATE VIEW notify_logs AS SELECT * FROM old_notify_logs"},
		{"trigger on payment table", 17, "CREATE TRIGGER mark_paid AFTER UPDATE ON orders BEGIN SELECT 1; END"},
		{"paid without receipt", 8, "DELETE FROM transactions"},
		{"missing callback attempt count", 9, "UPDATE callbacks SET attempts=NULL"},
		{"nonnumeric callback attempt count", 9, "UPDATE callbacks SET attempts='unknown'"},
		{"invalid pinned retry budget", 9, "UPDATE callbacks SET attempt_limit='unknown'"},
		{"negative pinned retry budget", 17, "UPDATE callbacks SET attempt_limit=-1"},
		{"confirmation wrong scan time", 9, `INSERT INTO transactions(provider,event_id,state,occurred_at) VALUES('okx','open','pending','2026-11-10'); INSERT INTO confirmation_tasks(provider,event_id,state,deadline,occurred_at) VALUES('okx','open','pending','2026-11-12','2026-11-11')`},
		{"confirmation missing order", 17, `INSERT INTO transactions(provider,event_id,state,occurred_at) VALUES('okx','open','pending','2026-11-10'); INSERT INTO confirmation_tasks(provider,event_id,state,deadline,occurred_at,order_id) VALUES('okx','open','pending','2026-11-12','2026-11-10',99)`},
		{"negative callback budget base", 9, "UPDATE callbacks SET attempt_base=-1"},
		{"missing confirmation state", 9, "INSERT INTO confirmation_tasks(provider,event_id,state,deadline) VALUES('okx','deposit',NULL,'2026-11-11')"},
		{"unreadable confirmation deadline", 9, "INSERT INTO confirmation_tasks(provider,event_id,state,deadline) VALUES('okx','deposit','pending','yesterday')"},
		{"refund state before refund support", 15, "UPDATE callbacks SET state='canceled_refunded'"},
		{"missing callback state", 11, "UPDATE callbacks SET state=NULL"},
		{"fractional selection count", 11, "UPDATE orders SET selection_changes=1.5"},
		{"fractional historical turn", 13, "UPDATE scan_cursors SET historical_turn=1.5"},
		{"fractional historical priority", 12, `INSERT INTO historical_scans(order_id,attempt_id,cursor,"from","to",operator,reason,state,priority) VALUES(1,1,'2026-11-10','2026-11-10','2026-11-11','system','check','pending',0.5)`},
		{"text historical duration", 12, `INSERT INTO historical_scans(order_id,attempt_id,cursor,"from","to",operator,reason,state,chunk_millis) VALUES(1,1,'2026-11-10','2026-11-10','2026-11-11','system','check','pending','unknown')`},
		{"missing current callback state", 17, "UPDATE callbacks SET state=NULL"},
		{"unknown idle order state", 8, "INSERT INTO orders(id,status) VALUES(2,'PENDNG')"},
		{"missing unclaimed transaction state", 17, "INSERT INTO transactions(provider,event_id) VALUES('okx','unclaimed')"},
		{"unknown unclaimed transaction state", 8, "INSERT INTO transactions(provider,event_id,state) VALUES('okx','unclaimed','confrimed')"},
		{"paid mismatched amount", 8, "UPDATE orders SET pay_units=101"},
		{"matching nonnumeric amounts", 17, "UPDATE orders SET pay_units='unknown'; UPDATE transactions SET units='unknown'"},
		{"fractional receipt units", 8, "UPDATE orders SET pay_units=1.5; UPDATE transactions SET units=1.5"},
		{"text amount on unclaimed instruction", 10, "UPDATE payment_attempts SET units='unknown'"},
		{"legacy reservation missing currency", 9, "INSERT INTO orders(id,status,provider,currency,pay_units) VALUES(2,'READY','okx','USDT',100); INSERT INTO slots VALUES(2,'okx',NULL,100)"},
		{"legacy reservation with text amount", 8, "INSERT INTO orders(id,status,provider,currency,pay_units) VALUES(2,'READY','okx','USDT','unknown'); INSERT INTO slots VALUES(2,'okx','USDT','unknown')"},
		{"legacy reservation with zero amount", 9, "INSERT INTO orders(id,status,provider,currency,pay_units) VALUES(2,'READY','okx','USDT',0); INSERT INTO slots VALUES(2,'okx','USDT',0)"},
		{"callback with unset order status", 8, "INSERT INTO orders(id) VALUES(2); INSERT INTO callbacks(order_id) VALUES(2)"},
		{"reservation with unset order status", 10, "UPDATE orders SET status=NULL; DELETE FROM transactions; DELETE FROM callbacks; INSERT INTO slots VALUES(1,'okx','USDT',100)"},
		{"active checkpoint missing receiver", 9, "UPDATE ton_scan_checkpoints SET receiver=NULL"},
		{"incomplete checkpoint cursor", 9, "UPDATE ton_scan_checkpoints SET lt=NULL"},
		{"paid wrong provider", 9, "UPDATE orders SET provider='bitget'"},
		{"paid wrong receiver", 10, "UPDATE orders SET receiver=NULL"},
		{"paid wrong currency", 17, "UPDATE orders SET currency='USDC'"},
		{"paid outside time", 17, "UPDATE orders SET selected_at='2026-11-10 00:31'"},
		{"paid missing deadline", 17, "UPDATE orders SET expires_at=NULL"},
		{"unknown signing key", 10, "UPDATE orders SET signing_key_id=99"},
		{"wrong pinned callback key", 10, "INSERT INTO signing_keys VALUES(2,'other');UPDATE callbacks SET signing_key_id=2"},
		{"missing attempt start", 10, "UPDATE payment_attempts SET selected_at=NULL"},
		{"missing attempt end", 10, "UPDATE payment_attempts SET expires_at=NULL"},
		{"missing settlement", 10, "UPDATE payment_attempts SET settle_until=NULL"},
		{"missing reservation amount", 10, "UPDATE payment_attempts SET units=NULL"},
		{"claimed attempt without amount", 10, "UPDATE transactions SET attempt_id=1,units=NULL"},
		{"claimed attempt without time", 10, "UPDATE transactions SET attempt_id=1,occurred_at=NULL"},
		{"missing manual audit", 10, "UPDATE transactions SET attempt_id=1,reason='manual_reconciled'"},
		{"audit without claim", 10, "INSERT INTO payment_recoveries VALUES(1,'admin','verified','okx','deposit',1)"},
		{"manual audit blank reason", 10, "UPDATE transactions SET attempt_id=1,reason='manual_reconciled';INSERT INTO payment_recoveries VALUES(1,'admin',char(9,10,12288),'okx','deposit',1)"},
		{"duplicate manual audit", 10, "UPDATE transactions SET attempt_id=1,reason='manual_reconciled';INSERT INTO payment_recoveries VALUES(1,'admin','verified','okx','deposit',1); INSERT INTO payment_recoveries SELECT * FROM payment_recoveries"},
		{"unreadable legacy acknowledgement", 11, "UPDATE callbacks SET state='queued',delivered_at='unreadable'"},
		{"in-flight callback without lease", 11, "UPDATE callbacks SET state='in_flight',next_at='2026-11-10'"},
		{"queued callback without due time", 11, "UPDATE callbacks SET state='queued'"},
		{"automatic proof for another account", 12, `INSERT INTO historical_scans(order_id,attempt_id,automatic,provider,receiver,cursor,"from","to",operator,reason,state)
		   VALUES(1,1,1,'okx','other','2026-11-11','2026-11-10','2026-11-11','system','checked','completed')`},
		{"missing delivery time", 11, "UPDATE callbacks SET state='delivered'"},
		{"unreadable delivery time", 11, "UPDATE callbacks SET state='delivered',delivered_at='yesterday'"},
		{"manual hold after delivery", 11, "UPDATE callbacks SET delivered_at='2026-11-11'"},
		{"due schedule unavailable", 11, "INSERT INTO orders(id,status) VALUES(2,'READY')"},
		{"history coverage provenance", 12, "INSERT INTO history_coverages VALUES(99,'okx','receiver','2026-11-10','2026-11-11','2026-11-12')"},
		{"missing historical scan operator", 10, "INSERT INTO historical_scans VALUES(1,1,'2026-11-10','2026-11-10','2026-11-11',NULL,'recheck','pending')"},
		{"unknown historical scan state", 10, "INSERT INTO historical_scans VALUES(1,1,'2026-11-10','2026-11-10','2026-11-11','admin','recheck','pendng')"},
		{"missing historical scan state", 17, `INSERT INTO historical_scans(order_id,attempt_id,cursor,"from","to",operator,reason) VALUES(1,1,'2026-11-10','2026-11-10','2026-11-11','admin','recheck')`},
		{"noninteger reserved units", 10, "UPDATE orders SET status='READY'; DELETE FROM transactions; DELETE FROM callbacks; INSERT INTO slots VALUES(1,'okx','USDT',100.0)"},
		{"invalid fair turn", 13, "UPDATE scan_cursors SET historical_turn=8"},
		{"missing recovery", 14, "DELETE FROM gateway_recoveries"},
		{"invalid generation", 14, "UPDATE gateway_recoveries SET generation=NULL"},
		{"missing cancellation trade number", 14, "UPDATE cancellation_intents SET trade_no=NULL"},
		{"unknown heartbeat backlog", 12, "INSERT INTO integration_healths VALUES('dujiao_cancel_sync',NULL,0,0,1)"},
		{"unreadable heartbeat failures", 12, "INSERT INTO integration_healths VALUES('dujiao_cancel_sync',0,'unknown',0,1)"},
		{"unknown gateway misses", 14, "INSERT INTO integration_healths VALUES('dujiao_cancel_sync',0,0,0,1,NULL)"},
		{"invalid discovery", 15, "INSERT INTO integration_healths VALUES('dujiao_cancel_sync',0,0,0,1,0,2,0)"},
		{"unreadable discovery lag", 15, "INSERT INTO integration_healths VALUES('dujiao_cancel_sync',0,0,0,1,0,0,'unknown')"},
		{"missing refund evidence", 16, "UPDATE callbacks SET state='canceled_refunded'"},
		{"invalid configuration", 17, "UPDATE settings SET payload=NULL"},
		{"unreadable callback retry delays", 17, `UPDATE settings SET payload='{"notify_retry_delays":[5,"later"]}'`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, db := fixture(t, tc.schema)
			exec(t, db, tc.setup)
			target := filepath.Join(t.TempDir(), "invalid.db")
			if _, err := Snapshot(t.Context(), path, target); err == nil {
				t.Fatal("invalid snapshot published")
			}
			assertNoFile(t, target)
			assertNoFile(t, target+".json")
		})
	}
}

func TestRefundProofsAndAllReceipts(t *testing.T) {
	path, db := fixture(t, 17)
	gen := strings.Repeat("a", 32)
	exec(t, db, "INSERT INTO cancellation_reviews VALUES(1,1,'okx','deposit','refund_recorded',?,'operator','checked refund','ref-1','2026-11-11')", gen)
	exec(t, db, "INSERT INTO cancellation_review_audits VALUES(1,1,?,'operator','checked refund','ref-1')", gen)
	exec(t, db, "UPDATE callbacks SET state='canceled_refunded'")
	if _, err := Drill(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"cancellation_reviews", "cancellation_review_audits"} {
		for column, valid := range map[string]string{"refund_reference": "ref-1", "operator": "operator", "reason": "checked refund"} {
			for _, bad := range []any{nil, " ", "\t\n\u3000", "different evidence"} {
				exec(t, db, "UPDATE "+table+" SET "+column+"=?", bad)
				if _, err := Check(t.Context(), path); err == nil {
					t.Fatalf("accepted missing or mismatched %s.%s", table, column)
				}
				exec(t, db, "UPDATE "+table+" SET "+column+"=?", valid)
			}
		}
	}
	exec(t, db, "UPDATE cancellation_reviews SET resolved_at='invalid date'")
	if _, err := Check(t.Context(), path); err == nil {
		t.Fatal("accepted unreadable refund time")
	}
	exec(t, db, "UPDATE cancellation_reviews SET resolved_at='2026-11-11'")
	exec(t, db, "UPDATE cancellation_reviews SET review_generation=?", strings.Repeat("z", 32))
	exec(t, db, "UPDATE cancellation_review_audits SET generation=?", strings.Repeat("z", 32))
	if _, err := Check(t.Context(), path); err == nil {
		t.Fatal("accepted invalid generation")
	}
	exec(t, db, "UPDATE cancellation_reviews SET review_generation=?", gen)
	exec(t, db, "UPDATE cancellation_review_audits SET generation=?", gen)
	exec(t, db, "INSERT INTO transactions(provider,event_id,state,attempt_id,receiver,currency,units,occurred_at) VALUES('okx','extra','confirmed',1,'receiver','USDT',100,'2026-11-10 00:30')")
	if _, err := Check(t.Context(), path); err == nil {
		t.Fatal("accepted a partially refunded terminal callback")
	}
	exec(t, db, "UPDATE callbacks SET state='merchant_review'")
	if _, err := Check(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	exec(t, db, "UPDATE cancellation_reviews SET state=NULL")
	if _, err := Check(t.Context(), path); err == nil {
		t.Fatal("accepted a NULL refund state")
	}
}

func TestHistoricalCoverage(t *testing.T) {
	path, db := fixture(t, 12)
	exec(t, db, `INSERT INTO historical_scans(id,order_id,attempt_id,cursor,"from","to",operator,reason,automatic,provider,receiver,created_at,state)
		VALUES(99,1,1,'2026-11-10 01:00','2026-11-10 00:00','2026-11-10 01:00','system','final',1,'okx','receiver','2026-11-12 02:00','completed')`)
	exec(t, db, "INSERT INTO history_coverages VALUES(99,'okx','receiver','2026-11-10 00:00','2026-11-10 01:00','2026-11-12 02:00')")
	if _, err := Check(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	for _, stamp := range []any{"2026-11-12 01:00", "2026-11-12 02:00:00.000000001", nil} {
		exec(t, db, "UPDATE history_coverages SET observed_at=?", stamp)
		if _, err := Check(t.Context(), path); err == nil {
			t.Fatal("accepted a false observation time")
		}
	}
	exec(t, db, "UPDATE history_coverages SET observed_at='2026-11-12 02:00'")
	exec(t, db, "UPDATE historical_scans SET cursor='2026-11-10 00:30',state='pending'")
	if _, err := Check(t.Context(), path); err == nil {
		t.Fatal("accepted coverage beyond scanner cursor")
	}
	exec(t, db, `UPDATE history_coverages SET "to"='2026-11-10 00:30'`)
	if _, err := Check(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	exec(t, db, "UPDATE historical_scans SET state='completed'")
	if _, err := Check(t.Context(), path); err == nil {
		t.Fatal("accepted unfinished range")
	}
}

func TestGatewayRequiresRestoredCopyOfArchive(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	live := filepath.Join(dir, "live.db")
	s, err := store.Open(live)
	if err != nil {
		t.Fatal(err)
	}
	gen, err := s.Recovery(ctx)
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "archive.db")
	sum := backup(t, live, archive).SHA256
	for _, open := range []func(string) (*store.Store, error){store.Open, store.OpenExisting} {
		if s, err := open(archive); err == nil {
			s.Close()
			t.Error("opened a backup for writing")
		}
	}
	if got, err := fileDigest(ctx, archive); err != nil || got != sum {
		t.Fatalf("gateway changed the backup: checksum %s, err %v", got, err)
	}
	partial := filepath.Join(dir, "incomplete.db")
	if err := os.WriteFile(partial+".json", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := store.Open(partial); err == nil {
		s.Close()
		t.Error("initialized a new ledger alongside an interrupted backup")
	}
	assertNoFile(t, partial)
	target := filepath.Join(dir, "restored.db")
	if _, err := Restore(ctx, archive, target); err != nil {
		t.Fatal(err)
	}
	restored, err := store.OpenExisting(target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	r, err := restored.Recovery(ctx)
	if err != nil || r.Generation == gen.Generation || r.Acknowledged {
		t.Fatalf("restored generation: %+v, %v", r, err)
	}
}

func TestBackupDoesNotPublishWhileGatewayInitializesTarget(t *testing.T) {
	source, _ := fixture(t, 17)
	target := filepath.Join(t.TempDir(), "new.db")
	lock, err := openLock(target, true)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := Snapshot(t.Context(), source, target); err == nil {
		t.Error("published archive while gateway held the target lock")
	}
	assertNoFile(t, target)
	assertNoFile(t, target+".json")
}

func TestArchivedWALAndPublication(t *testing.T) {
	path, _ := fixture(t, 17)
	target := filepath.Join(t.TempDir(), "valid.db")
	manifest := backup(t, path, target)
	db, err := sql.Open("sqlite", uri(target, "rw", false))
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, "PRAGMA journal_mode=WAL")
	db.Close()
	digest, err := fileDigest(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	manifest.SHA256 = strings.ToUpper(digest)
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(target+".json", raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Check(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	if _, err = Drill(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(t.TempDir(), "restored.db")
	lock, err := openLock(restored, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Restore(t.Context(), target, restored); err == nil {
		t.Fatal("active gateway lock ignored")
	}
	lock.Close()
	if _, err = Restore(t.Context(), target, restored); err != nil {
		t.Fatal(err)
	}
	if _, err = Restore(t.Context(), target, restored); err == nil {
		t.Fatal("overwrote restore target")
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal", ".json", ".lock", ""} {
		if _, err = Restore(t.Context(), target, target+suffix); err == nil {
			t.Fatal("overwrote source", suffix)
		}
		if _, err = Snapshot(t.Context(), target, target+suffix); err == nil {
			t.Fatal("used source side file", suffix)
		}
	}
	after, _ := fileDigest(t.Context(), target)
	if after != digest {
		t.Fatal("changed archive")
	}
	for _, s := range journals {
		assertNoFile(t, target+s)
	}
	db, err = sql.Open("sqlite", uri(target, "rw", false))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec(t, db, "INSERT INTO notify_logs VALUES(42)")
	if _, err = Check(t.Context(), target); err == nil {
		t.Fatal("accepted WAL pages outside signed backup")
	}
	if _, err = Drill(t.Context(), target); err == nil {
		t.Fatal("drilled an inconsistent archive")
	}
	db.Close()
	if _, err = Restore(t.Context(), target, filepath.Join(t.TempDir(), "altered.db")); err == nil {
		t.Fatal("restored changed backup")
	}
}

func TestOfflineReaderAndCompetingPublishers(t *testing.T) {
	source, db := fixture(t, 9)
	db.Close()
	lock, err := openLock(source, true)
	if err != nil {
		t.Fatal(err)
	}
	pass := func(*sql.DB, string) error { return nil }
	if err = offlineReader(t.Context(), source, pass); err == nil {
		t.Fatal("ignored writer lock")
	}
	lock.Close()
	if err = offlineReader(t.Context(), source, func(_ *sql.DB, _ string) error {
		if f, err := openLock(source, true); err == nil {
			f.Close()
			t.Fatal("released offline lock too early")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range journals {
		if err = os.WriteFile(source+suffix, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err = offlineReader(t.Context(), source, pass); err == nil {
			t.Fatal("ignored side file", suffix)
		}
		if err = os.Remove(source + suffix); err != nil {
			t.Fatal(err)
		}
	}
	alias := source + ".alias"
	if err = os.Link(source, alias); err != nil {
		t.Fatal(err)
	}
	if err = offlineReader(t.Context(), source, pass); err == nil {
		t.Fatal("accepted linked database")
	}
	if err = os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "out.db")
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() { _, e := Snapshot(t.Context(), source, target); results <- e })
	}
	wg.Wait()
	close(results)
	ok := 0
	for err := range results {
		if err == nil {
			ok++
		} else if !errors.Is(err, os.ErrExist) {
			t.Fatal(err)
		}
	}
	if ok != 1 {
		t.Fatalf("published %d backups to same path", ok)
	}
	if _, err = Check(t.Context(), target); err != nil {
		t.Fatal(err)
	}
}

func TestPublicationKeepsCompetingFiles(t *testing.T) {
	dir := t.TempDir()
	staged := filepath.Join(dir, "stage")
	manifest := staged + ".json"
	for _, p := range []string{staged, manifest} {
		if err := os.WriteFile(p, []byte("staged"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for i, suffix := range databaseFiles {
		target := filepath.Join(dir, fmt.Sprint(i))
		if err := os.WriteFile(target+suffix, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := publish(t.Context(), staged, manifest, target); err == nil {
			t.Fatal("overwrote competing file")
		}
		bytes, err := os.ReadFile(target + suffix)
		if err != nil || string(bytes) != "keep" {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	target := filepath.Join(dir, "canceled")
	if err := publish(ctx, staged, manifest, target); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	assertNoFile(t, target)
	assertNoFile(t, target+".json")
}

func TestDrillComparesCustomSchemaTypesAndMultiplicity(t *testing.T) {
	path, db := fixture(t, 9)
	exec(t, db, `CREATE TABLE "odd quote""name" (payload); INSERT INTO "odd quote""name" VALUES(x'610062')`)
	target := filepath.Join(t.TempDir(), "copy.db")
	backup(t, path, target)
	r, err := sql.Open("sqlite", uri(target, "rw", false))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err = compareBusinessData(t.Context(), db, r, 9); err != nil {
		t.Fatal(err)
	}
	exec(t, r, `UPDATE "odd quote""name" SET payload=CAST(payload AS TEXT)`)
	if err = compareBusinessData(t.Context(), db, r, 9); err == nil {
		t.Fatal("ignored SQLite storage class")
	}
}

func TestDrillPreservesRecoveryTableMetadata(t *testing.T) {
	for _, name := range []string{"gateway_recoveries", "GATEWAY_RECOVERIES"} {
		t.Run(name, func(t *testing.T) {
			path, db := fixture(t, 17)
			if name != "gateway_recoveries" {
				exec(t, db, "ALTER TABLE gateway_recoveries RENAME TO recovery_tmp; ALTER TABLE recovery_tmp RENAME TO GATEWAY_RECOVERIES")
			}
			exec(t, db, "ALTER TABLE gateway_recoveries ADD COLUMN archive_label TEXT DEFAULT 'original'")
			exec(t, db, "ALTER TABLE gateway_recoveries ADD COLUMN generation_label TEXT GENERATED ALWAYS AS (archive_label || generation)")
			if _, err := Drill(t.Context(), path); err != nil {
				t.Fatalf("rotation with original metadata: %v", err)
			}
			target := filepath.Join(t.TempDir(), "copy.db")
			backup(t, path, target)
			other, err := sql.Open("sqlite", uri(target, "rw", false))
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			exec(t, other, "UPDATE gateway_recoveries SET archive_label='different'")
			if err := compareBusinessData(t.Context(), db, other, 17); err == nil {
				t.Fatal("lost recovery metadata passed row comparison")
			}
		})
	}
}

func TestArchiveValidationRejectsMalformedAndSpecialFiles(t *testing.T) {
	source, db := fixture(t, 17)
	archive := filepath.Join(t.TempDir(), "archive")
	backup(t, source, archive)
	ctx, stop := context.WithCancel(t.Context())
	stop()
	canceled := filepath.Join(t.TempDir(), "canceled")
	if _, err := Restore(ctx, archive, canceled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	assertNoFile(t, canceled)
	sidecar := archive + ".json"
	for _, tc := range []struct{ content, message string }{
		{"[]", "invalid backup manifest"},
		{`{"SHA256":"` + strings.Repeat("a", 64) + `"}`, "invalid backup manifest"},
		{strings.Repeat(" ", 1<<20+1), "backup manifest exceeds 1 MiB"},
		{`{"sha256":"` + strings.Repeat("z", 64) + `"}`, "invalid backup checksum"},
		{`{"sha256":"` + strings.Repeat("a", 64) + `"}`, "backup checksum mismatch"},
	} {
		if err := os.WriteFile(sidecar, []byte(tc.content), 0600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), "restored")
		if _, err := Restore(t.Context(), archive, target); err == nil || Diagnostic(err) != tc.message {
			t.Fatalf("wanted %q, got %v", tc.message, err)
		}
		assertNoFile(t, target)
	}
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(sidecar, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Check(t.Context(), archive); err == nil {
		t.Fatal("accepted a FIFO as a manifest")
	}
	for _, trigger := range []string{
		"CREATE TRIGGER keep_ack BEFORE UPDATE ON gateway_recoveries BEGIN SELECT RAISE(IGNORE); END",
		"CREATE TRIGGER mark_paid AFTER UPDATE ON orders BEGIN SELECT 1; END",
	} {
		// A crafted archive with a matching manifest: Restore must refuse it.
		target := filepath.Join(t.TempDir(), "triggered")
		manifest := backup(t, source, target)
		tampered, err := sql.Open("sqlite", uri(target, "rw", false))
		if err != nil {
			t.Fatal(err)
		}
		exec(t, tampered, trigger)
		tampered.Close()
		digest, err := fileDigest(t.Context(), target)
		if err != nil {
			t.Fatal(err)
		}
		manifest.SHA256 = digest
		raw, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(target+".json", raw, 0600); err != nil {
			t.Fatal(err)
		}
		restore := filepath.Join(t.TempDir(), "restore")
		if _, err := Restore(t.Context(), target, restore); err == nil || Diagnostic(err) != "database contains triggers" {
			t.Fatalf("restored an archive with a trigger: %v", err)
		}
		assertNoFile(t, restore)
	}
	exec(t, db, "CREATE TRIGGER keep_ack BEFORE UPDATE ON gateway_recoveries BEGIN SELECT RAISE(IGNORE); END")
	if _, err := Snapshot(t.Context(), source, filepath.Join(t.TempDir(), "triggered")); err == nil {
		t.Fatal("backed up a database with a trigger")
	}
}

func TestPublishCanCancelWhileLocked(t *testing.T) {
	path := t.TempDir()
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err = publish(ctx, filepath.Join(path, "pending"), "", filepath.Join(path, "target")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	assertNoFile(t, filepath.Join(path, "target"))
}

func TestOnlineBackupWhileWriterKeepsCommitting(t *testing.T) {
	path, db := fixture(t, 9)
	// Force multiple backup_step calls while another connection updates two records atomically.
	exec(t, db, "CREATE TABLE pages(b BLOB); INSERT INTO pages VALUES(zeroblob(4 * 1024 * 1024)); CREATE TABLE balance(n INT); INSERT INTO balance VALUES (0),(0)")
	writer, stop := context.WithCancel(t.Context())
	defer stop()
	first, done := make(chan struct{}), make(chan error, 1)
	go func() {
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for i := 0; writer.Err() == nil; i++ {
			if _, err := db.ExecContext(writer, "UPDATE balance SET n=n+1"); err != nil {
				if writer.Err() == nil {
					done <- err
					return
				}
				break
			}
			if i == 0 {
				close(first)
			}
			select {
			case <-writer.Done():
			case <-ticker.C:
			}
		}
		done <- nil
	}()
	select {
	case <-first:
	case err := <-done:
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	target := filepath.Join(t.TempDir(), "online.db")
	_, err := Snapshot(ctx, path, target)
	stop()
	if writeErr := <-done; writeErr != nil {
		t.Fatal(writeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	r, err := sql.Open("sqlite", uri(target, "ro", false))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var minValue, maxValue int
	if err = r.QueryRow("SELECT min(n),max(n) FROM balance").Scan(&minValue, &maxValue); err != nil || minValue < 1 || minValue != maxValue {
		t.Fatalf("inconsistent snapshot: %d, %d, %v", minValue, maxValue, err)
	}
}

func TestPaymentWindowsCompareInstantsAcrossOffsets(t *testing.T) {
	const start = "2026-11-10 08:00:00.123456789+08:00"
	const end = "2026-11-09 19:00:00.123456791-05:00"
	const after = "2026-11-10T00:00:00.123456792Z"
	for _, schema := range []int{8, 10, 17} {
		t.Run(fmt.Sprint(schema), func(t *testing.T) {
			path, db := fixture(t, schema)
			exec(t, db, "UPDATE orders SET selected_at=?,expires_at=?", start, end)
			if schema >= 10 {
				exec(t, db, "UPDATE payment_attempts SET selected_at=?,expires_at=?,settle_until=?", start, end, after)
				exec(t, db, "UPDATE transactions SET attempt_id=1")
			}
			for _, inside := range []string{start, "2026-11-10T00:00:00.123456790Z", end} {
				exec(t, db, "UPDATE transactions SET occurred_at=?", inside)
				if _, err := Check(t.Context(), path); err != nil {
					t.Fatalf("rejected in-window receipt: %v", err)
				}
			}
			exec(t, db, "UPDATE transactions SET occurred_at=?", after)
			if _, err := Check(t.Context(), path); err == nil {
				t.Fatal("accepted receipt one nanosecond after expiry")
			}
			if schema >= 10 {
				exec(t, db, "UPDATE transactions SET occurred_at=?", end)
				exec(t, db, "INSERT INTO transactions(provider,event_id,state,receiver,currency,units,occurred_at,attempt_id) VALUES('okx','unclaimed','confirmed','receiver','USDT',100,?,1)", after)
				if _, err := Check(t.Context(), path); err == nil {
					t.Fatal("accepted unclaimed receipt one nanosecond outside its attempt")
				}
				exec(t, db, "DELETE FROM transactions WHERE event_id='unclaimed'")
				exec(t, db, "UPDATE payment_attempts SET settle_until=?", start)
				if _, err := Check(t.Context(), path); err == nil {
					t.Fatal("accepted settlement before expiry")
				}
			}
		})
	}
}
