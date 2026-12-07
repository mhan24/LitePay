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

var ErrSelectionThrottled = errors.New("付款方式切换过快。请等 2 秒再选")
var ErrSelectionLimit = errors.New("这笔订单已用完切换次数。请核对当前付款信息，如需更换请联系商户")

// The amount primary key bounds these lookups. Compare whole milliseconds in
// SQLite, then resolve ties and legacy formats at the original nanosecond precision.
const slotHeld = `order_id IS NOT NULL OR expires_at IS NULL OR CASE
 WHEN julianday(expires_at)>julianday(?) THEN 1
 WHEN julianday(expires_at)<julianday(?) THEN 0
 ELSE litepay_instant(expires_at)>=litepay_instant(?) END`

// Allocation first uses the requested coarse spacing. If full, it uses micro-unit gaps
// inside the SAME price envelope. Old instructions and their 48-hour reservations stay intact.
func allocateSlot(db *gorm.DB, order model.Order, provider, currency string, base, ceiling, step int64, preferredPrecision int, grace int, now time.Time) (int64, int, error) {
	floor := max(base, amount.MinMall)
	ceiling = min(ceiling, amount.MaxMall-1)
	if ceiling < floor {
		return 0, 0, errors.New("应付金额超出可核销范围，请勿转账。请联系商户核对订单金额")
	}
	firstCoarse := base + ((floor-base+step-1)/step)*step
	slotExp := order.ExpiresAt.Add(max(time.Duration(grace)*time.Second, LateVisibilityWindow))
	const claimSlotSQL = `INSERT INTO slots(provider,currency,units,order_id,expires_at) VALUES(?,?,?,?,?)
		ON CONFLICT(provider,currency,units) DO UPDATE SET order_id=excluded.order_id, expires_at=excluded.expires_at
		WHERE slots.order_id IS NULL AND slots.expires_at IS NOT NULL AND litepay_instant(slots.expires_at)<litepay_instant(?)`
	ctx, pool := txCtx(db), db.Statement.ConnPool

	// Fast path: claim the base coarse price in a single atomic statement.
	if firstCoarse <= ceiling {
		res, err := pool.ExecContext(ctx, claimSlotSQL, provider, currency, firstCoarse, order.ID, slotExp, now)
		if err != nil {
			return 0, 0, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return firstCoarse, preferredPrecision, nil
		}
	}

	// Base price is held: probe subsequent coarse offsets, then fine micro-unit gaps.
	var chosen int64
	err := sql.ErrNoRows
	if nextCoarse := firstCoarse + step; nextCoarse <= ceiling {
		err = pool.QueryRowContext(ctx, `WITH RECURSIVE candidates(units) AS (
				VALUES (?) UNION ALL SELECT units+? FROM candidates WHERE units<=?
			) SELECT units FROM candidates c WHERE units<=? AND NOT EXISTS (
				SELECT 1 FROM slots s WHERE s.provider=? AND s.currency=? AND s.units=c.units
				AND (`+slotHeld+`)
			) LIMIT 1`, nextCoarse, step, ceiling-step, ceiling, provider, currency, now, now, now).Scan(&chosen)
	}
	precision := preferredPrecision
	if errors.Is(err, sql.ErrNoRows) && step > 1 {
		chosen, err = firstFineSlot(db, provider, currency, floor, ceiling, now)
		precision = 6
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, errors.New("目前无法分配用于识别这笔转账的金额。请稍后再试，或选择其他付款方式")
	}
	if err != nil {
		return 0, 0, err
	}
	res, err := pool.ExecContext(ctx, claimSlotSQL, provider, currency, chosen, order.ID, slotExp, now)
	if err != nil {
		return 0, 0, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return 0, 0, errors.New("目前无法分配用于识别这笔转账的金额。请稍后再试，或选择其他付款方式")
	}
	return chosen, precision, nil
}

func firstFineSlot(db *gorm.DB, provider, currency string, floor, ceiling int64, now time.Time) (int64, error) {
	var expiredPossible bool
	if err := db.Raw(`SELECT EXISTS(SELECT 1 FROM slots INDEXED BY idx_detached_slot_day
		WHERE order_id IS NULL AND `+expiryKey+`<=julianday(?))`, now).Row().Scan(&expiredPossible); err != nil {
		return 0, err
	}
	held := db.Model(&model.Slot{}).Where("provider=? AND currency=? AND typeof(units)='integer'", provider, currency)
	if expiredPossible {
		held = held.Where("("+slotHeld+")", now, now, now)
	}
	held = held.Session(&gorm.Session{})

	// A full range has one held primary key per integer. Probe a short prefix
	// first, growing runs that are full and narrowing to the first gap.
	end := min(floor+63, ceiling)
	for floor <= ceiling {
		var count int64
		if err := held.Where("units BETWEEN ? AND ?", floor, end).Count(&count).Error; err != nil {
			return 0, err
		}
		if count == 0 {
			return floor, nil
		}
		width := end - floor + 1
		if count == width {
			floor = end + 1
			end = min(ceiling, floor+2*width-1)
		} else {
			// With count held amounts, at least one of the first count+1 is free.
			ceiling = floor + count
			end = floor + (ceiling-floor)/2
		}
	}
	return 0, sql.ErrNoRows
}
