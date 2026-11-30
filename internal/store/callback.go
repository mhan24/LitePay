package store

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"litepay/internal/model"
)

// RetryCallback opens a new attempt budget, keeping lifetime attempts and all delivery logs.
// The same trade/order/event identifiers remain the merchant's delivery idempotency key.
func (s *Store) RetryCallback(ctx context.Context, tradeNo, operator, reason string, maxAttempts int) error {
	operator = strings.TrimSpace(operator)
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 300 || operator == "" {
		return errors.New("请先核对商城订单状态，再填写重发原因（1 至 300 字）")
	}
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var o model.Order
		if err := db.Where("trade_no = ?", tradeNo).First(&o).Error; err != nil {
			return err
		}
		if o.Status != model.Paid {
			return errors.New("订单尚未核销，无法重发付款通知")
		}
		var held int64
		if err := db.Model(&model.CancellationReview{}).Where("order_id=?", o.ID).Count(&held).Error; err != nil {
			return err
		}
		if held > 0 {
			return errors.New("这笔订单已有取消后的到账核对记录，无法重发付款通知")
		}
		var proof int64
		if err := db.Model(&model.Transaction{}).Where("order_id = ? AND state = ?", o.ID, model.Confirmed).Count(&proof).Error; err != nil {
			return err
		}
		if proof != 1 {
			return errors.New("无法将订单对应到唯一一笔已确认的到账流水，请核对后再处理")
		}
		now := time.Now()
		var task struct {
			model.Callback
			Sending      bool
			Acknowledged bool
		}
		if err := db.Model(&model.Callback{}).Select(`order_id,state,attempts,attempt_base,attempt_limit,recoveries,
			delivered_at IS NOT NULL AS acknowledged,
			CASE WHEN litepay_instant(lease_until)>litepay_instant(?)
				OR (state='' AND attempts>0 AND litepay_instant(next_at)>litepay_instant(?)) THEN 1 ELSE 0 END AS sending`, now, now).
			First(&task, "order_id = ?", o.ID).Error; err != nil {
			return err
		}
		if task.Acknowledged {
			return errors.New("商城已确认收到付款通知，无需重发")
		}
		if task.State == "canceled_refunded" {
			return errors.New("订单已标记为取消退款，无法重发付款通知")
		}
		if task.Sending {
			return errors.New("通知仍在发送。请稍后查看本次发送结果")
		}
		limit := task.AttemptLimit
		if limit == 0 {
			limit = task.AttemptBase + maxAttempts
		}
		if task.State != "merchant_review" && task.State != "exhausted" && task.Attempts < limit {
			return errors.New("网关仍在自动重试。请稍后查看商户通知记录")
		}
		audit := model.CallbackRecovery{OrderID: o.ID, Operator: operator, Reason: reason, PreviousAttempts: task.Attempts}
		if err := db.Create(&audit).Error; err != nil {
			return err
		}
		return db.Model(&task.Callback).Updates(map[string]any{"attempt_base": task.Attempts, "attempt_limit": task.Attempts + maxAttempts, "next_at": now, "lease_until": time.Time{}, "recoveries": task.Recoveries + 1, "state": "queued"}).Error
	})
}
