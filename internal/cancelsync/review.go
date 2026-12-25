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
	if err := r.checkGeneration(ctx); err != nil {
		return err
	}
	type missingRow struct {
		id, attempts int64
		updated      float64
		order, trade string
		gen, receipt string
		anomaly      bool
		code, paid   string
		checked      string
	}
	rows, err := r.state.QueryContext(ctx, `WITH ids AS (
		SELECT payment_id FROM cancellations WHERE gateway=?1 AND trade_id=?2 AND outcome='missing_gateway'
		UNION
		SELECT payment_id FROM payment_anomalies WHERE gateway=?1 AND trade_id=?2 AND outcome='missing_gateway'
		)
		SELECT c.payment_id,c.order_id,c.trade_id,COALESCE(e.generation,''),
			CASE WHEN c.carried_generation='' THEN '' ELSE COALESCE(er.outcome,'') END,
			c.attempts,c.updated_at,0,'','',COALESCE(c.carried_generation,'')
		FROM cancellations c LEFT JOIN gateway_epochs e ON e.gateway=c.gateway
		LEFT JOIN epoch_receipts er ON er.gateway=c.gateway AND er.payment_id=c.payment_id
			AND er.trade_id=c.trade_id AND er.order_id=c.order_id AND er.generation=e.generation
		WHERE c.gateway=?1 AND c.outcome='missing_gateway' AND c.payment_id IN ids
		UNION ALL
		SELECT a.payment_id,a.order_id,a.trade_id,COALESCE(e.generation,''),COALESCE(er.outcome,''),
			a.attempts,a.updated_at,1,a.exception_code,a.paid_at,a.checked_generation
		FROM payment_anomalies a LEFT JOIN gateway_epochs e ON e.gateway=a.gateway
		LEFT JOIN epoch_receipts er ON er.gateway=a.gateway AND er.payment_id=a.payment_id
			AND er.trade_id=a.trade_id AND er.order_id=a.order_id AND er.generation=e.generation
		WHERE a.gateway=?1 AND a.outcome='missing_gateway' AND a.payment_id IN ids
		ORDER BY 1,2,8 LIMIT 2`, r.gateway, trade)
	matches, err := queryAll(rows, err, func(rs *sql.Rows, m *missingRow) error {
		var anomaly int
		if err := rs.Scan(&m.id, &m.order, &m.trade, &m.gen, &m.receipt, &m.attempts, &m.updated,
			&anomaly, &m.code, &m.paid, &m.checked); err != nil {
			return err
		}
		m.anomaly = anomaly != 0
		return nil
	})
	if err != nil {
		return err
	}
	if len(matches) == 0 {
		return errors.New("no unresolved missing task matches")
	}
	id, anomaly := matches[0].id, matches[0].anomaly
	current, found, err := r.source.lookupPaymentID(ctx, r.gateway, id, anomaly)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("merchant payment no longer matches")
	}
	reviewed := make([]missingRow, 0, len(matches))
	for _, m := range matches {
		if m.id != id || m.anomaly != anomaly || m.trade != current.trade || m.order != current.order || m.order == "" {
			return errors.New("multiple unresolved payment identities match")
		}
		if m.gen != "" {
			if m.anomaly && m.checked != m.gen {
				return errors.New("missing anomaly has not been checked for this gateway generation")
			}
			if !m.anomaly && m.receipt != "missing_gateway" && !(m.checked == m.gen && m.receipt == "closed") {
				return errors.New("missing confirmations have not been replayed for this gateway generation")
			}
		}
		if m.anomaly && (m.code != current.code || m.paid != current.paidAt) {
			return errors.New("merchant receipt changed; synchronize the conflict before review")
		}
		reviewed = append(reviewed, m)
	}
	order, gen := current.order, reviewed[0].gen
	outcome, err := r.cancel(ctx, current.trade, order, current.token)
	if err != nil {
		return err
	}
	if outcome == "missing_gateway" {
		if !anomaly && reviewed[0].receipt == "closed" {
			return errors.New("gateway order disappeared after the identity correction")
		}
		outcome = "reviewed_missing"
	} else if outcome != "closed" {
		return errors.New("gateway state changed; recheck payment before review")
	}
	if anomaly || outcome == "closed" || reviewed[0].checked != "" {
		// Closing the instruction does not rule out a late receipt. Any
		// evidence of funds must go through the refund review instead.
		data, err := r.reviewStatus(ctx, current.trade, order, current.token)
		if err != nil {
			return err
		}
		if data.Generation != gen || data.ReviewStatus != "none" {
			return errors.New("gateway payment evidence changed; recheck funds before review")
		}
		if anomaly && outcome == "closed" {
			return errors.New("merchant recorded a payment on a closed order; recheck the deposit before review")
		}
	}
	if gen != "" {
		currentGen, err := r.gatewayGeneration(ctx, current.token)
		if err != nil {
			return err
		}
		if currentGen != gen {
			return errors.New("gateway generation changed; replay missing confirmations before review")
		}
	}
	if err := r.confirmReviewSource(ctx, current); err != nil {
		return err
	}
	now := seconds(r.now())
	return withGeneration(ctx, r.state, r.gateway, gen, func(tx *sql.Tx) error {
		for _, m := range reviewed {
			var row sql.Result
			var err error
			if anomaly {
				row, err = tx.ExecContext(ctx, `UPDATE payment_anomalies SET outcome=?,checked_generation=?,updated_at=?,carried_generation=NULL
					WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=? AND outcome='missing_gateway'
					AND attempts=? AND updated_at=? AND exception_code=? AND paid_at=?`,
					outcome, gen, now, r.gateway, id, m.trade, m.order, m.attempts, m.updated, m.code, m.paid)
			} else {
				row, err = tx.ExecContext(ctx, `UPDATE cancellations SET outcome=?,updated_at=?,carried_generation=NULL WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=? AND outcome='missing_gateway' AND attempts=? AND updated_at=?`,
					outcome, now, r.gateway, id, m.trade, m.order, m.attempts, m.updated)
			}
			if err != nil {
				return err
			}
			n, err := row.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return errors.New("missing task changed during review")
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO missing_reviews(gateway,payment_id,trade_id,order_id,generation,operator,reason,created_at) VALUES(?,?,?,?,?,?,?,?)`, r.gateway, id, current.trade, m.order, gen, operatorName(), reason, now); err != nil {
				return err
			}
		}
		if gen != "" {
			return recordEpochReceipt(ctx, tx, r.gateway, id, current.trade, order, gen, outcome, now)
		}
		return nil
	})
}

type rowsQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type conflictEvidence struct {
	id                          int64
	trade, order, kind, outcome string
	attempts                    int64
	updated                     float64
	code, paid                  string
	closedInGeneration          bool
}

func unresolved(ctx context.Context, db rowsQuerier, gateway, trade string) ([]conflictEvidence, error) {
	rows, err := db.QueryContext(ctx, `WITH ids AS (
	SELECT payment_id FROM cancellations WHERE gateway=?1 AND trade_id=?2 AND outcome IN ('paid_conflict','source_review','missing_gateway')
	UNION SELECT payment_id FROM payment_anomalies WHERE gateway=?1 AND trade_id=?2 AND outcome IN ('paid_conflict','source_review','awaiting_funds','missing_gateway')
	)
	SELECT payment_id,trade_id,order_id,'cancellation',outcome,attempts,updated_at,'','',
		outcome='paid_conflict' AND attempts>0 AND EXISTS(
			SELECT 1 FROM epoch_receipts er JOIN gateway_epochs g USING(gateway,generation)
			WHERE er.gateway=c.gateway AND er.payment_id=c.payment_id AND er.trade_id=c.trade_id AND er.order_id=c.order_id
				AND er.generation=c.carried_generation AND er.outcome='closed')
	FROM cancellations c
	WHERE gateway=?1 AND outcome IN ('paid_conflict','source_review','missing_gateway') AND payment_id IN ids
	UNION ALL SELECT payment_id,trade_id,order_id,'anomaly',outcome,attempts,updated_at,exception_code,paid_at,0 FROM payment_anomalies
	WHERE gateway=?1 AND payment_id IN ids
	ORDER BY 1,2,3,4`, gateway, trade)
	return queryAll(rows, err, func(rs *sql.Rows, e *conflictEvidence) error {
		return rs.Scan(&e.id, &e.trade, &e.order, &e.kind, &e.outcome, &e.attempts, &e.updated, &e.code, &e.paid, &e.closedInGeneration)
	})
}

type paymentIdentity struct{ trade, order string }

// An intermediate correction may inherit a hold without ever receiving funds.
// Use real payment replies, including those under the current identifiers.
// Older journals could overwrite a late refund with a same-generation close.
// Accept that archive only with its exact anomaly and matching manual review.
const paymentHistorySQL = `(SELECT gateway,payment_id,trade_id,order_id FROM epoch_receipts
	WHERE outcome IN ('paid_conflict','reviewed_conflict')
	UNION ALL SELECT s.gateway,s.payment_id,s.trade_id,s.order_id FROM superseded_tasks s
	WHERE s.kind='anomaly' AND s.outcome='reviewed_conflict'
		AND s.review_generation<>'' AND s.review_generation=s.checked_generation
		AND EXISTS(SELECT 1 FROM conflict_reviews v WHERE v.gateway=s.gateway AND v.payment_id=s.payment_id
			AND v.trade_id=s.trade_id AND v.order_id=s.order_id AND v.generation=s.review_generation))`

func paymentHistory(ctx context.Context, db rowsQuerier, gateway string, id int64) ([]paymentIdentity, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT trade_id,order_id FROM `+paymentHistorySQL+`
		WHERE gateway=? AND payment_id=? ORDER BY trade_id,order_id`, gateway, id)
	return queryAll(rows, err, func(rs *sql.Rows, p *paymentIdentity) error {
		return rs.Scan(&p.trade, &p.order)
	})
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
	// A merchant can replace either identifier on the same payment. Never
	// cancel the replacement under the original review.
	id, order := before[0].id, before[0].order
	for _, e := range before {
		if e.id != id || e.trade != trade || e.order != order {
			return errors.New("multiple unresolved payment identities match")
		}
		if e.kind == "cancellation" && e.outcome == "source_review" {
			return errors.New("merchant receipt withdrawn; synchronize the corrected receipt before review")
		}
		// The upsert below must also notice a concurrently reviewed row.
		// Leave a superseded or unverified receipt for discovery to reconcile.
		switch e.outcome {
		case "paid_conflict", "missing_gateway", "source_review", "awaiting_funds":
		default:
			return errors.New("synchronize the pending merchant receipt before review")
		}
	}
	current, found, err := r.source.lookupPayment(ctx, r.gateway, id, trade, order, false)
	if err != nil {
		return err
	}
	unpaid := found
	receipt, late, err := r.source.lookupPayment(ctx, r.gateway, id, trade, order, true)
	if err != nil {
		return err
	}
	if late {
		current = receipt
	}
	if !unpaid && !late {
		return errors.New("merchant cancellation identity changed")
	}
	hasAnomaly := false
	for _, e := range before {
		if e.kind == "anomaly" {
			hasAnomaly = true
		}
	}
	if hasAnomaly {
		if !late || receipt.code == "" {
			return errors.New("merchant receipt changed; synchronize the conflict before review")
		}
		for _, e := range before {
			if e.kind == "anomaly" && (e.code != receipt.code || e.paid != receipt.paidAt) {
				return errors.New("merchant receipt changed; synchronize the conflict before review")
			}
		}
	}
	history, err := paymentHistory(ctx, r.state, r.gateway, id)
	if err != nil {
		return err
	}
	outcome, err := r.cancel(ctx, trade, order, current.token)
	if err != nil {
		return err
	}
	closedRecheck := outcome == "closed" && len(before) == 1 && before[0].closedInGeneration && len(history) > 0
	if outcome != "paid_conflict" && !(late && outcome == "closed") && !closedRecheck {
		return errors.New("gateway payment state changed; recheck funds")
	}
	// A restored order may now be closed even though this same identity
	// previously had funds. Only a genuinely empty replacement can lack a refund.
	self := paymentIdentity{trade, order}
	unfundedReplacement := !late && closedRecheck && !slices.Contains(history, self)
	hasPrior := false
	for _, p := range history {
		if p == self {
			continue
		}
		hasPrior = true
		// Superseded identifiers are read-only. Never send a cancellation.
		data, err := r.reviewStatus(ctx, p.trade, p.order, current.token)
		if err != nil {
			return err
		}
		if data.Generation != gen || !data.RefundRecorded {
			return errors.New("superseded payment has no current audited refund record")
		}
	}
	data, err := r.reviewStatus(ctx, trade, order, current.token)
	if err != nil {
		return err
	}
	if gen == "" || data.Generation != gen || !(data.RefundRecorded || unfundedReplacement && data.ReviewStatus == "none") {
		return errors.New("gateway has no current audited refund record")
	}
	currentGen, err := r.gatewayGeneration(ctx, current.token)
	if err != nil {
		return err
	}
	if currentGen != gen {
		return errors.New("gateway generation changed; replay conflicts before review")
	}
	if err := r.confirmReviewSource(ctx, current); err != nil {
		return err
	}
	now := seconds(r.now())
	return withGeneration(ctx, r.state, r.gateway, gen, func(tx *sql.Tx) error {
		current, err := unresolved(ctx, tx, r.gateway, trade)
		if err != nil {
			return err
		}
		originals, err := paymentHistory(ctx, tx, r.gateway, id)
		if err != nil {
			return err
		}
		if !slices.Equal(current, before) || !slices.Equal(originals, history) {
			return errors.New("paid conflict changed during review")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO conflict_reviews(gateway,payment_id,trade_id,order_id,generation,operator,reason,created_at) VALUES(?,?,?,?,?,?,?,?)`, r.gateway, id, trade, order, gen, operatorName(), reason, now); err != nil {
			return err
		}
		// On restore, recheck the old refunds even if the replacement is empty.
		if _, err = tx.ExecContext(ctx, `UPDATE cancellations SET outcome='reviewed_conflict',updated_at=?,
			carried_generation=CASE WHEN ? THEN ? END
			WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=? AND outcome IN ('paid_conflict','missing_gateway')`, now, hasPrior, gen, r.gateway, id, trade, order); err != nil {
			return err
		}
		if late && receipt.code != "" {
			// The merchant may have received the late payment before discovery
			// created an anomaly row. Materialize the exact reviewed receipt so
			// the next cross-lane discovery pass cannot turn it back into a
			// fresh conflict.
			if _, err = tx.ExecContext(ctx, `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,exception_code,paid_at,outcome,attempts,next_at,updated_at,review_generation,checked_generation)
				VALUES(?,?,?,?,?,?,'reviewed_conflict',0,?,?,?,?)
				ON CONFLICT(gateway,payment_id,trade_id,order_id) DO UPDATE SET
					exception_code=excluded.exception_code,paid_at=excluded.paid_at,outcome='reviewed_conflict',
					updated_at=excluded.updated_at,review_generation=excluded.review_generation,checked_generation=excluded.checked_generation,carried_generation=NULL`,
				r.gateway, id, trade, order, receipt.code, receipt.paidAt, now, now, gen, gen); err != nil {
				return err
			}
		}
		// The review journal covers the whole correction chain. The epoch
		// receipt must distinguish a verified refund from an empty replacement.
		receiptOutcome := "reviewed_conflict"
		if !data.RefundRecorded {
			receiptOutcome = "closed"
		}
		return recordEpochReceipt(ctx, tx, r.gateway, id, trade, order, gen, receiptOutcome, now)
	})
}
