// Package paymentdb checks and backs up the gateway database without running gateway migrations.
package paymentdb

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	"litepay/internal/settings"
	"litepay/internal/sqlitefile"
	_ "litepay/internal/sqlitetext"
	_ "litepay/internal/sqlitetime"

	sqlite "github.com/glebarez/go-sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

type Result struct {
	Schema    int              `json:"schema"`
	Integrity string           `json:"integrity"`
	Counts    map[string]int64 `json:"counts"`
	SHA256    string           `json:"sha256,omitempty"`
	CreatedAt string           `json:"created_at,omitempty"`
	Drill     string           `json:"drill,omitempty"`
}

// problem messages contain only application-defined text and numeric error codes.
type problem string

func (p problem) Error() string { return string(p) }

// Diagnostic describes operational failures without displaying data from the database.
func Diagnostic(err error) string {
	var p problem
	var errno syscall.Errno
	var e *sqlite.Error
	switch {
	case errors.As(err, &p):
		return p.Error()
	case errors.Is(err, sqlitefile.ErrInvalid):
		return sqlitefile.ErrInvalid.Error()
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "operation canceled or timed out"
	case errors.Is(err, os.ErrExist):
		return "destination database or side files already exist"
	case errors.Is(err, os.ErrNotExist):
		return "database, manifest, or gateway lock file not found"
	case errors.Is(err, syscall.EWOULDBLOCK):
		return "another operation holds the gateway lock"
	case errors.As(err, &errno):
		return errno.Error()
	case errors.As(err, &e):
		return fmt.Sprintf("SQLite operation failed (code %d)", e.Code())
	default:
		return "could not process the payment database"
	}
}

func uri(path, mode string, immutable bool) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	opts := url.Values{"mode": {mode}, "_pragma": {"busy_timeout(20000)", "trusted_schema(0)"}}
	if immutable {
		opts.Set("immutable", "1")
	}
	u.RawQuery = opts.Encode()
	return u.String()
}

func readonly(ctx context.Context, path string, use func(*sql.DB, string) error) error {
	if err := sqlitefile.CheckLive(path); err != nil {
		return err
	}
	dsn := uri(path, "ro", false)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var version int
	err = db.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&version)
	if err == nil {
		return use(db, dsn)
	}
	var e *sqlite.Error
	if !errors.As(err, &e) || e.Code()&255 != sqlite3.SQLITE_CANTOPEN {
		return err
	}
	return offlineReader(ctx, path, use)
}

// An immutable connection ignores journals. Use it only for a stopped WAL
// database under the same lock the gateway holds for its entire lifetime.
func offlineReader(ctx context.Context, path string, use func(*sql.DB, string) error) error {
	lock, err := openLock(path, false)
	if err != nil {
		return err
	}
	defer lock.Close()
	f, err := openRegular(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	var header [20]byte
	if _, err = io.ReadFull(f, header[:]); err != nil {
		return err
	}
	if !sqlitefile.SingleRegular(fi) || string(header[:16]) != "SQLite format 3\x00" || header[18] != 2 || header[19] != 2 {
		return problem("offline read requires a standalone checkpointed WAL database")
	}
	if err = requireUnused(path, journals); err != nil {
		return err
	}
	dsn := uri(path, "ro", true)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err = db.PingContext(ctx); err != nil {
		return err
	}
	return use(db, dsn)
}

func openLock(path string, exclusive bool) (*os.File, error) {
	flags := os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	kind := syscall.LOCK_SH
	if exclusive {
		flags = os.O_CREATE | os.O_RDWR | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
		kind = syscall.LOCK_EX
	}
	f, err := os.OpenFile(path+".lock", flags, 0600) // #nosec G304 -- operator-selected local gateway lock, opened without following symlinks.
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !sqlitefile.SingleRegular(fi) {
		err = problem("invalid gateway lock")
	}
	if err == nil {
		err = syscall.Flock(int(f.Fd()), kind|syscall.LOCK_NB)
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

var tables = []struct {
	since int
	names []string
}{
	{8, []string{"orders", "transactions", "callbacks", "scan_cursors", "settings", "credentials", "slots", "notify_logs"}},
	{9, []string{"confirmation_tasks", "ton_scan_checkpoints", "callback_recoveries"}},
	{10, []string{"payment_attempts", "signing_keys", "payment_recoveries", "historical_scans"}},
	{12, []string{"integration_healths", "history_coverages"}},
	{14, []string{"gateway_recoveries", "cancellation_intents"}},
	{16, []string{"cancellation_reviews", "cancellation_review_audits"}},
	{18, []string{"cancellation_dispute_audits", "dispute_candidates"}},
}

func validate(ctx context.Context, path string) (result Result, err error) {
	err = readonly(ctx, path, func(db *sql.DB, _ string) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var check string
		if err := tx.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); err != nil {
			return err
		}
		if check != "ok" {
			return problem("SQLite integrity check failed")
		}
		var problems int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&problems); err != nil {
			return err
		}
		if problems != 0 {
			return problem("foreign key check failed")
		}
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&result.Schema); err != nil {
			return err
		}
		if result.Schema < 8 || result.Schema > 18 {
			return problem("unsupported payment schema")
		}
		// LitePay defines no triggers. A trigger in an archive would run hidden
		// SQL on every later gateway write, for example to rewrite payments.
		var triggers int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='trigger'").Scan(&triggers); err != nil {
			return err
		}
		if triggers != 0 {
			return problem("database contains triggers")
		}
		result.Counts = make(map[string]int64)
		for _, group := range tables {
			if group.since > result.Schema {
				break
			}
			for _, name := range group.names {
				var count int64
				// Count only ordinary main-schema tables: a view can expose rows that the gateway cannot update.
				query := `SELECT (SELECT count(*) FROM main.` + name + `) FROM pragma_table_list
					WHERE schema='main' AND type='table' AND name=? COLLATE NOCASE`
				err = tx.QueryRowContext(ctx, query, name).Scan(&count)
				if errors.Is(err, sql.ErrNoRows) {
					return problem("required ledger object is not an ordinary table")
				}
				if err != nil {
					return err
				}
				result.Counts[name] = count
			}
		}
		for _, check := range invariants {
			if result.Schema < check.min || check.max != 0 && result.Schema > check.max {
				continue
			}
			if err = tx.QueryRowContext(ctx, check.query).Scan(&problems); err != nil {
				return err
			}
			if problems != 0 {
				return problem("payment evidence, reservation, or recovery invariants failed")
			}
		}
		rows, err := tx.QueryContext(ctx, "SELECT typeof(payload),payload FROM settings")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var typ string
			var raw []byte
			if err = rows.Scan(&typ, &raw); err != nil {
				return err
			}
			trimmed := bytes.TrimSpace(raw)
			var obj *settings.Patch
			empty := len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
			if typ != "text" || !empty && (json.Unmarshal(trimmed, &obj) != nil || obj == nil) {
				return problem("invalid stored configuration")
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
		result.Integrity = "ok"
		return tx.Commit()
	})
	return result, err
}

func canonical(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}

func normalizeJournal(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", uri(path, "rw", false))
	if err != nil {
		return err
	}
	defer db.Close()
	var mode string
	if err = db.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode); err != nil {
		return err
	}
	if mode != "delete" {
		return problem("could not switch the staged database to a standalone journal")
	}
	return nil
}
