package store

import (
	"context"
	"errors"
	"strings"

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

// OrderCallbackState fetches the buyer-relevant callback state for an order.
func (s *Store) OrderCallbackState(ctx context.Context, orderID uint) (CallbackView, error) {
	var cb CallbackView
	err := s.db.WithContext(ctx).
		Model(&model.Callback{}).
		Select("state, delivered_at").
		Where("order_id = ?", orderID).
		Find(&cb).Error
	return cb, err
}

// PendingCallbackCount returns the number of undelivered merchant notifications
// excluding orders already resolved as canceled and refunded.
func (s *Store) PendingCallbackCount(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.WithContext(ctx).
		Model(&model.Callback{}).
		Where("delivered_at IS NULL AND state <> ?", "canceled_refunded").
		Count(&n).Error
	return n, err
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
	out := &DashboardSnapshot{}
	queues, err := s.QueueStats(ctx)
	if err != nil {
		return nil, err
	}
	out.Queues = queues

	health, err := s.IntegrationHealth(ctx)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		out.CancelHealthMissing = true
	} else {
		out.CancelHealth = health
	}

	db := s.db.WithContext(ctx)
	queries := []error{
		db.Model(&model.Callback{}).
			Where("delivered_at IS NULL AND state = ?", "exhausted").
			Count(&out.ExhaustedCallbacks).Error,
		db.Model(&model.ConfirmationTask{}).
			Where("state = ?", "manual_review").
			Count(&out.ReviewConfirmations).Error,
		db.Order("id DESC").Limit(8).Find(&out.Orders).Error,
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
		db.Where("state = ?", "manual_review").Order("deadline").Limit(20).Find(&out.ConfirmationReviews).Error,
	}
	for _, qErr := range queries {
		if qErr != nil {
			return nil, qErr
		}
	}

	queue, err := s.CancellationReviewQueue(ctx)
	if err != nil {
		return nil, err
	}
	out.CancellationReviewQueue = queue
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

// ListOrders retrieves a page of orders filtered by exact order number and/or status.
func (s *Store) ListOrders(ctx context.Context, filter OrderFilter) (OrderPage, error) {
	page := filter.Page
	if page < 1 {
		page = 1
	}
	size := filter.PageSize
	if size <= 0 || size > 200 {
		size = 50
	}

	db := s.db.WithContext(ctx).Order("id DESC")
	if q := strings.TrimSpace(filter.Query); q != "" {
		db = db.Where("trade_no = ? OR out_trade_no = ?", q, q)
	}
	if status := NormalizeOrderStatus(filter.Status); status != "" {
		db = db.Where("status = ?", status)
	}

	var rows []model.Order
	if err := db.Offset((page - 1) * size).Limit(size + 1).Find(&rows).Error; err != nil {
		return OrderPage{}, err
	}
	hasNext := len(rows) > size
	if hasNext {
		rows = rows[:size]
	}
	return OrderPage{Orders: rows, HasNext: hasNext}, nil
}

// OrderDetail loads an order and all associated payment, transaction, callback,
// historical scan, and cancellation review records.
func (s *Store) OrderDetail(ctx context.Context, tradeNo string) (*OrderDetailSnapshot, error) {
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
		db.Where("review_id IN (SELECT id FROM cancellation_reviews WHERE order_id=?)", o.ID).
			Order("id").
			Find(&out.CancellationReviewAudits).Error,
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
	for _, qErr := range queries {
		if qErr != nil {
			return nil, qErr
		}
	}

	summary, err := s.CancellationReviewSummary(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	out.CancellationSummary = summary
	return out, nil
}
