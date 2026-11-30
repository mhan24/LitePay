package cancelsync

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

func operatorName() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "uid:" + strconv.Itoa(os.Getuid())
}
func reviewInputs(trade, reason string) error {
	if strings.TrimSpace(trade) == "" {
		return errors.New("review requires a trade ID")
	}
	if reason == "" || utf8.RuneCountInString(reason) > 300 {
		return errors.New("a review reason (1-300 characters) is required")
	}
	return nil
}

// The merchant database and journal are separate. Read the receipt again after gateway I/O.
func (r *Runner) confirmReviewSource(ctx context.Context, before sourcePayment) error {
	after, found, err := r.source.lookupPayment(ctx, r.gateway, before.id, before.trade, before.order, before.code != "")
	if err != nil {
		return err
	}
	if !found || before != after {
		return errors.New("merchant payment changed during review")
	}
	return nil
}

func (r *Runner) ReviewMissing(ctx context.Context, trade, reason string) error {
	reason = strings.TrimSpace(reason)
	if err := reviewInputs(trade, reason); err != nil {
		return err
	}
	rows, err := r.state.QueryContext(ctx, `SELECT c.payment_id,c.order_id,COALESCE(e.generation,''),COALESCE(er.outcome,''),c.attempts,c.updated_at
		FROM cancellations c LEFT JOIN gateway_epochs e ON e.gateway=c.gateway
		LEFT JOIN epoch_receipts er ON er.gateway=c.gateway AND er.payment_id=c.payment_id AND er.trade_id=c.trade_id AND er.order_id=c.order_id AND er.generation=e.generation
		WHERE c.gateway=? AND c.trade_id=? AND c.outcome='missing_gateway' LIMIT 2`, r.gateway, trade)
	if err != nil {
		return err
	}
	var id, attempts int64
	var updated float64
	var order, gen, receipt string
	count := 0
	for rows.Next() {
		count++
		if err := rows.Scan(&id, &order, &gen, &receipt, &attempts, &updated); err != nil {
			return errors.Join(err, rows.Close())
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if count != 1 {
		return errors.New("exactly one unresolved missing task must match")
	}
	if gen != "" && receipt != "missing_gateway" {
		return errors.New("missing confirmations have not been replayed for this gateway generation")
	}
	payment, found, err := r.source.lookupPayment(ctx, r.gateway, id, trade, order, false)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("merchant cancellation no longer matches")
	}
	outcome, err := r.cancel(ctx, trade, order, payment.token)
	if err != nil {
		return err
	}
	switch outcome {
	case "missing_gateway":
		outcome = "reviewed_missing"
	case "closed":
	default:
		return errors.New("gateway state changed; recheck payment before review")
	}
	if gen != "" {
		current, err := r.gatewayGeneration(ctx, payment.token)
		if err != nil {
			return err
		}
		if current != gen {
			return errors.New("gateway generation changed; replay missing confirmations before review")
		}
	}
	if err := r.confirmReviewSource(ctx, payment); err != nil {
		return err
	}
	now := seconds(r.now())
	return withGeneration(ctx, r.state, r.gateway, gen, func(tx *sql.Tx) error {
		row, err := tx.ExecContext(ctx, `UPDATE cancellations SET outcome=?,updated_at=? WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=? AND outcome='missing_gateway' AND attempts=? AND updated_at=?`, outcome, now, r.gateway, id, trade, order, attempts, updated)
		if err != nil {
			return err
		}
		n, err := row.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("missing cancellation changed during review")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO missing_reviews(gateway,payment_id,trade_id,order_id,generation,operator,reason,created_at) VALUES(?,?,?,?,?,?,?,?)`, r.gateway, id, trade, order, gen, operatorName(), reason, now); err != nil {
			return err
		}
		if gen != "" {
			_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO epoch_receipts(gateway,payment_id,trade_id,order_id,generation,outcome,updated_at) VALUES(?,?,?,?,?,?,?)`, r.gateway, id, trade, order, gen, outcome, now)
		}
		return err
	})
}

type rowsQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type conflictEvidence struct {
	id                   int64
	order, kind, outcome string
	attempts             int64
	updated              float64
	code, paid           string
}

func unresolved(ctx context.Context, db rowsQuerier, gateway, trade string) ([]conflictEvidence, error) {
	rows, err := db.QueryContext(ctx, `SELECT payment_id,order_id,'cancellation',outcome,attempts,updated_at,'','' FROM cancellations WHERE gateway=?1 AND trade_id=?2 AND outcome IN ('paid_conflict','missing_gateway')
	UNION ALL SELECT payment_id,order_id,'anomaly',outcome,attempts,updated_at,exception_code,paid_at FROM payment_anomalies WHERE gateway=?1 AND trade_id=?2 AND outcome<>'reviewed_conflict'
	ORDER BY 1,2,3`, gateway, trade)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []conflictEvidence
	for rows.Next() {
		var e conflictEvidence
		if err := rows.Scan(&e.id, &e.order, &e.kind, &e.outcome, &e.attempts, &e.updated, &e.code, &e.paid); err != nil {
			return nil, err
		}
		records = append(records, e)
	}
	return records, rows.Err()
}
func (r *Runner) ReviewConflict(ctx context.Context, trade, reason string) error {
	reason = strings.TrimSpace(reason)
	if err := reviewInputs(trade, reason); err != nil {
		return err
	}
	if err := r.checkGeneration(ctx); err != nil {
		return err
	}
	gen, err := journalGeneration(ctx, r.state, r.gateway)
	if err != nil {
		return err
	}
	before, err := unresolved(ctx, r.state, r.gateway, trade)
	if err != nil {
		return err
	}
	if len(before) == 0 {
		return errors.New("no unresolved paid conflict matches")
	}
	id, order := before[0].id, before[0].order
	anomaly := false
	for _, e := range before {
		if e.id != id || e.order != order {
			return errors.New("multiple unresolved payment identities match")
		}
		anomaly = anomaly || e.kind == "anomaly"
	}
	payment, unpaid, err := r.source.lookupPayment(ctx, r.gateway, id, trade, order, false)
	if err != nil {
		return err
	}
	receipt, late, err := r.source.lookupPayment(ctx, r.gateway, id, trade, order, true)
	if err != nil {
		return err
	}
	if unpaid == late {
		return errors.New("merchant cancellation identity changed")
	}
	if late {
		anomaly = true
		payment = receipt
		for _, e := range before {
			if e.kind == "anomaly" && (e.code != receipt.code || e.paid != receipt.paidAt) {
				return errors.New("merchant receipt changed; synchronize the conflict before review")
			}
		}
	}
	outcome, err := r.cancel(ctx, trade, order, payment.token)
	if err != nil {
		return err
	}
	if outcome != "paid_conflict" && !(anomaly && outcome == "closed") {
		return errors.New("gateway payment state changed; recheck funds")
	}
	data, err := r.reviewStatus(ctx, trade, order, payment.token)
	if err != nil {
		return err
	}
	if gen == "" || data.Generation != gen || !data.RefundRecorded {
		return errors.New("gateway has no current audited refund record")
	}
	if err := r.confirmReviewSource(ctx, payment); err != nil {
		return err
	}
	now := seconds(r.now())
	return withGeneration(ctx, r.state, r.gateway, gen, func(tx *sql.Tx) error {
		current, err := unresolved(ctx, tx, r.gateway, trade)
		if err != nil {
			return err
		}
		if !slices.Equal(current, before) {
			return errors.New("paid conflict changed during review")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO conflict_reviews(gateway,payment_id,trade_id,order_id,generation,operator,reason,created_at) VALUES(?,?,?,?,?,?,?,?)`, r.gateway, id, trade, order, gen, operatorName(), reason, now); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE cancellations SET outcome='reviewed_conflict',updated_at=? WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=? AND outcome IN ('paid_conflict','missing_gateway')`, now, r.gateway, id, trade, order); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE payment_anomalies SET outcome='reviewed_conflict',review_generation=?,checked_generation=?,updated_at=? WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=? AND outcome<>'reviewed_conflict'`, gen, gen, now, r.gateway, id, trade, order); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO epoch_receipts(gateway,payment_id,trade_id,order_id,generation,outcome,updated_at) VALUES(?,?,?,?,?,'reviewed_conflict',?)`, r.gateway, id, trade, order, gen, now)
		return err
	})
}
