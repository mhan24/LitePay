package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"litepay/internal/amount"
	"litepay/internal/model"
	_ "litepay/internal/sqlitetext"
)

func hasCancellationReview(db *gorm.DB, t *model.Transaction) (bool, error) {
	var found bool
	err := db.Statement.ConnPool.QueryRowContext(txCtx(db), "SELECT EXISTS(SELECT 1 FROM cancellation_reviews WHERE provider=? AND event_id=?)", t.Provider, t.EventID).Scan(&found)
	return found, err
}

func ensureCancellationReview(db *gorm.DB, o model.Order, t model.Transaction) error {
	if (o.Status != model.Canceled && o.Status != model.Paid) || t.State != model.Confirmed || t.EventID == "" || t.Units <= 0 || (t.Provider == "ton" && t.MasterchainSeqno <= 0) || (t.OrderID != nil && *t.OrderID != o.ID) {
		return errors.New("资金证据尚不能用于取消到账核对")
	}
	review := model.CancellationReview{OrderID: o.ID, Provider: t.Provider, EventID: t.EventID, State: "open"}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&review).Error; err != nil {
		return err
	}
	var saved model.CancellationReview
	if err := db.Select("order_id").First(&saved, "provider=? AND event_id=?", t.Provider, t.EventID).Error; err != nil {
		return err
	}
	if saved.OrderID != o.ID {
		return errors.New("取消到账核对记录归属冲突")
	}
	// Existing callbacks are held per order; a request already on the wire cannot be recalled.
	return refreshCancellationCallback(db, o.ID)
}

func (s *Store) RecordCancellationRefund(ctx context.Context, tradeNo, provider, eventID, operator, reference, reason string) error {
	operator = strings.TrimSpace(operator)
	reference = strings.TrimSpace(reference)
	reason = strings.TrimSpace(reason)
	if operator == "" || reference == "" || reason == "" || utf8.RuneCountInString(reference) > 200 || utf8.RuneCountInString(reason) > 300 {
		return errors.New("请填写实际退款凭证和核对说明。凭证最多 200 字，说明最多 300 字")
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		now := time.Now()
		var review model.CancellationReview
		var generation string
		var eligible, owned, claimed, missingAttempt, sending, current bool
		const check = `SELECT r.id,r.order_id,g.generation,
			(o.status IN ('CANCELED','PAID') AND ` + confirmedFundsSQL + `) IS TRUE,
			(` + receiptOwnerSQL + `) IS TRUE,t.order_id IS NOT NULL,t.attempt_id IS NULL,
			EXISTS(SELECT 1 FROM callbacks WHERE order_id=r.order_id AND state='in_flight'
				AND litepay_instant(lease_until)>litepay_instant(?)),(` + currentAuditSQL + `) IS TRUE
			FROM cancellation_reviews r JOIN orders o ON o.id=r.order_id
			JOIN transactions t ON t.provider=r.provider AND t.event_id=r.event_id
			CROSS JOIN gateway_recoveries g WHERE g.id=1 AND o.trade_no=? AND r.provider=? AND r.event_id=?`
		if err := db.Statement.ConnPool.QueryRowContext(ctx, check, now, tradeNo, provider, eventID).Scan(
			&review.ID, &review.OrderID, &generation, &eligible, &owned, &claimed, &missingAttempt, &sending, &current); err != nil {
			return mapNoRows(err)
		}
		switch {
		case !eligible:
			return errors.New("这笔流水尚不符合退款登记条件。请核对订单状态及平台确认的到账记录")
		case !owned && claimed:
			return errors.New("这笔流水已归入其他订单，请核对订单号")
		case !owned && missingAttempt:
			return errors.New("缺少与这笔流水对应的付款记录，无法登记退款凭证")
		case !owned:
			return errors.New("无法确认这笔额外到账只属于当前订单，请核对付款记录及相关流水")
		case sending:
			return errors.New("付款通知仍在发送。请等发送结束，核对商城实际交付情况后再登记退款凭证")
		case current:
			return errors.New("这笔到账已有退款凭证，请查看退款核对记录")
		}
		audit := model.CancellationReviewAudit{ReviewID: review.ID, Generation: generation, Operator: operator, Reason: reason, RefundReference: reference}
		if err := db.Create(&audit).Error; err != nil {
			return err
		}
		if err := db.Model(&review).Updates(map[string]any{"state": "refund_recorded", "review_generation": generation, "operator": operator, "reason": reason, "refund_reference": reference, "resolved_at": now}).Error; err != nil {
			return err
		}
		if err := db.Model(&model.Callback{}).Where("order_id=? AND delivered_at IS NULL AND state='in_flight' AND litepay_instant(lease_until)<=litepay_instant(?)", review.OrderID, now).Updates(map[string]any{"state": "merchant_review", "lease_until": time.Time{}}).Error; err != nil {
			return err
		}
		return refreshCancellationCallback(db, review.OrderID)
	})
}

// All consumers use the same per-receipt audit predicate and recovery snapshot.
const currentAuditSQL = `r.state IS 'refund_recorded' AND r.review_generation IS g.generation AND litepay_valid_instant(r.resolved_at)
 AND has_text(r.refund_reference) AND has_text(r.operator) AND has_text(r.reason)
 AND EXISTS(SELECT 1 FROM cancellation_review_audits a WHERE a.review_id=r.id AND a.generation=g.generation
 AND a.refund_reference=r.refund_reference AND a.operator=r.operator AND a.reason=r.reason)`

const confirmedFundsSQL = `t.state='confirmed' AND t.units>0 AND (t.provider<>'ton' OR t.masterchain_seqno>0)`

// Additional deposits need both the saved instruction and a unique, supported
// order across every instruction matching the receipt's exact payment window.
const receiptOwnerSQL = `CASE WHEN t.order_id IS NOT NULL THEN t.order_id=r.order_id ELSE EXISTS(
	SELECT 1 FROM payment_attempts a WHERE ` + receiptMatchSQL + `
	GROUP BY a.provider HAVING MIN(a.order_id)=r.order_id AND MAX(a.order_id)=r.order_id
	AND MAX(a.id=t.attempt_id)=1 AND MAX(` + supportedAttemptSQL + `)=1) END`

const currentCancellationReviewSQL = currentAuditSQL + ` AND EXISTS(
	SELECT 1 FROM transactions t WHERE t.provider=r.provider AND t.event_id=r.event_id
	AND ` + confirmedFundsSQL + ` AND ` + receiptOwnerSQL + `)`

type CancellationReviewDetail struct {
	ID                                                  uint
	Provider, EventID, State, RefundReference, Operator string
	Currency, Receiver, EvidenceState                   string
	Units                                               int64
	Current, MissingReceipt                             bool
}

func (r CancellationReviewDetail) Amount() string { return amount.String(r.Units) }

func (s *Store) CancellationReviewDetails(ctx context.Context, orderID uint) ([]CancellationReviewDetail, error) {
	var rows []CancellationReviewDetail
	// Check resolved_at in SQL so a malformed historical date still allows re-review.
	err := s.db.WithContext(ctx).Raw(`SELECT r.id,r.provider,r.event_id,r.state,r.refund_reference,r.operator,
		t.units,t.currency,t.receiver,t.state AS evidence_state,t.event_id IS NULL AS missing_receipt,
		(`+currentCancellationReviewSQL+`) IS TRUE AS current
		FROM cancellation_reviews r LEFT JOIN transactions t ON t.provider=r.provider AND t.event_id=r.event_id
		LEFT JOIN gateway_recoveries g ON g.id=1 WHERE r.order_id=? ORDER BY r.id`, orderID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.MissingReceipt {
			return nil, gorm.ErrRecordNotFound
		}
	}
	return rows, nil
}

type CancellationReviewSummary struct {
	Generation string
	Total      int64
	Pending    int64
	Stale      int64
	Uncovered  int64
}

func (r CancellationReviewSummary) Present() bool { return r.Total > 0 || r.Uncovered > 0 }
func (r CancellationReviewSummary) Current() bool {
	return r.Total > 0 && r.Pending == 0 && r.Stale == 0 && r.Uncovered == 0
}
func (r CancellationReviewSummary) Status() string {
	switch {
	case !r.Present():
		return "none"
	case r.Pending > 0 || r.Uncovered > 0:
		return "pending"
	case r.Stale > 0:
		return "recheck_required"
	default:
		return "refund_recorded"
	}
}

const uncoveredCancellationReceiptSQL = `t.order_id IS NULL AND t.state IN ('confirmed','ambiguous')
 AND (o.status='CANCELED' OR EXISTS(SELECT 1 FROM cancellation_reviews cr WHERE cr.order_id=o.id))
 AND NOT EXISTS(SELECT 1 FROM cancellation_reviews cr WHERE cr.provider=t.provider AND cr.event_id=t.event_id AND cr.order_id=o.id)`

const cancellationReviewQueueSQL = `SELECT o.trade_no,r.provider,r.event_id FROM cancellation_reviews r JOIN orders o ON o.id=r.order_id CROSS JOIN gateway_recoveries g WHERE g.id=1 AND NOT (` + currentCancellationReviewSQL + `)
 UNION ALL SELECT o.trade_no,t.provider,t.event_id FROM transactions t JOIN payment_attempts p ON p.id=t.attempt_id JOIN orders o ON o.id=p.order_id WHERE ` + uncoveredCancellationReceiptSQL + `
`

type CancellationReviewQueueItem struct {
	TradeNo  string
	Provider string
	EventID  string
}

func (s *Store) CancellationReviewQueue(ctx context.Context) ([]CancellationReviewQueueItem, error) {
	rows, _, err := s.cancellationReviewQueueWithCount(ctx)
	return rows, err
}

// Start with the requested order. Grouping the entire review history before
// filtering by order would revalidate every refund for each merchant lookup.
const reviewSummarySQL = `SELECT g.generation, COUNT(r.id),
 COUNT(r.id) FILTER (WHERE r.state IS NOT 'refund_recorded'),
 COUNT(r.id) FILTER (WHERE r.state='refund_recorded' AND NOT (` + currentCancellationReviewSQL + `)),
 (SELECT count(*) FROM payment_attempts p CROSS JOIN transactions t ON t.attempt_id=p.id
  WHERE p.order_id=o.id AND ` + uncoveredCancellationReceiptSQL + `)
 FROM orders o CROSS JOIN gateway_recoveries g LEFT JOIN cancellation_reviews r ON r.order_id=o.id
 WHERE g.id=1 AND `

const reviewByIDSQL = reviewSummarySQL + "o.id=? GROUP BY o.id"
const reviewByReferenceSQL = reviewSummarySQL + "o.trade_no=? AND o.out_trade_no=? GROUP BY o.id"

func (s *Store) cancellationReviewQueueWithCount(ctx context.Context) ([]CancellationReviewQueueItem, int64, error) {
	const query = `SELECT trade_no,provider,event_id,count(*) OVER () FROM (` + cancellationReviewQueueSQL + `)
		ORDER BY trade_no,provider,event_id LIMIT 10`
	rows, err := s.queryRows(ctx, query)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var total int64
	items := make([]CancellationReviewQueueItem, 0, 10)
	for rows.Next() {
		var item CancellationReviewQueueItem
		if err := rows.Scan(&item.TradeNo, &item.Provider, &item.EventID, &total); err != nil {
			return nil, 0, err
		}
		items = append(items, item)
	}
	return items, total, rows.Err()
}

func scanReviewSummary(row *sql.Row) (CancellationReviewSummary, error) {
	var r CancellationReviewSummary
	err := row.Scan(&r.Generation, &r.Total, &r.Pending, &r.Stale, &r.Uncovered)
	return r, mapNoRows(err)
}

func cancellationReviewSummary(db *gorm.DB, where string, args ...any) (CancellationReviewSummary, error) {
	return scanReviewSummary(db.Raw(reviewSummarySQL+where+" GROUP BY o.id", args...).Row())
}

func refreshCancellationCallback(db *gorm.DB, orderID uint) error {
	summary, err := cancellationReviewSummary(db, "o.id=?", orderID)
	if err != nil {
		return err
	}
	state := "merchant_review"
	if summary.Current() {
		state = "canceled_refunded"
	}
	return db.Model(&model.Callback{}).Where("order_id=? AND delivered_at IS NULL AND state<>'in_flight'", orderID).Update("state", state).Error
}

func (s *Store) CancellationReviewByReference(ctx context.Context, tradeNo, outTradeNo string) (CancellationReviewSummary, error) {
	summary, err := scanReviewSummary(s.queryRow(ctx, reviewByReferenceSQL, tradeNo, outTradeNo))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		r, recoveryErr := s.Recovery(ctx)
		return CancellationReviewSummary{Generation: r.Generation}, recoveryErr
	}
	return summary, err
}

func (s *Store) CancellationRefundReviewed(ctx context.Context, tradeNo, outTradeNo string) (bool, error) {
	summary, err := s.CancellationReviewByReference(ctx, tradeNo, outTradeNo)
	return summary.Current(), err
}

func attachCancellationReceipt(db *gorm.DB, o model.Order, a model.PaymentAttempt, t model.Transaction) error {
	if t.AttemptID == nil || *t.AttemptID != a.ID {
		if err := db.Model(&t).Update("attempt_id", a.ID).Error; err != nil {
			return err
		}
		t.AttemptID = &a.ID
	}
	return ensureCancellationReview(db, o, t)
}

const unclaimedReceiptsSQL = `SELECT DISTINCT t.provider,t.event_id,t.receiver,t.currency,t.units,
	t.occurred_at,t.attempt_id,t.masterchain_seqno,t.state FROM payment_attempts a
	CROSS JOIN transactions t INDEXED BY idx_tx_unclaimed_match ON ` + receiptMatchSQL + `
	WHERE a.order_id=? AND t.order_id IS NULL AND t.state='confirmed' ORDER BY t.occurred_at,t.event_id`

func collectUnclaimedCancellationReceipts(db *gorm.DB, o model.Order) error {
	rows, err := db.Statement.ConnPool.QueryContext(txCtx(db), unclaimedReceiptsSQL, o.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		return rows.Err()
	}
	// Read all candidates before changing the index that supplied them.
	var receipts []model.Transaction
	if err := db.ScanRows(rows, &receipts); err != nil {
		return err
	}
	for _, t := range receipts {
		a, matched, reason, err := matchAttempt(db, t, false)
		if err != nil {
			return err
		}
		if matched.ID != o.ID || (reason != "additional_payment" && !(reason == "order_closed" && o.Status == model.Canceled)) {
			continue
		}
		if err := attachCancellationReceipt(db, o, a, t); err != nil {
			return err
		}
	}
	return nil
}

func backfillAdditionalCancellationReviews(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var orders []model.Order
		if err := tx.Where("status IN ? AND EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=orders.id)", []string{model.Paid, model.Canceled}).Find(&orders).Error; err != nil {
			return err
		}
		for _, o := range orders {
			if err := collectUnclaimedCancellationReceipts(tx, o); err != nil {
				return err
			}
			if err := refreshCancellationCallback(tx, o.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) CallbackCanSend(ctx context.Context, task model.Callback) (bool, error) {
	var n int64
	err := s.db.WithContext(ctx).Model(&model.Callback{}).Where(callbackLeaseFence, task.OrderID, task.Attempts, task.LeaseUntil).Where("litepay_instant(lease_until)>litepay_instant(?)", time.Now()).Where("NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=callbacks.order_id)").Count(&n).Error
	return n == 1, err
}

func backfillCancellationReviews(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var rows []model.Transaction
		if err := tx.Where("state=? AND order_id IS NULL", model.Confirmed).Find(&rows).Error; err != nil {
			return err
		}
		for _, t := range rows {
			a, o, reason, err := matchAttempt(tx, t, false)
			if err != nil {
				return err
			}
			if reason != "order_closed" || o.Status != model.Canceled {
				continue
			}
			if err := attachCancellationReceipt(tx, o, a, t); err != nil {
				return err
			}
		}
		return nil
	})
}
