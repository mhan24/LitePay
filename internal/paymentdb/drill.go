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

func defaultCallbackTransition(db *sql.DB, orderID any) bool {
	var eligible bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM cancellation_reviews r CROSS JOIN gateway_recoveries g
		WHERE g.id=1 AND r.order_id=? AND r.state='refund_recorded' AND litepay_valid_instant(r.resolved_at)
		AND has_text(r.refund_reference) AND has_text(r.operator) AND has_text(r.reason)
		AND ((r.review_generation IS g.generation AND EXISTS(
			SELECT 1 FROM cancellation_review_audits x WHERE x.review_id=r.id
			AND x.generation=g.generation AND x.refund_reference=r.refund_reference
			AND x.operator=r.operator AND x.reason=r.reason))
		OR r.review_generation IS NOT g.generation))`, orderID).Scan(&eligible)
	return err == nil && eligible
}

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
		selectedColumns, stateIndex, orderIndex := 0, -1, -1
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
			if name == "callbacks" && version >= 16 && strings.EqualFold(col, "state") {
				stateIndex = selectedColumns
			}
			if name == "callbacks" && version >= 16 && strings.EqualFold(col, "order_id") {
				orderIndex = selectedColumns
			}
			selectedColumns++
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
		query := "SELECT " + strings.Join(fields, ",") + " FROM " + quoteName(name) + " NOT INDEXED"
		if name == "callbacks" && version >= 16 {
			if stateIndex < 0 || orderIndex < 0 {
				return problem("callback identity or state column is missing")
			}
			err = compareCallbackRows(ctx, a, b, query, stateIndex, orderIndex, defaultCallbackTransition)
		} else {
			err = compareRows(ctx, a, b, query)
		}
		if err != nil {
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
	rightColumns, err := right.Columns()
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(columns, rightColumns) {
		return problem("business rows differ after recovery")
	}
	leftValues, rightValues := make([]any, len(columns)), make([]any, len(rightColumns))
	leftArgs, rightArgs := make([]any, len(columns)), make([]any, len(rightColumns))
	for i := range columns {
		leftArgs[i] = &leftValues[i]
	}
	for i := range rightColumns {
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

// A restore reopens a refund callback after rotating the recovery generation.
// First compare all raw columns. If their only difference is the state of one
// callback, permit exactly canceled_refunded -> merchant_review.
func compareCallbackRows(ctx context.Context, a, b *sql.DB, query string, stateIndex, orderIndex int, direction func(*sql.DB, any) bool) error {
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
	rightColumns, err := right.Columns()
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(columns, rightColumns) {
		return problem("business rows differ after recovery")
	}
	leftValues, rightValues := make([]any, len(columns)), make([]any, len(rightColumns))
	leftArgs, rightArgs := make([]any, len(columns)), make([]any, len(rightColumns))
	for i := range columns {
		leftArgs[i] = &leftValues[i]
	}
	for i := range rightColumns {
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
		if !callbackState(leftValues[stateIndex*2], leftValues[stateIndex*2+1], "canceled_refunded") {
			if !reflect.DeepEqual(leftValues, rightValues) {
				return problem("business rows differ after recovery")
			}
			continue
		}
		if !direction(a, leftValues[orderIndex*2+1]) {
			if !reflect.DeepEqual(leftValues, rightValues) {
				return problem("business rows differ after recovery")
			}
			continue
		}
		if !callbackState(rightValues[stateIndex*2], rightValues[stateIndex*2+1], "merchant_review") {
			return problem("business rows differ after recovery")
		}
		leftValues[stateIndex*2], leftValues[stateIndex*2+1] = rightValues[stateIndex*2], rightValues[stateIndex*2+1]
		if !reflect.DeepEqual(leftValues, rightValues) {
			return problem("business rows differ after recovery")
		}
	}
	return errors.Join(left.Err(), right.Err())
}

func callbackState(kind, value any, want string) bool {
	switch text := value.(type) {
	case string:
		return kind == "text" && text == want
	case []byte:
		return kind == "text" && string(text) == want
	default:
		return false
	}
}
