package store

import (
	"context"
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

func (s *Store) QueueStats(ctx context.Context) (QueueStats, error) {
	var out QueueStats
	db := s.db.WithContext(ctx)

	err := db.Raw(`SELECT COUNT(*) callback_waiting,MAX(0,CAST(COALESCE(MAX((julianday('now')-julianday(litepay_instant(o.paid_at)))*86400),0) AS INTEGER)) oldest_callback_seconds FROM callbacks c JOIN orders o ON o.id=c.order_id WHERE o.status='PAID' AND c.delivered_at IS NULL AND c.state NOT IN ('merchant_review','exhausted','canceled_refunded') AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id)`).Scan(&out).Error
	if err != nil {
		return out, err
	}
	if err := db.Raw(`SELECT count(*) FROM (` + cancellationReviewQueueSQL + `)`).Scan(&out.CancellationReviewWaiting).Error; err != nil {
		return out, err
	}
	if err = db.Model(&model.Callback{}).Where("state='in_flight' AND delivered_at IS NULL AND litepay_instant(lease_until)>litepay_instant(?)", time.Now()).Count(&out.CallbackInFlight).Error; err != nil {
		return out, err
	}
	if err = db.Model(&model.Callback{}).Where("state='merchant_review' AND delivered_at IS NULL AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=callbacks.order_id)").Count(&out.CallbackReview).Error; err != nil {
		return out, err
	}
	var h struct {
		Pending   int64
		Remaining float64
		Oldest    float64
	}
	err = db.Raw(`SELECT count(*) pending,
 COALESCE(SUM(MAX(0,(julianday(litepay_instant("to"))-julianday(litepay_instant(cursor)))*86400)),0) remaining,
 MAX(0,COALESCE(MAX((julianday('now')-julianday(litepay_instant("from")))*86400),0)) oldest
 FROM historical_scans WHERE state='pending'`).Scan(&h).Error
	if err != nil {
		return out, err
	}
	out.HistoricalPending = h.Pending
	out.HistoricalRemainingSeconds = int64(h.Remaining)
	out.OldestHistoricalSeconds = int64(h.Oldest)
	var final struct {
		Waiting int64
		Oldest  int64
	}
	now := time.Now()
	err = db.Raw(`SELECT count(*) waiting,
 MAX(0,CAST(COALESCE(MAX((julianday('now')-julianday(litepay_instant(a.selected_at)))*86400),0) AS INTEGER)) oldest
 FROM payment_attempts a JOIN orders o ON o.id=a.order_id WHERE o.status='READY'
 AND a.settle_until<? AND litepay_instant(a.settle_until)<=litepay_instant(?) AND NOT `+finalSettlementProofSQL,
		now.UTC().Add(48*time.Hour).Format(time.DateOnly), now).Scan(&final).Error
	out.FinalReviewWaiting = final.Waiting
	out.OldestFinalWindowSeconds = final.Oldest
	return out, err
}

func (s *Store) IntegrationHealth(ctx context.Context) (model.IntegrationHealth, error) {
	var h model.IntegrationHealth
	err := s.db.WithContext(ctx).First(&h, "name=?", "dujiao_cancel_sync").Error
	return h, err
}
