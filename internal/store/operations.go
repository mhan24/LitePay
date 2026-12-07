package store

import (
	"context"
	"database/sql"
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
	stats            QueueStats
	exhausted        int64
	oldestPaidAt     time.Time
	oldestHistFrom   time.Time
	oldestFinalSelAt time.Time
	validUntil       time.Time
}

func (s *Store) queueStatsSnapshot(ctx context.Context, skipCancelCount bool) (queueSnapshot, error) {
	var snap queueSnapshot
	now := time.Now()
	const cbSQL = `SELECT
		COALESCE(SUM(CASE WHEN o.status='PAID' AND c.state NOT IN ('merchant_review','exhausted','canceled_refunded') AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id) THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN c.state='in_flight' AND litepay_instant(c.lease_until)>litepay_instant(?) THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN c.state='merchant_review' AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id) THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN c.state='exhausted' THEN 1 ELSE 0 END), 0),
		MIN(CASE WHEN o.status='PAID' AND c.state NOT IN ('merchant_review','exhausted','canceled_refunded') AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id) THEN litepay_instant(o.paid_at) END),
		MIN(CASE WHEN c.state='in_flight' AND litepay_instant(c.lease_until)>litepay_instant(?) THEN litepay_instant(c.lease_until) END)
	FROM callbacks c LEFT JOIN orders o ON o.id=c.order_id
	WHERE c.delivered_at IS NULL`

	queryRow := func(sqlText string, args ...any) (*sql.Row, error) {
		if s.useFastRead() {
			stmt, err := s.prepareReadStmt(sqlText)
			if err != nil {
				return nil, err
			}
			return stmt.QueryRowContext(ctx, args...), nil
		}
		return s.db.WithContext(ctx).Raw(sqlText, args...).Row(), nil
	}

	var oldestPaid, earliestLease sqlitetime.NullTime
	row, err := queryRow(cbSQL, now, now)
	if err != nil {
		return snap, err
	}
	if err := row.Scan(&snap.stats.CallbackWaiting, &snap.stats.CallbackInFlight, &snap.stats.CallbackReview, &snap.exhausted, &oldestPaid, &earliestLease); err != nil {
		return snap, err
	}
	if oldestPaid.Valid {
		snap.oldestPaidAt = oldestPaid.Time
		snap.stats.OldestCallbackSeconds = max(0, int64(now.Sub(oldestPaid.Time).Seconds()))
	}
	if earliestLease.Valid {
		snap.validUntil = earliestLease.Time
	}

	if !skipCancelCount {
		if row, err = queryRow(`SELECT count(*) FROM (` + cancellationReviewQueueSQL + `)`); err != nil {
			return snap, err
		}
		if err := row.Scan(&snap.stats.CancellationReviewWaiting); err != nil {
			return snap, err
		}
	}

	const histSQL = `SELECT count(*),
		COALESCE(SUM(MAX(0,(julianday(litepay_instant("to"))-julianday(litepay_instant(cursor)))*86400)),0),
		MIN(litepay_instant("from"))
		FROM historical_scans WHERE state='pending'`
	var remaining float64
	var oldestHist sqlitetime.NullTime
	if row, err = queryRow(histSQL); err != nil {
		return snap, err
	}
	if err := row.Scan(&snap.stats.HistoricalPending, &remaining, &oldestHist); err != nil {
		return snap, err
	}
	snap.stats.HistoricalRemainingSeconds = int64(remaining)
	if oldestHist.Valid {
		snap.oldestHistFrom = oldestHist.Time
		snap.stats.OldestHistoricalSeconds = max(0, int64(now.Sub(oldestHist.Time).Seconds()))
	}

	const finalSQL = `SELECT count(*), MIN(litepay_instant(a.selected_at))
		FROM payment_attempts a JOIN orders o ON o.id=a.order_id WHERE o.status='READY'
		AND a.settle_until<? AND litepay_instant(a.settle_until)<=litepay_instant(?) AND NOT ` + finalSettlementProofSQL
	finalDay := now.UTC().Add(48 * time.Hour).Format(time.DateOnly)
	var oldestFinal sqlitetime.NullTime
	if row, err = queryRow(finalSQL, finalDay, now); err != nil {
		return snap, err
	}
	if err := row.Scan(&snap.stats.FinalReviewWaiting, &oldestFinal); err != nil {
		return snap, err
	}
	if oldestFinal.Valid {
		snap.oldestFinalSelAt = oldestFinal.Time
		snap.stats.OldestFinalWindowSeconds = max(0, int64(now.Sub(oldestFinal.Time).Seconds()))
	}

	// Track next READY payment_attempt settle_until so a cached DashboardSnapshot
	// self-invalidates right when an attempt crosses into FinalReviewWaiting.
	const nextSettleSQL = `SELECT MIN(litepay_instant(a.settle_until))
		FROM payment_attempts a JOIN orders o ON o.id=a.order_id
		WHERE o.status='READY' AND litepay_instant(a.settle_until)>litepay_instant(?)`
	var nextSettle sqlitetime.NullTime
	if row, err = queryRow(nextSettleSQL, now); err == nil {
		if err := row.Scan(&nextSettle); err == nil && nextSettle.Valid {
			if snap.validUntil.IsZero() || nextSettle.Time.Before(snap.validUntil) {
				snap.validUntil = nextSettle.Time
			}
		}
	}
	return snap, nil
}

func (s *Store) QueueStats(ctx context.Context) (QueueStats, error) {
	snap, err := s.queueStatsSnapshot(ctx, false)
	return snap.stats, err
}

func (s *Store) IntegrationHealth(ctx context.Context) (model.IntegrationHealth, error) {
	var h model.IntegrationHealth
	err := s.db.WithContext(ctx).First(&h, "name=?", "dujiao_cancel_sync").Error
	return h, err
}
