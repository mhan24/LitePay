package worker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"litepay/internal/bybit"
	"litepay/internal/config"
	"litepay/internal/exchange"
	"litepay/internal/model"
	"litepay/internal/paymentdb"
	"litepay/internal/settings"
	"litepay/internal/store"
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

// One permanently unreadable hour must retain its checkpoint without
// preventing later, disjoint windows from producing real settlement proof.
type isolatedHistoryFailure struct {
	fixture
	before time.Time
	mode   string
}

func (f *isolatedHistoryFailure) History(ctx context.Context, from, to time.Time) ([]model.Transaction, error) {
	if from.Before(f.before) {
		switch f.mode {
		case "fetch":
			return nil, errors.New("synthetic history error")
		case "store":
			return []model.Transaction{{Provider: "binance", Receiver: "receiver", State: model.Confirmed, OccurredAt: from}}, nil
		}
	}
	return f.fixture.History(ctx, from, to)
}

func TestSettlementPassesAdvanceAroundFailedHours(t *testing.T) {
	for _, mode := range []string{"fetch", "store"} {
		t.Run(mode, func(t *testing.T) {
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
			base := time.Now().Truncate(time.Hour).Add(-60 * time.Hour)
			const count = 4
			for i := range count {
				se := base.Add(time.Duration(i)*2*time.Hour + time.Minute)
				end := se.Add(10 * time.Minute)
				id := fmt.Sprint("window-", i)
				o := model.Order{TradeNo: id, OutTradeNo: id, OriginUnits: 1000000, Status: model.Ready, Provider: "binance", Receiver: "receiver", Currency: "USDT", PayUnits: 1000000 + int64(i), SelectedAt: &se, ExpiresAt: end, NextExpiryCheckAt: end.Add(store.LateVisibilityWindow)}
				if err := st.DB().Create(&o).Error; err != nil {
					t.Fatal(err)
				}
				if err := st.DB().Create(&model.PaymentAttempt{OrderID: o.ID, Provider: o.Provider, Receiver: o.Receiver, Currency: o.Currency, Units: o.PayUnits, SelectedAt: se, ExpiresAt: end, SettleUntil: o.NextExpiryCheckAt}).Error; err != nil {
					t.Fatal(err)
				}
				if err := st.DB().Create(&model.Slot{OrderID: &o.ID, Provider: o.Provider, Currency: o.Currency, Units: o.PayUnits, ExpiresAt: o.NextExpiryCheckAt}).Error; err != nil {
					t.Fatal(err)
				}
			}
			src := &isolatedHistoryFailure{before: base.Add(4 * time.Hour), mode: mode}
			p := NewPoller(mgr, st)
			p.clients["binance"] = &connection{config: *mgr.Get(), source: src, uid: "receiver"}
			if err := st.ScanResult(ctx, "binance", time.Now(), nil); err != nil {
				t.Fatal(err)
			}
			for range 14 {
				_ = p.scanHistorical(ctx, mgr.Get(), "binance")
			}
			var jobs []model.HistoricalScan
			if err := st.DB().Order("id").Find(&jobs).Error; err != nil || len(jobs) != count {
				t.Fatalf("issued %d distinct jobs, want %d, err %v", len(jobs), count, err)
			}
			for i, j := range jobs {
				if !j.From.Equal(base.Add(time.Duration(i)*2*time.Hour)) || !j.Automatic || j.Priority != 2 {
					t.Fatal(j)
				}
				if i < 2 && (j.State != "pending" || j.LastError == "" || !j.Cursor.Equal(j.From)) {
					t.Fatal("failed proof advanced", j)
				}
				if i >= 2 && (j.State != "completed" || j.LastError != "" || !j.Cursor.Equal(j.To)) {
					t.Fatal("unrelated job stalled", j)
				}
			}
			if err := st.Expire(ctx, 0); err != nil {
				t.Fatal(err)
			}
			var n int64
			if err := st.DB().Model(&model.Slot{}).Where("order_id IS NOT NULL").Count(&n).Error; err != nil || n != 2 {
				t.Fatal("retained reservations", n, err)
			}
			src.mode = ""
			for range 2 {
				if err := p.scanHistorical(ctx, mgr.Get(), "binance"); err != nil {
					t.Fatal(err)
				}
			}
			if err := st.DB().Model(&model.HistoricalScan{}).Where("state='completed'").Count(&n).Error; err != nil || n != count {
				t.Fatal("failed jobs did not recover", n, err)
			}
		})
	}
}

func TestBybitHistoricalBoundariesRespectReportedPrecision(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Second).Add(-12*time.Minute + 500*time.Millisecond)
	end := start.Add(10 * time.Minute)
	for _, tc := range []struct {
		name       string
		stamp      int64
		wantReview bool
		cancel     bool
	}{
		{"first second", start.Unix(), true, false},
		{"same event on both pages", start.Unix(), true, false},
		{"last second", end.Unix(), true, false},
		{"full second", start.Unix() + 1, false, false},
		{"exact millisecond", end.Truncate(time.Second).UnixMilli(), false, false},
		{"canceled partial second", start.Unix(), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "gateway.db")
			st, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			var failBoundary atomic.Bool
			failBoundary.Store(tc.cancel)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v5/market/time":
					fmt.Fprintf(w, `{"retCode":0,"time":%d,"result":{}}`, time.Now().UnixMilli())
				case "/v5/user/query-api":
					fmt.Fprint(w, `{"retCode":0,"result":{"userID":123456,"isMaster":true}}`)
				case "/v5/asset/deposit/query-internal-record":
					// Model a source that filters on the same rounded timestamp
					// it reports. It cannot return a record before startTime.
					from, _ := strconv.ParseInt(r.URL.Query().Get("startTime"), 10, 64)
					to, _ := strconv.ParseInt(r.URL.Query().Get("endTime"), 10, 64)
					stamp := tc.stamp
					if stamp < 10000000000 {
						stamp *= 1000
					}
					if from == start.Truncate(time.Second).UnixMilli() && failBoundary.Load() {
						http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
						return
					}
					if (stamp < from || stamp > to) && tc.name != "same event on both pages" {
						if from == start.Truncate(time.Second).UnixMilli() {
							// A precise record in the probe bucket is outside this order.
							fmt.Fprintf(w, `{"retCode":0,"result":{"nextPageCursor":"","rows":[{"id":"earlier","type":1,"coin":"USDT","amount":"1","status":2,"createdTime":"%d","txID":"ref-bb1"}]}}`, from)
						} else {
							fmt.Fprint(w, `{"retCode":0,"result":{"nextPageCursor":"","rows":[]}}`)
						}
						return
					}
					fmt.Fprintf(w, `{"retCode":0,"result":{"nextPageCursor":"","rows":[{"id":"bb1","type":1,"coin":"USDT","amount":"1","status":2,"createdTime":"%d","txID":"ref-bb1"}]}}`, tc.stamp)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			cfg := config.Default()
			cfg.Server.Production = false
			cfg.Bybit.APIKey, cfg.Bybit.APISecret, cfg.Checkout.Bybit.UID = "key", "secret", "123456"
			mgr := settings.New(cfg, st)
			if err := mgr.Load(ctx); err != nil {
				t.Fatal(err)
			}
			o := model.Order{TradeNo: "bb-order", OutTradeNo: "mall-bb-order", OriginUnits: 1000000, Status: model.Ready, Provider: "bybit", Receiver: "123456", Currency: "USDT", PayUnits: 1000000, Precision: 6, SelectedAt: &start, ExpiresAt: end, NextExpiryCheckAt: end.Add(store.LateVisibilityWindow)}
			if tc.cancel {
				o.Status = model.Canceled
			}
			if err := st.DB().Create(&o).Error; err != nil {
				t.Fatal(err)
			}
			a := model.PaymentAttempt{OrderID: o.ID, Provider: o.Provider, Receiver: o.Receiver, Currency: o.Currency, Units: o.PayUnits, SelectedAt: start, ExpiresAt: end, SettleUntil: o.NextExpiryCheckAt}
			if err := st.DB().Create(&a).Error; err != nil {
				t.Fatal(err)
			}
			if err := st.RequestHistoricalScan(ctx, o.TradeNo, "admin", "receipt check"); err != nil {
				t.Fatal(err)
			}
			p := NewPoller(mgr, st)
			cli := bybit.New("key", "secret", srv.URL, 5000, 50)
			cli.UseTestTransport()
			p.clients["bybit"] = &connection{config: *mgr.Get(), source: cli}
			if failBoundary.Load() {
				if err := p.scanHistoryQueue(ctx, mgr.Get(), o.Provider, tc.cancel); err == nil {
					t.Fatal("ignored unavailable first second")
				}
				job, err := st.NextCancellationScan(ctx, o.Provider)
				if err != nil || !job.Cursor.Equal(start) || job.Pages != 0 || job.LastError == "" {
					t.Fatal("advanced past failed probe", job, err)
				}
				failBoundary.Store(false)
			}
			if err := p.scanHistoryQueue(ctx, mgr.Get(), o.Provider, tc.cancel); err != nil {
				t.Fatal(err)
			}
			d, err := st.OrderDetail(ctx, o.TradeNo)
			if err != nil {
				t.Fatal(err)
			}
			if len(d.HistoricalScans) == 0 || d.HistoricalScans[len(d.HistoricalScans)-1].State != "completed" || len(d.Transactions) != 1 {
				t.Fatalf("historical result: jobs=%+v, transactions=%+v", d.HistoricalScans, d.Transactions)
			}
			tx := d.Transactions[0]
			if tc.wantReview {
				if d.Order.Status != o.Status || len(d.Callbacks) != 0 || tx.State != model.Ambiguous || tx.Reason != "time_precision" || tx.OrderID != nil || tx.AttemptID == nil || *tx.AttemptID != a.ID {
					t.Fatalf("imprecise timestamp caused incorrect settlement: %s %+v", d.Order.Status, tx)
				}
				if len(d.Confirmations) != 1 || d.Confirmations[0].State != "manual_review" || (d.CancellationSummary.Uncovered == 1) != tc.cancel {
					t.Fatal(d.Confirmations, d.CancellationSummary)
				}
				if err := st.ReconcilePayment(ctx, o.TradeNo, o.Provider, tx.EventID, "admin", "check"); err == nil {
					t.Fatal("inexact evidence used for manual payment")
				}
			} else if d.Order.Status != model.Paid || tx.State != model.Confirmed || tx.OrderID == nil || *tx.OrderID != o.ID {
				t.Fatalf("unambiguous payment not claimed: %s %+v", d.Order.Status, tx)
			}
			if _, err := paymentdb.Snapshot(ctx, path, filepath.Join(t.TempDir(), "backup.db")); err != nil {
				t.Fatal("backup rejected valid precision evidence", err)
			}
		})
	}
}

// A complete page could fit in the API's page count but take longer than
// the per-request deadline. Partial results must never advance a checkpoint.
type slowPages struct {
	fixture
	maxSpan time.Duration
}

func (s *slowPages) History(ctx context.Context, start, end time.Time) ([]model.Transaction, error) {
	if end.Sub(start) > s.maxSpan {
		return nil, fmt.Errorf("history page: %w", context.DeadlineExceeded)
	}
	return s.fixture.History(ctx, start, end)
}

func TestHistoryTimeoutShrinksWithoutAdvancing(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey, cfg.Binance.APISecret, cfg.Checkout.Binance.UID = "key", "secret", "receiver"
	p := NewPoller(settings.New(cfg, st), st)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Millisecond)
	src := &slowPages{maxSpan: 30 * time.Minute}
	p.clients["binance"] = &connection{config: *cfg, source: src, uid: "receiver"}
	job := model.HistoricalScan{Provider: "binance", Receiver: "receiver", From: base, Cursor: base,
		To: base.Add(time.Hour), State: "pending"}
	if err := st.DB().Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := p.scanHistorical(ctx, cfg, job.Provider); err != nil {
		t.Fatal(err)
	}
	saved, err := st.NextHistoricalScan(ctx, job.Provider)
	if err != nil || !saved.Cursor.Equal(base) || saved.Pages != 0 || saved.ChunkMillis != src.maxSpan.Milliseconds() {
		t.Fatalf("timeout moved the checkpoint or kept the original span: %+v (%v)", saved, err)
	}
	for range 2 {
		if err := p.scanHistorical(ctx, cfg, job.Provider); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DB().First(&saved, job.ID).Error; err != nil || saved.State != "completed" || !saved.Cursor.Equal(job.To) || saved.Pages != 2 {
		t.Fatal(saved, err)
	}
}

func TestIncrementalTimeoutResumesWithSmallerRange(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	p := NewPoller(settings.New(cfg, st), st)
	cursor := time.Now().Add(-3 * time.Hour)
	if err := st.ScanResult(ctx, "okx", cursor, nil); err != nil {
		t.Fatal(err)
	}
	src := &slowPages{maxSpan: 20 * time.Minute}
	for range 4 {
		from, to, err := p.scanIncremental(ctx, cfg, "okx", src, cursor.Add(time.Hour))
		if errors.Is(err, context.DeadlineExceeded) {
			continue
		}
		if err != nil || from.After(cursor) || !to.After(cursor) || to.Sub(from) > src.maxSpan {
			t.Fatal(from, to, err)
		}
		return
	}
	t.Fatal("repeated the same timed-out incremental range")
}

func TestPendingRecheckNarrowsAfterPageTimeout(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := NewPoller(settings.New(config.Default(), st), st)
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	src := &slowPages{maxSpan: time.Second}
	from, to, err := p.recheckWindow(t.Context(), "bybit", src, at, time.Minute)
	if err != nil || !from.Equal(at) || !to.Equal(at.Add(time.Second-time.Nanosecond)) {
		t.Fatal(from, to, err)
	}
}

func TestBybitRoundedReceiptsAfterPartialSecond(t *testing.T) {
	for _, mode := range []string{"dense lookback", "reused historical coverage"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			st, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			cfg := config.Default()
			cfg.Server.Production = false
			cfg.Bybit.APIKey, cfg.Bybit.APISecret, cfg.Checkout.Bybit.UID = "key", "secret", "receiver"
			p := NewPoller(settings.New(cfg, st), st)
			sec := time.Now().Add(-time.Hour).Truncate(time.Second)
			cursor, end := sec.Add(200*time.Millisecond), sec.Add(5*time.Second)
			row := model.Transaction{Provider: "bybit", Receiver: "receiver", EventID: "rounded", Units: 1_000_000,
				Currency: "USDT", OccurredAt: sec, SecondPrecision: true, State: model.Confirmed}
			if mode == "dense lookback" {
				if err := st.ScanResult(ctx, row.Provider, cursor, nil); err != nil {
					t.Fatal(err)
				}
				src := &overlapOverflowSource{denseBefore: sec, rows: []model.Transaction{row}}
				_, through, err := p.scanIncremental(ctx, cfg, row.Provider, src, end)
				if err != nil || !through.After(cursor) {
					t.Fatal(through, err)
				}
			} else {
				src := &fixture{rows: []model.Transaction{row}}
				p.clients[row.Provider] = &connection{config: *cfg, source: src, uid: row.Receiver}
				start := sec.Add(-time.Minute)
				a := model.PaymentAttempt{OrderID: 1, Provider: row.Provider, Receiver: row.Receiver, SelectedAt: start, ExpiresAt: end}
				if err := st.DB().Create(&a).Error; err != nil {
					t.Fatal(err)
				}
				old := model.HistoricalScan{Automatic: true, OrderID: a.OrderID, AttemptID: a.ID, Provider: row.Provider, Receiver: row.Receiver,
					From: start, To: cursor, Cursor: start, State: "pending", CreatedAt: cursor, CoverageAfter: cursor}
				if err := st.DB().Create(&old).Error; err != nil {
					t.Fatal(err)
				}
				done := old
				done.Cursor, done.State = cursor, "completed"
				if err := st.SaveHistoricalScan(ctx, old, done, nil); err != nil {
					t.Fatal(err)
				}
				job := old
				job.ID, job.To, job.CreatedAt, job.CoverageAfter, job.RequiredAfter = 0, end, end, end, start
				if err := st.DB().Create(&job).Error; err != nil {
					t.Fatal(err)
				}
				if err := p.scanHistorical(ctx, cfg, row.Provider); err != nil {
					t.Fatal(err)
				}
				if err := st.DB().First(&job, job.ID).Error; err != nil || job.State != "completed" || !job.CoverageAfter.Equal(cursor) {
					t.Fatal("existing observations were lost or refreshed", job, err)
				}
			}
			var saved model.Transaction
			if err := st.DB().First(&saved, "event_id=?", row.EventID).Error; err != nil || !saved.SecondPrecision {
				t.Fatal("missed a payment reported at the start of the cursor second", err)
			}
		})
	}
}
