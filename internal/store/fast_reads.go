package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"litepay/internal/model"
	"litepay/internal/sqlitetime"
)

type trackedConnPool struct {
	*sql.DB
	writeGen  *atomic.Uint64
	inWriteTx *atomic.Int64
}

func (p *trackedConnPool) GetDBConn() (*sql.DB, error) { return p.DB, nil }

func (p *trackedConnPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	p.inWriteTx.Add(1)
	res, err := p.DB.ExecContext(ctx, query, args...)
	p.writeGen.Add(1)
	p.inWriteTx.Add(-1)
	return res, err
}

func (p *trackedConnPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	p.inWriteTx.Add(1)
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil {
		p.inWriteTx.Add(-1)
		return nil, err
	}
	return &trackedTx{Tx: tx, writeGen: p.writeGen, inWriteTx: p.inWriteTx}, nil
}

type trackedTx struct {
	*sql.Tx
	writeGen  *atomic.Uint64
	inWriteTx *atomic.Int64
	done      atomic.Bool
}

func (t *trackedTx) end(err error, commit bool) error {
	if t.done.CompareAndSwap(false, true) {
		// A successful rollback leaves every previously visible row unchanged.
		if commit || err != nil {
			t.writeGen.Add(1)
		}
		t.inWriteTx.Add(-1)
	}
	return err
}

func (t *trackedTx) Commit() error   { return t.end(t.Tx.Commit(), true) }
func (t *trackedTx) Rollback() error { return t.end(t.Tx.Rollback(), false) }

// Standalone writes with RETURNING use QueryContext instead of ExecContext.
// Explicit transactions already invalidate their reads on commit.
func (s *Store) registerWriteHooks(db *gorm.DB) {
	before := func(tx *gorm.DB) {
		if _, tracked := tx.Statement.ConnPool.(*trackedTx); tracked {
			return
		}
		s.inWriteTx.Add(1)
		tx.InstanceSet("litepay_write_hook", true)
	}
	after := func(tx *gorm.DB) {
		if _, ok := tx.InstanceGet("litepay_write_hook"); ok {
			s.writeGen.Add(1)
			s.inWriteTx.Add(-1)
		}
	}
	cb := db.Callback()
	_ = cb.Create().Before("gorm:create").Register("litepay:bc", before)
	_ = cb.Create().After("gorm:create").Register("litepay:ac", after)
	_ = cb.Update().Before("gorm:update").Register("litepay:bu", before)
	_ = cb.Update().After("gorm:update").Register("litepay:au", after)
	_ = cb.Delete().Before("gorm:delete").Register("litepay:bd", before)
	_ = cb.Delete().After("gorm:delete").Register("litepay:ad", after)
}

const maxCacheEntries = 4096

type OrderStatusData struct {
	Order    model.Order
	Callback CallbackView
	Review   CancellationReviewSummary
	Receipts []ReceiptAmount
}

type ReceiptAmount struct {
	Units    int64
	Currency string
}

type cachedDashboard struct {
	snap   DashboardSnapshot
	queues *queueSnapshot
}

type dailyStatsKey struct {
	startDay string
	days     int
}

type readCache struct {
	mu            sync.RWMutex
	gen           uint64
	orders        map[string]*model.Order
	orderStatus   map[string]OrderStatusData
	cursors       map[string]model.ScanCursor
	callbacks     map[uint]CallbackView
	reviews       map[uint]CancellationReviewSummary
	listOrders    map[OrderFilter]OrderPage
	orderDetails  map[string]*OrderDetailSnapshot
	dailyStats    map[dailyStatsKey][]DailyStat
	statusCounts  map[string]int
	providerStats map[string]ProviderStat
	heartbeat     *paymentHeartbeat
	dashboard     *cachedDashboard
	queues        *queueSnapshot
}

func (c *readCache) init() {
	c.orders = make(map[string]*model.Order, 64)
	c.orderStatus = make(map[string]OrderStatusData, 64)
	c.cursors = make(map[string]model.ScanCursor, 8)
	c.callbacks = make(map[uint]CallbackView, 64)
	c.reviews = make(map[uint]CancellationReviewSummary, 64)
	c.listOrders = make(map[OrderFilter]OrderPage, 16)
	c.orderDetails = make(map[string]*OrderDetailSnapshot, 32)
	c.dailyStats = make(map[dailyStatsKey][]DailyStat, 4)
}

func (c *readCache) resetLocked(gen uint64) {
	c.gen = gen
	clear(c.orders)
	clear(c.orderStatus)
	clear(c.cursors)
	clear(c.callbacks)
	clear(c.reviews)
	clear(c.listOrders)
	clear(c.orderDetails)
	clear(c.dailyStats)
	c.statusCounts, c.providerStats, c.dashboard, c.queues, c.heartbeat = nil, nil, nil, nil, nil
}

func (c *readCache) clearAll() {
	c.mu.Lock()
	c.resetLocked(c.gen + 1)
	c.mu.Unlock()
}

func (s *Store) useFastRead() bool {
	return s.roDB != nil && (!s.queryFns.IsValid() || s.queryFns.Len() == s.baseQueryFns)
}

// Zero disables caching during writes, after close, or with custom query hooks.
func (s *Store) WriteGen() uint64 {
	if !s.useFastRead() || s.closed.Load() || s.inWriteTx.Load() != 0 {
		return 0
	}
	return s.writeGen.Load()
}

func (s *Store) withCacheWrite(gen uint64, fn func()) {
	if gen == 0 {
		return
	}
	s.cache.mu.Lock()
	defer s.cache.mu.Unlock()
	if gen != s.WriteGen() {
		return
	}
	if s.cache.gen != gen {
		s.cache.resetLocked(gen)
	}
	fn()
}

// Cached snapshots are immutable. Clone mutable fields before returning them.
func cachedSnapshot[T any](s *Store, entry *T) (value T, gen uint64) {
	if gen = s.WriteGen(); gen != 0 {
		s.cache.mu.RLock()
		if s.cache.gen == gen {
			value = *entry
		}
		s.cache.mu.RUnlock()
	}
	return value, gen
}

func cachedLookup[K comparable, V any](ctx context.Context, s *Store, m map[K]V, key K, limit int, load func() (V, error)) (V, error) {
	if err := ctx.Err(); err != nil {
		var zero V
		return zero, err
	}
	gen := s.WriteGen()
	if gen == 0 {
		return load()
	}
	s.cache.mu.RLock()
	var value V
	var hit bool
	if s.cache.gen == gen {
		value, hit = m[key]
	}
	s.cache.mu.RUnlock()
	if hit {
		return value, nil
	}
	value, err := load()
	if err == nil {
		s.withCacheWrite(gen, func() {
			if len(m) < limit {
				m[key] = value
			}
		})
	}
	return value, err
}

const orderSelectCols = `o.id,o.trade_no,o.out_trade_no,o.name,o.origin_units,o.rate_usd,o.rate_at,COALESCE(o.pay_units,0),COALESCE(o.precision,0),o.provider,o.currency,o.receiver,o.currency_limit,COALESCE(o.reselect,0),o.merchant_reselect,o.status,o.selected_at,o.expires_at,o.paid_at,o.notify_url,o.return_url,o.created_at,o.updated_at,o.selection_changes,o.last_selection_at,o.next_expiry_check_at,o.signing_key_id,o.quote_precision,o.quote_step,o.quote_minimum,o.quote_max_offset`

type orderScanBuf struct {
	o                                                                             model.Order
	name, rateUSD, provider, currency, receiver, currencyLimit, notifyURL, retURL sql.NullString
	rateAt, selectedAt, expiresAt, paidAt, createdAt, updatedAt, lastSel, nextExp sqlitetime.NullTime
}

func (b *orderScanBuf) dests() []any {
	return []any{
		&b.o.ID, &b.o.TradeNo, &b.o.OutTradeNo, &b.name, &b.o.OriginUnits, &b.rateUSD, &b.rateAt,
		&b.o.PayUnits, &b.o.Precision, &b.provider, &b.currency, &b.receiver, &b.currencyLimit,
		&b.o.Reselect, &b.o.MerchantReselect, &b.o.Status, &b.selectedAt, &b.expiresAt, &b.paidAt,
		&b.notifyURL, &b.retURL, &b.createdAt, &b.updatedAt, &b.o.SelectionChanges, &b.lastSel, &b.nextExp, &b.o.SigningKeyID,
		&b.o.QuoteRules.Precision, &b.o.QuoteRules.Step, &b.o.QuoteRules.Minimum, &b.o.QuoteRules.MaxOffset,
	}
}

func (b *orderScanBuf) finish() model.Order {
	b.o.Name, b.o.RateUSD, b.o.Provider, b.o.Currency = b.name.String, b.rateUSD.String, b.provider.String, b.currency.String
	b.o.Receiver, b.o.CurrencyLimit, b.o.NotifyURL, b.o.ReturnURL = b.receiver.String, b.currencyLimit.String, b.notifyURL.String, b.retURL.String
	b.o.RateAt, b.o.SelectedAt, b.o.PaidAt, b.o.LastSelectionAt = b.rateAt.Ptr(), b.selectedAt.Ptr(), b.paidAt.Ptr(), b.lastSel.Ptr()
	b.o.ExpiresAt, b.o.CreatedAt, b.o.UpdatedAt, b.o.NextExpiryCheckAt = b.expiresAt.Time, b.createdAt.Time, b.updatedAt.Time, b.nextExp.Time
	return b.o
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneRows[T any](rows []T, detach func(*T)) []T {
	out := slices.Clone(rows)
	for i := range out {
		detach(&out[i])
	}
	return out
}

func detachOrder(o *model.Order, copyTime func(*time.Time) *time.Time) {
	o.MerchantReselect = clonePtr(o.MerchantReselect)
	o.RateAt, o.SelectedAt, o.PaidAt, o.LastSelectionAt = copyTime(o.RateAt), copyTime(o.SelectedAt), copyTime(o.PaidAt), copyTime(o.LastSelectionAt)
}

// Allocate timestamps a page at a time while keeping every returned pointer independent.
func cloneOrders(rows []model.Order) []model.Order {
	var times []time.Time
	copyTime := func(t *time.Time) *time.Time {
		if t == nil {
			return nil
		}
		if len(times) == 0 {
			times = make([]time.Time, len(rows))
		}
		next := &times[0]
		*next, times = *t, times[1:]
		return next
	}
	return cloneRows(rows, func(o *model.Order) { detachOrder(o, copyTime) })
}

func detachTransaction(t *model.Transaction) {
	t.OrderID, t.AttemptID = clonePtr(t.OrderID), clonePtr(t.AttemptID)
}

func detachCallback(c *CallbackView) {
	c.DeliveredAt = clonePtr(c.DeliveredAt)
}

func detachConfirmation(c *model.ConfirmationTask) {
	c.OrderID = clonePtr(c.OrderID)
}

func cloneOrderDetail(src *OrderDetailSnapshot) *OrderDetailSnapshot {
	cp := *src
	cp.Order = clonePtr(src.Order)
	detachOrder(cp.Order, clonePtr)
	cp.Transactions, cp.Callbacks, cp.Logs = cloneRows(src.Transactions, detachTransaction), cloneRows(src.Callbacks, detachCallback), slices.Clone(src.Logs)
	cp.Recoveries, cp.Confirmations = slices.Clone(src.Recoveries), cloneRows(src.Confirmations, detachConfirmation)
	cp.PaymentAttempts, cp.PaymentRecoveries = slices.Clone(src.PaymentAttempts), slices.Clone(src.PaymentRecoveries)
	for i := range cp.PaymentAttempts {
		cp.PaymentAttempts[i].RateAt = clonePtr(cp.PaymentAttempts[i].RateAt)
	}
	cp.HistoricalScans = slices.Clone(src.HistoricalScans)
	cp.CancellationReviews, cp.CancellationReviewAudits = slices.Clone(src.CancellationReviews), slices.Clone(src.CancellationReviewAudits)
	cp.DisputeAudits = slices.Clone(src.DisputeAudits)
	cp.SharedReceipts = slices.Clone(src.SharedReceipts)
	cp.PendingDisputes = cloneRows(src.PendingDisputes, detachTransaction)
	return &cp
}

func cloneDashboardSnapshot(cd *cachedDashboard, now time.Time) *DashboardSnapshot {
	cp := cd.snap
	cp.Orders = cloneOrders(cd.snap.Orders)
	cp.Evidence = cloneRows(cd.snap.Evidence, detachTransaction)
	cp.Scans = slices.Clone(cd.snap.Scans)
	cp.Callbacks = cloneRows(cd.snap.Callbacks, detachCallback)
	cp.TONCheckpoints = slices.Clone(cd.snap.TONCheckpoints)
	cp.ConfirmationReviews = cloneRows(cd.snap.ConfirmationReviews, func(row *ConfirmationReview) {
		detachConfirmation(&row.ConfirmationTask)
	})
	cp.CancellationReviewQueue = slices.Clone(cd.queues.reviews)
	cp.Queues = cd.queues.at(now)
	return &cp
}

func mapNoRows(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return gorm.ErrRecordNotFound
	}
	return err
}

// The SQLite driver compiles SQL on each execution, even for sql.Stmt.
// Use the read pool directly and preserve the caller's transaction on fallback.
func (s *Store) queryRow(ctx context.Context, query string, args ...any) *sql.Row {
	if s.useFastRead() {
		return s.roDB.QueryRowContext(ctx, query, args...)
	}
	return s.db.WithContext(ctx).Raw(query, args...).Row()
}

func (s *Store) queryRows(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if s.useFastRead() {
		return s.roDB.QueryContext(ctx, query, args...)
	}
	return s.db.WithContext(ctx).Raw(query, args...).Rows()
}

func (s *Store) GetByTradeNo(ctx context.Context, no string) (*model.Order, error) {
	o, err := cachedLookup(ctx, s, s.cache.orders, no, maxCacheEntries, func() (*model.Order, error) {
		if !s.useFastRead() {
			var o model.Order
			return &o, s.db.WithContext(ctx).Where("trade_no = ?", no).First(&o).Error
		}
		row := s.queryRow(ctx, "SELECT "+orderSelectCols+" FROM orders o WHERE trade_no = ?", no)
		var b orderScanBuf
		if err := row.Scan(b.dests()...); err != nil {
			return &model.Order{}, mapNoRows(err)
		}
		order := b.finish()
		return &order, nil
	})
	if err != nil {
		return o, err
	}
	out := *o
	detachOrder(&out, clonePtr)
	return &out, nil
}

func (s *Store) OrderStatusSnapshot(ctx context.Context, tradeNo string) (OrderStatusData, error) {
	result, err := cachedLookup(ctx, s, s.cache.orderStatus, tradeNo, maxCacheEntries, func() (OrderStatusData, error) {
		if !s.useFastRead() {
			return s.readOrderStatus(ctx, tradeNo)
		}
		const query = `SELECT ` + orderSelectCols + `, COALESCE(c.state, ''), c.delivered_at, COALESCE(g.generation, ''),
			EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id = o.id),
			EXISTS(SELECT 1 FROM transactions t JOIN cancellation_dispute_audits d
				ON d.provider=t.provider AND d.event_id=t.event_id WHERE ` + currentRefundedDisputeSQL + `)
		FROM orders o LEFT JOIN callbacks c ON c.order_id = o.id LEFT JOIN gateway_recoveries g ON g.id = 1 WHERE o.trade_no = ? LIMIT 1`
		row := s.queryRow(ctx, query, tradeNo)
		var b orderScanBuf
		var snap OrderStatusData
		var hasReview, hasRefundedDispute bool
		if err := row.Scan(append(b.dests(), &snap.Callback.State, &snap.Callback.DeliveredAt, &snap.Review.Generation, &hasReview, &hasRefundedDispute)...); err != nil {
			return OrderStatusData{}, mapNoRows(err)
		}
		snap.Order = b.finish()
		if hasReview || hasRefundedDispute || snap.Order.Status == model.Canceled {
			// Reviews require more queries. Re-read the order in the same
			// snapshot as the review decision and the confirmed receipts.
			return s.readOrderStatus(ctx, tradeNo)
		} else if snap.Review.Generation == "" {
			return OrderStatusData{}, gorm.ErrRecordNotFound
		}
		return snap, nil
	})
	detachOrder(&result.Order, clonePtr)
	detachCallback(&result.Callback)
	result.Receipts = slices.Clone(result.Receipts)
	return result, err
}

func (s *Store) OrderCallbackState(ctx context.Context, orderID uint) (CallbackView, error) {
	result, err := cachedLookup(ctx, s, s.cache.callbacks, orderID, maxCacheEntries, func() (CallbackView, error) {
		var cb CallbackView
		if !s.useFastRead() {
			err := s.db.WithContext(ctx).Model(&model.Callback{}).Select("state, delivered_at").Where("order_id = ?", orderID).Find(&cb).Error
			return cb, err
		}
		row := s.queryRow(ctx, "SELECT COALESCE(state, ''), delivered_at FROM callbacks WHERE order_id = ?", orderID)
		if err := row.Scan(&cb.State, &cb.DeliveredAt); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return CallbackView{}, err
		}
		return cb, nil
	})
	detachCallback(&result)
	return result, err
}

func (s *Store) Cursor(ctx context.Context, provider string) (model.ScanCursor, error) {
	return cachedLookup(ctx, s, s.cache.cursors, provider, 16, func() (model.ScanCursor, error) {
		var c model.ScanCursor
		if !s.useFastRead() {
			err := s.db.WithContext(ctx).First(&c, "provider = ?", provider).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return model.ScanCursor{Provider: provider}, nil
			}
			return c, err
		}
		row := s.queryRow(ctx, "SELECT historical_turn, provider, scanned_until, last_success, COALESCE(last_error, ''), COALESCE(pending_error, ''), pending_at FROM scan_cursors WHERE provider = ?", provider)
		var scannedUntil, lastSuccess, pendingAt sqlitetime.NullTime
		if err := row.Scan(&c.HistoricalTurn, &c.Provider, &scannedUntil, &lastSuccess, &c.LastError, &c.PendingError, &pendingAt); errors.Is(err, sql.ErrNoRows) {
			c = model.ScanCursor{Provider: provider}
		} else if err != nil {
			return model.ScanCursor{}, err
		} else {
			c.ScannedUntil, c.LastSuccess, c.PendingAt = scannedUntil.Time, lastSuccess.Time, pendingAt.Time
		}
		return c, nil
	})
}

const providerSuccessStatsSQL = `SELECT provider, SUM(paid) paid, SUM(failed) failed FROM (
	SELECT provider, COUNT(*) paid, 0 failed FROM orders WHERE status=? AND provider<>'' GROUP BY provider
	UNION ALL
	SELECT q.provider, 0, COUNT(*) FROM confirmation_tasks q JOIN orders o ON o.id=q.order_id
	WHERE q.state='manual_review' AND q.provider<>'' AND o.status NOT IN (?,?) GROUP BY q.provider
) GROUP BY provider`

func (s *Store) ProviderSuccessStats(ctx context.Context) (map[string]ProviderStat, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cached, gen := cachedSnapshot(s, &s.cache.providerStats)
	if cached != nil {
		return maps.Clone(cached), nil
	}
	rows, err := s.queryRows(ctx, providerSuccessStatsSQL, model.Paid, model.Expired, model.Canceled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]ProviderStat, 4)
	for rows.Next() {
		var prov string
		var stat ProviderStat
		if err := rows.Scan(&prov, &stat.Paid, &stat.Failed); err != nil {
			return nil, err
		}
		out[prov] = stat
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.withCacheWrite(gen, func() { s.cache.providerStats = maps.Clone(out) })
	return out, nil
}

func (s *Store) ListOrders(ctx context.Context, filter OrderFilter) (OrderPage, error) {
	page, size := max(filter.Page, 1), filter.PageSize
	if size <= 0 || size > 200 {
		size = 50
	}
	offset, limit := (page-1)*size, size+1
	q, status := strings.TrimSpace(filter.Query), NormalizeOrderStatus(filter.Status)
	key := OrderFilter{Query: q, Status: status, Page: page, PageSize: size}
	result, err := cachedLookup(ctx, s, s.cache.listOrders, key, 64, func() (OrderPage, error) {
		var clauses []string
		var args []any
		if q != "" {
			clauses = append(clauses, "(trade_no = ? OR out_trade_no = ?)")
			args = append(args, q, q)
		}
		if status != "" {
			clauses = append(clauses, "status = ?")
			args = append(args, status)
		}
		where := strings.Join(clauses, " AND ")
		if !s.useFastRead() {
			var orders []model.Order
			err := s.db.WithContext(ctx).Where(where, args...).Order("id DESC").Offset(offset).Limit(limit).Find(&orders).Error
			if err != nil {
				return OrderPage{}, err
			}
			return OrderPage{Orders: orders[:min(size, len(orders))], HasNext: len(orders) > size}, nil
		}
		if where != "" {
			where = " WHERE " + where
		}
		rows, err := s.queryRows(ctx, "SELECT "+orderSelectCols+" FROM orders o"+where+" ORDER BY id DESC LIMIT ? OFFSET ?", append(args, limit, offset)...)
		if err != nil {
			return OrderPage{}, err
		}
		defer rows.Close()
		orders, hasNext := make([]model.Order, 0, size), false
		var buf orderScanBuf
		dests := buf.dests()
		for rows.Next() {
			if len(orders) == size {
				hasNext = true
				break
			}
			buf = orderScanBuf{}
			if err := rows.Scan(dests...); err != nil {
				return OrderPage{}, err
			}
			orders = append(orders, buf.finish())
		}
		if err := rows.Err(); err != nil {
			return OrderPage{}, err
		}
		return OrderPage{Orders: orders, HasNext: hasNext}, nil
	})
	result.Orders = cloneOrders(result.Orders)
	return result, err
}

func (s *Store) CancellationReviewSummary(ctx context.Context, orderID uint) (CancellationReviewSummary, error) {
	return cachedLookup(ctx, s, s.cache.reviews, orderID, maxCacheEntries, func() (CancellationReviewSummary, error) {
		return scanReviewSummary(s.queryRow(ctx, reviewByIDSQL, orderID))
	})
}

func (s *Store) PendingCallbackCount(ctx context.Context) (int64, error) {
	row := s.queryRow(ctx, pendingCallbacksSQL+"SELECT count(*) FROM classified WHERE waiting")
	var n int64
	return n, row.Scan(&n)
}
