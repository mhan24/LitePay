package store

import (
	"context"
	"database/sql"
	"time"

	"litepay/internal/model"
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

type callbackQueueSummary struct {
	Waiting        int64
	InFlight       int64
	Review         int64
	Exhausted      int64
	OldestSeconds  int64
}

func (s *Store) callbackQueueSummary(ctx context.Context) (callbackQueueSummary, error) {
	var out callbackQueueSummary
	now := time.Now()
	const query = `SELECT
		COALESCE(SUM(CASE WHEN o.status='PAID' AND c.state NOT IN ('merchant_review','exhausted','canceled_refunded') AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id) THEN 1 ELSE 0 END), 0) AS waiting,
		COALESCE(SUM(CASE WHEN c.state='in_flight' AND litepay_instant(c.lease_until)>litepay_instant(?) THEN 1 ELSE 0 END), 0) AS in_flight,
		COALESCE(SUM(CASE WHEN c.state='merchant_review' AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id) THEN 1 ELSE 0 END), 0) AS review,
		COALESCE(SUM(CASE WHEN c.state='exhausted' THEN 1 ELSE 0 END), 0) AS exhausted,
		MAX(0, CAST(COALESCE(MAX(CASE WHEN o.status='PAID' AND c.state NOT IN ('merchant_review','exhausted','canceled_refunded') AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id) THEN (julianday('now')-julianday(litepay_instant(o.paid_at)))*86400 END), 0) AS INTEGER)) AS oldest_seconds
	FROM callbacks c LEFT JOIN orders o ON o.id=c.order_id
	WHERE c.delivered_at IS NULL`
	if !s.useFastRead() {
		err := s.db.WithContext(ctx).Raw(query, now).Scan(&out).Error
		return out, err
	}
	stmt, err := s.prepareReadStmt(&s.stmts.dashboardCallbacks, query)
	if err != nil {
		return out, err
	}
	err = stmt.QueryRowContext(ctx, now).Scan(&out.Waiting, &out.InFlight, &out.Review, &out.Exhausted, &out.OldestSeconds)
	return out, err
}

func (s *Store) queueStats(ctx context.Context, skipCancelCount bool) (QueueStats, int64, error) {
	var out QueueStats
	cb, err := s.callbackQueueSummary(ctx)
	if err != nil {
		return out, 0, err
	}
	out.CallbackWaiting = cb.Waiting
	out.CallbackInFlight = cb.InFlight
	out.CallbackReview = cb.Review
	out.OldestCallbackSeconds = cb.OldestSeconds

	now := time.Now()
	histSQL := `SELECT count(*),
		COALESCE(SUM(MAX(0,(julianday(litepay_instant("to"))-julianday(litepay_instant(cursor)))*86400)),0),
		MAX(0,COALESCE(MAX((julianday('now')-julianday(litepay_instant("from")))*86400),0))
		FROM historical_scans WHERE state='pending'`
	finalSQL := `SELECT count(*),
		MAX(0,CAST(COALESCE(MAX((julianday('now')-julianday(litepay_instant(a.selected_at)))*86400),0) AS INTEGER))
		FROM payment_attempts a JOIN orders o ON o.id=a.order_id WHERE o.status='READY'
		AND a.settle_until<? AND litepay_instant(a.settle_until)<=litepay_instant(?) AND NOT ` + finalSettlementProofSQL
	finalDay := now.UTC().Add(48 * time.Hour).Format(time.DateOnly)

	queryRow := func(sqlText string, args ...any) *sql.Row {
		if s.useFastRead() {
			return s.roDB.QueryRowContext(ctx, sqlText, args...)
		}
		return s.db.WithContext(ctx).Raw(sqlText, args...).Row()
	}
	if !skipCancelCount {
		if err := queryRow(`SELECT count(*) FROM (` + cancellationReviewQueueSQL + `)`).Scan(&out.CancellationReviewWaiting); err != nil {
			return out, 0, err
		}
	}
	var remaining, oldest float64
	if err := queryRow(histSQL).Scan(&out.HistoricalPending, &remaining, &oldest); err != nil {
		return out, 0, err
	}
	out.HistoricalRemainingSeconds = int64(remaining)
	out.OldestHistoricalSeconds = int64(oldest)
	if err := queryRow(finalSQL, finalDay, now).Scan(&out.FinalReviewWaiting, &out.OldestFinalWindowSeconds); err != nil {
		return out, 0, err
	}
	return out, cb.Exhausted, nil
}

func (s *Store) QueueStats(ctx context.Context) (QueueStats, error) {
	out, _, err := s.queueStats(ctx, false)
	return out, err
}

func (s *Store) IntegrationHealth(ctx context.Context) (model.IntegrationHealth, error) {
	var h model.IntegrationHealth
	err := s.db.WithContext(ctx).First(&h, "name=?", "dujiao_cancel_sync").Error
	return h, err
}
