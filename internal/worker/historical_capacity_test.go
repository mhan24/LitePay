package worker

import (
	"context"
	"errors"
	"fmt"
	"litepay/internal/config"
	"litepay/internal/exchange"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/store"
	"testing"
	"time"
)

type denseHistory struct{ fixture }

func (d *denseHistory) History(ctx context.Context, from, to time.Time) ([]model.Transaction, error) {
	if to.Sub(from) > 10*time.Minute {
		return nil, fmt.Errorf("dense pages: %w", exchange.ErrHistoryLimit)
	}
	return d.fixture.History(ctx, from, to)
}

// Simulate a throttled source where only two dense windows fit in a scan.
type throttledHistory struct {
	fixture
	remaining int
}

func (s *throttledHistory) History(ctx context.Context, from, to time.Time) ([]model.Transaction, error) {
	if s.remaining == 0 {
		return nil, context.DeadlineExceeded
	}
	s.remaining--
	if to.Sub(from) > time.Second {
		return nil, exchange.ErrHistoryLimit
	}
	return s.fixture.History(ctx, from, to)
}

func TestIncrementalScanRetainsSmallerWindowAfterTimeout(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	p := NewPoller(settings.New(cfg, st), st)
	cursor := time.Now().Add(-2 * time.Hour).Truncate(time.Millisecond)
	if err := st.ScanResult(ctx, "binance", cursor, nil); err != nil {
		t.Fatal(err)
	}
	next := cursor.Add(time.Millisecond)
	src := &throttledHistory{}
	src.rows = []model.Transaction{{Provider: "binance", EventID: "first-unscanned", Receiver: "receiver",
		Currency: "USDT", Units: 1000000, OccurredAt: next, State: model.Confirmed}}
	for round := range 12 {
		src.remaining = 2
		from, end, err := p.scanIncremental(ctx, cfg, "binance", src, cursor.Add(time.Hour))
		if errors.Is(err, context.DeadlineExceeded) {
			if err := st.ScanResult(ctx, "binance", end, err); err != nil {
				t.Fatal(err)
			}
			if got, err := st.Cursor(ctx, "binance"); err != nil || !got.ScannedUntil.Equal(cursor) {
				t.Fatal("partial response advanced cursor", got, err)
			}
			continue
		}
		if err != nil || !from.Equal(next) || end.Before(next) || round == 0 {
			t.Fatalf("unexpected window %v..%v in round %d: %v", from, end, round, err)
		}
		var saved model.Transaction
		if err := st.DB().First(&saved, "event_id=?", "first-unscanned").Error; err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatal("repeated timeouts never advanced through a dense interval")
}

func TestHistoricalScanRecoversStepAfterLocalizedDensity(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey, cfg.Binance.APISecret, cfg.Checkout.Binance.UID = "key", "secret", "receiver"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-2 * time.Hour).Truncate(time.Millisecond)
	job := model.HistoricalScan{Provider: "binance", Receiver: "receiver", From: base,
		Cursor: base, To: base.Add(time.Hour), ChunkMillis: 1, State: "pending"}
	if err := st.DB().Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	src := &fixture{rows: []model.Transaction{{Provider: job.Provider, EventID: "tail", Receiver: job.Receiver,
		Currency: "USDT", Units: 1000000, OccurredAt: job.To, State: model.Confirmed}}}
	p := NewPoller(mgr, st)
	p.clients["binance"] = &connection{config: *mgr.Get(), source: src, uid: job.Receiver}
	for range 25 {
		if err := p.scanHistorical(ctx, mgr.Get(), "binance"); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DB().First(&job, job.ID).Error; err != nil || job.State != "completed" || !job.Cursor.Equal(job.To) {
		t.Fatal("scan did not recover from a one-millisecond step", job.Cursor.Sub(base), err)
	}
	var saved model.Transaction
	if err := st.DB().First(&saved, "event_id=?", "tail").Error; err != nil {
		t.Fatal(err)
	}
}

func TestHistoricalBudgetShrinksAndResumesWithoutLosingEvidence(t *testing.T) {
	ctx := context.Background()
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
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = st.Create(ctx, model.Order{TradeNo: "dense", OutTradeNo: "dense", OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "dense", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	selected := time.Now().Truncate(time.Hour).Add(-2*time.Hour + 5*time.Minute)
	expires := selected.Add(30 * time.Minute)
	st.DB().Model(o).Updates(map[string]any{"selected_at": selected, "expires_at": expires})
	st.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Updates(map[string]any{"selected_at": selected, "expires_at": expires, "settle_until": expires.Add(store.LateVisibilityWindow)})
	source := &denseHistory{fixture: fixture{rows: []model.Transaction{{Provider: "binance", EventID: "dense-event", Receiver: "receiver", Currency: "USDT", Units: o.PayUnits, OccurredAt: selected.Add(time.Minute), State: model.Confirmed}}}}
	p := NewPoller(mgr, st)
	p.clients["binance"] = &connection{config: *mgr.Get(), source: source, uid: "receiver"}
	for range 2 {
		if err = p.scanHistorical(ctx, mgr.Get(), "binance"); err != nil {
			t.Fatal(err)
		}
	}
	job, err := st.NextHistoricalScan(ctx, "binance")
	if err != nil || !job.Cursor.Equal(selected.Truncate(time.Hour)) || job.Pages != 0 {
		t.Fatal(job, err)
	}
	for range 6 {
		if err = p.scanHistorical(ctx, mgr.Get(), "binance"); err != nil {
			t.Fatal(err)
		}
	}
	fresh, _ := st.GetByTradeNo(ctx, o.TradeNo)
	if fresh.Status != model.Paid {
		t.Fatal("dense evidence lost", fresh.Status)
	}
}

func TestOverlappingDayWindowsReuseRealCoverageAcrossCohorts(t *testing.T) {
	ctx := context.Background()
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
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Truncate(time.Hour).Add(-150 * time.Hour)
	for i := range 48 {
		selected := base.Add(time.Duration(i)*time.Hour + 5*time.Minute)
		expires := selected.Add(24 * time.Hour)
		order := model.Order{TradeNo: fmt.Sprint("overlap-", i), OutTradeNo: fmt.Sprint("overlap-", i), OriginUnits: 1000000, Status: model.Ready, Provider: "binance", Receiver: "receiver", Currency: "USDT", PayUnits: 1000000 + int64(i), SelectedAt: &selected, ExpiresAt: expires, NextExpiryCheckAt: expires.Add(store.LateVisibilityWindow)}
		if err = st.DB().Create(&order).Error; err != nil {
			t.Fatal(err)
		}
		if err = st.DB().Create(&model.PaymentAttempt{OrderID: order.ID, Provider: order.Provider, Receiver: order.Receiver, Currency: order.Currency, Units: order.PayUnits, SelectedAt: selected, ExpiresAt: expires, SettleUntil: expires.Add(store.LateVisibilityWindow)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	source := &fixture{}
	p := NewPoller(mgr, st)
	p.clients["binance"] = &connection{config: *mgr.Get(), source: source, uid: "receiver"}
	for range 72 {
		if err = p.scanHistorical(ctx, mgr.Get(), "binance"); err != nil {
			t.Fatal(err)
		}
	}
	var complete int64
	st.DB().Model(&model.HistoricalScan{}).Where("state='completed'").Count(&complete)
	if complete != 48 || source.calls != 72 {
		t.Fatal("overlap caused repeated API queries", complete, source.calls)
	}
	st.ScanResult(ctx, "binance", time.Now(), nil)
	if err = st.Expire(ctx, 0); err != nil {
		t.Fatal(err)
	}
	var ready int64
	st.DB().Model(&model.Order{}).Where("status=?", model.Ready).Count(&ready)
	if ready != 0 {
		t.Fatal("shared coverage failed final settlement", ready)
	}
	t.Log("48 overlapping 24-hour windows: 72 mock API calls; coverage timestamps preserved; all final reviews complete")
}

type unfilteredHistory struct {
	rows []model.Transaction
}

func (u *unfilteredHistory) AccountUID(context.Context) (string, error) { return "receiver", nil }
func (u *unfilteredHistory) History(_ context.Context, _, _ time.Time) ([]model.Transaction, error) {
	return append([]model.Transaction(nil), u.rows...), nil
}

func TestHistoricalScanIgnoresOutgoingAndOutOfRangeRows(t *testing.T) {
	ctx := context.Background()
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
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = st.Create(ctx, model.Order{TradeNo: "hist-filter", OutTradeNo: "hist-filter", OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "hist-filter", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	selected := time.Now().Add(-3 * time.Hour)
	expires := selected.Add(10 * time.Minute)
	st.DB().Model(o).Updates(map[string]any{"selected_at": selected, "expires_at": expires})
	st.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Updates(map[string]any{"selected_at": selected, "expires_at": expires, "settle_until": expires.Add(store.LateVisibilityWindow)})
	if err = st.RequestHistoricalScan(ctx, o.TradeNo, "operator", "verify scan with outgoing transfer in window"); err != nil {
		t.Fatal(err)
	}
	valid := model.Transaction{Provider: "binance", EventID: "valid-in", Reference: "ref-in", Receiver: "receiver", Currency: "USDT", Units: o.PayUnits, OccurredAt: selected.Add(2 * time.Minute), State: model.Confirmed}
	outgoing := model.Transaction{Provider: "binance", EventID: "outgoing-other-uid", Reference: "ref-in", Receiver: "other-user-uid", Currency: "USDT", Units: 5000000, OccurredAt: selected.Add(3 * time.Minute), State: model.Rejected, Reason: "not_incoming_payment"}
	outOfWindow := model.Transaction{Provider: "binance", EventID: "before-window", Reference: "ref-old", Receiver: "receiver", Currency: "USDT", Units: 5000000, OccurredAt: selected.Add(-5 * time.Minute), State: model.Confirmed}
	p := NewPoller(mgr, st)
	p.clients["binance"] = &connection{config: *mgr.Get(), source: &unfilteredHistory{rows: []model.Transaction{outgoing, outOfWindow, valid}}, uid: "receiver"}

	if err = p.scanHistorical(ctx, mgr.Get(), "binance"); err != nil {
		t.Fatalf("historical scan failed on outgoing/out-of-window rows: %v", err)
	}
	var job model.HistoricalScan
	if err = st.DB().First(&job, "order_id = ?", o.ID).Error; err != nil {
		t.Fatal(err)
	}
	if job.State != "completed" {
		t.Fatalf("expected historical scan completed, got %s (%s)", job.State, job.LastError)
	}
	var stored model.Transaction
	if err = st.DB().First(&stored, "event_id = ?", valid.EventID).Error; err != nil {
		t.Fatalf("expected valid transaction saved: %v", err)
	}
	if stored.State != model.Confirmed {
		t.Fatalf("expected valid transaction to remain confirmed (not tainted by outgoing ref), got %s (%s)", stored.State, stored.Reason)
	}
}

type millisecondHistory struct {
	fixture
	boundary   time.Time
	failSecond bool
	overlap    model.Transaction
}

func (s *millisecondHistory) History(_ context.Context, from, to time.Time) ([]model.Transaction, error) {
	if from.UnixMilli() != to.UnixMilli() || (s.failSecond && to.UnixMilli() == s.boundary.UnixMilli()) {
		return nil, exchange.ErrHistoryLimit
	}
	rows := s.inWindow(from.Truncate(time.Millisecond), to.Truncate(time.Millisecond))
	if to.UnixMilli() == s.boundary.UnixMilli() {
		rows = append(rows, s.overlap)
	}
	return rows, nil
}

func TestHistoricalScanCompletesAdjacentDenseMilliseconds(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		t.Run(fmt.Sprintf("automatic_%t", automatic), func(t *testing.T) {
			ctx := t.Context()
			st, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			cfg := config.Default()
			cfg.Server.Production = false
			cfg.Binance.APIKey, cfg.Binance.APISecret, cfg.Checkout.Binance.UID = "key", "secret", "receiver"
			mgr := settings.New(cfg, st)
			if err := mgr.Load(ctx); err != nil {
				t.Fatal(err)
			}
			base := time.Now().Truncate(time.Millisecond).Add(-time.Hour)
			observed := base.Add(time.Minute)
			earlier := observed.Add(-time.Minute)
			// A legacy checkpoint can be anywhere within the last queried millisecond.
			job := model.HistoricalScan{Automatic: automatic, Provider: "binance", Receiver: "receiver",
				From: base.Add(-time.Millisecond), Cursor: base.Add(-100 * time.Microsecond), To: base.Add(1100 * time.Microsecond),
				Pages: 1, State: "pending", CreatedAt: observed, CoverageAfter: earlier, RequiredAfter: earlier}
			if err := st.DB().Create(&job).Error; err != nil {
				t.Fatal(err)
			}
			src := &millisecondHistory{boundary: base, failSecond: true}
			for i := range 3 {
				id := fmt.Sprintf("receipt-%d", i)
				src.rows = append(src.rows, model.Transaction{Provider: job.Provider, Receiver: job.Receiver, EventID: id, Reference: id,
					OccurredAt: job.From.Add(time.Duration(i) * time.Millisecond), Units: 1000000, Currency: "USDT", State: model.Confirmed})
			}
			src.overlap = src.rows[0]
			p := NewPoller(mgr, st)
			p.clients["binance"] = &connection{config: *mgr.Get(), source: src, uid: "receiver"}
			scan := func() error { return p.scanHistorical(ctx, mgr.Get(), "binance") }
			if err := scan(); err != nil {
				t.Fatal(err)
			}
			var saved model.HistoricalScan
			if err := st.DB().First(&saved, job.ID).Error; err != nil || saved.ChunkMillis != 1 {
				t.Fatal("three dense millisecond buckets did not shrink", saved.ChunkMillis, err)
			}
			if err := scan(); err != nil {
				t.Fatal(err)
			}
			src.failSecond = false
			src.overlap.Units++
			if err := scan(); err == nil {
				t.Fatal("accepted inconsistent overlap between the two responses")
			}
			var receipts, proofs int64
			if err := st.DB().Model(&model.Transaction{}).Count(&receipts).Error; err != nil {
				t.Fatal(err)
			}
			if err := st.DB().Model(&model.HistoryCoverage{}).Count(&proofs).Error; err != nil {
				t.Fatal(err)
			}
			if err := st.DB().First(&saved, job.ID).Error; err != nil || !saved.Cursor.Equal(job.Cursor) || saved.Pages != job.Pages || receipts != 0 || proofs != 0 {
				t.Fatal("incomplete interval advanced", saved, receipts, proofs, err)
			}
			src.overlap = src.rows[0]
			for range 2 {
				if err := scan(); err != nil {
					t.Fatal(err)
				}
			}
			if err := st.DB().First(&saved, job.ID).Error; err != nil || saved.State != "completed" || !saved.Cursor.Equal(job.To) || !saved.CoverageAfter.Equal(earlier) {
				t.Fatal(saved, err)
			}
			if err := st.DB().Model(&model.Transaction{}).Where("state = ?", model.Confirmed).Count(&receipts).Error; err != nil || receipts != 3 {
				t.Fatal("missing or ambiguous receipts", receipts, err)
			}
			var intervals []model.HistoryCoverage
			if err := st.DB().Order("id").Find(&intervals).Error; err != nil {
				t.Fatal(err)
			}
			if automatic {
				if len(intervals) != 2 || !intervals[0].From.Equal(job.Cursor) || !intervals[0].To.Equal(intervals[1].From) || !intervals[1].To.Equal(job.To) ||
					!intervals[0].ObservedAt.Equal(observed) || !intervals[1].ObservedAt.Equal(observed) {
					t.Fatal("unexpected coverage or freshness", intervals)
				}
			} else if len(intervals) != 0 {
				t.Fatal("manual job generated shared coverage", intervals)
			}
		})
	}
}
