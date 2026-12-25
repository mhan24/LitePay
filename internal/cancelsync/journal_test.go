package cancelsync

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func stateScalar[T int | float64 | string](t *testing.T, db *sql.DB, query string, args ...any) T {
	t.Helper()
	var value T
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("query %s: %v", query, err)
	}
	return value
}

func TestJournalAdoptsLegacySchemaAndKeepsReceipts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal #?.db")
	// Use a separate connection and the schema of the first Python release.
	p := filepath.Join(dir, "legacy.db")
	before, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = before.Exec(`CREATE TABLE cancellations(gateway TEXT NOT NULL,payment_id INTEGER NOT NULL,trade_id TEXT NOT NULL,order_id TEXT NOT NULL,outcome TEXT NOT NULL,attempts INTEGER NOT NULL,next_at REAL NOT NULL,updated_at REAL NOT NULL,PRIMARY KEY(gateway,payment_id,trade_id,order_id));
		INSERT INTO cancellations VALUES('gateway',1,'trade','order','closed',3,25,20)`); err != nil {
		t.Fatal(err)
	}
	before.Close()
	if err = os.Rename(p, path); err != nil {
		t.Fatal(err)
	}
	db, err := OpenJournal(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if stateScalar[int](t, db, "SELECT attempts FROM cancellations") != 3 || stateScalar[int](t, db, "SELECT missing_streak FROM cancellations") != 0 || stateScalar[string](t, db, "PRAGMA journal_mode") != "wal" {
		t.Fatal("legacy receipt not preserved")
	}
	db.Close()
	db, err = OpenJournal(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if stateScalar[string](t, db, "SELECT outcome FROM cancellations") != "closed" {
		t.Fatal("legacy receipt was lost on restart")
	}
	mem, err := OpenJournal(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Close()
	if stateScalar[int](t, mem, "SELECT count(*) FROM cancellations") != 0 {
		t.Fatal("memory journal not empty")
	}
}

func TestJournalRefusesForeignMetadataWithoutTables(t *testing.T) {
	for _, setting := range []string{"application_id", "user_version"} {
		t.Run(setting, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "other.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			_, err = db.Exec("PRAGMA " + setting + "=17")
			if closeErr := db.Close(); err != nil || closeErr != nil {
				t.Fatal(err, closeErr)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if journal, err := OpenJournal(t.Context(), path); err == nil {
				journal.Close()
				t.Fatal("accepted a database with foreign header metadata")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("database changed after rejected open: %v", err)
			}
		})
	}
}

func TestJournalRefusesUnrelatedAndOrphanedFiles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "merchant.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE merchant(id INTEGER PRIMARY KEY); INSERT INTO merchant VALUES(7)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if j, err := OpenJournal(t.Context(), p); err == nil {
		j.Close()
		t.Fatal("accepted unrelated database")
	}
	db, err = sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if stateScalar[string](t, db, "PRAGMA journal_mode") != "delete" || stateScalar[int](t, db, "SELECT count(*) FROM sqlite_master WHERE name='cancellations'") != 0 || stateScalar[int](t, db, "SELECT id FROM merchant") != 7 {
		t.Fatal("changed unrelated database")
	}
	for _, suffix := range sqliteSuffixes[1:] {
		t.Run(suffix, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "state")
			if err := os.WriteFile(f+suffix, []byte("preserved"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenJournal(t.Context(), f); err == nil {
				t.Fatal("accepted orphaned SQLite side file")
			}
			if _, err := os.Stat(f); !os.IsNotExist(err) {
				t.Fatal("created main database")
			}
			if data, err := os.ReadFile(f + suffix); err != nil || string(data) != "preserved" {
				t.Fatal("modified side file", err)
			}
		})
	}
}

func TestJournalFileAndSideAliases(t *testing.T) {
	for _, suffix := range sqliteSuffixes {
		t.Run("hardlink"+suffix, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "journal")
			if err := os.WriteFile(p, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if suffix != "" {
				if err := os.WriteFile(p+suffix, []byte("preserved"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Link(p+suffix, p+"-other"); err != nil {
				t.Fatal(err)
			}
			if j, err := OpenJournal(t.Context(), p); err == nil {
				j.Close()
				t.Fatal("accepted hard-linked journal file")
			}
		})
	}
	p := filepath.Join(t.TempDir(), "retry.db")
	if err := os.WriteFile(p+"-wal", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(p+"-wal", p+"-alias"); err != nil {
		t.Fatal(err)
	}
	for _, database := range []string{p + "-wal", p + "-alias"} {
		if err := checkSeparateFiles(database, p); err == nil {
			t.Fatal("accepted overlapping files")
		}
	}
}

func TestCLIRejectsInvalidPathsAndReviewFlags(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"empty source", []string{"--database", ""}},
		{"credential on command line", []string{"--database", "postgres://localhost/shop"}},
		{"memory journal", []string{"--state", ":memory:"}}, {"URI journal", []string{"--state", "file:x?mode=memory"}}, {"empty journal", []string{"--state", " "}},
		{"empty missing review", []string{"--review-missing", "  ", "--reason", "valid"}}, {"empty conflict review", []string{"--review-conflict", "", "--reason", "valid"}},
		{"ambiguous review", []string{"--review-conflict", "t", "--review-missing", "t", "--reason", "valid"}},
		{"empty reason", []string{"--review-missing", "t"}}, {"long reason", []string{"--review-conflict", "t", "--reason", strings.Repeat("中", 301)}},
		{"http", []string{"--gateway", "http://pay.example.com"}}, {"origin path", []string{"--gateway", "https://pay.example.com/path"}},
		{"origin user", []string{"--gateway", "https://a@pay.example.com"}}, {"origin port", []string{"--gateway", "https://pay.example.com:8443"}},
		{"origin query", []string{"--gateway", "https://pay.example.com?name"}}, {"extra argument", []string{"unexpected"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			state := filepath.Join(d, "journal")
			args := []string{"--database", filepath.Join(d, "source"), "--state", state, "--gateway", "https://pay.example.com", "--once"}
			if code := Command(t.Context(), append(args, tc.args...), io.Discard); code != 2 {
				t.Fatal(code)
			}
			if _, err := os.Stat(state); !os.IsNotExist(err) {
				t.Fatal("created a journal while rejecting input")
			}
		})
	}
}

func TestCLIRequiresPostgresURLInSourceEnv(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "journal")
	t.Setenv("LITEPAY_TEST_SOURCE_OPTION", filepath.Join(dir, "merchant.db"))
	code := Command(t.Context(), []string{"--once", "--database-url-env", "LITEPAY_TEST_SOURCE_OPTION", "--state", state, "--gateway", fixtureGateway}, io.Discard)
	if code != 2 {
		t.Errorf("expected invalid configuration, got exit %d", code)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatal("invalid source selection created a journal")
	}
}

func TestCLIOnceSourceFailureRecordsAttempt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state")
	code := Command(t.Context(), []string{"--once", "--database", filepath.Join(dir, "missing"), "--state", path, "--gateway", "https://pay.example.com"}, io.Discard)
	if code != 1 {
		t.Fatal(code)
	}
	db, err := OpenJournal(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if stateScalar[float64](t, db, "SELECT last_attempt FROM health") <= 0 || stateScalar[float64](t, db, "SELECT last_success FROM health") != 0 {
		t.Fatal("missing source reported success")
	}
}

func TestSystemdNotify(t *testing.T) {
	for _, source := range []string{"available", "missing"} {
		t.Run(source, func(t *testing.T) {
			f := newCommerceFixture(t)
			if source == "missing" {
				f.path += ".absent"
			}
			checkSystemdNotify(t, f)
		})
	}
}

func checkSystemdNotify(t *testing.T, f *commerceFixture) {
	// Darwin Unix datagram socket names must be shorter than 104 characters.
	dir, err := os.MkdirTemp("/tmp", "lp-notify-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "notify")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	t.Setenv("NOTIFY_SOCKET", path)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	code := make(chan int, 1)
	go func() {
		code <- Command(ctx, []string{"--database", f.path, "--state", f.statePath, "--gateway", fixtureGateway}, io.Discard)
	}()
	// The first watchdog message follows a full synchronization pass. Under a
	// saturated race-test run that pass can take longer than two seconds even
	// though the daemon is healthy. Leave enough room for the pass to finish
	// while still failing promptly if it is actually stuck.
	if err = conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"READY=1", "WATCHDOG=1"} {
		var b [64]byte
		n, _, err := conn.ReadFromUnix(b[:])
		if err != nil || string(b[:n]) != want {
			t.Fatal(want, n, err)
		}
	}
	cancel()
	select {
	case got := <-code:
		if got != 0 {
			t.Fatal(got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("daemon did not stop during poll interval")
	}
}

func TestHealthSnapshotDuringConcurrentAnomalyReview(t *testing.T) {
	f := newCommerceFixture(t)
	sourceExec(t, f.state, "INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,outcome,exception_code,paid_at,next_at,updated_at) VALUES(?,1,'trade','order','awaiting_funds','late','2026-01-01',1,1)", fixtureGateway)
	writer, err := OpenJournal(t.Context(), f.statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	done := make(chan error, 1)
	go func() {
		for range 60 {
			_, err := writer.ExecContext(t.Context(), "UPDATE payment_anomalies SET outcome=CASE outcome WHEN 'awaiting_funds' THEN 'paid_conflict' ELSE 'awaiting_funds' END")
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for range 60 {
		snapshot, err := statusSnapshot(t.Context(), f.state, fixtureGateway, 20)
		if err != nil || snapshot.Pending+snapshot.Conflicts != 1 || snapshot.ReplayComplete {
			t.Fatalf("incoherent snapshot %+v, err %v", snapshot, err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
