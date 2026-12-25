package worker

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/store"
)

func TestPendingScheduleFollowsReceiver(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.OKX.APIKey, cfg.OKX.APISecret, cfg.OKX.Passphrase = "key", "secret", "pass"
	cfg.Checkout.OKX.UID = "receiver"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	p := NewPoller(mgr, st)
	src := &fixture{}
	p.UseTestSource("okx", src)
	row := model.Transaction{Provider: "okx", State: model.Unconfirmed, Receiver: "old",
		Currency: "USDT", Units: 1_000_000}
	for i := range pendingRecheckLimit + 1 {
		row.EventID = fmt.Sprint(i)
		row.OccurredAt = now.Add(-time.Duration(i+3) * time.Hour)
		if _, err := st.Process(ctx, row, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.ScanResult(ctx, "okx", now, nil); err != nil {
		t.Fatal(err)
	}
	// One mandatory scan of the new account, then the idle throttle applies.
	for range 2 {
		if err := p.Scan(ctx, "okx"); err != nil {
			t.Fatal(err)
		}
	}
	if src.calls != 1 {
		t.Errorf("old account caused extra scans: %d calls", src.calls)
	}
	row.EventID, row.Receiver, row.OccurredAt = "current", "receiver", now.Add(-2*time.Hour)
	if _, err := st.Process(ctx, row, ""); err != nil {
		t.Fatal(err)
	}
	row.State = model.Confirmed
	src.rows, src.calls = []model.Transaction{row}, 0
	if err := p.Scan(ctx, "okx"); err != nil {
		t.Fatal(err)
	}
	if src.calls != 2 || src.from.After(row.OccurredAt) || src.to.Before(row.OccurredAt) {
		t.Fatalf("expected incremental scan and one current-account recheck: %v", src.windows)
	}
	times, err := st.PendingTimes(ctx, "okx", "", 100)
	if err != nil || len(times) != pendingRecheckLimit+1 || !times[len(times)-1].Before(row.OccurredAt) {
		t.Fatal("old evidence should remain pending and current evidence should resolve", times, err)
	}
}

func TestReceiverSwitchResetsPendingAndIncrementalRetryPositions(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	cfg := config.Default()
	cfg.OKX.LookbackBuffer = 1
	cfg.Checkout.OKX.UID = "old"
	p := NewPoller(settings.New(cfg, st), st)
	cursor := now.Add(-time.Hour)
	if err := st.ScanResult(ctx, "okx", cursor, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.scanIncremental(ctx, cfg, "okx", &fixture{err: context.DeadlineExceeded}, now); err != context.DeadlineExceeded {
		t.Fatal("expected a paused retry window", err)
	}
	for i, uid := range []string{"receiver", "old", "receiver"} {
		row := model.Transaction{Provider: "okx", EventID: fmt.Sprint(i), Receiver: uid, Currency: "USDT",
			Units: 1_000_000, OccurredAt: now.Add(time.Duration(i-6) * time.Hour), State: model.Unconfirmed}
		if _, err := st.Process(ctx, row, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.recheckPending(ctx, cfg, "okx", &fixture{}, cursor, now); err != nil {
		t.Fatal(err)
	}
	current := *cfg
	current.Checkout.OKX.UID = "receiver"
	src := &fixture{}
	if _, end, err := p.scanIncremental(ctx, &current, "okx", src, now); err != nil || !end.Equal(now) {
		t.Fatalf("inherited another receiver's retry: %v, %v", end, err)
	}
	if err := p.recheckPending(ctx, &current, "okx", src, cursor, now); err != nil {
		t.Fatal(err)
	}
	if len(src.windows) != 3 || src.windows[1][0].After(now.Add(-6*time.Hour)) {
		t.Fatalf("new receiver inherited the previous pagination position: %v", src.windows)
	}
}

type isolatedSource struct {
	uid     string
	entered chan struct{}
	block   bool
	once    sync.Once
}

func TestScanScopeFollowsProviderConfiguration(t *testing.T) {
	p := NewPoller(nil, nil)
	cfg := config.Default()
	p.recordScanScope(cfg, config.ProviderOKX)
	next := *cfg
	next.Bybit.APIKey = "new-key"
	if !p.scopeScanned(&next, config.ProviderOKX) || p.scopeScanned(&next, config.ProviderBybit) {
		t.Fatal("changing a different platform must preserve only the scanned platform's readiness")
	}
	next.Checkout.OKX.UID = "new-receiver"
	if p.scopeScanned(&next, config.ProviderOKX) {
		t.Fatal("new receiver must be scanned")
	}
	next = *cfg
	next.OKX.Passphrase = "new-passphrase"
	if p.scopeScanned(&next, config.ProviderOKX) {
		t.Fatal("new credentials must be scanned")
	}
}

func BenchmarkProviderScanScope(b *testing.B) {
	p := NewPoller(nil, nil)
	cfg := config.Default()
	p.recordScanScope(cfg, config.ProviderOKX)
	b.ReportAllocs()
	for b.Loop() {
		if !p.scopeScanned(cfg, config.ProviderOKX) {
			b.Fatal("missing scan")
		}
	}
}

func (s *isolatedSource) AccountUID(context.Context) (string, error) { return s.uid, nil }
func (s *isolatedSource) History(ctx context.Context, from, to time.Time) ([]model.Transaction, error) {
	s.once.Do(func() { close(s.entered) })
	if s.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, nil
}

func TestIndependentProviderSchedulingAndExpiryDuringTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	cfg.OKX.APIKey = "key"
	cfg.OKX.APISecret = "secret"
	cfg.OKX.Passphrase = "pass"
	cfg.Checkout.OKX.UID = "receiver"
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	p := NewPoller(mgr, st)
	slow := &isolatedSource{uid: "receiver", entered: make(chan struct{}), block: true}
	fast := &isolatedSource{uid: "receiver", entered: make(chan struct{})}
	p.clients["binance"] = &connection{config: *mgr.Get(), source: slow}
	p.clients["okx"] = &connection{config: *mgr.Get(), source: fast}
	_, err = st.Create(ctx, model.Order{TradeNo: "expiry-worker", OutTradeNo: "expiry-worker", OriginUnits: 1000000, ExpiresAt: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	for name, ch := range map[string]chan struct{}{"slow": slow.entered, "fast": fast.entered} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal("provider blocked", name)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		o, _ := st.GetByTradeNo(ctx, "expiry-worker")
		if o.Status == model.Expired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expiry blocked by provider")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduler did not shut down")
	}
}

type panickingSource struct {
	entered chan struct{}
	once    sync.Once
}

func (s *panickingSource) AccountUID(context.Context) (string, error) { return "receiver", nil }
func (s *panickingSource) History(context.Context, time.Time, time.Time) ([]model.Transaction, error) {
	s.once.Do(func() { close(s.entered) })
	panic("simulated provider panic")
}

func TestPollerRunRecoversFromProviderPanicAndKeepsOtherProvidersAndExpiryRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	cfg.OKX.APIKey = "key"
	cfg.OKX.APISecret = "secret"
	cfg.OKX.Passphrase = "pass"
	cfg.Checkout.OKX.UID = "receiver"
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	p := NewPoller(mgr, st)
	panicSrc := &panickingSource{entered: make(chan struct{})}
	healthySrc := &isolatedSource{uid: "receiver", entered: make(chan struct{})}
	p.UseTestSource("binance", &fixture{})
	if err := p.Scan(ctx, "binance"); err != nil {
		t.Fatal(err)
	}
	if ready, err := p.ProviderReady(ctx, mgr.Get(), "binance"); err != nil || !ready {
		t.Fatal("fixture must start ready", ready, err)
	}
	if _, err := st.Create(ctx, model.Order{TradeNo: "pending-scan", OutTradeNo: "pending-scan", OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Select(ctx, "pending-scan", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120); err != nil {
		t.Fatal(err)
	}
	p.clients["binance"] = &connection{config: *mgr.Get(), source: panicSrc}
	p.clients["okx"] = &connection{config: *mgr.Get(), source: healthySrc}
	_, err = st.Create(ctx, model.Order{TradeNo: "expiry-during-panic", OutTradeNo: "expiry-during-panic", OriginUnits: 1000000, ExpiresAt: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	for name, ch := range map[string]chan struct{}{"panic": panicSrc.entered, "healthy": healthySrc.entered} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal("provider did not run", name)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		o, _ := st.GetByTradeNo(ctx, "expiry-during-panic")
		if o.Status == model.Expired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expiry did not run after provider panic")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not shut down cleanly after panic recovery")
	}
	if ready, err := p.ProviderReady(t.Context(), mgr.Get(), "binance"); err != nil || ready {
		t.Fatal("provider still ready after the incremental scan panicked", ready, err)
	}
}

func TestNotifierRunRecoversFromPanicAndReleasesLeaseOnShutdownCancel(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "notifier.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var delivered atomic.Int64
	merchant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		delivered.Add(1)
		fmt.Fprint(w, "success")
	}))
	defer merchant.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Server.CallbackWorkers = 1
	cfg.Notify.MaxAttempts = 1
	cfg.Notify.RetryDelays = []int{1}
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = st.Create(ctx, model.Order{TradeNo: "panic-recover-cb", OutTradeNo: "panic-recover-cb", OriginUnits: 1000000, NotifyURL: merchant.URL, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "panic-recover-cb", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Process(ctx, model.Transaction{Provider: "binance", EventID: "panic-ev", Receiver: "receiver", Currency: "USDT", Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}, ""); err != nil {
		t.Fatal(err)
	}

	var panicked atomic.Bool
	hook := "test:notifier_panic_once"
	if err = st.DB().Callback().Query().After("gorm:query").Register(hook, func(db *gorm.DB) {
		if db.Statement.Table == "signing_keys" && panicked.CompareAndSwap(false, true) {
			panic("simulated notifier panic")
		}
	}); err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(mgr, st)
	n.UseTestTransport()
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { n.Run(runCtx); close(done) }()
	deadline := time.Now().Add(3 * time.Second)
	var recovered model.Callback
	for {
		if err = st.DB().First(&recovered, "order_id = ?", o.ID).Error; err != nil {
			cancel()
			<-done
			t.Fatal(err)
		}
		if recovered.DeliveredAt != nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("recovered notifier worker did not deliver callback")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if !panicked.Load() || recovered.State != "delivered" || recovered.Attempts != 1 || delivered.Load() != 1 {
		t.Fatalf("unexpected recovery after signing panic: callback=%+v requests=%d", recovered, delivered.Load())
	}

	// Part 2: shutdown cancellation during in-flight HTTP request releases lease without exhausting attempts.
	inFlight := make(chan struct{})
	stopSlow := make(chan struct{})
	slowMerchant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(inFlight)
		select {
		case <-r.Context().Done():
		case <-stopSlow:
		}
	}))
	defer slowMerchant.Close()
	defer close(stopSlow)
	_, err = st.Create(ctx, model.Order{TradeNo: "shutdown-release-cb", OutTradeNo: "shutdown-release-cb", OriginUnits: 2000000, NotifyURL: slowMerchant.URL, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	o2, err := st.Select(ctx, "shutdown-release-cb", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Process(ctx, model.Transaction{Provider: "binance", EventID: "shutdown-ev", Receiver: "receiver", Currency: "USDT", Units: o2.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}, ""); err != nil {
		t.Fatal(err)
	}
	runCtx2, cancel2 := context.WithCancel(ctx)
	done2 := make(chan struct{})
	go func() { n.Run(runCtx2); close(done2) }()
	select {
	case <-inFlight:
	case <-time.After(2 * time.Second):
		cancel2()
		<-done2
		t.Fatal("slow merchant never received request")
	}
	cancel2()
	select {
	case <-done2:
	case <-time.After(2 * time.Second):
		t.Fatal("notifier did not shut down cleanly")
	}
	var cb model.Callback
	if err = st.DB().First(&cb, "order_id = ?", o2.ID).Error; err != nil {
		t.Fatal(err)
	}
	if cb.State != "queued" || cb.Attempts != 0 {
		t.Fatalf("expected shutdown cancellation to release callback lease (queued, attempts=0), got state=%s attempts=%d", cb.State, cb.Attempts)
	}
	var logs []model.NotifyLog
	if err = st.DB().Order("id").Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	if len(logs) != 2 || logs[0].OrderID != o.ID || !logs[0].Success ||
		logs[1].OrderID != o2.ID || logs[1].Success || logs[1].StatusCode != 0 ||
		logs[1].Attempt != 1 || logs[1].Error != "callback_interrupted" {
		t.Fatalf("expected only the acknowledged request and the interrupted delivery, got %+v", logs)
	}
}
