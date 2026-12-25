package store

import (
	"context"
	"time"

	"litepay/internal/model"
	"litepay/internal/sqlitetime"
)

type QueueStats struct {
	CancellationReviewWaiting  int64 `json:"cancellation_review_waiting"`
	FinalReviewWaiting         int64 `json:"final_review_waiting"`
	OldestFinalWindowSeconds   int64 `json:"oldest_final_window_seconds"`
	CallbackWaiting            int64 `json:"callback_waiting"`
	CallbackInFlight           int64 `json:"callback_in_flight"`
	CallbackReview             int64 `json:"callback_review"`
	OldestCallbackSeconds      int64 `json:"oldest_callback_seconds"`
	HistoricalPending          int64 `json:"historical_pending"`
	HistoricalRemainingSeconds int64 `json:"historical_remaining_seconds"`
	OldestHistoricalSeconds    int64 `json:"oldest_historical_seconds"`
}

type queueSnapshot struct {
	stats                QueueStats
	exhausted            int64
	reviews              []CancellationReviewQueueItem
	paid, history, final sqlitetime.NullTime
	asOf, validUntil     time.Time
}

// Writes invalidate both views. Without writes, leases and settlement windows
// can still change counts. Queue ages always advance with the caller's clock.
func (q *queueSnapshot) valid(now time.Time) bool {
	return q != nil && !now.Before(q.asOf) && (q.validUntil.IsZero() || now.Before(q.validUntil))
}

func (q *queueSnapshot) at(now time.Time) QueueStats {
	age := func(t sqlitetime.NullTime) int64 {
		if !t.Valid {
			return 0
		}
		return max(0, int64(now.Sub(t.Time)/time.Second))
	}
	stats := q.stats
	stats.OldestCallbackSeconds = age(q.paid)
	stats.OldestHistoricalSeconds = age(q.history)
	stats.OldestFinalWindowSeconds = age(q.final)
	return stats
}

// A cancellation review owns the next action even if the callback still
// carries an older state. Count active delivery leases independently.
const dashboardCallbackSQL = `o.status='PAID' AND c.state<>'canceled_refunded'
	AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id)`

func (s *Store) queueStatsSnapshot(ctx context.Context, now time.Time) (*queueSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cached, gen := cachedSnapshot(s, &s.cache.queues)
	if cached.valid(now) {
		return cached, nil
	}
	q, err := readSnapshot(ctx, s, func(reader *Store) (*queueSnapshot, error) {
		return reader.loadQueueSnapshot(ctx, now)
	})
	if err != nil {
		return nil, err
	}
	s.withCacheWrite(gen, func() { s.cache.queues = q })
	return q, nil
}

// The dashboard and token rotation page use the same automatic delivery queue.
const pendingCallbacksSQL = `WITH pending AS (
		SELECT c.state,o.paid_at,` + dashboardCallbackSQL + ` AS eligible,
			CASE WHEN c.state='in_flight' THEN litepay_instant(c.lease_until) END AS lease
		FROM callbacks c LEFT JOIN orders o ON o.id=c.order_id WHERE c.delivered_at IS NULL
	), classified AS (
		SELECT *,eligible AND state NOT IN ('merchant_review','exhausted') AS waiting FROM pending
	) `

func (s *Store) loadQueueSnapshot(ctx context.Context, now time.Time) (*queueSnapshot, error) {
	const cbSQL = pendingCallbacksSQL + `SELECT count(*) FILTER (WHERE waiting),count(*) FILTER (WHERE lease>litepay_instant(?)),
		count(*) FILTER (WHERE eligible AND state='merchant_review'),count(*) FILTER (WHERE eligible AND state='exhausted'),
		min(litepay_instant(paid_at)) FILTER (WHERE waiting),min(lease) FILTER (WHERE lease>litepay_instant(?))
		FROM classified`
	const histSQL = `SELECT count(*),
		CAST(COALESCE(SUM(MAX(0,(julianday(litepay_instant("to"))-julianday(litepay_instant(cursor)))*86400)),0) AS INTEGER),
		MIN(litepay_instant("from")) FROM historical_scans WHERE state='pending'`
	const finalSQL = `WITH attempts AS MATERIALIZED (
		SELECT o.id AS order_id,litepay_instant(a.settle_until) AS deadline,
			litepay_instant(a.selected_at) AS selected_at,
			CASE WHEN julianday(a.settle_until)>julianday(?) THEN 0
			     WHEN litepay_instant(a.settle_until)<=litepay_instant(?) THEN NOT ` + finalSettlementProofSQL + ` ELSE 0 END AS waiting
		FROM orders o ` + settlementAttemptJoin + ` WHERE o.status='READY'
	), waiting AS (
		SELECT order_id,min(selected_at) AS selected_at FROM attempts WHERE waiting=1 GROUP BY order_id
	) SELECT count(*),min(selected_at),
		(SELECT min(deadline) FROM attempts WHERE deadline>litepay_instant(?)) FROM waiting`

	q := &queueSnapshot{asOf: now.Round(0)} // Compare wall time across clock rollbacks.
	stats := &q.stats
	var lease, settle sqlitetime.NullTime
	if err := s.queryRow(ctx, cbSQL, now, now).Scan(&stats.CallbackWaiting, &stats.CallbackInFlight,
		&stats.CallbackReview, &q.exhausted, &q.paid, &lease); err != nil {
		return nil, err
	}
	if err := s.queryRow(ctx, histSQL).Scan(&stats.HistoricalPending, &stats.HistoricalRemainingSeconds, &q.history); err != nil {
		return nil, err
	}
	if err := s.queryRow(ctx, finalSQL, now, now, now).Scan(&stats.FinalReviewWaiting, &q.final, &settle); err != nil {
		return nil, err
	}
	q.validUntil = lease.Time
	if settle.Valid && (!lease.Valid || settle.Time.Before(lease.Time)) {
		q.validUntil = settle.Time
	}
	var err error
	q.reviews, stats.CancellationReviewWaiting, err = s.cancellationReviewQueueWithCount(ctx)
	if err != nil {
		return nil, err
	}
	return q, nil
}

func (s *Store) QueueStats(ctx context.Context) (QueueStats, error) {
	now := time.Now()
	q, err := s.queueStatsSnapshot(ctx, now)
	if err != nil {
		return QueueStats{}, err
	}
	return q.at(now), nil
}

func (s *Store) IntegrationHealth(ctx context.Context) (model.IntegrationHealth, error) {
	var h model.IntegrationHealth
	err := s.db.WithContext(ctx).First(&h, "name=?", "dujiao_cancel_sync").Error
	return h, err
}
