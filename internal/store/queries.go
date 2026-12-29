package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"litepay/internal/model"
	"litepay/internal/sqlitetime"
)

type CallbackView struct {
	State, LastError, TradeNo, OutTradeNo string
	Attempts                              int
	NextAt                                sqlitetime.Time  `gorm:"type:datetime"`
	DeliveredAt                           *sqlitetime.Time `gorm:"type:datetime"`
}

type ConfirmationReview struct {
	model.ConfirmationTask
	TradeNo, CandidateTradeNo string
}

type SharedReceipt struct {
	Provider, EventID, TradeNo, Currency string
	Units                                int64
}

type DashboardSummary struct {
	Queues              QueueStats
	CancelHealth        model.IntegrationHealth
	CancelHealthMissing bool
	ExhaustedCallbacks  int64
	ReviewConfirmations int64
}

type DashboardSnapshot struct {
	DashboardSummary
	Orders                  []model.Order
	Evidence                []model.Transaction
	Scans                   []model.ScanCursor
	Callbacks               []CallbackView
	TONCheckpoints          []model.TONScanCheckpoint
	ConfirmationReviews     []ConfirmationReview
	CancellationReviewQueue []CancellationReviewQueueItem
}

type OrderFilter struct {
	Query, Status  string
	Page, PageSize int
}

type OrderPage struct {
	Orders  []model.Order
	HasNext bool
}

type OrderDetailSnapshot struct {
	Order                    *model.Order
	Transactions             []model.Transaction
	Callbacks                []CallbackView
	Logs                     []model.NotifyLog
	Recoveries               []model.CallbackRecovery
	Confirmations            []model.ConfirmationTask
	PaymentAttempts          []model.PaymentAttempt
	PaymentRecoveries        []model.PaymentRecovery
	HistoricalScans          []model.HistoricalScan
	CancellationReviews      []CancellationReviewDetail
	CancellationReviewAudits []model.CancellationReviewAudit
	PendingDisputes          []model.Transaction
	SharedReceipts           []SharedReceipt
	DisputeAudits            []model.CancellationDisputeAudit
	CancellationSummary      CancellationReviewSummary
}

func (s *Store) confirmedReceiptQuery(ctx context.Context, orderID uint) *gorm.DB {
	return s.db.WithContext(ctx).Table("transactions t").
		Joins("JOIN cancellation_reviews r ON r.provider=t.provider AND r.event_id=t.event_id").
		Where("r.order_id=? AND t.state=?", orderID, model.Confirmed).Order("r.id")
}

func (s *Store) ConfirmedCancellationReceipts(ctx context.Context, orderID uint) ([]model.Transaction, error) {
	var receipts []model.Transaction
	err := s.confirmedReceiptQuery(ctx, orderID).Select("t.*").Find(&receipts).Error
	return receipts, err
}

func (s *Store) readOrderStatus(ctx context.Context, tradeNo string) (OrderStatusData, error) {
	return readSnapshot(ctx, s, func(reader *Store) (OrderStatusData, error) {
		o, err := reader.GetByTradeNo(ctx, tradeNo)
		if err != nil {
			return OrderStatusData{}, err
		}
		cb, err := reader.OrderCallbackState(ctx, o.ID)
		if err != nil {
			return OrderStatusData{}, err
		}
		review, err := reader.CancellationReviewSummary(ctx, o.ID)
		if err != nil {
			return OrderStatusData{}, err
		}
		out := OrderStatusData{Order: *o, Callback: cb, Review: review}
		if review.Present() {
			err = reader.confirmedReceiptQuery(ctx, o.ID).Select("t.units,t.currency").Find(&out.Receipts).Error
		}
		return out, err
	})
}

// Pin multi-query reports to one SQLite snapshot. The temporary Store routes
// every query through the transaction and cannot reuse per-query cache entries.
func readSnapshot[T any](ctx context.Context, s *Store, read func(*Store) (T, error)) (T, error) {
	if s.roDB == nil {
		return read(s)
	}
	tx, err := s.roDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		var zero T
		return zero, err
	}
	defer tx.Rollback()
	db := s.db.WithContext(ctx)
	db.Statement.ConnPool = tx
	return read(&Store{db: db})
}

// CachedDashboardSummary avoids copying rows already rendered by the caller.
// Both the rows and the time-sensitive counts must belong to the same snapshot.
func (s *Store) CachedDashboardSummary(ctx context.Context, gen uint64) (DashboardSummary, bool) {
	if ctx.Err() != nil {
		return DashboardSummary{}, false
	}
	cached, current := cachedSnapshot(s, &s.cache.dashboard)
	now := time.Now()
	if cached == nil || current != gen || !cached.queues.valid(now) {
		return DashboardSummary{}, false
	}
	summary := cached.snap.DashboardSummary
	summary.Queues = cached.queues.at(now)
	return summary, true
}

func (s *Store) DashboardSnapshot(ctx context.Context) (*DashboardSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	cached, gen := cachedSnapshot(s, &s.cache.dashboard)
	if cached != nil && cached.queues.valid(now) {
		return cloneDashboardSnapshot(cached, now), nil
	}
	entry, err := readSnapshot(ctx, s, func(reader *Store) (*cachedDashboard, error) {
		return reader.loadDashboard(ctx, now)
	})
	if err != nil {
		return nil, err
	}
	s.withCacheWrite(gen, func() {
		s.cache.dashboard = entry
		s.cache.queues = entry.queues
	})
	return cloneDashboardSnapshot(entry, now), nil
}

func (s *Store) loadDashboard(ctx context.Context, now time.Time) (*cachedDashboard, error) {
	out := &DashboardSnapshot{}
	qSnap, err := s.queueStatsSnapshot(ctx, now)
	if err != nil {
		return nil, err
	}
	out.ExhaustedCallbacks = qSnap.exhausted

	if health, err := s.IntegrationHealth(ctx); err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		out.CancelHealthMissing = true
	} else {
		out.CancelHealth = health
	}

	recentPage, err := s.ListOrders(ctx, OrderFilter{Page: 1, PageSize: 8})
	if err != nil {
		return nil, err
	}
	out.Orders = recentPage.Orders

	db := s.db.WithContext(ctx)
	queries := []error{
		db.Model(&model.ConfirmationTask{}).Where("state = ?", "manual_review").Count(&out.ReviewConfirmations).Error,
		db.Where("order_id IS NULL").Order("updated_at DESC").Limit(20).Find(&out.Evidence).Error,
		db.Find(&out.Scans).Error,
		db.Table("callbacks c").Select("c.state,c.attempts,c.last_error,c.next_at,o.trade_no,o.out_trade_no").
			Joins("JOIN orders o ON o.id=c.order_id").Where("c.delivered_at IS NULL").Where(dashboardCallbackSQL).
			Order("c.next_at").Limit(20).Scan(&out.Callbacks).Error,
		db.Where("active = ?", true).Find(&out.TONCheckpoints).Error,
	}
	if out.ReviewConfirmations > 0 {
		queries = append(queries, db.Table("confirmation_tasks q").Select(`q.*,o.trade_no,
			(SELECT other.trade_no FROM dispute_candidates dc JOIN orders other ON other.id=dc.order_id
			WHERE dc.provider=q.provider AND dc.event_id=q.event_id ORDER BY dc.order_id LIMIT 1) AS candidate_trade_no`).
			Joins("LEFT JOIN orders o ON o.id=q.order_id").Where("q.state=?", "manual_review").
			Order("q.deadline,q.rowid").Limit(20).Find(&out.ConfirmationReviews).Error)
	}
	for _, qErr := range queries {
		if qErr != nil {
			return nil, qErr
		}
	}

	return &cachedDashboard{snap: *out, queues: qSnap}, nil
}

func NormalizeOrderStatus(raw string) string {
	switch s := strings.ToUpper(strings.TrimSpace(raw)); s {
	case model.Pending, model.Ready, model.Paid, model.Expired, model.Canceled:
		return s
	default:
		return ""
	}
}

func (s *Store) OrderDetail(ctx context.Context, tradeNo string) (*OrderDetailSnapshot, error) {
	detail, err := cachedLookup(ctx, s, s.cache.orderDetails, tradeNo, 256, func() (*OrderDetailSnapshot, error) {
		return readSnapshot(ctx, s, func(reader *Store) (*OrderDetailSnapshot, error) {
			return reader.loadOrderDetail(ctx, tradeNo)
		})
	})
	if err != nil {
		return nil, err
	}
	return cloneOrderDetail(detail), nil
}

// A deposit first seen after settlement has neither a claim nor an attempt
// link. Show it for reconciliation only if a supported instruction matches
// and no other order shares the window. Confirmation tasks carry their own link.
const orderReceiptsSQL = `order_id=? OR attempt_id IN (SELECT id FROM payment_attempts WHERE order_id=?)
	OR rowid IN (SELECT t.rowid` + unclaimedReceiptJoin + `
		AND t.attempt_id IS NULL AND ` + supportedAttemptSQL + `
		AND NOT EXISTS (SELECT 1 FROM payment_attempts a WHERE ` + receiptMatchSQL + ` AND a.order_id<>?))
	OR rowid IN (SELECT t.rowid FROM confirmation_tasks q CROSS JOIN transactions t
		ON t.provider=q.provider AND t.event_id=q.event_id
		WHERE q.order_id=? AND t.order_id IS NULL AND t.attempt_id IS NULL AND t.state IN ('pending','ambiguous','rejected'))`

func (s *Store) loadOrderDetail(ctx context.Context, tradeNo string) (*OrderDetailSnapshot, error) {
	o, err := s.GetByTradeNo(ctx, tradeNo)
	if err != nil {
		return nil, err
	}
	reviews, err := s.CancellationReviewDetails(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	out := &OrderDetailSnapshot{Order: o, CancellationReviews: reviews}
	db := s.db.WithContext(ctx)
	queries := []error{
		db.Where(orderReceiptsSQL, o.ID, o.ID, o.ID, o.ID, o.ID).Find(&out.Transactions).Error,
		db.Where("order_id = ?", o.ID).Order("id DESC").Find(&out.Logs).Error,
		db.Model(&model.Callback{}).Select("state,attempts,last_error,delivered_at,next_at").Where("order_id = ?", o.ID).Find(&out.Callbacks).Error,
		db.Where("order_id = ?", o.ID).Order("id DESC").Find(&out.Recoveries).Error,
		db.Where("order_id = ?", o.ID).Find(&out.Confirmations).Error,
		db.Where("order_id = ?", o.ID).Order("id").Find(&out.PaymentAttempts).Error,
		db.Where("order_id = ?", o.ID).Order("id DESC").Find(&out.PaymentRecoveries).Error,
		db.Where("order_id = ?", o.ID).Order("id DESC").Find(&out.HistoricalScans).Error,
		db.Raw(`SELECT x.provider,x.event_id,o.trade_no,t.currency,t.units FROM dispute_candidates x
			JOIN dispute_candidates y ON x.provider=y.provider AND x.event_id=y.event_id AND x.order_id<>y.order_id
			JOIN transactions t ON t.provider=x.provider AND t.event_id=x.event_id
			JOIN orders o ON o.id=y.order_id WHERE x.order_id=? ORDER BY x.provider,x.event_id,y.order_id`, o.ID).Scan(&out.SharedReceipts).Error,
	}
	if len(reviews) > 0 {
		queries = append(queries, db.Where("review_id IN (SELECT id FROM cancellation_reviews WHERE order_id=?)", o.ID).Order("id").Find(&out.CancellationReviewAudits).Error)
	}
	for _, qErr := range queries {
		if qErr != nil {
			return nil, qErr
		}
	}
	if len(reviews) == 0 && o.Status != model.Canceled {
		r, err := s.Recovery(ctx)
		if err != nil {
			return nil, err
		}
		out.CancellationSummary = CancellationReviewSummary{Generation: r.Generation}
	} else if out.CancellationSummary, err = s.CancellationReviewSummary(ctx, o.ID); err != nil {
		return nil, err
	} else {
		if out.CancellationSummary.Uncovered > 0 {
			if err := db.Raw("SELECT t.*"+pendingDisputeSQL+" AND o.id=? ORDER BY t.provider,t.event_id", o.ID).Scan(&out.PendingDisputes).Error; err != nil {
				return nil, err
			}
		}
	}
	if len(reviews) > 0 || o.Status == model.Canceled || len(out.SharedReceipts) > 0 {
		if err := db.Where(`order_id=? OR id IN (SELECT d.id FROM dispute_candidates dc
			JOIN cancellation_dispute_audits d ON d.provider=dc.provider AND d.event_id=dc.event_id
			WHERE dc.order_id=? AND d.attempt_id=0)`, o.ID, o.ID).Order("id").Find(&out.DisputeAudits).Error; err != nil {
			return nil, err
		}
	}
	return out, nil
}
