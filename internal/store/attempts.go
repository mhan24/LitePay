package store

import (
	"errors"
	"time"

	"gorm.io/gorm"
	"litepay/internal/amount"
	"litepay/internal/model"
)

// This is a conservative reconciliation bound, not a claim about exchange indexing SLAs.
const LateVisibilityWindow = 48 * time.Hour

// SQLite's datetime columns preserve their original offsets. Comparing their
// text directly can bind a receipt to the wrong order after a restore or DST change.
const attemptWindowSQL = ` BETWEEN litepay_instant(a.selected_at) AND litepay_instant(a.expires_at)`
const receiptInAttemptSQL = `litepay_instant(t.occurred_at)` + attemptWindowSQL

func createAttempt(db *gorm.DB, o model.Order) error {
	if o.SelectedAt == nil || o.Provider == "" || o.PayUnits <= 0 {
		return nil
	}
	_, err := db.Statement.ConnPool.ExecContext(txCtx(db), `INSERT INTO payment_attempts(order_id,provider,receiver,currency,units,precision,selected_at,expires_at,settle_until,rate_usd,rate_at,recovered_from_event,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,'',?)`,
		o.ID, o.Provider, o.Receiver, o.Currency, o.PayUnits, o.Precision, *o.SelectedAt, o.ExpiresAt, o.ExpiresAt.Add(LateVisibilityWindow), o.RateUSD, o.RateAt, time.Now())
	return err
}

func migratePaymentAttempts(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var orders []model.Order
		if err := tx.Where(`provider <> '' AND selected_at IS NOT NULL AND pay_units > 0 AND NOT EXISTS
			(SELECT 1 FROM payment_attempts a WHERE a.order_id=orders.id AND a.provider=orders.provider
			AND a.receiver=orders.receiver AND a.currency=orders.currency AND a.units=orders.pay_units
			AND litepay_instant(a.selected_at)=litepay_instant(orders.selected_at)
			AND litepay_instant(a.expires_at)=litepay_instant(orders.expires_at))`).Find(&orders).Error; err != nil {
			return err
		}
		for _, o := range orders {
			if err := createAttempt(tx, o); err != nil {
				return err
			}
		}
		// A pre-migration confirmation task is authoritative evidence of an older selection.
		// Recover only that proven association; detached slots without an account/window are not guessed.
		var tasks []model.ConfirmationTask
		if err := tx.Table("confirmation_tasks q").Select("q.*").
			Joins("JOIN transactions t ON t.provider=q.provider AND t.event_id=q.event_id").
			Where("t.state IN ?", []string{model.Unconfirmed, model.Confirmed}).
			Where(`q.order_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM payment_attempts a
				WHERE a.order_id=q.order_id AND a.provider=t.provider AND a.receiver=t.receiver
				AND a.currency=t.currency AND a.units=t.units AND ` + receiptInAttemptSQL + `)`).
			Find(&tasks).Error; err != nil {
			return err
		}
		for _, q := range tasks {
			var t model.Transaction
			var o model.Order
			if err := tx.First(&t, "provider = ? AND event_id = ?", q.Provider, q.EventID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				return err
			}
			if err := tx.First(&o, *q.OrderID).Error; err != nil {
				return err
			}
			if o.Status == model.Paid || o.Status == model.Canceled || t.Units <= 0 || t.OccurredAt.After(o.ExpiresAt) {
				continue
			}
			var n int64
			if err := tx.Table("payment_attempts a").Where("order_id = ? AND provider = ? AND receiver = ? AND currency = ? AND units = ? AND litepay_instant(?)"+attemptWindowSQL, o.ID, t.Provider, t.Receiver, t.Currency, t.Units, t.OccurredAt).Count(&n).Error; err != nil {
				return err
			}
			if n == 0 {
				settleUntil := q.Deadline
				if settleUntil.Before(o.ExpiresAt) {
					settleUntil = o.ExpiresAt.Add(LateVisibilityWindow)
				}
				a := model.PaymentAttempt{OrderID: o.ID, Provider: t.Provider, Receiver: t.Receiver, Currency: t.Currency, Units: t.Units, Precision: 6, SelectedAt: t.OccurredAt, ExpiresAt: o.ExpiresAt, SettleUntil: settleUntil, RecoveredFromEvent: q.EventID}
				if err := tx.Create(&a).Error; err != nil {
					return err
				}
			}
		}
		if err := withholdUnsupportedSelections(tx, nil); err != nil {
			return err
		}
		// Older versions released a detached slot after the short checkout grace period.
		// Restore the hold from known instructions, preserving any newer slot owner.
		now := time.Now()
		return tx.Exec(`INSERT INTO slots(provider,currency,units,expires_at)
			SELECT provider,currency,units,settle_until FROM (
				SELECT a.provider,a.currency,a.units,a.settle_until,ROW_NUMBER() OVER (
					PARTITION BY a.provider,a.currency,a.units ORDER BY litepay_instant(a.settle_until) DESC,a.id DESC
				) AS position FROM payment_attempts a
				LEFT JOIN slots s ON s.provider=a.provider AND s.currency=a.currency AND s.units=a.units
				WHERE a.settle_until>=? AND litepay_instant(a.settle_until)>=litepay_instant(?)
				AND (s.expires_at IS NULL OR litepay_instant(s.expires_at)<litepay_instant(a.settle_until))
			) WHERE position=1
			ON CONFLICT(provider,currency,units) DO UPDATE SET expires_at=excluded.expires_at`, now.UTC().Add(-24*time.Hour).Format(time.DateOnly), now).Error
	})
}

// Older repairs could infer an instruction from fields that the exchange subsequently disputed.
const supportedAttemptSQL = `(COALESCE(a.recovered_from_event,'')='' OR EXISTS(
	SELECT 1 FROM transactions t WHERE t.provider=a.provider AND t.event_id=a.recovered_from_event
	AND t.state IN ('confirmed','pending') AND t.receiver=a.receiver AND t.currency=a.currency
	AND t.units=a.units AND litepay_instant(t.occurred_at)=litepay_instant(a.selected_at)))`

type checkedAttempt struct {
	model.PaymentAttempt
	Supported bool
}

func checkedAttempts(db *gorm.DB) *gorm.DB {
	return db.Table("payment_attempts a").Select("a.*, " + supportedAttemptSQL + " AS supported").
		Order("supported DESC").Order("COALESCE(a.recovered_from_event,'')='' DESC")
}

// Keep the original evidence and instruction for review. A zero payable amount on READY
// prevents checkout from publishing an unsupported instruction while other attempts can settle.
func withholdUnsupportedSelections(db *gorm.DB, event *model.Transaction) error {
	const selected = `a.order_id=o.id AND a.provider=o.provider AND a.receiver=o.receiver
		AND a.currency=o.currency AND a.units=o.pay_units AND litepay_instant(a.selected_at)=litepay_instant(o.selected_at)
		AND litepay_instant(a.expires_at)=litepay_instant(o.expires_at)`
	orders := db.Table("payment_attempts a").Select("a.order_id").Joins("JOIN orders o ON "+selected).
		Where("o.status=? AND a.recovered_from_event<>'' AND NOT "+supportedAttemptSQL, model.Ready).
		Where("NOT EXISTS(SELECT 1 FROM payment_attempts a WHERE " + selected + " AND " + supportedAttemptSQL + ")")
	if event != nil {
		orders = orders.Where("a.provider=? AND a.recovered_from_event=?", event.Provider, event.EventID)
	}
	return db.Model(&model.Order{}).Where("id IN (?)", orders).Update("pay_units", 0).Error
}

func applyAttempt(o *model.Order, a model.PaymentAttempt) {
	o.Provider = a.Provider
	o.Receiver = a.Receiver
	o.Currency = a.Currency
	o.PayUnits = a.Units
	o.Precision = a.Precision
	o.SelectedAt = &a.SelectedAt
	o.RateUSD = a.RateUSD
	o.RateAt = a.RateAt
}

// matchAttempt deduplicates repeated instructions for one order. Historical paid orders
// are retained in the match set so a second deposit becomes additional_payment evidence.
func matchAttempt(db *gorm.DB, t model.Transaction, confirmation bool) (model.PaymentAttempt, model.Order, string, error) {
	return matchAttemptAt(db, t, confirmation, time.Now())
}

func matchAttemptAt(db *gorm.DB, t model.Transaction, confirmation bool, now time.Time) (model.PaymentAttempt, model.Order, string, error) {
	var rows []checkedAttempt
	if err := checkedAttempts(db).Where("a.provider = ? AND a.receiver = ? AND a.currency = ? AND a.units = ? AND litepay_instant(?)"+attemptWindowSQL, t.Provider, t.Receiver, t.Currency, t.Units, t.OccurredAt).Order("a.id DESC").Find(&rows).Error; err != nil {
		return model.PaymentAttempt{}, model.Order{}, "", err
	}
	if len(rows) == 0 {
		return model.PaymentAttempt{}, model.Order{}, "no_match", nil
	}
	a := rows[0].PaymentAttempt
	for _, candidate := range rows[1:] {
		if candidate.OrderID != a.OrderID {
			return model.PaymentAttempt{}, model.Order{}, "multiple_orders", nil
		}
	}
	if !rows[0].Supported {
		return model.PaymentAttempt{}, model.Order{}, "unverified_attempt", nil
	}
	var o model.Order
	if err := db.First(&o, a.OrderID).Error; err != nil {
		return a, o, "", err
	}
	if o.Status == model.Paid {
		return a, o, "additional_payment", nil
	}
	if o.Status != model.Ready {
		return a, o, "order_closed", nil
	}
	if !confirmation {
		if !amount.MallCompatible(a.Units) {
			return a, o, "invalid_payment", nil
		}
		if !now.Before(a.SettleUntil) {
			return a, o, "late_payment_review_required", nil
		}
		var held bool
		if err := db.Raw(`SELECT EXISTS(SELECT 1 FROM confirmation_tasks WHERE provider=? AND event_id=?
			AND (state='manual_review' OR deadline IS NULL OR litepay_instant(deadline)<=litepay_instant(?)))`, t.Provider, t.EventID, now).Row().Scan(&held); err != nil {
			return a, o, "", err
		}
		if held {
			return a, o, "confirmation_review_required", nil
		}
	}
	return a, o, "", nil
}
