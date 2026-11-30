package server

import (
	"context"
	"github.com/gin-gonic/gin"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/paymentdb"
	"litepay/internal/settings"
	"litepay/internal/store"
	"litepay/internal/worker"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGatewayRestoreReplaysIndependentClosedJournalBeforeAcceptingPayment(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "live.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { st.Close() }()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Server.CancelSyncRequired = true
	cfg.Binance.APIKey = "key"
	cfg.Binance.APISecret = "secret"
	cfg.Checkout.Binance.UID = "receiver"
	build := func() (*gin.Engine, *settings.Manager, *worker.Poller) {
		mgr := settings.New(cfg, st)
		if err := mgr.Load(ctx); err != nil {
			t.Fatal(err)
		}
		p := verifiedPoller(t, mgr, st)
		engine, err := New(mgr, st, p)
		if err != nil {
			t.Fatal(err)
		}
		return engine, mgr, p
	}
	engine, mgr, poller := build()
	var handler atomic.Pointer[gin.Engine]
	handler.Store(engine)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.Load().ServeHTTP(w, r) }))
	defer gateway.Close()
	_, err = st.Create(ctx, model.Order{TradeNo: "restore-trade", OutTradeNo: "restore-mall", OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Select(ctx, "restore-trade", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120); err != nil {
		t.Fatal(err)
	}
	st.ScanResult(ctx, "binance", time.Now(), nil)
	archive := filepath.Join(root, "before.db")
	if _, err := paymentdb.Snapshot(ctx, path, archive); err != nil {
		t.Fatal(err)
	}
	merchant := filepath.Join(root, "merchant.db")
	seedCanceledMerchant(t, merchant, gateway.URL, mgr.Get().BEpusdt.APIToken, [][2]string{{"restore-trade", "restore-mall"}})
	bridge, journal := openTestBridge(t, merchant, filepath.Join(root, "bridge.db"), gateway)
	checkBridgeCycle(t, bridge, true)
	assertJournalValue(t, journal, "SELECT outcome FROM cancellations", "closed")
	canceled, _ := st.GetByTradeNo(ctx, "restore-trade")
	if canceled.Status != model.Canceled {
		t.Fatal(canceled)
	}
	original, _ := st.Recovery(ctx)
	if !original.Acknowledged {
		t.Fatal("initial reconciliation never acknowledged")
	}
	st.Close()
	if _, err := paymentdb.Restore(ctx, archive, filepath.Join(root, "restored.db")); err != nil {
		t.Fatal(err)
	}
	st, err = store.Open(filepath.Join(root, "restored.db"))
	if err != nil {
		t.Fatal(err)
	}
	engine, mgr, poller = build()
	handler.Store(engine)
	restored, _ := st.Recovery(ctx)
	if restored.Generation == original.Generation || restored.Acknowledged {
		t.Fatal(restored)
	}
	rolledBack, _ := st.GetByTradeNo(ctx, "restore-trade")
	if rolledBack.Status != model.Ready {
		t.Fatal("fixture failed to restore cancellation", rolledBack)
	}
	if w := signedCreateRequest(t, engine, mgr.Get(), map[string]any{"order_id": "paused", "amount": 1, "notify_url": "https://shop.example/notify", "redirect_url": "https://shop.example/"}); !strings.Contains(w.Body.String(), "暂停接单") {
		t.Fatal("restored gateway accepted creation", w.Body.String())
	}
	if w := getRequest(engine, "/readyz"); w.Code != 503 {
		t.Fatal(w.Code)
	}
	if w := getRequest(engine, "/pay/restore-trade"); w.Code != 503 || strings.Contains(w.Body.String(), "复制金额") {
		t.Fatal("payment instructions exposed during recovery")
	}
	if err = poller.Scan(ctx, "binance"); err != nil {
		t.Fatal("paused scanner should not contact exchange", err)
	}
	n := worker.NewNotifier(mgr, st)
	if did, e := n.Deliver(ctx); did || e != nil {
		t.Fatal("notifications escaped recovery hold", did, e)
	}
	assertJournalValue(t, journal, "SELECT outcome FROM cancellations", "closed")
	checkBridgeCycle(t, bridge, true)
	assertJournalValue(t, journal, "SELECT count(*) FROM epoch_receipts", 2)
	canceled, _ = st.GetByTradeNo(ctx, "restore-trade")
	if canceled.Status != model.Canceled {
		t.Fatal("old journal success suppressed recovery replay", canceled)
	}
	primeScanners(t, poller, mgr)
	if w := getRequest(engine, "/readyz"); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var callbacks int64
	st.DB().Model(&model.Callback{}).Count(&callbacks)
	if callbacks != 0 {
		t.Fatal("canceled order notified")
	}
}
