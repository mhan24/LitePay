package paymentdb

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

func Drill(ctx context.Context, path string) (Result, error) {
	dir, err := os.MkdirTemp("", "litepay-recovery-drill-")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(dir)
	archive := filepath.Join(dir, "backup.db")
	target := filepath.Join(dir, "restored.db")
	if _, err = Snapshot(ctx, path, archive); err != nil {
		return Result{}, err
	}
	result, err := Restore(ctx, archive, target)
	if err != nil {
		return Result{}, err
	}
	a, err := sql.Open("sqlite", uri(archive, "ro", false))
	if err != nil {
		return Result{}, err
	}
	defer a.Close()
	b, err := sql.Open("sqlite", uri(target, "ro", false))
	if err != nil {
		return Result{}, err
	}
	defer b.Close()
	if err = compareBusinessData(ctx, a, b, result.Schema); err != nil {
		return Result{}, err
	}
	result.Drill = "passed"
	return result, nil
}

func quoteName(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func compareBusinessData(ctx context.Context, a, b *sql.DB, version int) error {
	if err := compareRows(ctx, a, b, "SELECT type,name,tbl_name,sql FROM sqlite_schema ORDER BY type,name"); err != nil {
		return err
	}
	rows, err := a.QueryContext(ctx, "SELECT name,wr FROM pragma_table_list WHERE schema='main' AND type IN ('table','shadow','virtual') AND name<>'sqlite_schema'")
	if err != nil {
		return err
	}
	type table struct {
		name         string
		withoutRowID bool
	}
	var names []table
	for rows.Next() {
		var t table
		if err = rows.Scan(&t.name, &t.withoutRowID); err != nil {
			return errors.Join(err, rows.Close())
		}
		names = append(names, t)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, t := range names {
		name := t.name
		// Rotation changes four fields and can change generated columns derived from them.
		// The schema comparison already checks the generation expressions.
		cols, err := a.QueryContext(ctx, `SELECT name, NOT (?2>=14 AND ?1='gateway_recoveries' COLLATE NOCASE AND
				(hidden IN (2,3) OR name COLLATE NOCASE IN ('generation','acknowledged','reason','created_at')))
			FROM pragma_table_xinfo(?1) ORDER BY cid`, name, version)
		if err != nil {
			return err
		}
		var fields []string
		shadowed := map[string]bool{}
		for cols.Next() {
			var col string
			var compare bool
			if err = cols.Scan(&col, &compare); err != nil {
				return errors.Join(err, cols.Close())
			}
			shadowed[strings.ToLower(col)] = true
			if !compare {
				continue
			}
			id := quoteName(col)
			// Convert text to raw bytes to avoid timestamp normalization by the driver.
			fields = append(fields, "typeof("+id+")", "CASE typeof("+id+") WHEN 'text' THEN CAST("+id+" AS BLOB) ELSE "+id+" END")
		}
		if err = errors.Join(cols.Err(), cols.Close()); err != nil {
			return err
		}
		if !t.withoutRowID {
			for _, id := range []string{"rowid", "_rowid_", "oid"} {
				if !shadowed[id] {
					fields = append(fields, id)
					break
				}
			}
		}
		// Both files originate from the same SQLite backup. Scanning the table
		// B-tree preserves rowid or WITHOUT ROWID primary-key order.
		if err = compareRows(ctx, a, b, "SELECT "+strings.Join(fields, ",")+" FROM "+quoteName(name)+" NOT INDEXED"); err != nil {
			return err
		}
	}
	return nil
}

// Read one row at a time; neither credentials nor order values are logged.
func compareRows(ctx context.Context, a, b *sql.DB, query string) error {
	left, err := a.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer left.Close()
	right, err := b.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer right.Close()
	columns, err := left.Columns()
	if err != nil {
		return err
	}
	leftValues, rightValues := make([]any, len(columns)), make([]any, len(columns))
	leftArgs, rightArgs := make([]any, len(columns)), make([]any, len(columns))
	for i := range columns {
		leftArgs[i] = &leftValues[i]
		rightArgs[i] = &rightValues[i]
	}
	for {
		l, r := left.Next(), right.Next()
		if l != r {
			return problem("business rows differ after recovery")
		}
		if !l {
			break
		}
		if err = left.Scan(leftArgs...); err != nil {
			return err
		}
		if err = right.Scan(rightArgs...); err != nil {
			return err
		}
		if !reflect.DeepEqual(leftValues, rightValues) {
			return problem("business rows differ after recovery")
		}
	}
	return errors.Join(left.Err(), right.Err())
}
