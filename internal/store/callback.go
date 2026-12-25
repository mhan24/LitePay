package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
)

// A cancellation can arrive during a live request whose worker later dies.
// Once its lease expires, fence late writes and surface the outstanding review.
const expiredCallbackHoldSQL = `state='in_flight' AND delivered_at IS NULL
	AND litepay_instant(lease_until)<=litepay_instant(?)
	AND EXISTS (SELECT 1 FROM cancellation_reviews r WHERE r.order_id=callbacks.order_id)`

func holdExpiredCallbacks(db *gorm.DB, now time.Time) *gorm.DB {
	return db.Exec(`UPDATE callbacks SET state='merchant_review',lease_until=?,updated_at=? WHERE `+expiredCallbackHoldSQL, time.Time{}, now, now)
}

// ExpireCallbackHolds also runs when cancellation sync has paused delivery.
func (s *Store) ExpireCallbackHolds(ctx context.Context) error {
	now := time.Now()
	var due bool
	if err := s.queryRow(ctx, "SELECT EXISTS(SELECT 1 FROM callbacks WHERE "+expiredCallbackHoldSQL+")", now).Scan(&due); err != nil || !due {
		return err
	}
	return holdExpiredCallbacks(s.db.WithContext(ctx), now).Error
}

// RetryCallback opens a new attempt budget, keeping lifetime attempts and all delivery logs.
// The same trade/order/event identifiers remain the merchant's delivery idempotency key.
func (s *Store) RetryCallback(ctx context.Context, tradeNo, operator, reason string, maxAttempts int) error {
	var err error
	if operator, reason, err = validateAuditText(operator, reason, 300, "请先核对商城订单状态，再填写重发原因（1 至 300 字）"); err != nil {
		return err
	}
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		now := time.Now()
		var task struct {
			model.Callback
			Status                                       string
			Held, Proven, Missing, Sending, Acknowledged bool
		}
		if err := db.Raw(`SELECT o.status,c.order_id,c.state,c.attempts,c.recoveries,c.order_id IS NULL AS missing,
			`+callbackAttemptLimitSQL+` AS attempt_limit,c.delivered_at IS NOT NULL AS acknowledged,
			EXISTS(SELECT 1 FROM cancellation_reviews WHERE order_id=o.id) AS held,
			(SELECT count(*) FROM transactions WHERE order_id=o.id AND state='confirmed')=1 AS proven,
			COALESCE(litepay_instant(c.lease_until)>litepay_instant(?),0) OR
				(c.state='' AND c.attempts>0 AND COALESCE(litepay_instant(c.next_at)>litepay_instant(?),0)) AS sending
			FROM orders o LEFT JOIN callbacks c ON c.order_id=o.id WHERE o.trade_no=?`, maxAttempts, now, now, tradeNo).Take(&task).Error; err != nil {
			return err
		}
		switch {
		case task.Status != model.Paid:
			return errors.New("订单尚未核销，无法重发付款通知")
		case task.Held:
			return errors.New("这笔订单已有取消后的到账核对记录，无法重发付款通知")
		case !task.Proven:
			return errors.New("无法将订单对应到唯一一笔已确认的到账流水，请核对后再处理")
		case task.Missing:
			return gorm.ErrRecordNotFound
		case task.Acknowledged:
			return errors.New("商城已确认收到付款通知，无需重发")
		case task.State == "canceled_refunded":
			return errors.New("订单已标记为取消退款，无法重发付款通知")
		case task.Sending:
			return errors.New("通知仍在发送。请稍后查看本次发送结果")
		case task.State != "merchant_review" && task.State != "exhausted" && task.Attempts < task.AttemptLimit:
			return errors.New("网关仍在自动重试。请稍后查看商户通知记录")
		}
		audit := model.CallbackRecovery{OrderID: task.OrderID, Operator: operator, Reason: reason, PreviousAttempts: task.Attempts}
		if err := db.Create(&audit).Error; err != nil {
			return err
		}
		return db.Model(&task.Callback).Updates(map[string]any{"attempt_base": task.Attempts, "attempt_limit": task.Attempts + maxAttempts, "next_at": now, "lease_until": time.Time{}, "recoveries": task.Recoveries + 1, "state": "queued"}).Error
	})
}
