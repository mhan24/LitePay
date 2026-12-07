package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"litepay/internal/model"
	"litepay/internal/sqlitetime"
)

// CallbackView projects notification fields safely across legacy SQLite timestamp formats.
type CallbackView struct {
	State       string
	LastError   string
	TradeNo     string
	OutTradeNo  string
	Attempts    int
	NextAt      sqlitetime.Time  `gorm:"type:datetime"`
	DeliveredAt *sqlitetime.Time `gorm:"type:datetime"`
}

// DashboardSnapshot aggregates all operational data needed by the admin overview.
type DashboardSnapshot struct {
	Queues                  QueueStats
	CancelHealth            model.IntegrationHealth
	CancelHealthMissing     bool
	Orders                  []model.Order
	Evidence                []model.Transaction
	Scans                   []model.ScanCursor
	Callbacks               []CallbackView
	TONCheckpoints          []model.TONScanCheckpoint
	ConfirmationReviews     []model.ConfirmationTask
	CancellationReviewQueue []CancellationReviewQueueItem
	ExhaustedCallbacks      int64
	ReviewConfirmations     int64
}

// OrderFilter defines query parameters for listing orders in the admin console.
type OrderFilter struct {
	Query    string
	Status   string
	Page     int
	PageSize int
}

// OrderPage holds one page of orders plus pagination metadata.
type OrderPage struct {
	Orders  []model.Order
	HasNext bool
}

// OrderDetailSnapshot holds the complete audit and lifecycle record for a single order.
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
	CancellationSummary      CancellationReviewSummary
}

// ConfirmedCancellationReceipts returns confirmed transactions attached to cancellation
// reviews for the given order, ordered by review creation.
func (s *Store) ConfirmedCancellationReceipts(ctx context.Context, orderID uint) ([]model.Transaction, error) {
	var receipts []model.Transaction
	err := s.db.WithContext(ctx).
		Table("transactions t").
		Select("t.*").
		Joins("JOIN cancellation_reviews r ON r.provider=t.provider AND r.event_id=t.event_id").
		Where("r.order_id=? AND t.state=?", orderID, model.Confirmed).
		Order("r.id").
		Find(&receipts).Error
	return receipts, err
}

// DashboardSnapshot loads all queues, recent orders, scan cursors, unmatched evidence,
// and pending callbacks for the admin dashboard.
func (s *Store) DashboardSnapshot(ctx context.Context) (*DashboardSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	gen, cacheable := s.canReadCache()
	now := time.Now()
	if cacheable {
		s.cache.mu.RLock()
		if s.cache.gen == gen && s.cache.dashboard != nil && (s.cache.dashboard.validUntil.IsZero() || now.Before(s.cache.dashboard.validUntil)) {
			snap := cloneDashboardSnapshot(s.cache.dashboard, now)
			s.cache.mu.RUnlock()
			return snap, nil
		}
		s.cache.mu.RUnlock()
	}

	out := &DashboardSnapshot{}
	qSnap, err := s.queueStatsSnapshot(ctx, true)
	if err != nil {
		return nil, err
	}
	out.Queues = qSnap.stats
	out.ExhaustedCallbacks = qSnap.exhausted

	health, err := s.IntegrationHealth(ctx)
	if err != nil {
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
		db.Model(&model.ConfirmationTask{}).
			Where("state = ?", "manual_review").
			Count(&out.ReviewConfirmations).Error,
		db.Where("order_id IS NULL").Order("updated_at DESC").Limit(20).Find(&out.Evidence).Error,
		db.Find(&out.Scans).Error,
		db.Table("callbacks c").
			Select("c.state,c.attempts,c.last_error,c.next_at,o.trade_no,o.out_trade_no").
			Joins("JOIN orders o ON o.id=c.order_id").
			Where("c.delivered_at IS NULL AND c.state <> ?", "canceled_refunded").
			Order("c.next_at").
			Limit(20).
			Scan(&out.Callbacks).Error,
		db.Where("active = ?", true).Find(&out.TONCheckpoints).Error,
	}
	if out.ReviewConfirmations > 0 {
		queries = append(queries, db.Where("state = ?", "manual_review").Order("deadline").Limit(20).Find(&out.ConfirmationReviews).Error)
	}
	for _, qErr := range queries {
		if qErr != nil {
			return nil, qErr
		}
	}

	queue, totalCancel, err := s.cancellationReviewQueueWithCount(ctx)
	if err != nil {
		return nil, err
	}
	out.CancellationReviewQueue = queue
	out.Queues.CancellationReviewWaiting = totalCancel

	if cacheable && s.canCommitCache(gen) {
		entry := &cachedDashboard{
			snap:             *out,
			oldestPaidAt:     qSnap.oldestPaidAt,
			oldestHistFrom:   qSnap.oldestHistFrom,
			oldestFinalSelAt: qSnap.oldestFinalSelAt,
			validUntil:       qSnap.validUntil,
		}
		s.cache.mu.Lock()
		if s.cache.gen != gen {
			s.cache.resetLocked(gen)
		}
		s.cache.dashboard = entry
		s.cache.mu.Unlock()
		return cloneDashboardSnapshot(entry, now), nil
	}
	return out, nil
}

// NormalizeOrderStatus returns a canonical order status if valid, otherwise empty string.
func NormalizeOrderStatus(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case model.Pending:
		return model.Pending
	case model.Ready:
		return model.Ready
	case model.Paid:
		return model.Paid
	case model.Expired:
		return model.Expired
	case model.Canceled:
		return model.Canceled
	default:
		return ""
	}
}

// OrderDetail loads an order and all associated payment, transaction, callback,
// historical scan, and cancellation review records.
func (s *Store) OrderDetail(ctx context.Context, tradeNo string) (*OrderDetailSnapshot, error) {
	cached, gen, cacheable, hit := cacheGet(s, s.cache.orderDetails, tradeNo)
	if hit {
		return cloneOrderDetail(cached), nil
	}

	o, err := s.GetByTradeNo(ctx, tradeNo)
	if err != nil {
		return nil, err
	}
	out := &OrderDetailSnapshot{Order: o}

	reviews, reviewErr := s.CancellationReviewDetails(ctx, o.ID)
	if reviewErr != nil {
		return nil, reviewErr
	}
	out.CancellationReviews = reviews

	db := s.db.WithContext(ctx)
	queries := []error{
		db.Where("order_id = ? OR attempt_id IN (SELECT id FROM payment_attempts WHERE order_id=?)", o.ID, o.ID).
			Find(&out.Transactions).Error,
		db.Where("order_id = ?", o.ID).Order("id DESC").Find(&out.Logs).Error,
		db.Model(&model.Callback{}).
			Select("state,attempts,last_error,delivered_at").
			Where("order_id = ?", o.ID).
			Find(&out.Callbacks).Error,
		db.Where("order_id = ?", o.ID).Order("id DESC").Find(&out.Recoveries).Error,
		db.Where("order_id = ?", o.ID).Find(&out.Confirmations).Error,
		db.Where("order_id = ?", o.ID).Order("id").Find(&out.PaymentAttempts).Error,
		db.Where("order_id = ?", o.ID).Order("id DESC").Find(&out.PaymentRecoveries).Error,
		db.Where("order_id = ?", o.ID).Order("id DESC").Find(&out.HistoricalScans).Error,
	}
	if len(reviews) > 0 {
		queries = append(queries, db.Where("review_id IN (SELECT id FROM cancellation_reviews WHERE order_id=?)", o.ID).
			Order("id").
			Find(&out.CancellationReviewAudits).Error)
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
	} else {
		summary, err := s.CancellationReviewSummary(ctx, o.ID)
		if err != nil {
			return nil, err
		}
		out.CancellationSummary = summary
	}

	cachePut(s, gen, cacheable, s.cache.orderDetails, 256, tradeNo, cloneOrderDetail(out))
	return out, nil
}
