package store

import (
	"database/sql"
	"errors"
	"time"

	"gorm.io/gorm"
	"litepay/internal/amount"
	"litepay/internal/model"
)

const MaxPaymentAttempts = 6
const MaxSelectionChanges = 12
const SelectionInterval = 2 * time.Second

var ErrSelectionThrottled = errors.New("切换过于频繁，请等待 2 秒后重试")
var ErrSelectionLimit = errors.New("本订单付款方式切换次数已达上限，请使用当前付款信息或联系商户")

// Allocation first uses the requested coarse spacing. If full, it uses micro-unit gaps
// inside the SAME price envelope. Old instructions and their 48-hour reservations stay intact.
func allocateSlot(db *gorm.DB, order model.Order, provider, currency string, base, ceiling, step int64, preferredPrecision int, grace int, now time.Time) (int64, int, error) {
	floor := max(base, amount.MinMall)
	ceiling = min(ceiling, amount.MaxMall-1)
	if ceiling < floor {
		return 0, 0, errors.New("应付金额超出可核销范围")
	}
	// Check each candidate against the slot primary key and stop at the first gap.
	// Allocating a free base price need not load every occupied amount above it.
	firstCoarse := base + ((floor-base+step-1)/step)*step
	var chosen int64
	err := db.Raw(`WITH RECURSIVE candidates(units) AS (
			VALUES (?) UNION ALL SELECT units+? FROM candidates WHERE units<=?
		) SELECT units FROM candidates c WHERE units<=? AND NOT EXISTS (
			SELECT 1 FROM slots s WHERE s.provider=? AND s.currency=? AND s.units=c.units
			AND (s.order_id IS NOT NULL OR s.expires_at>=?)
		) LIMIT 1`, firstCoarse, step, ceiling-step, ceiling, provider, currency, now).Row().Scan(&chosen)
	precision := preferredPrecision
	if errors.Is(err, sql.ErrNoRows) && step > 1 {
		chosen, err = firstFineSlot(db, provider, currency, floor, ceiling, now)
		precision = 6
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, errors.New("允许的精确金额区间已满，请稍后重试或选择其他付款方式")
	}
	if err != nil {
		return 0, 0, err
	}
	// Only remove the one expired, detached row being reused. Large cleanup runs in bounded batches.
	if err := db.Where("provider = ? AND currency = ? AND units = ? AND order_id IS NULL AND expires_at < ?", provider, currency, chosen, now).Delete(&model.Slot{}).Error; err != nil {
		return 0, 0, err
	}
	slot := model.Slot{Provider: provider, Currency: currency, Units: chosen, OrderID: &order.ID, ExpiresAt: order.ExpiresAt.Add(max(time.Duration(grace)*time.Second, LateVisibilityWindow))}
	if err := db.Create(&slot).Error; err != nil {
		return 0, 0, err
	}
	return chosen, precision, nil
}

func firstFineSlot(db *gorm.DB, provider, currency string, floor, ceiling int64, now time.Time) (int64, error) {
	rows, err := db.Raw(`SELECT units FROM slots WHERE provider=? AND currency=? AND units BETWEEN ? AND ?
		AND (order_id IS NOT NULL OR expires_at>=?) ORDER BY units`, provider, currency, floor, ceiling, now).Rows()
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	candidate := floor
	var occupied int64
	for rows.Next() {
		if err := rows.Scan(&occupied); err != nil {
			return 0, err
		}
		if occupied != candidate {
			break
		}
		candidate++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if candidate > ceiling {
		return 0, sql.ErrNoRows
	}
	return candidate, nil
}
