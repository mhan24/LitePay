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

	"gorm.io/gorm"

	"litepay/internal/model"
	"litepay/internal/sqlitetime"
)

// trackedConnPool wraps GORM's ConnPool (including PreparedStmtDB) so every
// transaction commit/rollback and direct Exec advances the Store's write generation.
type trackedConnPool struct {
	gorm.ConnPool
	sqlDB     *sql.DB
	writeGen  *atomic.Uint64
	inWriteTx *atomic.Int64
}

func (p *trackedConnPool) GetDBConn() (*sql.DB, error) { return p.sqlDB, nil }

func (p *trackedConnPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	p.inWriteTx.Add(1)
	res, err := p.ConnPool.ExecContext(ctx, query, args...)
	p.writeGen.Add(1)
	p.inWriteTx.Add(-1)
	return res, err
}

func (p *trackedConnPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	beginner, ok := p.ConnPool.(gorm.ConnPoolBeginner)
	if !ok {
		return nil, gorm.ErrInvalidTransaction
	}
	p.inWriteTx.Add(1)
	tx, err := beginner.BeginTx(ctx, opts)
	if err != nil {
		p.inWriteTx.Add(-1)
		return nil, err
	}
	return &trackedTx{ConnPool: tx, writeGen: p.writeGen, inWriteTx: p.inWriteTx}, nil
}

type trackedTx struct {
	gorm.ConnPool
	writeGen  *atomic.Uint64
	inWriteTx *atomic.Int64
	done      atomic.Bool
}

func (t *trackedTx) finish() {
	if t.done.CompareAndSwap(false, true) {
		t.writeGen.Add(1)
		t.inWriteTx.Add(-1)
	}
}

func (t *trackedTx) end(commit bool) error {
	c, ok := t.ConnPool.(gorm.TxCommitter)
	if !ok {
		t.finish()
		return gorm.ErrInvalidTransaction
	}
	var err error
	if commit {
		err = c.Commit()
	} else {
		err = c.Rollback()
	}
	t.finish()
	return err
}

func (t *trackedTx) Commit() error   { return t.end(true) }
func (t *trackedTx) Rollback() error { return t.end(false) }

// registerWriteHooks ensures single-statement GORM writes executed via PreparedStmtDB
// also advance the write generation.
func (s *Store) registerWriteHooks(db *gorm.DB) {
	before := func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.SQL.Len() > 0 {
			sqlText := strings.TrimSpace(tx.Statement.SQL.String())
			if len(sqlText) >= 6 && strings.EqualFold(sqlText[:6], "SELECT") {
				return
			}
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
	_ = db.Callback().Create().Before("gorm:create").Register("litepay:bc", before)
	_ = db.Callback().Create().After("gorm:create").Register("litepay:ac", after)
	_ = db.Callback().Update().Before("gorm:update").Register("litepay:bu", before)
	_ = db.Callback().Update().After("gorm:update").Register("litepay:au", after)
	_ = db.Callback().Delete().Before("gorm:delete").Register("litepay:bd", before)
	_ = db.Callback().Delete().After("gorm:delete").Register("litepay:ad", after)
	_ = db.Callback().Raw().Before("gorm:raw").Register("litepay:br", before)
	_ = db.Callback().Raw().After("gorm:raw").Register("litepay:ar", after)
}

const maxCacheEntries = 4096

// OrderStatusData holds all database state needed to serve /api/order/status in one read.
type OrderStatusData struct {
	Order    model.Order
	Callback CallbackView
	Review   CancellationReviewSummary
}

type readCache struct {
	mu                 sync.RWMutex
	gen                uint64
	orders             map[string]model.Order
	orderStatus        map[string]OrderStatusData
	cursors            map[string]model.ScanCursor
	callbacks          map[uint]CallbackView
	reviews            map[uint]CancellationReviewSummary
	listOrders         map[OrderFilter]OrderPage
	orderDetails       map[string]*OrderDetailSnapshot
	providerStats      map[string]ProviderStat
	providerStatsValid bool
}

func (c *readCache) init() {
	c.orders = make(map[string]model.Order, 64)
	c.orderStatus = make(map[string]OrderStatusData, 64)
	c.cursors = make(map[string]model.ScanCursor, 8)
	c.callbacks = make(map[uint]CallbackView, 64)
	c.reviews = make(map[uint]CancellationReviewSummary, 64)
	c.listOrders = make(map[OrderFilter]OrderPage, 16)
	c.orderDetails = make(map[string]*OrderDetailSnapshot, 32)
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
	c.providerStats = nil
	c.providerStatsValid = false
}

func (c *readCache) clearAll() {
	c.mu.Lock()
	c.resetLocked(c.gen + 1)
	c.mu.Unlock()
}

func cacheGet[K comparable, V any](s *Store, m map[K]V, key K) (V, uint64, bool, bool) {
	var zero V
	gen, ok := s.canReadCache()
	if !ok {
		return zero, 0, false, false
	}
	s.cache.mu.RLock()
	if s.cache.gen == gen {
		if v, hit := m[key]; hit {
			s.cache.mu.RUnlock()
			return v, gen, true, true
		}
	}
	s.cache.mu.RUnlock()
	return zero, gen, true, false
}

func cachePut[K comparable, V any](s *Store, gen uint64, cacheable bool, m map[K]V, maxSize int, key K, val V) {
	if !cacheable || !s.canCommitCache(gen) {
		return
	}
	s.cache.mu.Lock()
	if s.cache.gen != gen {
		s.cache.resetLocked(gen)
	}
	if len(m) < maxSize {
		m[key] = val
	}
	s.cache.mu.Unlock()
}

func (s *Store) useFastRead() bool {
	return s.roDB != nil && (!s.queryFns.IsValid() || s.queryFns.Len() == s.baseQueryFns)
}

func (s *Store) canReadCache() (uint64, bool) {
	if !s.useFastRead() || s.closed.Load() || s.inWriteTx.Load() != 0 {
		return 0, false
	}
	return s.writeGen.Load(), true
}

func (s *Store) canCommitCache(gen uint64) bool {
	return !s.closed.Load() && s.inWriteTx.Load() == 0 && s.writeGen.Load() == gen
}

type readStmts struct {
	mu                 sync.Mutex
	byTradeNo          *sql.Stmt
	orderCallback      *sql.Stmt
	cursor             *sql.Stmt
	providerStats      *sql.Stmt
	listAll            *sql.Stmt
	listByStatus       *sql.Stmt
	listByQuery        *sql.Stmt
	listByQueryStatus  *sql.Stmt
	pendingCallbacks   *sql.Stmt
	orderStatusFast    *sql.Stmt
	dashboardCallbacks *sql.Stmt
	reviewSummaryByID  *sql.Stmt
}

func (rs *readStmts) closeAll() {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	for _, p := range []**sql.Stmt{
		&rs.byTradeNo, &rs.orderCallback, &rs.cursor, &rs.providerStats,
		&rs.listAll, &rs.listByStatus, &rs.listByQuery, &rs.listByQueryStatus,
		&rs.pendingCallbacks, &rs.orderStatusFast, &rs.dashboardCallbacks, &rs.reviewSummaryByID,
	} {
		if *p != nil {
			_ = (*p).Close()
			*p = nil
		}
	}
}

func (s *Store) prepareReadStmt(slot **sql.Stmt, query string) (*sql.Stmt, error) {
	s.stmts.mu.Lock()
	defer s.stmts.mu.Unlock()
	if *slot != nil {
		return *slot, nil
	}
	stmt, err := s.roDB.Prepare(query)
	if err != nil {
		return nil, err
	}
	*slot = stmt
	return stmt, nil
}

const orderSelectCols = `id,trade_no,out_trade_no,name,origin_units,rate_usd,rate_at,pay_units,precision,provider,currency,receiver,currency_limit,reselect,merchant_reselect,status,selected_at,expires_at,paid_at,notify_url,return_url,created_at,updated_at,selection_changes,last_selection_at,next_expiry_check_at,signing_key_id`
const orderSelectColsO = `o.id,o.trade_no,o.out_trade_no,o.name,o.origin_units,o.rate_usd,o.rate_at,o.pay_units,o.precision,o.provider,o.currency,o.receiver,o.currency_limit,o.reselect,o.merchant_reselect,o.status,o.selected_at,o.expires_at,o.paid_at,o.notify_url,o.return_url,o.created_at,o.updated_at,o.selection_changes,o.last_selection_at,o.next_expiry_check_at,o.signing_key_id`

type orderScanBuf struct {
	o                                                                              model.Order
	name, rateUSD, provider, currency, receiver, currencyLimit, notifyURL, retURL  sql.NullString
	merchReselect                                                                  sql.NullBool
	rateAt, selectedAt, expiresAt, paidAt, createdAt, updatedAt, lastSel, nextExp  sqlitetime.NullTime
}

func (b *orderScanBuf) dests() []any {
	return []any{
		&b.o.ID, &b.o.TradeNo, &b.o.OutTradeNo, &b.name, &b.o.OriginUnits,
		&b.rateUSD, &b.rateAt, &b.o.PayUnits, &b.o.Precision,
		&b.provider, &b.currency, &b.receiver, &b.currencyLimit,
		&b.o.Reselect, &b.merchReselect, &b.o.Status,
		&b.selectedAt, &b.expiresAt, &b.paidAt,
		&b.notifyURL, &b.retURL, &b.createdAt, &b.updatedAt,
		&b.o.SelectionChanges, &b.lastSel, &b.nextExp, &b.o.SigningKeyID,
	}
}

func (b *orderScanBuf) finish() model.Order {
	b.o.Name, b.o.RateUSD, b.o.Provider, b.o.Currency = b.name.String, b.rateUSD.String, b.provider.String, b.currency.String
	b.o.Receiver, b.o.CurrencyLimit, b.o.NotifyURL, b.o.ReturnURL = b.receiver.String, b.currencyLimit.String, b.notifyURL.String, b.retURL.String
	b.o.RateAt, b.o.SelectedAt, b.o.PaidAt, b.o.LastSelectionAt = b.rateAt.Ptr(), b.selectedAt.Ptr(), b.paidAt.Ptr(), b.lastSel.Ptr()
	b.o.ExpiresAt, b.o.CreatedAt, b.o.UpdatedAt, b.o.NextExpiryCheckAt = b.expiresAt.Time, b.createdAt.Time, b.updatedAt.Time, b.nextExp.Time
	if b.merchReselect.Valid {
		v := b.merchReselect.Bool
		b.o.MerchantReselect = &v
	}
	return b.o
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneOrder(o model.Order) *model.Order {
	o.MerchantReselect = clonePtr(o.MerchantReselect)
	o.RateAt = clonePtr(o.RateAt)
	o.SelectedAt = clonePtr(o.SelectedAt)
	o.PaidAt = clonePtr(o.PaidAt)
	o.LastSelectionAt = clonePtr(o.LastSelectionAt)
	return &o
}

func cloneOrderDetail(src *OrderDetailSnapshot) *OrderDetailSnapshot {
	cp := *src
	cp.Order = cloneOrder(*src.Order)
	cp.Transactions = slices.Clone(src.Transactions)
	cp.Callbacks = slices.Clone(src.Callbacks)
	cp.Logs = slices.Clone(src.Logs)
	cp.Recoveries = slices.Clone(src.Recoveries)
	cp.Confirmations = slices.Clone(src.Confirmations)
	cp.PaymentAttempts = slices.Clone(src.PaymentAttempts)
	cp.PaymentRecoveries = slices.Clone(src.PaymentRecoveries)
	cp.HistoricalScans = slices.Clone(src.HistoricalScans)
	cp.CancellationReviews = slices.Clone(src.CancellationReviews)
	cp.CancellationReviewAudits = slices.Clone(src.CancellationReviewAudits)
	return &cp
}

func (s *Store) GetByTradeNo(ctx context.Context, no string) (*model.Order, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.useFastRead() {
		var o model.Order
		return &o, s.db.WithContext(ctx).Where("trade_no = ?", no).First(&o).Error
	}
	if cached, gen, cacheable, hit := cacheGet(s, s.cache.orders, no); hit {
		return cloneOrder(cached), nil
	} else {
		stmt, err := s.prepareReadStmt(&s.stmts.byTradeNo, "SELECT "+orderSelectCols+" FROM orders WHERE trade_no = ? LIMIT 1")
		if err != nil {
			return nil, err
		}
		var b orderScanBuf
		if err := stmt.QueryRowContext(ctx, no).Scan(b.dests()...); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return &model.Order{}, gorm.ErrRecordNotFound
			}
			return &model.Order{}, err
		}
		o := b.finish()
		cachePut(s, gen, cacheable, s.cache.orders, maxCacheEntries, no, o)
		return cloneOrder(o), nil
	}
}

// OrderStatusSnapshot fetches order, callback state, and cancellation review summary in one read.
func (s *Store) OrderStatusSnapshot(ctx context.Context, tradeNo string) (OrderStatusData, error) {
	if err := ctx.Err(); err != nil {
		return OrderStatusData{}, err
	}
	if !s.useFastRead() {
		o, err := s.GetByTradeNo(ctx, tradeNo)
		if err != nil {
			return OrderStatusData{}, err
		}
		cb, err := s.OrderCallbackState(ctx, o.ID)
		if err != nil {
			return OrderStatusData{}, err
		}
		review, err := s.CancellationReviewSummary(ctx, o.ID)
		return OrderStatusData{Order: *o, Callback: cb, Review: review}, err
	}
	if cached, gen, cacheable, hit := cacheGet(s, s.cache.orderStatus, tradeNo); hit {
		return cached, nil
	} else {
		const query = `SELECT ` + orderSelectColsO + `,
			COALESCE(c.state, ''), c.delivered_at, COALESCE(g.generation, ''),
			EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id = o.id)
		FROM orders o
		LEFT JOIN callbacks c ON c.order_id = o.id
		LEFT JOIN gateway_recoveries g ON g.id = 1
		WHERE o.trade_no = ? LIMIT 1`
		stmt, err := s.prepareReadStmt(&s.stmts.orderStatusFast, query)
		if err != nil {
			return OrderStatusData{}, err
		}
		var b orderScanBuf
		var cbState sql.NullString
		var cbDelivered sqlitetime.NullTime
		var generation string
		var hasReview bool
		if err := stmt.QueryRowContext(ctx, tradeNo).Scan(append(b.dests(), &cbState, &cbDelivered, &generation, &hasReview)...); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return OrderStatusData{}, gorm.ErrRecordNotFound
			}
			return OrderStatusData{}, err
		}
		snap := OrderStatusData{
			Order:    b.finish(),
			Callback: CallbackView{State: cbState.String},
			Review:   CancellationReviewSummary{Generation: generation},
		}
		if cbDelivered.Valid {
			t := sqlitetime.Time{Time: cbDelivered.Time}
			snap.Callback.DeliveredAt = &t
		}
		if hasReview || snap.Order.Status == model.Canceled {
			if snap.Review, err = s.CancellationReviewSummary(ctx, snap.Order.ID); err != nil {
				return OrderStatusData{}, err
			}
		} else if generation == "" {
			return OrderStatusData{}, gorm.ErrRecordNotFound
		}
		cachePut(s, gen, cacheable, s.cache.orderStatus, maxCacheEntries, tradeNo, snap)
		return snap, nil
	}
}

func (s *Store) OrderCallbackState(ctx context.Context, orderID uint) (CallbackView, error) {
	if err := ctx.Err(); err != nil {
		return CallbackView{}, err
	}
	if !s.useFastRead() {
		var cb CallbackView
		return cb, s.db.WithContext(ctx).Model(&model.Callback{}).Select("state, delivered_at").Where("order_id = ?", orderID).Find(&cb).Error
	}
	if cached, gen, cacheable, hit := cacheGet(s, s.cache.callbacks, orderID); hit {
		return cached, nil
	} else {
		stmt, err := s.prepareReadStmt(&s.stmts.orderCallback, "SELECT COALESCE(state, ''), delivered_at FROM callbacks WHERE order_id = ? LIMIT 1")
		if err != nil {
			return CallbackView{}, err
		}
		var cb CallbackView
		var deliv sqlitetime.NullTime
		if err := stmt.QueryRowContext(ctx, orderID).Scan(&cb.State, &deliv); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return CallbackView{}, err
		}
		if deliv.Valid {
			t := sqlitetime.Time{Time: deliv.Time}
			cb.DeliveredAt = &t
		}
		cachePut(s, gen, cacheable, s.cache.callbacks, maxCacheEntries, orderID, cb)
		return cb, nil
	}
}

func (s *Store) Cursor(ctx context.Context, provider string) (model.ScanCursor, error) {
	if err := ctx.Err(); err != nil {
		return model.ScanCursor{}, err
	}
	if !s.useFastRead() {
		var c model.ScanCursor
		if err := s.db.WithContext(ctx).First(&c, "provider = ?", provider).Error; errors.Is(err, gorm.ErrRecordNotFound) {
			return model.ScanCursor{Provider: provider}, nil
		} else {
			return c, err
		}
	}
	if cached, gen, cacheable, hit := cacheGet(s, s.cache.cursors, provider); hit {
		return cached, nil
	} else {
		stmt, err := s.prepareReadStmt(&s.stmts.cursor, "SELECT historical_turn, provider, scanned_until, last_success, COALESCE(last_error, ''), COALESCE(pending_error, ''), pending_at FROM scan_cursors WHERE provider = ? LIMIT 1")
		if err != nil {
			return model.ScanCursor{}, err
		}
		var c model.ScanCursor
		var scannedUntil, lastSuccess, pendingAt sqlitetime.NullTime
		err = stmt.QueryRowContext(ctx, provider).Scan(&c.HistoricalTurn, &c.Provider, &scannedUntil, &lastSuccess, &c.LastError, &c.PendingError, &pendingAt)
		if errors.Is(err, sql.ErrNoRows) {
			c = model.ScanCursor{Provider: provider}
		} else if err != nil {
			return model.ScanCursor{}, err
		} else {
			c.ScannedUntil, c.LastSuccess, c.PendingAt = scannedUntil.Time, lastSuccess.Time, pendingAt.Time
		}
		cachePut(s, gen, cacheable, s.cache.cursors, 16, provider, c)
		return c, nil
	}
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
	if !s.useFastRead() {
		var rows []struct {
			Provider string
			ProviderStat
		}
		if err := s.db.WithContext(ctx).Raw(providerSuccessStatsSQL, model.Paid, model.Expired, model.Canceled).Scan(&rows).Error; err != nil {
			return nil, err
		}
		out := make(map[string]ProviderStat, len(rows))
		for _, row := range rows {
			out[row.Provider] = row.ProviderStat
		}
		return out, nil
	}
	gen, cacheable := s.canReadCache()
	if cacheable {
		s.cache.mu.RLock()
		if s.cache.gen == gen && s.cache.providerStatsValid {
			out := maps.Clone(s.cache.providerStats)
			s.cache.mu.RUnlock()
			return out, nil
		}
		s.cache.mu.RUnlock()
	}
	stmt, err := s.prepareReadStmt(&s.stmts.providerStats, providerSuccessStatsSQL)
	if err != nil {
		return nil, err
	}
	rows, err := stmt.QueryContext(ctx, model.Paid, model.Expired, model.Canceled)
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
	if cacheable && s.canCommitCache(gen) {
		s.cache.mu.Lock()
		if s.cache.gen != gen {
			s.cache.resetLocked(gen)
		}
		s.cache.providerStats = maps.Clone(out)
		s.cache.providerStatsValid = true
		s.cache.mu.Unlock()
	}
	return out, nil
}

func (s *Store) ListOrders(ctx context.Context, filter OrderFilter) (OrderPage, error) {
	page := max(filter.Page, 1)
	size := filter.PageSize
	if size <= 0 || size > 200 {
		size = 50
	}
	offset, limit := (page-1)*size, size+1
	q, status := strings.TrimSpace(filter.Query), NormalizeOrderStatus(filter.Status)
	if !s.useFastRead() {
		db := s.db.WithContext(ctx).Order("id DESC")
		if q != "" {
			db = db.Where("trade_no = ? OR out_trade_no = ?", q, q)
		}
		if status != "" {
			db = db.Where("status = ?", status)
		}
		var rows []model.Order
		if err := db.Offset(offset).Limit(limit).Find(&rows).Error; err != nil {
			return OrderPage{}, err
		}
		hasNext := len(rows) > size
		if hasNext {
			rows = rows[:size]
		}
		return OrderPage{Orders: rows, HasNext: hasNext}, nil
	}
	key := OrderFilter{Query: q, Status: status, Page: page, PageSize: size}
	if cached, gen, cacheable, hit := cacheGet(s, s.cache.listOrders, key); hit {
		return OrderPage{Orders: slices.Clone(cached.Orders), HasNext: cached.HasNext}, nil
	} else {
		var stmt *sql.Stmt
		var args []any
		var err error
		switch {
		case q == "" && status == "":
			stmt, err = s.prepareReadStmt(&s.stmts.listAll, "SELECT "+orderSelectCols+" FROM orders ORDER BY id DESC LIMIT ? OFFSET ?")
			args = []any{limit, offset}
		case q == "":
			stmt, err = s.prepareReadStmt(&s.stmts.listByStatus, "SELECT "+orderSelectCols+" FROM orders WHERE status = ? ORDER BY id DESC LIMIT ? OFFSET ?")
			args = []any{status, limit, offset}
		case status == "":
			stmt, err = s.prepareReadStmt(&s.stmts.listByQuery, "SELECT "+orderSelectCols+" FROM orders WHERE trade_no = ? OR out_trade_no = ? ORDER BY id DESC LIMIT ? OFFSET ?")
			args = []any{q, q, limit, offset}
		default:
			stmt, err = s.prepareReadStmt(&s.stmts.listByQueryStatus, "SELECT "+orderSelectCols+" FROM orders WHERE (trade_no = ? OR out_trade_no = ?) AND status = ? ORDER BY id DESC LIMIT ? OFFSET ?")
			args = []any{q, q, status, limit, offset}
		}
		if err != nil {
			return OrderPage{}, err
		}
		rows, err := stmt.QueryContext(ctx, args...)
		if err != nil {
			return OrderPage{}, err
		}
		defer rows.Close()
		orders := make([]model.Order, 0, size)
		hasNext := false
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
		cachePut(s, gen, cacheable, s.cache.listOrders, 64, key, OrderPage{Orders: slices.Clone(orders), HasNext: hasNext})
		return OrderPage{Orders: orders, HasNext: hasNext}, nil
	}
}

func (s *Store) CancellationReviewSummary(ctx context.Context, orderID uint) (CancellationReviewSummary, error) {
	if err := ctx.Err(); err != nil {
		return CancellationReviewSummary{}, err
	}
	if !s.useFastRead() {
		return cancellationReviewSummary(s.db.WithContext(ctx), "o.id=?", orderID)
	}
	if cached, gen, cacheable, hit := cacheGet(s, s.cache.reviews, orderID); hit {
		return cached, nil
	} else {
		const query = `SELECT g.generation, COALESCE(rev.total, 0), COALESCE(rev.pending, 0), COALESCE(rev.stale, 0),
			(SELECT count(*) FROM transactions t JOIN payment_attempts p ON p.id=t.attempt_id WHERE p.order_id=o.id AND ` + uncoveredCancellationReceiptSQL + `)
		FROM orders o CROSS JOIN gateway_recoveries g
		LEFT JOIN (
			SELECT r.order_id, COUNT(*) total,
				SUM(CASE WHEN r.state IS NOT 'refund_recorded' THEN 1 ELSE 0 END) pending,
				SUM(CASE WHEN r.state='refund_recorded' AND NOT (` + currentCancellationReviewSQL + `) THEN 1 ELSE 0 END) stale
			FROM cancellation_reviews r CROSS JOIN gateway_recoveries g WHERE g.id=1 GROUP BY r.order_id
		) rev ON rev.order_id=o.id WHERE g.id=1 AND o.id=?`
		stmt, err := s.prepareReadStmt(&s.stmts.reviewSummaryByID, query)
		if err != nil {
			return CancellationReviewSummary{}, err
		}
		var res CancellationReviewSummary
		if err := stmt.QueryRowContext(ctx, orderID).Scan(&res.Generation, &res.Total, &res.Pending, &res.Stale, &res.Uncovered); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return CancellationReviewSummary{}, gorm.ErrRecordNotFound
			}
			return CancellationReviewSummary{}, err
		}
		cachePut(s, gen, cacheable, s.cache.reviews, maxCacheEntries, orderID, res)
		return res, nil
	}
}

func (s *Store) PendingCallbackCount(ctx context.Context) (int64, error) {
	if !s.useFastRead() {
		var n int64
		return n, s.db.WithContext(ctx).Model(&model.Callback{}).Where("delivered_at IS NULL AND state <> ?", "canceled_refunded").Count(&n).Error
	}
	stmt, err := s.prepareReadStmt(&s.stmts.pendingCallbacks, "SELECT COUNT(*) FROM callbacks WHERE delivered_at IS NULL AND state <> ?")
	if err != nil {
		return 0, err
	}
	var n int64
	return n, stmt.QueryRowContext(ctx, "canceled_refunded").Scan(&n)
}
