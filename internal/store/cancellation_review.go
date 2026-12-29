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
	recovery, err := s.Recovery(ctx)
	if err != nil {
		return err
	}
	return s.RecordCancellationRefundAtGeneration(ctx, tradeNo, provider, eventID, operator, reference, reason, recovery.Generation)
}

// A form read before a restore cannot certify the receipt for the new generation.
func (s *Store) RecordCancellationRefundAtGeneration(ctx context.Context, tradeNo, provider, eventID, operator, reference, reason, expectedGeneration string) error {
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
		case expectedGeneration == "" || expectedGeneration != generation:
			return errors.New("恢复代际已变化，请刷新订单详情并重新核对原退款凭证")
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
		if err := resolveConfirmation(db, provider, eventID); err != nil {
			return err
		}
		return refreshCancellationCallback(db, review.OrderID)
	})
}

// Historical review state remains evidence of what was recorded. Current
// predicates below decide whether that record still applies to this recovery.
const recordedCancellationReviewSQL = `r.state IS 'refund_recorded' AND litepay_valid_instant(r.resolved_at)
 AND has_text(r.refund_reference) AND has_text(r.operator) AND has_text(r.reason)`

// All consumers use the same per-receipt audit predicate and recovery snapshot.
const currentAuditSQL = recordedCancellationReviewSQL + ` AND r.review_generation IS g.generation
 AND EXISTS(SELECT 1 FROM cancellation_review_audits a WHERE a.review_id=r.id AND a.generation=g.generation
 AND a.refund_reference=r.refund_reference AND a.operator=r.operator AND a.reason=r.reason)`

const confirmedFundsSQL = `t.state='confirmed' AND t.units>0 AND (t.provider<>'ton' OR t.masterchain_seqno>0)`

// Additional deposits need both the saved instruction and a unique, supported
// order across every instruction matching the receipt's exact payment window.
const receiptOwnerSQL = `CASE WHEN t.order_id IS NOT NULL THEN t.order_id=r.order_id ELSE EXISTS(
	SELECT 1 FROM payment_attempts a WHERE ` + receiptMatchSQL + `
	GROUP BY a.provider HAVING MIN(a.order_id)=r.order_id AND MAX(a.order_id)=r.order_id
	AND MAX(a.id=t.attempt_id)=1 AND MAX(` + supportedAttemptSQL + `)=1) END`

const currentCancellationReviewSQL = `((` + currentAuditSQL + `) AND EXISTS(
	SELECT 1 FROM transactions t WHERE t.provider=r.provider AND t.event_id=r.event_id
	AND ` + confirmedFundsSQL + ` AND ` + receiptOwnerSQL + `))
 OR ((` + recordedCancellationReviewSQL + `) AND EXISTS(
	SELECT 1 FROM transactions t JOIN cancellation_dispute_audits d
		ON d.provider=t.provider AND d.event_id=t.event_id
	WHERE t.provider=r.provider AND t.event_id=r.event_id
	AND t.order_id IS NULL AND t.state='confirmed' AND ` + currentDisputeSQL + ` AND d.order_id=r.order_id
	AND d.outcome='refunded'))`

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
	// 核对记录关联的原始流水缺失属于内部数据不完整，不能退回为订单不存在。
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
			return nil, &CancellationReviewDataError{}
		}
	}
	return rows, nil
}

type CancellationReviewDataError struct{}

func (*CancellationReviewDataError) Error() string {
	return "取消核对记录缺少关联到账流水"
}

type CancellationReviewSummary struct {
	Generation       string
	Total            int64
	Pending          int64
	Stale            int64
	Uncovered        int64
	refundedDisputes int64
}

func (r CancellationReviewSummary) Present() bool {
	return r.Total > 0 || r.Uncovered > 0 || r.refundedDisputes > 0
}
func (r CancellationReviewSummary) Current() bool {
	return (r.Total > 0 || r.refundedDisputes > 0) && r.Pending == 0 && r.Stale == 0 && r.Uncovered == 0
}
func (r CancellationReviewSummary) Complete() bool {
	return r.Pending == 0 && r.Stale == 0 && r.Uncovered == 0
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

// An independently checked dispute can remove an uncovered event from the queue.
// Only an audited external refund can satisfy Current. Neither outcome
// adds a confirmed deposit to Total or settles a separate confirmed receipt.
const currentDisputeSQL = `d.provider=t.provider AND d.event_id=t.event_id
 AND (d.attempt_id=coalesce(t.attempt_id,0) OR (d.attempt_id=0 AND EXISTS(
 SELECT 1 FROM dispute_candidates dc WHERE dc.provider=t.provider AND dc.event_id=t.event_id AND dc.order_id=d.order_id)))
 AND d.generation=g.generation AND d.outcome IN ('excluded','refunded') AND litepay_valid_instant(d.created_at)
 AND has_text(d.reference) AND has_text(d.operator) AND has_text(d.reason)`
const cancellationScopeSQL = `(o.status='CANCELED' OR EXISTS(SELECT 1 FROM cancellation_reviews cr WHERE cr.order_id=o.id))`
const currentRefundedDisputeSQL = `d.outcome='refunded' AND ` + currentDisputeSQL + ` AND ` + disputeScopeSQL

// A recorded refund whose original ownership evidence was later contradicted
// needs a new human conclusion. It stays confirmed because replay must never
// rewrite reviewed funds, so only a current-generation refunded conclusion can
// restore the review without manufacturing another payment claim.
const reviewedReceiptNeedsDisputeSQL = `t.state='confirmed' AND t.order_id IS NULL
 AND EXISTS(SELECT 1 FROM cancellation_reviews cr WHERE cr.order_id=o.id
	AND cr.provider=t.provider AND cr.event_id=t.event_id AND (cr.state IS 'refund_recorded' OR cr.state IS 'open')
	AND (cr.state IS 'open' OR (litepay_valid_instant(cr.resolved_at) AND has_text(cr.refund_reference)
	AND has_text(cr.operator) AND has_text(cr.reason)))
	AND NOT EXISTS(SELECT 1 FROM payment_attempts a WHERE ` + receiptMatchSQL + `
		GROUP BY a.provider HAVING MIN(a.order_id)=cr.order_id AND MAX(a.order_id)=cr.order_id
		AND MAX(a.id=t.attempt_id)=1 AND MAX(` + supportedAttemptSQL + `)=1))
 AND NOT EXISTS(SELECT 1 FROM cancellation_dispute_audits d WHERE ` + currentDisputeSQL + `
	AND ` + disputeScopeSQL + ` AND d.outcome='refunded')`

const uncoveredCancellationReceiptSQL = `t.order_id IS NULL AND t.state IN ('confirmed','ambiguous')
 AND ` + cancellationScopeSQL + `
 AND ((NOT EXISTS(SELECT 1 FROM cancellation_reviews cr WHERE cr.provider=t.provider AND cr.event_id=t.event_id AND cr.order_id=o.id)
	AND (t.state<>'ambiguous' OR NOT EXISTS(SELECT 1 FROM cancellation_dispute_audits d WHERE ` + currentDisputeSQL + ` AND ` + disputeScopeSQL + `)))
	OR (` + reviewedReceiptNeedsDisputeSQL + `))`

// A shared event has one platform disposition, irrespective of which
// candidate's detail page the operator used. Do not share other audits.
const disputeScopeSQL = `(d.order_id=o.id OR (d.attempt_id=0 AND EXISTS(
 SELECT 1 FROM dispute_candidates x JOIN dispute_candidates y ON y.provider=x.provider AND y.event_id=x.event_id
 WHERE x.provider=d.provider AND x.event_id=d.event_id AND x.order_id=d.order_id AND y.order_id=o.id)))`

const disputeLinksSQL = `(SELECT provider,event_id,order_id FROM confirmation_tasks WHERE order_id IS NOT NULL
 UNION ALL SELECT provider,event_id,order_id FROM dispute_candidates)`

// A pending receipt can be disputed before it ever acquires an attempt ID.
// Use its saved task only in that case. Never infer a link from a new amount.
const taskDisputeLinkSQL = `t.attempt_id IS NULL AND t.state='ambiguous'
 AND t.provider=q.provider AND t.event_id=q.event_id`

// A frozen shared-dispute candidate is visible to every candidate order even
// when the receipt retains the original matching attempt as audit evidence.
const disputeCandidateLinkSQL = `t.state='ambiguous'
 AND t.provider=q.provider AND t.event_id=q.event_id`

// Push the order filter into every branch. A correlated count over the
// combined links can otherwise materialize all historical confirmations.
const linkedEventRowsSQL = `SELECT t.rowid FROM payment_attempts p CROSS JOIN transactions t ON t.attempt_id=p.id WHERE p.order_id=o.id
 UNION ALL SELECT t.rowid FROM confirmation_tasks q CROSS JOIN transactions t ON ` + taskDisputeLinkSQL + ` WHERE q.order_id=o.id
 UNION ALL SELECT t.rowid FROM dispute_candidates q CROSS JOIN transactions t ON ` + disputeCandidateLinkSQL + ` WHERE q.order_id=o.id`

const uncoveredCountSQL = `(SELECT count(*) FROM transactions t NOT INDEXED
 WHERE t.rowid IN (` + linkedEventRowsSQL + `) AND ` + uncoveredCancellationReceiptSQL + `)`

const pendingDisputeSQL = ` FROM orders o CROSS JOIN gateway_recoveries g
 CROSS JOIN transactions t NOT INDEXED ON t.rowid IN (` + linkedEventRowsSQL + `)
 WHERE g.id=1 AND o.status IN ('PAID','CANCELED') AND t.state IN ('ambiguous','confirmed') AND ` + uncoveredCancellationReceiptSQL

func (s *Store) RecordCancellationDispute(ctx context.Context, tradeNo string, d model.CancellationDisputeAudit) error {
	d.Operator, d.Reference, d.Reason = strings.TrimSpace(d.Operator), strings.TrimSpace(d.Reference), strings.TrimSpace(d.Reason)
	if (d.Outcome != "excluded" && d.Outcome != "refunded") || d.Operator == "" || d.Reference == "" || d.Reason == "" ||
		utf8.RuneCountInString(d.Reference) > 200 || utf8.RuneCountInString(d.Reason) > 300 {
		return errors.New("请核对冲突流水并填写结论、平台凭证（最多 200 字）和核对说明（最多 300 字）")
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		now := time.Now()
		var sending bool
		var state string
		const check = `SELECT o.id,CASE WHEN EXISTS(SELECT 1 FROM dispute_candidates dc
			WHERE dc.provider=t.provider AND dc.event_id=t.event_id) THEN 0 ELSE coalesce(t.attempt_id,0) END,t.state,
			EXISTS(SELECT 1 FROM callbacks WHERE (order_id=o.id OR order_id IN (
			SELECT dc.order_id FROM dispute_candidates dc WHERE dc.provider=t.provider AND dc.event_id=t.event_id)) AND state='in_flight'
			AND litepay_instant(lease_until)>litepay_instant(?))` + pendingDisputeSQL + `
			AND o.trade_no=? AND t.provider=? AND t.event_id=? AND g.generation=?`
		err := db.Statement.ConnPool.QueryRowContext(ctx, check, now, tradeNo, d.Provider, d.EventID, d.Generation).Scan(&d.OrderID, &d.AttemptID, &state, &sending)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("没有对应的待核对冲突流水，或恢复代际已变化。请刷新订单详情后重新核对")
		}
		if err != nil {
			return err
		}
		if sending {
			return errors.New("付款通知仍在发送，请等发送结束再核对")
		}
		if state == model.Confirmed && d.Outcome != "refunded" {
			return errors.New("已登记退款的流水必须选择“已核实外部退款”，不能按无额外到账排除")
		}
		d.ID, d.CreatedAt = 0, now
		if err := db.Create(&d).Error; err != nil {
			return err
		}
		if state == model.Confirmed && d.Outcome == "refunded" {
			var review model.CancellationReview
			err := db.Where("order_id=? AND provider=? AND event_id=? AND state='open'",
				d.OrderID, d.Provider, d.EventID).Take(&review).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if err == nil {
				if err := db.Model(&review).Updates(map[string]any{
					"state": "refund_recorded", "review_generation": d.Generation,
					"operator": d.Operator, "reason": d.Reason,
					"refund_reference": d.Reference, "resolved_at": now,
				}).Error; err != nil {
					return err
				}
				audit := model.CancellationReviewAudit{
					ReviewID: review.ID, Generation: d.Generation, Operator: d.Operator,
					Reason: d.Reason, RefundReference: d.Reference,
				}
				if err := db.Create(&audit).Error; err != nil {
					return err
				}
			}
		}
		if err := db.Exec(`UPDATE confirmation_tasks SET state='resolved',updated_at=? WHERE provider=? AND event_id=?
			AND (order_id IS NULL OR order_id=?) AND state IN ('pending','manual_review')`, now, d.Provider, d.EventID, d.OrderID).Error; err != nil {
			return err
		}
		var affected []uint
		// Candidates without a cancellation must keep their ordinary fulfillment state.
		if err := db.Raw(`SELECT ? UNION SELECT dc.order_id FROM dispute_candidates dc
			WHERE dc.provider=? AND dc.event_id=? AND EXISTS (SELECT 1 FROM cancellation_reviews r WHERE r.order_id=dc.order_id)`,
			d.OrderID, d.Provider, d.EventID).Scan(&affected).Error; err != nil {
			return err
		}
		for _, id := range affected {
			if err := refreshCancellationCallback(db, id); err != nil {
				return err
			}
		}
		return nil
	})
}

const cancellationReviewQueueSQL = `SELECT DISTINCT o.trade_no,r.provider,r.event_id FROM cancellation_reviews r JOIN orders o ON o.id=r.order_id CROSS JOIN gateway_recoveries g WHERE g.id=1 AND NOT (` + currentCancellationReviewSQL + `)
 UNION SELECT o.trade_no,t.provider,t.event_id FROM transactions t JOIN payment_attempts p ON p.id=t.attempt_id JOIN orders o ON o.id=p.order_id CROSS JOIN gateway_recoveries g WHERE g.id=1 AND ` + uncoveredCancellationReceiptSQL + `
 UNION SELECT o.trade_no,t.provider,t.event_id FROM confirmation_tasks q JOIN transactions t ON ` + taskDisputeLinkSQL + `
 JOIN orders o ON o.id=q.order_id CROSS JOIN gateway_recoveries g WHERE g.id=1 AND ` + uncoveredCancellationReceiptSQL + `
 UNION SELECT o.trade_no,t.provider,t.event_id FROM dispute_candidates q JOIN transactions t ON ` + disputeCandidateLinkSQL + `
 JOIN orders o ON o.id=q.order_id CROSS JOIN gateway_recoveries g WHERE g.id=1 AND ` + uncoveredCancellationReceiptSQL + `
`

type CancellationReviewQueueItem struct {
	TradeNo  string
	Provider string
	EventID  string
}

// Start with the requested order. Grouping the entire review history before
// filtering by order would revalidate every refund for each merchant lookup.
const reviewSummarySQL = `SELECT g.generation, COUNT(r.id),
 COUNT(r.id) FILTER (WHERE r.state IS NOT 'refund_recorded' AND NOT (` + currentCancellationReviewSQL + `)),
 COUNT(r.id) FILTER (WHERE r.state='refund_recorded' AND NOT (` + currentCancellationReviewSQL + `)),
	 ` + uncoveredCountSQL + `,
	 (SELECT COUNT(*) FROM transactions t JOIN cancellation_dispute_audits d
		ON d.provider=t.provider AND d.event_id=t.event_id
			WHERE ` + currentRefundedDisputeSQL + `)
 FROM orders o CROSS JOIN gateway_recoveries g LEFT JOIN cancellation_reviews r ON r.order_id=o.id
 WHERE g.id=1 AND `

const reviewByIDSQL = reviewSummarySQL + "o.id=? GROUP BY o.id"
const reviewByReferenceSQL = reviewSummarySQL + "o.trade_no=? AND o.out_trade_no=? AND " + cancellationScopeSQL + " GROUP BY o.id"

// PublicReview reports this order's cancellation only. A shared receipt's
// disposition remains available to operators for every candidate.
func (s OrderStatusData) PublicReview() CancellationReviewSummary {
	if s.Order.Status != model.Canceled && s.Review.Total == 0 {
		return CancellationReviewSummary{Generation: s.Review.Generation}
	}
	return s.Review
}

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
	err := row.Scan(&r.Generation, &r.Total, &r.Pending, &r.Stale, &r.Uncovered, &r.refundedDisputes)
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
		var unfinished bool
		if err := db.Statement.ConnPool.QueryRowContext(txCtx(db),
			`SELECT EXISTS(SELECT 1 FROM cancellation_reviews WHERE order_id=? AND state<>'refund_recorded')`,
			orderID).Scan(&unfinished); err != nil {
			return err
		}
		if !unfinished {
			state = "canceled_refunded"
		}
	}
	return db.Model(&model.Callback{}).Where(`order_id=? AND delivered_at IS NULL
		AND (state<>'in_flight' OR litepay_instant(lease_until)<=litepay_instant(?))`, orderID, time.Now()).
		Updates(map[string]any{"state": state, "lease_until": time.Time{}}).Error
}

func (s *Store) CancellationReviewByReference(ctx context.Context, tradeNo, outTradeNo string) (CancellationReviewSummary, error) {
	summary, err := scanReviewSummary(s.queryRow(ctx, reviewByReferenceSQL, tradeNo, outTradeNo))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		r, recoveryErr := s.Recovery(ctx)
		return CancellationReviewSummary{Generation: r.Generation}, recoveryErr
	}
	return summary, err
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

const unclaimedReceiptJoin = ` FROM payment_attempts a
	CROSS JOIN transactions t INDEXED BY idx_tx_unclaimed_match ON ` + receiptMatchSQL + `
	WHERE a.order_id=? AND t.order_id IS NULL AND t.state='confirmed'`

const unclaimedReceiptsSQL = `SELECT DISTINCT t.provider,t.event_id,t.receiver,t.currency,t.units,
	t.occurred_at,t.second_precision,t.attempt_id,t.masterchain_seqno,t.state` + unclaimedReceiptJoin + ` ORDER BY t.occurred_at,t.event_id`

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
		if reason == "unverified_attempt" && a.ID != 0 {
			res := db.Model(&t).Where(`order_id IS NULL AND state='confirmed'
				AND NOT EXISTS(SELECT 1 FROM cancellation_reviews WHERE provider=? AND event_id=?)`,
				t.Provider, t.EventID).Updates(map[string]any{"state": model.Ambiguous, "reason": reason, "attempt_id": a.ID})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				continue
			}
			t.State, t.Reason, t.AttemptID = model.Ambiguous, reason, &a.ID
			if err := withholdUnsupportedSelections(db,
				&model.Transaction{Provider: a.Provider, EventID: a.RecoveredFromEvent}); err != nil {
				return err
			}
			if err := flagDisputedConfirmation(db, t, time.Now()); err != nil {
				return err
			}
			continue
		}
		if reason == "multiple_orders" {
			res := db.Model(&t).Where(`order_id IS NULL AND state='confirmed'
				AND NOT EXISTS(SELECT 1 FROM cancellation_reviews WHERE provider=? AND event_id=?)`,
				t.Provider, t.EventID).Updates(map[string]any{"state": model.Ambiguous, "reason": reason})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 1 {
				if err := withholdUnsupportedSelections(db, &t); err != nil {
					return err
				}
				if err := saveSharedDispute(db, t, time.Now()); err != nil {
					return err
				}
			}
			continue
		}
		if reason == "time_precision" && matched.ID == o.ID {
			// A seconds-only receipt can have been stored before the first
			// instruction existed, so its saved attempt may be empty. The
			// current unique overlap is still evidence for this order. Recheck
			// only an unclaimed receipt and never overwrite an audited one.
			res := db.Model(&t).Where(`order_id IS NULL AND state='confirmed'
				AND (attempt_id IS NULL OR attempt_id IN (SELECT id FROM payment_attempts WHERE order_id=?))
				AND NOT EXISTS(SELECT 1 FROM cancellation_reviews WHERE provider=? AND event_id=?)`,
				o.ID, t.Provider, t.EventID).Updates(map[string]any{
				"state": model.Ambiguous, "reason": reason, "attempt_id": gorm.Expr("COALESCE(attempt_id, ?)", a.ID),
			})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 1 {
				t.State, t.Reason = model.Ambiguous, reason
				if t.AttemptID == nil {
					t.AttemptID = &a.ID
				}
				if err := withholdUnsupportedSelections(db, &t); err != nil {
					return err
				}
				if err := flagDisputedConfirmation(db, t, time.Now()); err != nil {
					return err
				}
			}
			continue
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

// Older cancellation processing could save the order ID as the instruction
// ID for a partial-second Bybit receipt. Repair only the exact, unaudited
// manual-review case. Never infer payment from a partial overlap.
func repairPartialSecondLinks(db *gorm.DB, now time.Time) error {
	var rows []model.Transaction
	if err := db.Raw(`SELECT t.* FROM transactions t
		JOIN confirmation_tasks q ON q.provider=t.provider AND q.event_id=t.event_id
		JOIN orders o ON o.id=t.attempt_id
		LEFT JOIN payment_attempts old ON old.id=t.attempt_id
		WHERE t.provider='bybit' AND t.second_precision=1 AND t.reason='time_precision'
		AND t.state='ambiguous' AND t.order_id IS NULL AND q.state='manual_review'
		AND (q.order_id IS NULL OR q.order_id=old.order_id OR q.order_id=o.id)
		AND o.status IN ('CANCELED','PAID') AND ` + cancellationScopeSQL + `
		AND NOT EXISTS(SELECT 1 FROM payment_attempts a WHERE (a.id=t.attempt_id OR a.order_id<>o.id) AND ` + receiptMatchSQL + `)
		AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.provider=t.provider AND r.event_id=t.event_id)
		AND NOT EXISTS(SELECT 1 FROM cancellation_dispute_audits d WHERE d.provider=t.provider AND d.event_id=t.event_id)
		AND NOT EXISTS(SELECT 1 FROM dispute_candidates c WHERE c.provider=t.provider AND c.event_id=t.event_id)`).Find(&rows).Error; err != nil {
		return err
	}
	for _, t := range rows {
		a, o, reason, err := matchAttempt(db, t, false)
		if err != nil {
			return err
		}
		if reason != "time_precision" || t.AttemptID == nil || *t.AttemptID != o.ID {
			continue
		}
		if err := db.Model(&t).UpdateColumn("attempt_id", a.ID).Error; err != nil {
			return err
		}
		if err := db.Exec(`UPDATE confirmation_tasks SET order_id=?,updated_at=? WHERE provider=? AND event_id=?`,
			o.ID, now, t.Provider, t.EventID).Error; err != nil {
			return err
		}
	}
	return nil
}

// sharedDisputeCandidatesSQL freezes every instruction whose saved payment
// window could explain the receipt. This is a review relation, never a payment
// claim. A completed cancellation review keeps the receipt on its established
// path.
const sharedDisputeCandidatesSQL = `t.state='ambiguous' AND t.order_id IS NULL
	AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r
		WHERE r.provider=t.provider AND r.event_id=t.event_id)`

func sharedDisputeCandidateOrders(db *gorm.DB, provider, eventID string) ([]uint, error) {
	type candidate struct {
		OrderID   uint
		Supported bool
		Reason    string
	}
	var rows []candidate
	err := db.Raw(`SELECT DISTINCT a.order_id,`+supportedAttemptSQL+` AS supported,t.reason
		FROM transactions t
		JOIN payment_attempts a ON `+receiptMatchSQL+`
		JOIN orders o ON o.id=a.order_id
		WHERE t.provider=? AND t.event_id=? AND `+sharedDisputeCandidatesSQL+`
		ORDER BY a.order_id`, provider, eventID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	supported := false
	multipleOrders := false
	for _, row := range rows {
		supported = supported || row.Supported
		multipleOrders = multipleOrders || row.Reason == "multiple_orders"
	}
	var owners []uint
	for _, row := range rows {
		// Automatic matching prefers a supported instruction over a recovered
		// one whose source changed. Freeze the same candidate set for review.
		// With no supported instruction at all, keep every overlapping order
		// available to the operator instead of orphaning the evidence.
		if supported && !row.Supported || !supported && !multipleOrders {
			continue
		}
		if len(owners) == 0 || owners[len(owners)-1] != row.OrderID {
			owners = append(owners, row.OrderID)
		}
	}
	return owners, nil
}

// A duplicate_reference receipt can describe a changed amount or an event
// outside every payment instruction, so no instruction match exists. When its
// reference identifies exactly one order already in cancellation review,
// preserve that order as a review association without claiming the receipt or
// treating it as a payment-instruction candidate.
func duplicateReferenceReviewOrders(db *gorm.DB, t *model.Transaction) ([]uint, error) {
	if t.Provider == "" || t.Reference == "" {
		return nil, nil
	}
	var owners []uint
	const query = `SELECT DISTINCT r.order_id FROM (
		SELECT x.order_id FROM transactions x
		WHERE x.provider=? AND x.reference=? AND x.event_id<>? AND x.order_id IS NOT NULL
		UNION ALL SELECT a.order_id FROM transactions x JOIN payment_attempts a ON a.id=x.attempt_id
		WHERE x.provider=? AND x.reference=? AND x.event_id<>?
		UNION ALL SELECT q.order_id FROM transactions x JOIN confirmation_tasks q
			ON q.provider=x.provider AND q.event_id=x.event_id
		WHERE x.provider=? AND x.reference=? AND x.event_id<>? AND q.order_id IS NOT NULL
		UNION ALL SELECT dc.order_id FROM transactions x JOIN dispute_candidates dc
			ON dc.provider=x.provider AND dc.event_id=x.event_id
		WHERE x.provider=? AND x.reference=? AND x.event_id<>?
	) r JOIN orders o ON o.id=r.order_id
	WHERE o.status='CANCELED' OR EXISTS(SELECT 1 FROM cancellation_reviews cr WHERE cr.order_id=o.id)
	ORDER BY r.order_id`
	err := db.Raw(query,
		t.Provider, t.Reference, t.EventID,
		t.Provider, t.Reference, t.EventID,
		t.Provider, t.Reference, t.EventID,
		t.Provider, t.Reference, t.EventID,
	).Scan(&owners).Error
	return owners, err
}

// Link only orphaned tasks with a single review owner. On startup (orderID=0)
// visit the orphans once, including those on canceled orders without refunds.
func linkDuplicateReferences(db *gorm.DB, orderID uint, now time.Time) error {
	return linkDuplicateReferenceTasks(db, orderID, now, nil)
}

func linkDuplicateReferenceTasks(db *gorm.DB, orderID uint, now time.Time, source *model.Transaction) error {
	query := `SELECT t.* FROM transactions t JOIN confirmation_tasks q
		ON q.provider=t.provider AND q.event_id=t.event_id
		WHERE q.order_id IS NULL AND q.state IN ('manual_review','pending','resolved')
		AND t.state='ambiguous' AND t.order_id IS NULL AND t.reason='duplicate_reference'`
	var args []any
	if source != nil {
		query += ` AND t.provider=? AND t.reference=? AND t.event_id<>? AND q.state='manual_review'
			AND EXISTS(SELECT 1 FROM orders o WHERE o.id=? AND ` + cancellationScopeSQL + `)`
		args = []any{source.Provider, source.Reference, source.EventID, orderID}
	} else if orderID != 0 {
		// Restrict live cancellations to references already linked to this
		// order, including pending receipts with only a confirmation task.
		query += ` AND t.reference IN (
			SELECT reference FROM transactions WHERE order_id=?
			UNION ALL SELECT x.reference FROM payment_attempts a JOIN transactions x ON x.attempt_id=a.id WHERE a.order_id=?
			UNION ALL SELECT x.reference FROM ` + disputeLinksSQL + ` l
				JOIN transactions x ON x.provider=l.provider AND x.event_id=l.event_id WHERE l.order_id=?)`
		args = []any{orderID, orderID, orderID}
	}
	var rows []model.Transaction
	if err := db.Raw(query, args...).Scan(&rows).Error; err != nil {
		return err
	}
	for _, t := range rows {
		owners, err := sharedDisputeCandidateOrders(db, t.Provider, t.EventID)
		if err != nil {
			return err
		}
		if len(owners) == 0 {
			owners, err = duplicateReferenceReviewOrders(db, &t)
			if err != nil {
				return err
			}
		}
		if len(owners) != 1 || orderID != 0 && owners[0] != orderID {
			continue
		}
		res := db.Exec(`UPDATE confirmation_tasks SET order_id=?,updated_at=?
			WHERE provider=? AND event_id=? AND order_id IS NULL
			AND EXISTS(SELECT 1 FROM orders o WHERE o.id=? AND `+cancellationScopeSQL+`)`,
			owners[0], now, t.Provider, t.EventID, owners[0])
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			if err := db.Exec(`UPDATE callbacks SET state='merchant_review'
				WHERE order_id=? AND state='canceled_refunded' AND delivered_at IS NULL`, owners[0]).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func saveSharedDisputeCandidates(db *gorm.DB, provider, eventID string) ([]uint, error) {
	owners, err := sharedDisputeCandidateOrders(db, provider, eventID)
	if err != nil || len(owners) < 2 {
		return owners, err
	}
	for _, owner := range owners {
		if err := db.Exec(`INSERT INTO dispute_candidates(provider,event_id,order_id)
			VALUES(?,?,?) ON CONFLICT DO NOTHING`, provider, eventID, owner).Error; err != nil {
			return nil, err
		}
	}
	return owners, err
}

func clearDisputeCandidates(db *gorm.DB, provider, eventID string) error {
	return db.Exec(`DELETE FROM dispute_candidates WHERE provider=? AND event_id=?`, provider, eventID).Error
}

func detachSharedDisputeTask(db *gorm.DB, provider, eventID string, now time.Time) error {
	return db.Exec(`UPDATE confirmation_tasks SET order_id=NULL,state='manual_review',updated_at=?
		WHERE provider=? AND event_id=? AND state IN ('pending','resolved','manual_review')`,
		now, provider, eventID).Error
}

// Freeze the original candidate set without assigning the receipt to any
// order. Candidate membership is independent of which pending task first
// matched one of the overlapping instructions.
func saveSharedDispute(db *gorm.DB, t model.Transaction, now time.Time) error {
	if err := db.Exec(`INSERT INTO confirmation_tasks(provider,event_id,occurred_at,deadline,state,updated_at)
		VALUES(?,?,?,?,'manual_review',?) ON CONFLICT(provider,event_id) DO NOTHING`,
		t.Provider, t.EventID, t.OccurredAt, t.OccurredAt.Add(ConfirmationWait), now).Error; err != nil {
		return err
	}
	owners, err := saveSharedDisputeCandidates(db, t.Provider, t.EventID)
	if err != nil {
		return err
	}
	// An overlapping review must remain unassigned even when its original
	// pending match selected one instruction. Keep any existing link when no
	// multiple-candidate snapshot can be established, so a malformed legacy
	// task does not lose its only order association.
	if len(owners) > 1 {
		if err := detachSharedDisputeTask(db, t.Provider, t.EventID, now); err != nil {
			return err
		}
	}
	return db.Exec(`UPDATE callbacks SET state='merchant_review' WHERE state='canceled_refunded' AND delivered_at IS NULL
		AND order_id IN (SELECT order_id FROM dispute_candidates WHERE provider=? AND event_id=?)`, t.Provider, t.EventID).Error
}

// Version 17 can leave a linked, confirmed receipt without a review when
// imported instructions overlap. Re-evaluate only orders with that gap.
func backfillUncoveredReceipts(db *gorm.DB) error {
	var shared []model.Transaction
	if err := db.Where(`order_id IS NULL AND state='ambiguous' AND reason='multiple_orders'
		AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r
			WHERE r.provider=transactions.provider AND r.event_id=transactions.event_id)`).Find(&shared).Error; err != nil {
		return err
	}
	now := time.Now()
	for _, tx := range shared {
		if err := saveSharedDispute(db, tx, now); err != nil {
			return err
		}
	}
	var orders []model.Order
	if err := db.Table("orders o").Where(`o.id IN (
		SELECT p.order_id FROM transactions t JOIN payment_attempts p ON p.id=t.attempt_id
		WHERE t.state='confirmed' AND t.order_id IS NULL AND NOT EXISTS (
			SELECT 1 FROM cancellation_reviews r WHERE r.provider=t.provider AND r.event_id=t.event_id))
		AND (o.status='CANCELED' OR (o.status='PAID' AND EXISTS (
			SELECT 1 FROM cancellation_reviews r WHERE r.order_id=o.id)))`).Find(&orders).Error; err != nil {
		return err
	}
	for _, o := range orders {
		if err := collectUnclaimedCancellationReceipts(db, o); err != nil {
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
			if err := linkDuplicateReferences(tx, o.ID, time.Now()); err != nil {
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
	const query = "SELECT EXISTS(SELECT 1 FROM callbacks WHERE " + callbackLeaseFence +
		" AND litepay_instant(lease_until)>litepay_instant(?) AND " + callbackUnheldSQL + ")"
	var allowed bool
	err := s.db.Statement.ConnPool.QueryRowContext(ctx, query, task.OrderID, task.Attempts, task.LeaseUntil, time.Now()).Scan(&allowed)
	return allowed, err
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
