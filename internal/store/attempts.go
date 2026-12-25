package store

import (
	"time"

	"gorm.io/gorm"
	"litepay/internal/amount"
	"litepay/internal/model"
)

// This is a conservative reconciliation bound, not a claim about exchange indexing SLAs.
const LateVisibilityWindow = 48 * time.Hour

// Prune expired instructions through idx_attempt_window. Keep legacy dates
// and millisecond ties for the exact inclusive check across time zones.
const attemptEndSQL = "coalesce(julianday(a.expires_at),1e9)"
const receiptOccurrenceEndSQL = `CASE WHEN t.second_precision=1
	THEN substr(litepay_instant(t.occurred_at),1,20)||'999999999Z'
	ELSE litepay_instant(t.occurred_at) END`
const receiptMatchSQL = `a.provider=t.provider AND a.receiver=t.receiver AND a.currency=t.currency AND a.units=t.units
	AND ` + attemptEndSQL + `>=coalesce(julianday(t.occurred_at),-1)
	AND litepay_instant(a.expires_at)>=litepay_instant(t.occurred_at)
	AND litepay_instant(a.selected_at)<=` + receiptOccurrenceEndSQL

// A matching interval can partially overlap a seconds-only observation.
// A confirmation task can take its deadline only from a supported full window.
const receiptCoveredSQL = `(t.second_precision=0 OR
	(litepay_instant(a.selected_at)<=litepay_instant(t.occurred_at)
	AND litepay_instant(a.expires_at)>=` + receiptOccurrenceEndSQL + `))`
const supportedCoverageSQL = supportedAttemptSQL + ` AND ` + receiptCoveredSQL

const selectedAttemptSQL = `a.order_id=o.id AND a.provider=o.provider AND a.receiver=o.receiver
		AND a.currency=o.currency AND a.units=o.pay_units AND litepay_instant(a.selected_at)=litepay_instant(o.selected_at)
		AND litepay_instant(a.expires_at)=litepay_instant(o.expires_at)`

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
		if err := tx.Table("orders o").Where(`provider <> '' AND selected_at IS NOT NULL AND pay_units > 0
			AND NOT EXISTS (SELECT 1 FROM payment_attempts a WHERE ` + selectedAttemptSQL + ")").Find(&orders).Error; err != nil {
			return err
		}
		for _, o := range orders {
			if err := createAttempt(tx, o); err != nil {
				return err
			}
		}
		// A legacy task proves its own order association. Never infer one from a detached slot.
		var tasks []struct {
			model.PaymentAttempt
			Status  *string
			Pending bool
		}
		// An older task can independently support a reconstructed instruction.
		// Never promote a later derived task, a partial second, or a link
		// matching the deadline copied by the old owner backfill.
		if err := tx.Raw(`SELECT q.order_id,t.provider,t.receiver,t.currency,t.units,6 AS precision,
			t.occurred_at AS selected_at,o.expires_at,q.deadline AS settle_until,q.event_id AS recovered_from_event,o.status,
			t.state='pending' AS pending
			FROM confirmation_tasks q JOIN transactions t ON t.provider=q.provider AND t.event_id=q.event_id
			LEFT JOIN orders o ON o.id=q.order_id
			WHERE q.order_id IS NOT NULL AND t.state IN ('pending','confirmed')
			AND NOT EXISTS (SELECT 1 FROM payment_attempts a WHERE a.order_id=q.order_id AND ` + receiptMatchSQL + `
				AND (coalesce(a.recovered_from_event,'')='' OR a.recovered_from_event=q.event_id
					OR NOT ` + receiptCoveredSQL + `
					OR (t.state='confirmed' AND EXISTS(SELECT 1 FROM transactions origin
						WHERE origin.provider=a.provider AND origin.event_id=a.recovered_from_event
						AND origin.state='confirmed' AND origin.receiver=a.receiver AND origin.currency=a.currency
						AND origin.units=a.units AND litepay_instant(origin.occurred_at)=litepay_instant(a.selected_at)))
					OR (q.state='pending' AND litepay_instant(q.deadline)=litepay_instant(a.settle_until))
					OR (litepay_instant(q.updated_at)<litepay_instant(a.created_at)) IS NOT TRUE))
			ORDER BY q.rowid`).Scan(&tasks).Error; err != nil {
			return err
		}
		// All recovered windows for the same instruction end at the order expiry.
		// Pending sources can fail independently and retain their own deadlines.
		type instruction struct {
			order                        uint
			provider, receiver, currency string
			units                        int64
		}
		earliest := make(map[instruction]time.Time)
		var missing []model.PaymentAttempt
		for _, q := range tasks {
			if q.Status == nil {
				return gorm.ErrRecordNotFound
			}
			if *q.Status == model.Paid || *q.Status == model.Canceled || q.Units <= 0 || q.SelectedAt.After(q.ExpiresAt) {
				continue
			}
			if !q.Pending {
				key := instruction{q.OrderID, q.Provider, q.Receiver, q.Currency, q.Units}
				if start, ok := earliest[key]; ok && !q.SelectedAt.Before(start) {
					continue
				}
				earliest[key] = q.SelectedAt
			}
			if q.SettleUntil.Before(q.ExpiresAt) {
				q.SettleUntil = q.ExpiresAt.Add(LateVisibilityWindow)
			}
			missing = append(missing, q.PaymentAttempt)
		}
		if err := tx.CreateInBatches(&missing, 64).Error; err != nil {
			return err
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

const checkedAttemptsSQL = `SELECT a.*, ` + supportedAttemptSQL + ` AS supported FROM payment_attempts a `
const attemptPreferenceSQL = ` ORDER BY supported DESC,COALESCE(a.recovered_from_event,'')='' DESC`

// Keep the original evidence and instruction for review. A zero payable amount on READY
// prevents checkout from publishing an unsupported instruction while other attempts can settle.
func withholdUnsupportedSelections(db *gorm.DB, event *model.Transaction) error {
	orders := db.Table("payment_attempts a").Select("a.order_id").Joins("JOIN orders o ON "+selectedAttemptSQL).
		Where("o.status=? AND a.recovered_from_event<>'' AND NOT "+supportedAttemptSQL, model.Ready).
		Where("NOT EXISTS(SELECT 1 FROM payment_attempts a WHERE " + selectedAttemptSQL + " AND " + supportedAttemptSQL + ")")
	if event != nil {
		orders = orders.Where("a.provider=? AND a.recovered_from_event=?", event.Provider, event.EventID)
	}
	return db.Model(&model.Order{}).Where("id IN (?)", orders).Update("pay_units", 0).Error
}

func handleUnsupportedSelections(db *gorm.DB, event *model.Transaction, cancellationOrder uint) error {
	if cancellationOrder == 0 {
		return withholdUnsupportedSelections(db, event)
	}
	// An unassigned receipt can support another order's current or past
	// instruction. Roll back that observation until ordinary scans resume.
	var affected bool
	if err := db.Statement.ConnPool.QueryRowContext(txCtx(db), `SELECT EXISTS(
		SELECT 1 FROM payment_attempts a WHERE a.provider=? AND a.recovered_from_event=?
		AND a.order_id<>? AND NOT `+supportedAttemptSQL+`)`, event.Provider, event.EventID, cancellationOrder).Scan(&affected); err != nil {
		return err
	}
	if affected {
		return errOutsideCancellationScan
	}
	return nil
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
	const match = checkedAttemptsSQL + `WHERE a.provider=? AND a.receiver=? AND a.currency=? AND a.units=?
		AND ` + attemptEndSQL + `>=coalesce(julianday(?),-1) AND litepay_instant(?)<=litepay_instant(a.expires_at)
		AND litepay_instant(?)>=litepay_instant(a.selected_at)` + attemptPreferenceSQL + `,a.recovered_from_event=? DESC,a.id DESC`
	if err := db.Raw(match, t.Provider, t.Receiver, t.Currency, t.Units, t.OccurredAt, t.OccurredAt, t.OccurrenceEnd(), t.EventID).Find(&rows).Error; err != nil {
		return model.PaymentAttempt{}, model.Order{}, "", err
	}
	if len(rows) == 0 {
		return model.PaymentAttempt{}, model.Order{}, "no_match", nil
	}
	a := rows[0].PaymentAttempt
	if !rows[0].Supported {
		for _, candidate := range rows[1:] {
			if candidate.OrderID != a.OrderID {
				return model.PaymentAttempt{}, model.Order{}, "multiple_orders", nil
			}
		}
		return a, model.Order{}, "unverified_attempt", nil
	}
	for _, candidate := range rows[1:] {
		if candidate.Supported && candidate.OrderID != a.OrderID {
			return model.PaymentAttempt{}, model.Order{}, "multiple_orders", nil
		}
	}
	var o model.Order
	if err := db.First(&o, a.OrderID).Error; err != nil {
		return a, o, "", err
	}
	// A coarse timestamp can straddle either endpoint. Preserve the link
	// for review but never claim it on the strength of partial overlap.
	if t.SecondPrecision {
		covered := false
		for _, candidate := range rows {
			if candidate.Supported && !t.OccurredAt.Before(candidate.SelectedAt) && !t.OccurrenceEnd().After(candidate.ExpiresAt) {
				a, covered = candidate.PaymentAttempt, true
				break
			}
		}
		if !covered {
			return a, o, "time_precision", nil
		}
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
		if err := db.Statement.ConnPool.QueryRowContext(txCtx(db), `SELECT EXISTS(SELECT 1 FROM confirmation_tasks WHERE provider=? AND event_id=?
			AND (state='manual_review' OR deadline IS NULL OR litepay_instant(deadline)<=litepay_instant(?)))`, t.Provider, t.EventID, now).Scan(&held); err != nil {
			return a, o, "", err
		}
		if held {
			return a, o, "confirmation_review_required", nil
		}
	}
	return a, o, "", nil
}
