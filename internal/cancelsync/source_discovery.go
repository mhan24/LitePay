package cancelsync

import (
	"context"
	"database/sql"
	"errors"
)

const (
	recentOrderBatch    = 200
	discoveryOrderBatch = 50
	orderPaymentBatch   = 50
	auditPaymentBatch   = 500
	paymentUpdateBatch  = 200
)

type sourceCursor struct {
	stamp string
	id    int64
}

// cursorPage uses separate indexed equality and range seeks so resuming deep in
// a single timestamp group does not rescan its earlier rows. The extra row is
// kept as evidence of unread source work, even on pages with no eligible payments.
func (s *Source) cursorPage(ctx context.Context, anomaly bool, after sourceCursor, limit int) (page []sourceCursor, unread *sourceCursor, err error) {
	table, column := "orders", "canceled_at"
	if anomaly {
		table, column = "payments", "updated_at"
	}
	prefix := "SELECT CAST(" + column + " AS TEXT), id FROM " + table + " WHERE " + column
	order := " ORDER BY " + column + ",id LIMIT ?"
	read := func(query string, args ...any) error {
		rows, err := s.query(ctx, query, args...)
		items, err := queryAll(rows, err, func(r *sql.Rows, c *sourceCursor) error { return r.Scan(&c.stamp, &c.id) })
		page = append(page, items...)
		return err
	}
	if after == (sourceCursor{}) {
		err = read(prefix+" IS NOT NULL"+order, limit+1)
	} else {
		err = read(prefix+"=? AND id>? ORDER BY id LIMIT ?", after.stamp, after.id, limit+1)
		if err == nil && len(page) <= limit {
			err = read(prefix+">?"+order, after.stamp, limit+1-len(page))
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if len(page) > limit {
		unread = &page[limit]
		page = page[:limit]
	}
	return page, unread, nil
}

func nextCursor(prior sourceCursor, page []sourceCursor) sourceCursor {
	if len(page) == 0 {
		return prior
	}
	return page[len(page)-1]
}

func unreadSince(unread *sourceCursor) float64 {
	if unread == nil {
		return 0
	}
	t, _, ok := sourceTime(unread.stamp)
	if !ok {
		return 0
	}
	return float64(t.Unix()) + float64(t.Nanosecond()/1000)/1e6
}

const enqueueCancellationSQL = `INSERT INTO cancellations(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at)
 VALUES(?,?,?,?,'queued',0,?,?) ON CONFLICT(gateway,payment_id,trade_id,order_id) DO UPDATE SET
 outcome='queued',attempts=0,next_at=excluded.next_at,updated_at=excluded.updated_at,missing_streak=0
 WHERE cancellations.outcome='merchant_changed'
 OR (cancellations.outcome IN ('closed','reviewed_missing','reviewed_conflict','missing_gateway','paid_conflict')
 AND EXISTS(SELECT 1 FROM gateway_epochs e WHERE e.gateway=cancellations.gateway AND NOT EXISTS(
 SELECT 1 FROM epoch_receipts r WHERE r.gateway=cancellations.gateway AND r.payment_id=cancellations.payment_id
 AND r.trade_id=cancellations.trade_id AND r.order_id=cancellations.order_id AND r.generation=e.generation)))`

const enqueueAnomalySQL = `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,exception_code,paid_at,outcome,next_at,updated_at)
 VALUES(?,?,?,?,?,?,'queued',?,?) ON CONFLICT(gateway,payment_id,trade_id,order_id) DO UPDATE SET
 exception_code=excluded.exception_code,paid_at=excluded.paid_at,outcome='queued',attempts=0,next_at=excluded.next_at,updated_at=excluded.updated_at
 WHERE payment_anomalies.outcome IN ('merchant_changed','source_review') OR payment_anomalies.exception_code<>excluded.exception_code
 OR payment_anomalies.paid_at<>excluded.paid_at OR (payment_anomalies.outcome IN ('reviewed_conflict','reviewed_missing','paid_conflict','awaiting_funds')
	AND payment_anomalies.checked_generation<>COALESCE((SELECT generation FROM gateway_epochs WHERE gateway=excluded.gateway),''))`

type carriedQueue struct {
	outcome string
}

func enqueuePayments(ctx context.Context, tx *sql.Tx, gateway string, payments []sourcePayment, now float64) error {
	for _, p := range payments {
		var stale, hasCancellation, hasAnomaly bool
		if err := tx.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM cancellations WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?))
			OR EXISTS(SELECT 1 FROM payment_anomalies WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?)),
			EXISTS(SELECT 1 FROM cancellations WHERE gateway=? AND payment_id=?),
			EXISTS(SELECT 1 FROM payment_anomalies WHERE gateway=? AND payment_id=?)`,
			gateway, p.id, p.trade, p.order, gateway, p.id, p.trade, p.order,
			gateway, p.id, gateway, p.id).Scan(&stale, &hasCancellation, &hasAnomaly); err != nil {
			return err
		}
		anomalyTarget := p.code != ""
		crossLane := anomalyTarget && hasCancellation || !anomalyTarget && hasAnomaly
		var carried carriedQueue
		if stale || crossLane {
			replaceAll := crossLane
			preserveReviewed := false
			if crossLane && anomalyTarget {
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
					SELECT 1 FROM payment_anomalies a JOIN gateway_epochs e ON e.gateway=a.gateway
					WHERE a.gateway=? AND a.payment_id=? AND a.trade_id=? AND a.order_id=?
					AND a.exception_code=? AND a.paid_at=? AND a.outcome='reviewed_conflict'
					AND a.review_generation<>'' AND a.review_generation=a.checked_generation
					AND a.review_generation=e.generation)`,
					gateway, p.id, p.trade, p.order, p.code, p.paidAt).Scan(&preserveReviewed); err != nil {
					return err
				}
			}
			var conflict, missing, awaiting int
			if !crossLane {
				if err := tx.QueryRowContext(ctx, `SELECT
					EXISTS(SELECT 1 FROM cancellations WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?) AND outcome IN ('paid_conflict','source_review'))
					OR EXISTS(SELECT 1 FROM payment_anomalies WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?) AND outcome IN ('paid_conflict','source_review')),
					EXISTS(SELECT 1 FROM cancellations WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?) AND outcome='missing_gateway')
					OR EXISTS(SELECT 1 FROM payment_anomalies WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?) AND outcome='missing_gateway'),
					EXISTS(SELECT 1 FROM payment_anomalies WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?) AND outcome='awaiting_funds')`,
					gateway, p.id, p.trade, p.order, gateway, p.id, p.trade, p.order,
					gateway, p.id, p.trade, p.order, gateway, p.id, p.trade, p.order,
					gateway, p.id, p.trade, p.order).Scan(&conflict, &missing, &awaiting); err != nil {
					return err
				}
				if conflict != 0 {
					carried.outcome = "paid_conflict"
				} else if missing != 0 {
					carried.outcome = "missing_gateway"
				} else if awaiting != 0 {
					carried.outcome = "awaiting_funds"
				}
			}
			var err error
			if replaceAll {
				_, err = tx.ExecContext(ctx, `INSERT INTO superseded_tasks(gateway,payment_id,kind,trade_id,order_id,outcome,attempts,updated_at,next_at,missing_streak,exception_code,paid_at,review_generation,checked_generation,replaced_at)
					SELECT gateway,payment_id,'cancellation',trade_id,order_id,outcome,attempts,updated_at,next_at,missing_streak,'','','','',? FROM cancellations
					WHERE gateway=? AND payment_id=?
					ON CONFLICT(gateway,payment_id,kind,trade_id,order_id) DO NOTHING`, now, gateway, p.id)
			} else {
				_, err = tx.ExecContext(ctx, `INSERT INTO superseded_tasks(gateway,payment_id,kind,trade_id,order_id,outcome,attempts,updated_at,next_at,missing_streak,exception_code,paid_at,review_generation,checked_generation,replaced_at)
					SELECT gateway,payment_id,'cancellation',trade_id,order_id,outcome,attempts,updated_at,next_at,missing_streak,'','','','',? FROM cancellations
					WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?)
					ON CONFLICT(gateway,payment_id,kind,trade_id,order_id) DO NOTHING`,
					now, gateway, p.id, p.trade, p.order)
			}
			if err != nil {
				return err
			}
			if replaceAll {
				_, err = tx.ExecContext(ctx, `INSERT INTO superseded_tasks(gateway,payment_id,kind,trade_id,order_id,outcome,attempts,updated_at,next_at,missing_streak,exception_code,paid_at,review_generation,checked_generation,replaced_at)
					SELECT gateway,payment_id,'anomaly',trade_id,order_id,outcome,attempts,updated_at,next_at,0,exception_code,paid_at,review_generation,checked_generation,? FROM payment_anomalies
					WHERE gateway=? AND payment_id=? AND (?=0 OR trade_id<>? OR order_id<>? OR exception_code<>? OR paid_at<>?
						OR outcome<>'reviewed_conflict' OR review_generation='' OR review_generation<>checked_generation
						OR review_generation<>COALESCE((SELECT generation FROM gateway_epochs WHERE gateway=?),''))
					ON CONFLICT(gateway,payment_id,kind,trade_id,order_id) DO NOTHING`,
					now, gateway, p.id, preserveReviewed, p.trade, p.order, p.code, p.paidAt, gateway)
			} else {
				_, err = tx.ExecContext(ctx, `INSERT INTO superseded_tasks(gateway,payment_id,kind,trade_id,order_id,outcome,attempts,updated_at,next_at,missing_streak,exception_code,paid_at,review_generation,checked_generation,replaced_at)
					SELECT gateway,payment_id,'anomaly',trade_id,order_id,outcome,attempts,updated_at,next_at,0,exception_code,paid_at,review_generation,checked_generation,? FROM payment_anomalies
					WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?)
					ON CONFLICT(gateway,payment_id,kind,trade_id,order_id) DO NOTHING`,
					now, gateway, p.id, p.trade, p.order)
			}
			if err != nil {
				return err
			}
			if replaceAll {
				_, err = tx.ExecContext(ctx, `DELETE FROM cancellations WHERE gateway=? AND payment_id=?`, gateway, p.id)
			} else {
				_, err = tx.ExecContext(ctx, `DELETE FROM cancellations WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?) AND outcome IN ('queued','retry','merchant_changed','paid_conflict','missing_gateway','closed','reviewed_missing','reviewed_conflict')`,
					gateway, p.id, p.trade, p.order)
			}
			if err != nil {
				return err
			}
			if replaceAll {
				_, err = tx.ExecContext(ctx, `DELETE FROM payment_anomalies
					WHERE gateway=? AND payment_id=? AND (?=0 OR trade_id<>? OR order_id<>? OR exception_code<>? OR paid_at<>?
						OR outcome<>'reviewed_conflict' OR review_generation='' OR review_generation<>checked_generation
						OR review_generation<>COALESCE((SELECT generation FROM gateway_epochs WHERE gateway=?),''))`,
					gateway, p.id, preserveReviewed, p.trade, p.order, p.code, p.paidAt, gateway)
			} else {
				_, err = tx.ExecContext(ctx, `DELETE FROM payment_anomalies WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?) AND outcome IN ('queued','retry','merchant_changed','paid_conflict','reviewed_conflict','reviewed_missing','source_review','awaiting_funds','missing_gateway')`,
					gateway, p.id, p.trade, p.order)
			}
			if err != nil {
				return err
			}
		}
		var err error
		if anomalyTarget {
			_, err = tx.ExecContext(ctx, enqueueAnomalySQL, gateway, p.id, p.trade, p.order, p.code, p.paidAt, now, now)
		} else {
			_, err = tx.ExecContext(ctx, enqueueCancellationSQL, gateway, p.id, p.trade, p.order, now, now)
		}
		if err != nil {
			return err
		}
		if carried.outcome == "" {
			continue
		}
		if anomalyTarget {
			_, err = tx.ExecContext(ctx, `UPDATE payment_anomalies SET outcome=?,checked_generation=COALESCE((SELECT generation FROM gateway_epochs WHERE gateway=?),''),updated_at=? WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=?`,
				carried.outcome, gateway, now, gateway, p.id, p.trade, p.order)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE cancellations SET outcome=?,updated_at=? WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=?`,
				carried.outcome, now, gateway, p.id, p.trade, p.order)
			var generation string
			if err == nil && (carried.outcome == "paid_conflict" || carried.outcome == "missing_gateway") {
				err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT generation FROM gateway_epochs WHERE gateway=?),'')`, gateway).Scan(&generation)
				if err == nil && generation != "" {
					err = recordEpochReceipt(ctx, tx, gateway, p.id, p.trade, p.order, generation, carried.outcome, now)
				}
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Source) allPayments(ctx context.Context, gateway string, ids []int64) ([]sourcePayment, error) {
	regular, err := s.payments(ctx, gateway, ids, false)
	if err != nil {
		return nil, err
	}
	anomalies, err := s.payments(ctx, gateway, ids, true)
	if err != nil {
		return nil, err
	}
	return append(regular, anomalies...), nil
}

// The checkpoint comparison fences concurrent cycles. Source reads finish
// before the journal's write transaction; work and its checkpoint commit together.
func commitSourcePage(ctx context.Context, db *sql.DB, query string, args []any, write func(*sql.Tx) error) error {
	return inTx(ctx, db, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		return write(tx)
	})
}

func loadDiscoveryCursor(ctx context.Context, state *sql.DB, table, stampCol, idCol, gateway string, currentMax int64) (old, start sourceCursor, maximum int64, restored bool, err error) {
	if _, err = state.ExecContext(ctx, "INSERT OR IGNORE INTO "+table+"(gateway) VALUES(?)", gateway); err != nil {
		return
	}
	if err = state.QueryRowContext(ctx, "SELECT "+stampCol+","+idCol+",max_payment_id FROM "+table+" WHERE gateway=?", gateway).Scan(&old.stamp, &old.id, &maximum); err != nil {
		return
	}
	start, restored = old, currentMax < maximum
	if restored {
		start = sourceCursor{}
	}
	return
}

func (s *Source) Discover(ctx context.Context, state *sql.DB, gateway string, now float64) error {
	var currentMax int64
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(id),0) FROM payments").Scan(&currentMax); err != nil {
		return err
	}
	if err := s.discoverOrders(ctx, state, gateway, currentMax, now); err != nil {
		return err
	}
	if err := s.expandOrders(ctx, state, gateway, now); err != nil {
		return err
	}
	if err := s.auditPayments(ctx, state, gateway, now); err != nil {
		return err
	}
	return s.discoverPaymentUpdates(ctx, state, gateway, currentMax, now)
}

func (s *Source) discoverOrders(ctx context.Context, state *sql.DB, gateway string, currentMax int64, now float64) error {
	old, start, maximum, restored, err := loadDiscoveryCursor(ctx, state, "discovery", "canceled_at", "order_id", gateway, currentMax)
	if err != nil {
		return err
	}
	page, unread, err := s.cursorPage(ctx, false, start, recentOrderBatch)
	if err != nil {
		return err
	}
	next := nextCursor(start, page)
	const checkpoint = `UPDATE discovery SET canceled_at=?,order_id=?,max_payment_id=? WHERE gateway=? AND canceled_at=? AND order_id=? AND max_payment_id=?`
	return commitSourcePage(ctx, state, checkpoint, []any{next.stamp, next.id, currentMax, gateway, old.stamp, old.id, maximum}, func(tx *sql.Tx) error {
		if restored {
			if _, err := tx.ExecContext(ctx, "DELETE FROM discovery_orders WHERE gateway=?", gateway); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE discovery SET audit_payment_id=0,next_audit=0 WHERE gateway=?", gateway); err != nil {
				return err
			}
		}
		for _, c := range page {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO discovery_orders(gateway,order_id,after_payment_id) VALUES(?,?,0)", gateway, c.id); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO discovery_health(gateway,pending,oldest_unread_at,checked_at) VALUES(?,?,?,?) ON CONFLICT(gateway) DO UPDATE SET pending=excluded.pending,oldest_unread_at=excluded.oldest_unread_at,checked_at=excluded.checked_at`, gateway, unread != nil, unreadSince(unread), now)
		return err
	})
}

func (s *Source) expandOrders(ctx context.Context, state *sql.DB, gateway string, now float64) error {
	// Close the result before opening journal transactions on its single connection.
	type task struct{ id, after int64 }
	rows, err := state.QueryContext(ctx, "SELECT order_id,after_payment_id FROM discovery_orders WHERE gateway=? ORDER BY order_id LIMIT ?", gateway, discoveryOrderBatch)
	tasks, err := queryAll(rows, err, func(r *sql.Rows, t *task) error { return r.Scan(&t.id, &t.after) })
	if err != nil {
		return err
	}
	for _, t := range tasks {
		ids, err := s.ids(ctx, "SELECT id FROM payments WHERE order_id=? AND id>? ORDER BY id LIMIT ?", t.id, t.after, orderPaymentBatch)
		if err != nil {
			return err
		}
		payments, err := s.allPayments(ctx, gateway, ids)
		if err != nil {
			return err
		}
		query := "DELETE FROM discovery_orders WHERE gateway=? AND order_id=? AND after_payment_id=?"
		args := []any{gateway, t.id, t.after}
		if len(ids) == orderPaymentBatch {
			query = "UPDATE discovery_orders SET after_payment_id=? WHERE gateway=? AND order_id=? AND after_payment_id=?"
			args = []any{ids[len(ids)-1], gateway, t.id, t.after}
		}
		if err := commitSourcePage(ctx, state, query, args, func(tx *sql.Tx) error { return enqueuePayments(ctx, tx, gateway, payments, now) }); err != nil {
			return err
		}
	}
	return nil
}

func (s *Source) auditPayments(ctx context.Context, state *sql.DB, gateway string, now float64) error {
	var auditID, maximum int64
	var due float64
	if err := state.QueryRowContext(ctx, "SELECT audit_payment_id,next_audit,max_payment_id FROM discovery WHERE gateway=?", gateway).Scan(&auditID, &due, &maximum); err != nil {
		return err
	}
	if now < due {
		return nil
	}
	ids, err := s.ids(ctx, "SELECT id FROM payments WHERE id>? ORDER BY id LIMIT ?", auditID, auditPaymentBatch)
	if err != nil {
		return err
	}
	payments, err := s.allPayments(ctx, gateway, ids)
	if err != nil {
		return err
	}
	var next int64
	if len(ids) == auditPaymentBatch {
		next = ids[len(ids)-1]
	}
	return commitSourcePage(ctx, state, `UPDATE discovery SET audit_payment_id=?,next_audit=? WHERE gateway=? AND audit_payment_id=? AND next_audit=? AND max_payment_id=?`,
		[]any{next, now + 30, gateway, auditID, due, maximum}, func(tx *sql.Tx) error { return enqueuePayments(ctx, tx, gateway, payments, now) })
}

// The payment cursor also catches ordinary cancellations whose gateway
// identifiers were filled in after the order's canceled_at was consumed.
func (s *Source) discoverPaymentUpdates(ctx context.Context, state *sql.DB, gateway string, currentMax int64, now float64) error {
	old, start, maximum, _, err := loadDiscoveryCursor(ctx, state, "anomaly_discovery", "updated_at", "payment_id", gateway, currentMax)
	if err != nil {
		return err
	}
	page, unread, err := s.cursorPage(ctx, true, start, paymentUpdateBatch)
	if err != nil {
		return err
	}
	next := nextCursor(start, page)
	ids := make([]int64, 0, len(page))
	for _, c := range page {
		ids = append(ids, c.id)
	}
	payments, err := s.allPayments(ctx, gateway, ids)
	if err != nil {
		return err
	}
	return commitSourcePage(ctx, state, `UPDATE anomaly_discovery SET updated_at=?,payment_id=?,max_payment_id=?,pending=?,oldest_unread_at=? WHERE gateway=? AND updated_at=? AND payment_id=? AND max_payment_id=?`,
		[]any{next.stamp, next.id, currentMax, unread != nil, unreadSince(unread), gateway, old.stamp, old.id, maximum}, func(tx *sql.Tx) error {
			// Respect the bounded order expansion queue. Only skip ordinary
			// payments if that durable task has yet to reach their ID.
			updates := payments[:0]
			for _, p := range payments {
				if p.code == "" {
					var pending bool
					if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM discovery_orders
						WHERE gateway=? AND order_id=? AND after_payment_id<?)`, gateway, p.merchantOrderID, p.id).Scan(&pending); err != nil {
						return err
					}
					if pending {
						continue
					}
				}
				updates = append(updates, p)
			}
			return enqueuePayments(ctx, tx, gateway, updates, now)
		})
}

// ReplayGeneration revisits all merchant payments once per restored gateway generation.
func (s *Source) ReplayGeneration(ctx context.Context, state *sql.DB, gateway string, now float64) error {
	var generation string
	var auditID int64
	var scanned bool
	err := state.QueryRowContext(ctx, "SELECT generation,audit_id,scanned FROM gateway_epochs WHERE gateway=?", gateway).Scan(&generation, &auditID, &scanned)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || scanned {
		return err
	}
	ids, err := s.ids(ctx, "SELECT id FROM payments WHERE id>? ORDER BY id LIMIT ?", auditID, auditPaymentBatch)
	if err != nil {
		return err
	}
	payments, err := s.allPayments(ctx, gateway, ids)
	if err != nil {
		return err
	}
	next := auditID
	if len(ids) > 0 {
		next = ids[len(ids)-1]
	}
	finished := len(ids) < auditPaymentBatch
	return withGeneration(ctx, state, gateway, generation, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE gateway_epochs SET audit_id=?,scanned=? WHERE gateway=? AND generation=? AND scanned=0 AND audit_id=?", next, finished, gateway, generation, auditID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		if err := enqueuePayments(ctx, tx, gateway, payments, now); err != nil {
			return err
		}
		if finished {
			_, err = tx.ExecContext(ctx, `UPDATE payment_anomalies SET outcome='queued',attempts=0,next_at=?,updated_at=? WHERE gateway=? AND outcome IN ('reviewed_conflict','reviewed_missing','paid_conflict','source_review','awaiting_funds') AND checked_generation<>?`, now, now, gateway, generation)
		}
		return err
	})
}
