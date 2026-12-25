package cancelsync

import (
	"context"
	"database/sql"
	"errors"
	"time"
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
	return s.cursorRange(ctx, anomaly, after, sourceCursor{}, limit)
}

func (s *Source) cursorRange(ctx context.Context, anomaly bool, after, until sourceCursor, limit int) (page []sourceCursor, unread *sourceCursor, err error) {
	table, column := "orders", "canceled_at"
	if anomaly {
		table, column = "payments", "updated_at"
	}
	prefix := "SELECT CAST(" + column + " AS TEXT), id FROM " + table + " WHERE "
	if until != (sourceCursor{}) {
		prefix += "(" + column + ",id)<=(?,?) AND "
	}
	prefix += column
	order := " ORDER BY " + column + ",id LIMIT ?"
	read := func(query string, args ...any) error {
		if until != (sourceCursor{}) {
			args = append([]any{until.stamp, until.id}, args...)
		}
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
		// Joining the overlap and forward pages must not overwrite unread.
		page = page[:limit:limit]
	}
	return page, unread, nil
}

// The forward cursor is ordered by the merchant index, not by commit time.
// A smaller ID can become visible at the same timestamp, and in SQLite
// "12:00:00.1Z" sorts before "12:00:00Z". Revisit the indexed part of that
// second behind the cursor, independently of the forward page and slow audit.
func (s *Source) boundaryStart(stamp string) string {
	if len(stamp) < 19 {
		return "" // Date-only and empty legacy values have no second boundary.
	}
	t, zoned, ok := sourceTime(stamp)
	if !ok {
		return ""
	}
	if !s.postgres {
		return stamp[:19]
	}
	if zoned {
		return t.UTC().Format(time.RFC3339)
	}
	return t.Format("2006-01-02 15:04:05")
}

type boundaryScan struct {
	until, after sourceCursor
	verified     bool
}

func loadBoundary(ctx context.Context, q rowQuerier, gateway string, payments bool) (b boundaryScan, err error) {
	err = q.QueryRowContext(ctx, `SELECT until_stamp,until_id,after_stamp,after_id,verified
		FROM discovery_boundaries WHERE gateway=? AND payments=?`, gateway, payments).
		Scan(&b.until.stamp, &b.until.id, &b.after.stamp, &b.after.id, &b.verified)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return
}

type discoveryPage struct {
	forward, overlap []sourceCursor
	unread           *sourceCursor
	prior, boundary  boundaryScan
}

// A single forward page can span several seconds. On the next cycle, also
// look for commits between its previous checkpoint and its last row. On a
// fresh scan there is no checkpoint, so start at the first timestamped row.
// For a single second the normal replay already starts at its lower bound.
func (s *Source) forwardBoundary(start sourceCursor, page []sourceCursor) boundaryScan {
	if len(page) == 0 {
		return boundaryScan{}
	}
	last := page[len(page)-1]
	end := s.boundaryStart(last.stamp)
	if end == "" {
		return boundaryScan{}
	}
	begin := s.boundaryStart(start.stamp)
	if begin == "" {
		for _, c := range page {
			if begin = s.boundaryStart(c.stamp); begin != "" {
				start = sourceCursor{stamp: begin}
				break
			}
		}
	}
	if begin == end {
		return boundaryScan{}
	}
	return boundaryScan{after: start, until: last}
}

// Resume a dense pass from its own checkpoint, even across restarts. Extend
// its upper bound to the previous forward checkpoint so no intermediate
// second is skipped. Repeating a completed pass on a quiet source must not
// cause alternating healthy and unhealthy heartbeats.
func (s *Source) readDiscoveryPage(ctx context.Context, state *sql.DB, gateway string, payments bool, start sourceCursor, limit int) (p discoveryPage, err error) {
	p.prior, err = loadBoundary(ctx, state, gateway, payments)
	if err != nil {
		return p, err
	}
	p.forward, p.unread, err = s.cursorPage(ctx, payments, start, limit)
	if err != nil {
		return p, err
	}
	p.boundary = s.forwardBoundary(start, p.forward)
	if start == (sourceCursor{}) {
		return p, err
	}
	b := p.prior
	if b.after == (sourceCursor{}) {
		floor := s.boundaryStart(start.stamp)
		if floor == "" {
			return p, nil
		}
		b = boundaryScan{until: start, after: sourceCursor{stamp: floor}, verified: b.verified && b.until == start}
	} else if b.until != start {
		b.until, b.verified = start, false
	}
	var more *sourceCursor
	p.overlap, more, err = s.cursorRange(ctx, payments, b.after, b.until, limit)
	if err != nil {
		return p, err
	}
	if more == nil {
		if p.boundary.after != (sourceCursor{}) {
			return p, nil // Finished the previous interval. Keep the new one.
		}
		b.after, b.verified = sourceCursor{}, true
	} else {
		b.after = nextCursor(b.after, p.overlap)
		if !b.verified {
			p.unread = more
		}
	}
	p.boundary = b
	return p, nil
}

func (p discoveryPage) saveBoundary(ctx context.Context, tx *sql.Tx, gateway string, payments bool) error {
	// The primary cursor need not move while an overlap pass advances.
	current, err := loadBoundary(ctx, tx, gateway, payments)
	if err != nil {
		return err
	}
	if current != p.prior {
		return errors.New("discovery boundary changed during scan")
	}
	b := p.boundary
	if b == current {
		return nil
	}
	if b == (boundaryScan{}) {
		_, err = tx.ExecContext(ctx, "DELETE FROM discovery_boundaries WHERE gateway=? AND payments=?", gateway, payments)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO discovery_boundaries
			(gateway,payments,until_stamp,until_id,after_stamp,after_id,verified) VALUES(?,?,?,?,?,?,?)`,
			gateway, payments, b.until.stamp, b.until.id, b.after.stamp, b.after.id, b.verified)
	}
	return err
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
 OR (cancellations.carried_generation IS NULL AND cancellations.outcome IN ('closed','reviewed_missing','reviewed_conflict','missing_gateway','paid_conflict')
 AND EXISTS(SELECT 1 FROM gateway_epochs e WHERE e.gateway=cancellations.gateway AND NOT EXISTS(
 SELECT 1 FROM epoch_receipts r WHERE r.gateway=cancellations.gateway AND r.payment_id=cancellations.payment_id
 AND r.trade_id=cancellations.trade_id AND r.order_id=cancellations.order_id AND r.generation=e.generation)))`

const enqueueAnomalySQL = `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,exception_code,paid_at,outcome,next_at,updated_at)
 VALUES(?,?,?,?,?,?,'queued',?,?) ON CONFLICT(gateway,payment_id,trade_id,order_id) DO UPDATE SET
 exception_code=excluded.exception_code,paid_at=excluded.paid_at,attempts=0,next_at=excluded.next_at,updated_at=excluded.updated_at,
 outcome=CASE WHEN payment_anomalies.carried_generation IS NULL THEN 'queued' ELSE payment_anomalies.outcome END,
 checked_generation='',carried_generation=CASE WHEN payment_anomalies.carried_generation IS NOT NULL THEN '' END
 WHERE payment_anomalies.outcome IN ('merchant_changed','source_review') OR payment_anomalies.exception_code<>excluded.exception_code
 OR payment_anomalies.paid_at<>excluded.paid_at OR (payment_anomalies.carried_generation IS NULL AND payment_anomalies.outcome IN ('reviewed_conflict','reviewed_missing','paid_conflict','awaiting_funds')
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
			// Older journals recorded the gateway check only on the active
			// anomaly. Preserve that proof before archiving, never a copied hold.
			if hasAnomaly {
				if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO epoch_receipts(gateway,payment_id,trade_id,order_id,generation,outcome,updated_at)
					SELECT gateway,payment_id,trade_id,order_id,checked_generation,outcome,updated_at FROM payment_anomalies
					WHERE gateway=? AND payment_id=? AND outcome='paid_conflict' AND attempts>0
						AND checked_generation<>'' AND carried_generation IS NULL`, gateway, p.id); err != nil {
					return err
				}
			}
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
			if !anomalyTarget {
				// A withdrawn late receipt still requires merchant evidence. Close
				// the current instruction, but do not let that discharge the hold.
				// A replacement awaiting its first check also has zero attempts.
				// Distinguish that chain from a lone, never-checked legacy entry
				// whose two identifiers have both been replaced.
				var withdrawn bool
				if err := tx.QueryRowContext(ctx, `SELECT
					EXISTS(SELECT 1 FROM cancellations WHERE gateway=?1 AND payment_id=?2 AND outcome='source_review')
					OR EXISTS(SELECT 1 FROM payment_anomalies WHERE gateway=?1 AND payment_id=?2
						AND (outcome IN ('paid_conflict','source_review','queued','retry','missing_gateway')
							OR (outcome='awaiting_funds' AND (attempts>0 OR checked_generation<>'' OR trade_id=?3 OR order_id=?4
								OR EXISTS(SELECT 1 FROM superseded_tasks WHERE gateway=?1 AND payment_id=?2
									AND kind='anomaly' AND outcome='awaiting_funds')))))`,
					gateway, p.id, p.trade, p.order).Scan(&withdrawn); err != nil {
					return err
				}
				if withdrawn {
					carried.outcome = "source_review"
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
				_, err = tx.ExecContext(ctx, `DELETE FROM cancellations WHERE gateway=? AND payment_id=? AND (trade_id<>? OR order_id<>?) AND outcome IN ('queued','retry','merchant_changed','paid_conflict','source_review','missing_gateway','closed','reviewed_missing','reviewed_conflict')`,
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
			// Discovery may archive the paid identity *after* checkGeneration
			// has replayed prior holds. Check again against the new archive in
			// this transaction, including changes across the two queues.
			if !anomalyTarget && carried.outcome != "source_review" {
				var needsReview bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+paymentHistorySQL+` h
					JOIN gateway_epochs g ON g.gateway=h.gateway
					WHERE h.gateway=? AND h.payment_id=? AND NOT EXISTS(SELECT 1 FROM conflict_reviews v
						WHERE v.gateway=h.gateway AND v.payment_id=h.payment_id AND v.generation=g.generation))`,
					gateway, p.id).Scan(&needsReview); err != nil {
					return err
				}
				if needsReview {
					carried.outcome = "paid_conflict"
				}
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
		// Preserve the unresolved evidence, but only dispatch can establish
		// a receipt for the replacement identifiers.
		if anomalyTarget {
			_, err = tx.ExecContext(ctx, `UPDATE payment_anomalies SET outcome=?,checked_generation='',attempts=0,next_at=?,updated_at=?,
				carried_generation=CASE WHEN ?<>'awaiting_funds' THEN '' END
				WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=?`,
				carried.outcome, now, now, carried.outcome, gateway, p.id, p.trade, p.order)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE cancellations SET outcome=?,carried_generation='',attempts=0,missing_streak=0,next_at=?,updated_at=?
				WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=?`,
				carried.outcome, now, now, gateway, p.id, p.trade, p.order)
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
	page, err := s.readDiscoveryPage(ctx, state, gateway, false, start, recentOrderBatch)
	if err != nil {
		return err
	}
	next := nextCursor(start, page.forward)
	const checkpoint = `UPDATE discovery SET canceled_at=?,order_id=?,max_payment_id=? WHERE gateway=? AND canceled_at=? AND order_id=? AND max_payment_id=?`
	return commitSourcePage(ctx, state, checkpoint, []any{next.stamp, next.id, currentMax, gateway, old.stamp, old.id, maximum}, func(tx *sql.Tx) error {
		if err := page.saveBoundary(ctx, tx, gateway, false); err != nil {
			return err
		}
		if restored {
			if _, err := tx.ExecContext(ctx, "DELETE FROM discovery_seen_orders WHERE gateway=?", gateway); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM discovery_orders WHERE gateway=?", gateway); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE discovery SET audit_payment_id=0,next_audit=0 WHERE gateway=?", gateway); err != nil {
				return err
			}
		}
		// Remember orders while their seconds can still be revisited.
		// Re-adding expanded low IDs would starve the rest of the queue.
		latest := s.boundaryStart(next.stamp)
		resuming := page.boundary.after != (sourceCursor{})
		for i, c := range append(page.overlap, page.forward...) {
			overlap := i < len(page.overlap)
			second := s.boundaryStart(c.stamp)
			if second != "" && (overlap || resuming || second == latest) {
				res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO discovery_seen_orders(gateway,second,order_id) VALUES(?,?,?)", gateway, second, c.id)
				if err != nil {
					return err
				}
				n, err := res.RowsAffected()
				if err != nil {
					return err
				}
				if overlap && n == 0 {
					continue
				}
			}
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO discovery_orders(gateway,order_id,after_payment_id) VALUES(?,?,0)", gateway, c.id); err != nil {
				return err
			}
		}
		if resuming {
			// The primary cursor can be many seconds ahead of the overlap.
			floor := s.boundaryStart(page.boundary.after.stamp)
			if _, err := tx.ExecContext(ctx, "DELETE FROM discovery_seen_orders WHERE gateway=? AND second<?", gateway, floor); err != nil {
				return err
			}
		} else if latest != s.boundaryStart(start.stamp) || page.prior.after != (sourceCursor{}) {
			if _, err := tx.ExecContext(ctx, "DELETE FROM discovery_seen_orders WHERE gateway=? AND second<>?", gateway, latest); err != nil {
				return err
			}
		}
		unread := page.unread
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
	page, err := s.readDiscoveryPage(ctx, state, gateway, true, start, paymentUpdateBatch)
	if err != nil {
		return err
	}
	next := nextCursor(start, page.forward)
	unread := page.unread
	ids := make([]int64, 0, len(page.forward)+len(page.overlap))
	for _, c := range append(page.overlap, page.forward...) {
		ids = append(ids, c.id)
	}
	payments, err := s.allPayments(ctx, gateway, ids)
	if err != nil {
		return err
	}
	return commitSourcePage(ctx, state, `UPDATE anomaly_discovery SET updated_at=?,payment_id=?,max_payment_id=?,pending=?,oldest_unread_at=? WHERE gateway=? AND updated_at=? AND payment_id=? AND max_payment_id=?`,
		[]any{next.stamp, next.id, currentMax, unread != nil, unreadSince(unread), gateway, old.stamp, old.id, maximum}, func(tx *sql.Tx) error {
			if err := page.saveBoundary(ctx, tx, gateway, true); err != nil {
				return err
			}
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
			_, err = tx.ExecContext(ctx, `UPDATE payment_anomalies SET outcome='queued',attempts=0,next_at=?,updated_at=? WHERE gateway=? AND carried_generation IS NULL AND outcome IN ('reviewed_conflict','reviewed_missing','paid_conflict','source_review','awaiting_funds') AND checked_generation<>?`, now, now, gateway, generation)
		}
		return err
	})
}
