package store

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"litepay/internal/amount"
	"litepay/internal/model"
)

// ReconcilePayment can only consume already-validated, unclaimed evidence matching a stored
// instruction within its original payment window. It never trusts a typed amount or screenshot.
func (s *Store) ReconcilePayment(ctx context.Context, tradeNo, provider, eventID, operator, reason string) error {
	operator = strings.TrimSpace(operator)
	reason = strings.TrimSpace(reason)
	if operator == "" || reason == "" || utf8.RuneCountInString(reason) > 300 {
		return errors.New("请核对商城订单和实际到账，再填写补单原因（1 至 300 字）")
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var o model.Order
		if err := db.Where("trade_no = ?", tradeNo).First(&o).Error; err != nil {
			return err
		}
		if o.Status != model.Expired && o.Status != model.Ready {
			return errors.New("只有自然过期或已选付款方式、尚待到账确认的订单可以补单。已核销或已取消的订单不能补单")
		}
		var t model.Transaction
		if err := db.Where("provider = ? AND event_id = ?", provider, eventID).First(&t).Error; err != nil {
			return err
		}
		validCurrency := (t.Provider == "binance" || t.Provider == "okx" || t.Provider == "bybit" || t.Provider == "bitget") && (t.Currency == "USDT" || t.Currency == "USDC")
		if t.State != model.Confirmed || t.OrderID != nil || t.Units <= 0 || t.Receiver == "" || !validCurrency {
			return errors.New("请选择平台已最终确认、尚未认领的到账流水，并核对收款账户、币种和金额")
		}
		var reviewed int64
		if err := db.Model(&model.CancellationReview{}).Where("provider = ? AND event_id = ?", t.Provider, t.EventID).Count(&reviewed).Error; err != nil {
			return err
		}
		if reviewed > 0 {
			return errors.New("这笔流水正在用于核对取消后的到账，无法用于补单")
		}
		a, matched, matchReason, err := matchAttempt(db, t, true)
		if err != nil {
			return err
		}
		if matchReason == "multiple_orders" || matched.ID != 0 && matched.ID != o.ID {
			return errors.New("无法确认这笔流水只属于当前订单，请核对关联订单")
		}
		if matched.ID != o.ID {
			return errors.New("这笔流水与订单保存的付款信息不符，请核对账户、币种、金额和转账时间")
		}
		if !amount.MallCompatible(a.Units) {
			return errors.New("原付款记录的金额超出可核销范围，无法用它补单")
		}
		// Duplicate/conflicting references can never be cleared by manual recovery.
		duplicate, err := hasDuplicateReference(db, &t)
		if err != nil {
			return err
		}
		if duplicate {
			return errors.New("多条流水使用同一参考号，无法据此补单")
		}
		audit := model.PaymentRecovery{OrderID: o.ID, AttemptID: a.ID, Provider: t.Provider, EventID: t.EventID, Operator: operator, Reason: reason}
		if err := db.Create(&audit).Error; err != nil {
			return err
		}
		applyAttempt(&o, a)
		now := time.Now()
		o.Status = model.Paid
		o.PaidAt = &now
		if err := db.Save(&o).Error; err != nil {
			return err
		}
		if err := db.Model(&t).Updates(map[string]any{"order_id": o.ID, "attempt_id": a.ID, "reason": "manual_reconciled"}).Error; err != nil {
			return err
		}
		if err := db.Model(&model.ConfirmationTask{}).Where("provider = ? AND event_id = ?", t.Provider, t.EventID).Update("state", "resolved").Error; err != nil {
			return err
		}
		if err := db.Model(&model.Slot{}).Where("order_id = ?", o.ID).Update("order_id", nil).Error; err != nil {
			return err
		}
		return db.Create(&model.Callback{OrderID: o.ID, SigningKeyID: o.SigningKeyID, NextAt: now, State: "queued"}).Error
	})
}
