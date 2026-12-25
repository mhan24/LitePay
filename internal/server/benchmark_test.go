package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"litepay/internal/amount"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/sign"
	"litepay/internal/store"
	"litepay/internal/worker"
)

type benchServerFixture struct {
	engine      *gin.Engine
	st          *store.Store
	mgr         *settings.Manager
	readyTrade  string
	paidTrade   string
	adminCookie *http.Cookie
	adminPath   string
}

func setupBenchServer(b *testing.B, seedOrders int) *benchServerFixture {
	b.Helper()
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.Cleanup(func() { slog.SetDefault(prevLogger) })

	dbPath := filepath.Join(b.TempDir(), "http-bench.db")
	st, err := store.Open(dbPath)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })

	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "bench-password"
	cfg.Server.BaseURL = "https://pay.example"
	cfg.Server.NotifyHosts = []string{"shop.example"}
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "uid-1001"
	cfg.OKX.APIKey = "okx-key"
	cfg.OKX.APISecret = "okx-secret"
	cfg.OKX.Passphrase = "okx-pass"
	cfg.Checkout.OKX.UID = "uid-2002"

	mgr := settings.New(cfg, st)
	ctx := context.Background()
	if err := mgr.Load(ctx); err != nil {
		b.Fatal(err)
	}

	poller := worker.NewPoller(mgr, st)
	poller.UseTestSource("binance", emptyScanner{"uid-1001"})
	poller.UseTestSource("okx", emptyScanner{"uid-2002"})
	for _, prov := range []string{"binance", "okx"} {
		for i := 0; i < 20; i++ {
			if err := poller.Scan(ctx, prov); err != nil {
				b.Fatal(err)
			}
			ready, err := poller.ProviderReady(ctx, mgr.Get(), prov)
			if err != nil {
				b.Fatal(err)
			}
			if ready {
				break
			}
		}
	}

	// Seed realistic database state.
	now := time.Now()
	orders := make([]model.Order, 0, seedOrders)
	for i := 0; i < seedOrders; i++ {
		status := model.Paid
		switch i % 10 {
		case 0:
			status = model.Ready
		case 1:
			status = model.Expired
		case 2:
			status = model.Canceled
		case 3:
			status = model.Pending
		}
		prov := "binance"
		uid := "uid-1001"
		if i%2 == 1 {
			prov = "okx"
			uid = "uid-2002"
		}
		created := now.Add(-time.Duration(seedOrders-i) * time.Minute)
		exp := created.Add(30 * time.Minute)
		if status == model.Ready || status == model.Pending {
			exp = now.Add(25 * time.Minute)
		}
		o := model.Order{
			TradeNo:     fmt.Sprintf("http-trade-%06d", i),
			OutTradeNo:  fmt.Sprintf("http-out-%06d", i),
			Name:        "Benchmark Product",
			OriginUnits: int64(10+i%50) * amount.Scale,
			Status:      status,
			ExpiresAt:   exp,
			NotifyURL:   "https://shop.example/notify",
			ReturnURL:   "https://shop.example/return",
			Reselect:    true,
			CreatedAt:   created,
			UpdatedAt:   created,
		}
		if status != model.Pending {
			sel := created.Add(5 * time.Second)
			o.Provider = prov
			o.Currency = "USDT"
			o.Receiver = uid
			o.PayUnits = o.OriginUnits + int64(i%900)*1000
			o.Precision = 3
			o.SelectedAt = &sel
			o.SelectionChanges = 1
			o.LastSelectionAt = &sel
			o.NextExpiryCheckAt = exp.Add(store.LateVisibilityWindow)
		}
		if status == model.Paid {
			paidAt := created.Add(20 * time.Second)
			o.PaidAt = &paidAt
		}
		orders = append(orders, o)
	}
	if err := st.DB().CreateInBatches(&orders, 200).Error; err != nil {
		b.Fatal(err)
	}

	var readyTrade, paidTrade string
	callbacks := make([]model.Callback, 0, seedOrders)
	for i := range orders {
		o := &orders[i]
		if o.Status == model.Ready && readyTrade == "" {
			readyTrade = o.TradeNo
		}
		if o.Status == model.Paid && paidTrade == "" {
			paidTrade = o.TradeNo
		}
		if o.Status == model.Paid && o.PaidAt != nil {
			deliv := o.PaidAt.Add(2 * time.Second)
			callbacks = append(callbacks, model.Callback{
				OrderID:      o.ID,
				State:        "delivered",
				Attempts:     1,
				AttemptLimit: 5,
				NextAt:       *o.PaidAt,
				DeliveredAt:  &deliv,
				UpdatedAt:    deliv,
			})
		}
	}
	if err := st.DB().CreateInBatches(&callbacks, 200).Error; err != nil {
		b.Fatal(err)
	}

	engine, err := New(mgr, st, poller)
	if err != nil {
		b.Fatal(err)
	}

	// Obtain admin session cookie.
	adminPath := mgr.Get().AdminPath()
	form := url.Values{"username": {mgr.Get().Admin.Username}, "password": {"bench-password"}}
	req := httptest.NewRequest("POST", adminPath+"/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther && w.Code != http.StatusFound && w.Code != http.StatusOK {
		b.Fatalf("admin login failed: %d %s", w.Code, w.Body.String())
	}
	var adminCookie *http.Cookie
	for _, ck := range w.Result().Cookies() {
		if ck.Name == adminCookieName {
			adminCookie = ck
		}
	}
	if adminCookie == nil {
		b.Fatal("missing admin session cookie")
	}

	return &benchServerFixture{
		engine:      engine,
		st:          st,
		mgr:         mgr,
		readyTrade:  readyTrade,
		paidTrade:   paidTrade,
		adminCookie: adminCookie,
		adminPath:   adminPath,
	}
}

func BenchmarkHTTPOrderStatus(b *testing.B) {
	f := setupBenchServer(b, 2000)
	// Bypass only the per-IP sliding window cap in this throughput benchmark by using a fresh Handlers route without rate-limit capping.
	cfg := f.mgr.Get()
	poller := worker.NewPoller(f.mgr, f.st)
	poller.UseTestSource("binance", emptyScanner{"uid-1001"})
	_ = poller.Scan(context.Background(), "binance")
	h := &Handlers{cfg: f.mgr, st: f.st, log: slog.New(slog.NewTextHandler(io.Discard, nil)), poller: poller}
	r := gin.New()
	r.GET("/api/order/status", h.OrderStatus)
	_ = cfg

	target := "/api/order/status?order_id=" + f.readyTrade
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
		if w.Code != http.StatusOK {
			b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
}

func BenchmarkHTTPOrderStatusParallel(b *testing.B) {
	f := setupBenchServer(b, 2000)
	poller := worker.NewPoller(f.mgr, f.st)
	poller.UseTestSource("binance", emptyScanner{"uid-1001"})
	_ = poller.Scan(context.Background(), "binance")
	h := &Handlers{cfg: f.mgr, st: f.st, log: slog.New(slog.NewTextHandler(io.Discard, nil)), poller: poller}
	r := gin.New()
	r.GET("/api/order/status", h.OrderStatus)

	target := "/api/order/status?order_id=" + f.readyTrade
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
			if w.Code != http.StatusOK {
				b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		}
	})
}

func BenchmarkHTTPCashierPage(b *testing.B) {
	f := setupBenchServer(b, 2000)
	// Create a pending order (needs provider selection -> exercises ProviderSuccessStats + provider readiness).
	ctx := context.Background()
	o, err := f.st.Create(ctx, model.Order{
		TradeNo:     "cashier-pending-trade",
		OutTradeNo:  "cashier-pending-out",
		Name:        "Pending Item",
		OriginUnits: 15 * amount.Scale,
		NotifyURL:   "https://shop.example/notify",
		ReturnURL:   "https://shop.example/return",
		ExpiresAt:   time.Now().Add(30 * time.Minute),
		Reselect:    true,
	})
	if err != nil {
		b.Fatal(err)
	}
	// Use distinct RemoteAddr per 50 calls to stay within per-order rate limit? Better: test full route via engine with a fresh non-rate-limited engine or direct route.
	poller := worker.NewPoller(f.mgr, f.st)
	poller.UseTestSource("binance", emptyScanner{"uid-1001"})
	poller.UseTestSource("okx", emptyScanner{"uid-2002"})
	_ = poller.Scan(ctx, "binance")
	_ = poller.Scan(ctx, "okx")
	r, err := New(f.mgr, f.st, poller)
	if err != nil {
		b.Fatal(err)
	}
	_ = r
	h := &Handlers{cfg: f.mgr, st: f.st, log: slog.New(slog.NewTextHandler(io.Discard, nil)), poller: poller}
	ginEngine := gin.New()
	ginEngine.GET("/pay/:trade_no", h.CashierPage)

	target := "/pay/" + o.TradeNo
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", target, nil)
		req.Header.Set("Accept", "application/json")
		ginEngine.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
}

func BenchmarkHTTPBEpusdtCreateOrder(b *testing.B) {
	f := setupBenchServer(b, 500)
	token := f.mgr.Get().BEpusdt.APIToken
	var seq atomic.Int64
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		n := seq.Add(1)
		payload := map[string]any{
			"order_id":     fmt.Sprintf("bench-order-%d", n),
			"amount":       json.Number("12.34"),
			"notify_url":   "https://shop.example/notify",
			"redirect_url": "https://shop.example/return",
			"fiat":         "USD",
		}
		payload["signature"] = sign.BEpusdtSignGeneric(payload, token)
		body, _ := json.Marshal(payload)
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/order/create-order", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		f.engine.ServeHTTP(w, req)
		var response struct {
			StatusCode int `json:"status_code"`
			Data       struct {
				TradeID string `json:"trade_id"`
			} `json:"data"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil ||
			response.StatusCode != http.StatusOK || response.Data.TradeID == "" {
			b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
}

func BenchmarkHTTPAdminDashboard(b *testing.B) {
	f := setupBenchServer(b, 2000)
	target := f.adminPath + "/"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", target, nil)
		req.Header.Set("Accept", "application/json")
		req.AddCookie(f.adminCookie)
		f.engine.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
}

func BenchmarkHTTPAdminOrders(b *testing.B) {
	f := setupBenchServer(b, 2000)
	target := f.adminPath + "/orders?status=PAID&page=1"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", target, nil)
		req.Header.Set("Accept", "application/json")
		req.AddCookie(f.adminCookie)
		f.engine.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
}
