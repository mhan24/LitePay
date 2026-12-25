// Package cancelsync reconciles merchant cancellations with the LitePay gateway.
package cancelsync

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "github.com/glebarez/go-sqlite"
	"litepay/internal/sqlitefile"
)

//go:embed journal.sql
var journalSchema string

var sqliteSuffixes = sqlitefile.Suffixes[:]

// Older journals used the literal CLI origin as a key. Reuse a unique spelling
// so reviews and receipts survive configuration changes without rewriting them.
func journalGateway(ctx context.Context, db *sql.DB, gateway string) (string, error) {
	want, err := parseGatewayOrigin(gateway)
	if err != nil {
		return "", err
	}
	rows, err := db.QueryContext(ctx, `SELECT gateway FROM discovery
		UNION SELECT gateway FROM discovery_orders
		UNION SELECT gateway FROM discovery_boundaries
		UNION SELECT gateway FROM discovery_seen_orders
		UNION SELECT gateway FROM discovery_health
		UNION SELECT gateway FROM anomaly_discovery
		UNION SELECT gateway FROM gateway_epochs
		UNION SELECT gateway FROM cancellations
		UNION SELECT gateway FROM payment_anomalies
		UNION SELECT gateway FROM superseded_tasks
		UNION SELECT gateway FROM epoch_receipts
		UNION SELECT gateway FROM conflict_reviews
		UNION SELECT gateway FROM missing_reviews`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var match string
	for rows.Next() {
		var key sql.NullString
		if err := rows.Scan(&key); err != nil {
			return "", err
		}
		if candidate, err := parseGatewayOrigin(key.String); err == nil && candidate == want {
			if match != "" {
				return "", errors.New("multiple journal keys for the same gateway; reconcile the existing journals before retrying")
			}
			match = key.String
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if match != "" {
		return match, nil
	}
	return want.String(), nil
}

func inTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func queryAll[T any](rows *sql.Rows, err error, scan func(*sql.Rows, *T) error) ([]T, error) {
	if err != nil {
		return nil, err
	}
	var out []T
	for rows.Next() {
		var item T
		if err := scan(rows, &item); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		out = append(out, item)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

func recordEpochReceipt(ctx context.Context, tx *sql.Tx, gateway string, id int64, trade, order, gen, outcome string, now float64) error {
	// A canceled order still answers "closed" after a late deposit. Preserve
	// the anomaly's payment evidence across lane changes. Without an anomaly,
	// legacy journals may contain a copied hold awaiting its first real reply.
	_, err := tx.ExecContext(ctx, `INSERT INTO epoch_receipts(gateway,payment_id,trade_id,order_id,generation,outcome,updated_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(gateway,payment_id,trade_id,order_id,generation) DO UPDATE SET outcome=excluded.outcome,updated_at=excluded.updated_at
		WHERE excluded.outcome IN ('paid_conflict','reviewed_conflict')
			OR epoch_receipts.outcome NOT IN ('paid_conflict','reviewed_conflict')
			OR NOT EXISTS(SELECT 1 FROM superseded_tasks s WHERE s.gateway=excluded.gateway
				AND s.payment_id=excluded.payment_id AND s.kind='anomaly'
				AND s.trade_id=excluded.trade_id AND s.order_id=excluded.order_id)`,
		gateway, id, trade, order, gen, outcome, now)
	return err
}

func resolveFile(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if _, err := os.Lstat(abs); !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("cannot resolve file %q", abs)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(abs)), nil
}

func checkSeparateFiles(source, state string) error {
	a, err := resolveFile(source)
	if err != nil {
		return err
	}
	b, err := resolveFile(state)
	if err != nil {
		return err
	}
	for _, sx := range sqlitefile.Suffixes {
		p := a + sx
		info, err := os.Stat(p) // #nosec G703 -- Compare identities of the operator-supplied local files before opening either database.
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		for _, sy := range sqlitefile.Suffixes {
			q := b + sy
			other, err := os.Stat(q)
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			if p == q || (info != nil && other != nil && os.SameFile(info, other)) {
				return errors.New("state must be separate from the commerce database and its SQLite side files")
			}
		}
	}
	return nil
}

func journalFile(path string) (string, error) {
	name, err := resolveFile(path)
	if err != nil {
		return "", err
	}
	exists := false
	for _, suffix := range sqlitefile.Suffixes {
		fi, err := os.Lstat(name + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if suffix == "" {
			exists = true
		}
		if !exists {
			return "", errors.New("journal database is missing but SQLite side files remain")
		}
		if !sqlitefile.SingleRegular(fi) {
			return "", errors.New("journal files must be regular with a single link")
		}
	}
	if !exists {
		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600) // #nosec G304 -- Local operator chooses the journal; exclusive creation prevents overwriting.
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				return journalFile(name)
			}
			return "", err
		}
		if err = f.Close(); err != nil {
			return "", err
		}
	}
	return name, nil
}

func OpenJournal(ctx context.Context, path string) (*sql.DB, error) {
	dsn := ":memory:?_txlock=immediate"
	if path != ":memory:" {
		if strings.TrimSpace(path) == "" || strings.HasPrefix(path, "file:") {
			return nil, errors.New("state requires a filesystem path")
		}
		name, err := journalFile(path)
		if err != nil {
			return nil, err
		}
		u := url.URL{Scheme: "file", Path: name}
		q := u.Query()
		q.Set("mode", "rw")
		q.Set("_txlock", "immediate")
		q.Set("_pragma", "busy_timeout(20000)")
		u.RawQuery = q.Encode()
		dsn = u.String()
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = initJournal(ctx, db, path != ":memory:"); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func initJournal(ctx context.Context, db *sql.DB, onDisk bool) error {
	var nonempty bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE name NOT GLOB 'sqlite_*')
		OR (SELECT application_id FROM pragma_application_id) <> 0
		OR (SELECT user_version FROM pragma_user_version) <> 0`).Scan(&nonempty); err != nil {
		return err
	}
	if nonempty {
		columns := map[string]bool{}
		identity := map[string]int{}
		rows, err := db.QueryContext(ctx, `SELECT name,pk FROM pragma_table_info('cancellations')`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var col string
			var pos int
			if err := rows.Scan(&col, &pos); err != nil {
				return errors.Join(err, rows.Close())
			}
			columns[col] = true
			if pos != 0 {
				identity[col] = pos
			}
		}
		if err = errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if !maps.Equal(identity, map[string]int{"gateway": 1, "payment_id": 2, "trade_id": 3, "order_id": 4}) || !columns["outcome"] || !columns["attempts"] || !columns["next_at"] || !columns["updated_at"] {
			return errors.New("state file is not a LitePay cancellation journal")
		}
	}
	if onDisk {
		var mode string
		if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
			return err
		}
		if mode != "wal" {
			return errors.New("could not enable WAL on cancellation journal")
		}
	}
	return inTx(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, journalSchema); err != nil {
			return err
		}
		var superseded bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('superseded_tasks'))`).Scan(&superseded); err != nil {
			return err
		}
		if !superseded {
			return errors.New("state file does not support merchant identity supersession")
		}
		// A carried hold survives the identity correction and gateway restores.
		// NULL means ordinary work, '' needs a fresh request, otherwise the
		// value is the generation in which the replacement was checked.
		for _, m := range []struct{ table, column, migrate string }{
			{"cancellations", "missing_streak", "ALTER TABLE cancellations ADD COLUMN missing_streak INTEGER NOT NULL DEFAULT 0"},
			{"cancellations", "carried_generation", `ALTER TABLE cancellations ADD COLUMN carried_generation TEXT;
				UPDATE cancellations SET carried_generation='' WHERE attempts=0 AND outcome IN ('paid_conflict','missing_gateway')
				AND EXISTS(SELECT 1 FROM superseded_tasks s WHERE s.gateway=cancellations.gateway AND s.payment_id=cancellations.payment_id
					AND s.kind='cancellation' AND (s.trade_id<>cancellations.trade_id OR s.order_id<>cancellations.order_id))`},
			{"payment_anomalies", "carried_generation", `ALTER TABLE payment_anomalies ADD COLUMN carried_generation TEXT;
				UPDATE payment_anomalies SET carried_generation='',checked_generation='' WHERE attempts=0 AND outcome IN ('paid_conflict','missing_gateway')
				AND EXISTS(SELECT 1 FROM superseded_tasks s WHERE s.gateway=payment_anomalies.gateway AND s.payment_id=payment_anomalies.payment_id
					AND s.kind='anomaly' AND (s.trade_id<>payment_anomalies.trade_id OR s.order_id<>payment_anomalies.order_id))`},
		} {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)`, m.table, m.column).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				if _, err := tx.ExecContext(ctx, m.migrate); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func journalGeneration(ctx context.Context, q rowQuerier, gateway string) (string, error) {
	var generation string
	err := q.QueryRowContext(ctx, `SELECT COALESCE((SELECT generation FROM gateway_epochs WHERE gateway=?),'')`, gateway).Scan(&generation)
	return generation, err
}

func ensureGeneration(ctx context.Context, q rowQuerier, gateway, expected string) error {
	cur, err := journalGeneration(ctx, q, gateway)
	if err != nil {
		return err
	}
	if cur != expected {
		return errors.New("gateway generation changed before recording the result")
	}
	return nil
}

func withGeneration(ctx context.Context, db *sql.DB, gateway, expected string, fn func(*sql.Tx) error) error {
	return inTx(ctx, db, func(tx *sql.Tx) error {
		if err := ensureGeneration(ctx, tx, gateway, expected); err != nil {
			return err
		}
		return fn(tx)
	})
}

type queueStatus struct {
	Pending, Failures, Conflicts, Missing, DiscoveryPending, DiscoveryLag int64
	Generation                                                            string
	ReplayComplete                                                        bool
}

func statusSnapshot(ctx context.Context, db *sql.DB, gateway string, now float64) (queueStatus, error) {
	// A single SQLite statement observes both queues, discovery cursors and the recovery generation together.
	var s queueStatus
	var scanned bool
	err := db.QueryRowContext(ctx, `WITH
	c AS (SELECT outcome, payment_id,trade_id,order_id FROM cancellations WHERE gateway=?1 AND outcome IN ('queued','retry','missing_gateway','paid_conflict','source_review')),
	a AS (SELECT outcome,payment_id,trade_id,order_id FROM payment_anomalies WHERE gateway=?1 AND outcome IN ('queued','retry','awaiting_funds','paid_conflict','source_review','missing_gateway')),
	discovery_status AS (
		SELECT COALESCE((SELECT pending FROM discovery_health WHERE gateway=?1),1) pending,
		       COALESCE((SELECT oldest_unread_at FROM discovery_health WHERE gateway=?1),0) oldest
		UNION ALL SELECT COALESCE((SELECT pending FROM anomaly_discovery WHERE gateway=?1),1),
		       COALESCE((SELECT oldest_unread_at FROM anomaly_discovery WHERE gateway=?1),0))
	SELECT
	(SELECT count(*) FROM c WHERE outcome IN ('retry','queued'))+(SELECT count(*) FROM a WHERE outcome IN ('queued','retry','awaiting_funds'))+(SELECT count(*) FROM discovery_orders WHERE gateway=?1),
	(SELECT count(*) FROM c WHERE outcome IN ('retry','missing_gateway'))+(SELECT count(*) FROM a WHERE outcome IN ('retry','missing_gateway')),
	(SELECT count(*) FROM (SELECT payment_id,trade_id,order_id FROM c WHERE outcome IN ('paid_conflict','source_review') UNION SELECT payment_id,trade_id,order_id FROM a WHERE outcome IN ('paid_conflict','source_review'))),
	(SELECT count(*) FROM c WHERE outcome='missing_gateway'),
	(SELECT max(pending) FROM discovery_status),
	CAST(max(0,COALESCE(?2-(SELECT min(oldest) FROM discovery_status WHERE pending<>0 AND oldest>0),0)) AS INTEGER),
	COALESCE((SELECT generation FROM gateway_epochs WHERE gateway=?1),''),
	COALESCE((SELECT scanned FROM gateway_epochs WHERE gateway=?1),0)`, gateway, now).Scan(&s.Pending, &s.Failures, &s.Conflicts, &s.Missing, &s.DiscoveryPending, &s.DiscoveryLag, &s.Generation, &scanned)
	s.ReplayComplete = s.Generation != "" && scanned && s.Pending == 0 && s.Failures == 0 && s.Conflicts == 0 && s.DiscoveryPending == 0
	return s, err
}

func resetDiscovery(ctx context.Context, db *sql.DB, gateway string) error {
	return inTx(ctx, db, func(tx *sql.Tx) error {
		for _, q := range []string{
			`INSERT INTO discovery(gateway) VALUES(?) ON CONFLICT(gateway) DO UPDATE SET canceled_at='',order_id=0,audit_payment_id=0,next_audit=0`,
			`DELETE FROM discovery_orders WHERE gateway=?`, `DELETE FROM discovery_health WHERE gateway=?`, `DELETE FROM anomaly_discovery WHERE gateway=?`,
			`DELETE FROM discovery_boundaries WHERE gateway=?`, `DELETE FROM discovery_seen_orders WHERE gateway=?`,
		} {
			if _, err := tx.ExecContext(ctx, q, gateway); err != nil {
				return err
			}
		}
		return nil
	})
}
