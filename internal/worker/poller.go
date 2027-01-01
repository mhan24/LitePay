package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"litepay/internal/binance"
	"litepay/internal/config"
	"litepay/internal/exchange"
	"litepay/internal/model"
	"litepay/internal/provider"
	"litepay/internal/settings"
	"litepay/internal/store"
)

type source interface {
	AccountUID(context.Context) (string, error)
	History(context.Context, time.Time, time.Time) ([]model.Transaction, error)
}
type connection struct {
	config config.Config
	source source
	uid    string
}

type scanWindow struct {
	cursor, from, to time.Time
	receiver         string
}

type providerScan struct {
	sync.Mutex
	retry                         *scanWindow
	pendingReceiver, pendingAfter string
}

// Each provider serializes its own clients, request budgets and account verification.
type Poller struct {
	cfg           *settings.Manager
	st            *store.Store
	mu            sync.Mutex
	scans         map[string]*providerScan
	clients       map[string]*connection
	scannedScope  map[string]*config.Config
	onAlert       func(key, text string)
	onOrderUpdate func(string)
	// testTransports 仅由端到端测试置位：创建的交易所客户端访问本地模拟服务。
	testTransports bool
}

func (p *Poller) SetAlertHook(fn func(key, text string)) {
	p.mu.Lock()
	p.onAlert = fn
	p.mu.Unlock()
}

func (p *Poller) SetOrderUpdateHook(fn func(string)) {
	p.mu.Lock()
	p.onOrderUpdate = fn
	p.mu.Unlock()
}

func NewPoller(cfg *settings.Manager, st *store.Store) *Poller {
	scans := make(map[string]*providerScan, len(config.DefaultProviderOrder))
	for _, k := range config.DefaultProviderOrder {
		scans[k] = &providerScan{}
	}
	return &Poller{cfg: cfg, st: st, clients: map[string]*connection{}, scannedScope: map[string]*config.Config{}, scans: scans}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	select {
	case <-ctx.Done():
		timer.Stop()
		return false
	case <-timer.C:
		return true
	}
}

func saveContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), 2*time.Second)
}

func (p *Poller) recoveryReady(ctx context.Context, cfg *config.Config) (bool, error) {
	if !cfg.Server.CancelSyncRequired {
		return true, nil
	}
	return p.st.RecoveryReady(ctx)
}

func (p *Poller) processRows(ctx context.Context, rows []model.Transaction) error {
	markAmbiguous(rows)
	matches, err := p.st.ProcessScanMatches(ctx, rows)
	if len(matches) == 0 {
		return err
	}
	p.mu.Lock()
	publish := p.onOrderUpdate
	p.mu.Unlock()
	if publish != nil {
		for _, trade := range matches {
			publish(trade)
		}
	}
	return err
}

// UseTestTransports 只用于端到端测试：调度器创建的交易所客户端只访问本地模拟服务，
// 已缓存的连接一并作废。生产代码不得调用。
func (p *Poller) UseTestTransports() {
	p.mu.Lock()
	p.testTransports = true
	p.clients = map[string]*connection{}
	clear(p.scannedScope)
	p.mu.Unlock()
}

func (p *Poller) client(ctx context.Context, cfg *config.Config, key string) (source, error) {
	if !cfg.ProviderEnabled(key) {
		return nil, errors.New("付款平台不可用")
	}

	p.mu.Lock()
	cached := p.clients[key]
	if cached == nil || !provider.SameClientConfig(key, cached.config, *cfg) {
		cli, err := provider.NewClient(cfg, key)
		if err != nil {
			p.mu.Unlock()
			return nil, errors.New("付款平台不可用")
		}
		cached = &connection{config: *cfg, source: cli}
		if p.testTransports {
			if u, ok := cli.(interface{ UseTestTransport() }); ok {
				u.UseTestTransport()
			}
		}
		p.clients[key] = cached
	}
	uid := cached.uid
	src := cached.source
	p.mu.Unlock()
	if uid == "" {
		uid, err := src.AccountUID(ctx)
		if err != nil {
			return nil, err
		}
		want := cfg.ProviderUID(key)
		if uid != want {
			return nil, errors.New("API 账户与收款 UID 不一致")
		}
		p.mu.Lock()
		cached.uid = uid
		p.mu.Unlock()
	}
	return src, nil
}

// duplicate external references are evidence of ambiguity, not separate payable orders.
func markAmbiguous(rows []model.Transaction) {
	refs := make(map[string]int, len(rows))
	for i := range rows {
		if ref := rows[i].Reference; ref != "" {
			refs[ref]++
		}
	}
	for i := range rows {
		if refs[rows[i].Reference] > 1 {
			rows[i].State = model.Ambiguous
			rows[i].Reason = "duplicate_reference"
		}
	}
}
func (p *Poller) Scan(parent context.Context, provider string) error {
	lock := p.scans[provider]
	if lock == nil {
		return nil
	}
	lock.Lock()
	defer lock.Unlock()
	cfg := p.cfg.Get()
	if !cfg.ProviderEnabled(provider) {
		return nil
	}
	ctx, err := p.st.ScanContext(parent, cfg.Server.CancelSyncRequired)
	if errors.Is(err, store.ErrScanPaused) {
		return p.scanHistoryQueue(parent, cfg, provider, true)
	} else if err != nil {
		return err
	}
	historyParent := ctx
	defer func() {
		if historyParent.Err() != nil {
			return
		}
		latest := p.cfg.Get()
		if !latest.ProviderEnabled(provider) {
			return
		}
		if ready, err := p.recoveryReady(historyParent, latest); err != nil {
			if historyParent.Err() == nil {
				slog.Warn("恢复期间无法复查历史补扫门禁", "provider", provider, "error", err)
			}
			return
		} else if !ready {
			// The cancellation queue has its own order-level restrictions.
			// It must not inherit a retired ordinary scan's generation.
			if err := p.scanHistoryQueue(parent, latest, provider, true); err != nil && historyParent.Err() == nil {
				slog.Warn("恢复期间取消订单历史补查未完成", "provider", provider, "error", err)
			}
			return
		}
		if err := p.scanHistorical(historyParent, latest, provider); err != nil && historyParent.Err() == nil {
			slog.Warn("管理员历史补扫未完成", "provider", provider, "error", err)
		}
	}()
	// Active orders and durable confirmation tasks scan frequently; idle accounts still reconcile.
	if due, err := p.st.ScanDueForReceiver(ctx, provider, cfg.ProviderUID(provider)); err != nil {
		return err
	} else if !due {
		if ready, err := p.ProviderReady(ctx, cfg, provider); err != nil || ready {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	cli, coveredFrom, end, err := p.scanCurrent(ctx, cfg, provider)
	// 未确认到账按各自原始创建时间单独补查：它只补充事实、不推进游标，因此旧记录既不会
	// 把正常增量扫描拖回旧窗口，也不会被增量游标越过之后彻底丢失。
	var pendingErr error
	if err == nil {
		// Leave enough time to retry a single receipt even after a long
		// incremental scan. Shutdown still cancels both reads.
		deadline, _ := ctx.Deadline()
		pendingCtx, stop := context.WithTimeout(historyParent, max(time.Until(deadline), 12*time.Second))
		defer stop()
		pendingErr = p.recheckPending(pendingCtx, cfg, provider, cli, coveredFrom, end)
	}
	if parentErr := historyParent.Err(); parentErr != nil && err != nil {
		return parentErr
	}
	if errors.Is(err, store.ErrScanPaused) || errors.Is(pendingErr, store.ErrScanPaused) {
		return nil
	}
	// Use the parent deadline-independent write to retain a safe diagnostic even after API timeout.
	saveCtx, saveCancel := saveContext(ctx)
	defer saveCancel()
	if e := p.st.ScanResult(saveCtx, provider, end, err); e != nil {
		if errors.Is(e, store.ErrScanPaused) {
			return nil
		}
		return e
	}
	if err != nil {
		return err
	}
	p.recordScanScope(cfg, provider)
	if parentErr := historyParent.Err(); parentErr != nil && pendingErr != nil {
		return parentErr
	}
	// 补查结果单独记录，不影响扫描游标与订单过期判断。
	if e := p.st.PendingResult(saveCtx, provider, pendingErr); e != nil {
		return e
	}
	return pendingErr
}

// Route an account or incremental-scan panic through ScanResult so readiness reflects the failed scan.
func (p *Poller) scanCurrent(ctx context.Context, cfg *config.Config, provider string) (cli source, from, end time.Time, err error) {
	defer recoverScanPanic(provider, &err)
	end = time.Now()
	cli, err = p.client(ctx, cfg, provider)
	if err == nil {
		from, end, err = p.scanIncremental(ctx, cfg, provider, cli, end)
	}
	return
}

// scanIncremental 正常增量扫描：从游标继续读到当前时刻，返回本次真正覆盖到的时间区间。
// 只有完整成功的查询才推进游标；不完整响应返回错误，游标保持原位。
// Binance Pay 历史无游标、按时间窗口二分拆分且有请求预算：窗口过密时一次 History 会耗尽
// 预算返回 incomplete。这里减半窗口重试，成功后游标只推进到本次真正读完的位置；被跳过的
// 后半段留在游标之后，下一轮从该位置继续扫，不丢记录。
func (p *Poller) scanIncremental(ctx context.Context, cfg *config.Config, provider string, cli source, end time.Time) (time.Time, time.Time, error) {
	ctx, err := p.st.ScanContext(ctx, cfg.Server.CancelSyncRequired)
	if err != nil {
		return time.Time{}, end, err
	}
	start, end, scannedUntil, err := p.scanBounds(ctx, cfg, provider, end)
	if err != nil {
		return start, end, err
	}
	origEnd := end
	// A throttled source can exhaust the scan deadline while bisecting.
	// Resume the narrower query only while its underlying cursor is unchanged.
	// On a first scan an older newly discovered order still takes precedence.
	state := p.scans[provider]
	receiver := cfg.ProviderUID(provider)
	if retry := state.retry; retry != nil {
		if retry.receiver == receiver && retry.cursor.Equal(scannedUntil) && !retry.to.After(end) && (!scannedUntil.IsZero() || !retry.from.After(start)) {
			start, end = retry.from, retry.to
		} else {
			state.retry = nil
		}
	}
	for {
		if err := p.st.CheckScan(ctx); err != nil {
			return start, end, err
		}
		queryCtx := ctx
		if provider == config.ProviderBinance {
			// Leave room for retries at Binance's two-second request interval.
			queryCtx = binance.WithRequestBudget(ctx, 4)
		}
		rows, err := cli.History(queryCtx, start, end)
		if err == nil {
			if provider == config.ProviderBybit && !scannedUntil.IsZero() && start.After(scannedUntil) {
				// A rounded receipt may have appeared later in the same
				// second, after the previous cursor was recorded.
				boundary := scannedUntil.Truncate(time.Second)
				if err := p.st.CheckScan(ctx); err != nil {
					return start, end, err
				}
				first, err := cli.History(queryCtx, boundary, boundary)
				if err != nil {
					return start, end, err
				}
				rows, err = mergeRoundedHistory(first, rows, scannedUntil, end)
				if err != nil {
					return start, end, err
				}
			}
			err = p.processRows(ctx, rows)
			if err == nil {
				state.retry = nil
			}
			return start, end, err
		}
		timedOut := errors.Is(err, context.DeadlineExceeded)
		if !scanOverflow(err) && !timedOut {
			return start, end, err
		}
		// History endpoints include both Unix-millisecond bounds. Split on that
		// grid so a dense second can advance one complete millisecond at a time.
		span := end.UnixMilli() - start.UnixMilli()
		nextEnd := start.Add(time.Duration(span/2) * time.Millisecond)
		overlap := scannedUntil.Add(-2 * time.Second)
		if !scannedUntil.IsZero() && origEnd.UnixMilli() > scannedUntil.UnixMilli() &&
			start.UnixMilli() <= scannedUntil.UnixMilli() && (nextEnd.UnixMilli() <= scannedUntil.UnixMilli() || !start.Before(overlap)) {
			// Keep a short overlap for delayed indexing if it fits. Only
			// drop the covered prefix when even that interval is too dense.
			if start.Before(overlap) {
				start, end = overlap, origEnd
			} else {
				start = scannedUntil.Truncate(time.Millisecond).Add(time.Millisecond)
				if end.Before(start) {
					end = origEnd
				}
			}
		} else if span == 0 {
			return start, end, err
		} else {
			end = nextEnd
		}
		state.retry = &scanWindow{cursor: scannedUntil, from: start, to: end, receiver: receiver}
		if timedOut {
			return start, end, err
		}
		if err := ctx.Err(); err != nil {
			return start, end, err
		}
	}
}

// scanOverflow 判断是否是“本次窗口数据太密、受请求预算限制”可重试的失败，而不是网络或账户错误。
func scanOverflow(err error) bool {
	var apiErr *binance.APIError
	return errors.Is(err, exchange.ErrHistoryLimit) ||
		(errors.As(err, &apiErr) && (apiErr.Kind == binance.ErrorIncomplete || apiErr.Kind == binance.ErrorBudget))
}

// pendingRecheckLimit 限制单轮补查的不同到账时刻数，同一时刻的流水由同一次历史查询返回。
const pendingRecheckLimit = 10

// recheckPending 按原始创建时间重读仍处于补查期内的未确认到账。交易所历史按创建时间
// 分页、状态变化不会移动记录，增量游标越过之后就再也读不到，所以这里按记录自身的时间
// 查询历史窗口，不推进增量游标。每轮轮转最多 pendingRecheckLimit 个不同的到账时刻；
// 已被本轮增量扫描或成功补查覆盖的时刻可以复用查询结果。
func (p *Poller) recheckPending(ctx context.Context, cfg *config.Config, provider string, cli source, from, to time.Time) error {
	ctx, err := p.st.ScanContext(ctx, cfg.Server.CancelSyncRequired)
	if err != nil {
		return err
	}
	receiver := cfg.ProviderUID(provider)
	state := p.scans[provider]
	after := ""
	if state.pendingReceiver == receiver {
		after = state.pendingAfter
	}
	times, err := p.st.PendingTimesForReceiver(ctx, provider, receiver, after, pendingRecheckLimit)
	if err == nil && len(times) == 0 && after != "" {
		after = ""
		times, err = p.st.PendingTimesForReceiver(ctx, provider, receiver, after, pendingRecheckLimit)
	}
	if err != nil {
		return err
	}
	defer func() { state.pendingReceiver, state.pendingAfter = receiver, after }()
	lookback := time.Duration(cfg.ProviderLookback(provider)) * time.Minute
	var firstErr error
	var coveredFrom, coveredThrough time.Time
	for _, pending := range times {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		at := pending.Time
		if (!at.Before(coveredFrom) && !at.After(coveredThrough)) || (!at.Before(from) && !at.After(to)) {
			after = pending.Key
			continue
		}
		if err := p.st.CheckScan(ctx); err != nil {
			return err
		}
		windowStart, windowEnd, itemErr := p.recheckWindow(ctx, provider, cli, at, lookback)
		if errors.Is(itemErr, store.ErrScanPaused) {
			return itemErr
		}
		// Retry a canceled window, but rotate past one that consumed the deadline.
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				after = pending.Key
			}
			return err
		}
		after = pending.Key
		if itemErr == nil {
			coveredFrom, coveredThrough = windowStart, windowEnd
		} else if firstErr == nil {
			firstErr = itemErr
		}
	}
	return firstErr
}

func (p *Poller) recheckWindow(ctx context.Context, provider string, cli source, at time.Time, lookback time.Duration) (start, end time.Time, err error) {
	defer recoverScanPanic(provider, &err)
	start, end = at.Add(-lookback), at.Add(lookback)
	wide, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := cli.History(wide, start, end)
	if (scanOverflow(err) || errors.Is(err, context.DeadlineExceeded)) && ctx.Err() == nil {
		// Re-read just the receipt's timestamp bucket when the surrounding history is too dense.
		precision := time.Millisecond
		if provider == config.ProviderBybit && at.Nanosecond() == 0 {
			precision = time.Second
		}
		start = at.Truncate(precision)
		end = start.Add(precision - time.Nanosecond)
		if err := p.st.CheckScan(ctx); err != nil {
			return start, end, err
		}
		rows, err = cli.History(ctx, start, end)
	}
	if err != nil {
		return start, end, err
	}
	if err := ctx.Err(); err != nil {
		return start, end, err
	}
	return start, end, p.processRows(ctx, rows)
}

// Run 每秒推进付款窗口，并按各平台的查询间隔调度扫描。是否需要请求交易所由 Scan
// 自身判断，这里不再重复粗略的“有没有订单”判断。
func (p *Poller) Run(ctx context.Context) {
	var workers sync.WaitGroup
	for _, provider := range config.DefaultProviderOrder {
		workers.Go(func() {
			for ctx.Err() == nil {
				if err := p.scanOnceSafe(ctx, provider); err != nil && ctx.Err() == nil {
					slog.Warn("收款扫描未完成", "provider", provider, "error", err)
					p.mu.Lock()
					fn := p.onAlert
					p.mu.Unlock()
					if fn != nil && p.cfg.Get().ProviderEnabled(provider) {
						fn("poll_err_"+provider, fmt.Sprintf("LitePay 通道扫描异常 (%s): %v", provider, err))
					}
				}
				if !sleepCtx(ctx, time.Duration(max(p.cfg.Get().ProviderInterval(provider), 1))*time.Second) {
					return
				}
			}
		})
	}
	defer workers.Wait()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.expireOnceSafe(ctx); err != nil && ctx.Err() == nil {
				slog.Error("订单过期状态写入失败", "error", err)
			}
		}
	}
}

func (p *Poller) scanOnceSafe(ctx context.Context, provider string) (err error) {
	defer recoverScanPanic(provider, &err)
	return p.Scan(ctx, provider)
}

func recoverScanPanic(provider string, err *error) {
	if r := recover(); r != nil {
		slog.Error("收款扫描发生异常", "provider", provider, "panic_type", fmt.Sprintf("%T", r), "stack", string(debug.Stack()))
		*err = errors.New("收款扫描发生内部异常")
	}
}

func (p *Poller) expireOnceSafe(ctx context.Context) (err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("订单过期检查发生异常", "panic_type", fmt.Sprintf("%T", r), "stack", string(debug.Stack()))
			err = errors.New("订单过期检查发生内部异常")
		}
	}()
	if err := p.st.ExpireCallbackHolds(ctx); err != nil {
		return err
	}
	cfg := p.cfg.Get()
	if ready, err := p.recoveryReady(ctx, cfg); err != nil || !ready {
		return err
	}
	return p.st.Expire(ctx, cfg.Order.SlotGraceSeconds)
}

// scanBounds never skips a previously unscanned gap, including time after cancellation.
func (p *Poller) scanBounds(ctx context.Context, cfg *config.Config, provider string, end time.Time) (time.Time, time.Time, time.Time, error) {
	cursor, err := p.st.Cursor(ctx, provider)
	if err != nil {
		return end, end, time.Time{}, err
	}
	// A clock rollback invalidates the previous upper bound. Rebuild coverage as on the first scan.
	if cursor.ScannedUntil.After(end) {
		cursor.ScannedUntil = time.Time{}
	}
	lookback := time.Duration(cfg.ProviderLookback(provider)) * time.Minute
	first := cursor.ScannedUntil.IsZero()
	start := cursor.ScannedUntil.Add(-lookback)
	if first {
		start = end.Add(-cfg.InitialScanLookback())
		// 首次扫描要覆盖最早一张待付订单，此后的扫描从已验证的游标继续。
		earliest, err := p.st.EarliestReadySelection(ctx, provider)
		if err != nil {
			return end, end, cursor.ScannedUntil, err
		}
		if floor := earliest.Add(-lookback); !earliest.IsZero() && floor.Before(start) {
			start = floor
		}
	}
	if start.After(end) {
		start = end.Add(-lookback)
	}
	if first {
		if end.Sub(start) > time.Hour {
			end = start.Add(time.Hour)
		}
	} else if end.Sub(cursor.ScannedUntil) > time.Hour {
		end = cursor.ScannedUntil.Add(time.Hour)
	}
	return start, end, cursor.ScannedUntil, nil
}

func (p *Poller) BinanceUsage() binance.Usage {
	p.mu.Lock()
	defer p.mu.Unlock()
	if conn := p.clients[config.ProviderBinance]; conn != nil {
		if cli, ok := conn.source.(*binance.Client); ok {
			return cli.Usage()
		}
	}
	return binance.Usage{}
}
