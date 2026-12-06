//go:build visual

package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/store"
)

// TestVisualReview runs the normal HTTP routes against synthetic data and an
// in-memory database. No merchant callbacks or exchange workers are started.
func TestVisualReview(t *testing.T) {
	output := os.Getenv("VISUAL_OUT")
	if !filepath.IsAbs(output) {
		t.Fatal("set VISUAL_OUT to an absolute output directory")
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Username, cfg.Admin.Password = "demo", "visual-review-only"
	cfg.Binance.APIKey, cfg.Binance.APISecret = "fixture", "fixture"
	cfg.Checkout.Binance.UID = "900000001"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, id := range []string{"1001", "1002"} {
		order := model.Order{
			TradeNo: "DEMO-GATEWAY-" + id, OutTradeNo: "DEMO-SHOP-20261130-" + id,
			Name: "演示商品", OriginUnits: 24801000, Reselect: true,
			CreatedAt: now.Truncate(time.Hour), ExpiresAt: now.Add(15 * time.Minute),
		}
		if _, err := st.Create(t.Context(), order); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Cancel(t.Context(), "DEMO-GATEWAY-1002"); err != nil {
		t.Fatal(err)
	}
	longID := func(prefix string) string { return prefix + strings.Repeat("7", maxOrderIDBytes-len(prefix)) }
	longOrder, err := st.Create(t.Context(), model.Order{
		TradeNo: longID("DEMO-GATEWAY-"), OutTradeNo: longID("DEMO-SHOP-"),
		Name: "长订单号演示商品", OriginUnits: 24801000, CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(15 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Each receipt gets the exact amount and receiver reserved by the real store.
	selectOrder := func(id string, units int64) *model.Order {
		t.Helper()
		order, err := st.Create(t.Context(), model.Order{
			TradeNo: "DEMO-GATEWAY-" + id, OutTradeNo: "DEMO-SHOP-20261130-" + id,
			Name: "演示商品", OriginUnits: units, ExpiresAt: now.Add(15 * time.Minute),
		})
		if err != nil {
			t.Fatal(err)
		}
		order, err = st.Select(t.Context(), order.TradeNo, "binance", "USDT", cfg.Checkout.Binance.UID, 2, 10000, 10000, 99, 120)
		if err != nil {
			t.Fatal(err)
		}
		return order
	}
	receive := func(order *model.Order) error {
		_, err := st.Process(t.Context(), model.Transaction{
			EventID: "DEMO-RECEIPT-" + order.TradeNo, Provider: order.Provider, Receiver: order.Receiver,
			Currency: order.Currency, Units: order.PayUnits, OccurredAt: time.Now(), State: model.Confirmed,
		}, "")
		return err
	}
	paid := selectOrder("1003", 27000000)
	for i, id := range []string{"1004", "1005"} {
		order := selectOrder(id, int64(28+i)*1000000)
		if err := st.Cancel(t.Context(), order.TradeNo); err != nil {
			t.Fatal(err)
		}
		if err := receive(order); err != nil {
			t.Fatal(err)
		}
		if id == "1005" {
			if err := st.RecordCancellationRefund(t.Context(), order.TradeNo, order.Provider, "DEMO-RECEIPT-"+order.TradeNo,
				"demo", "DEMO-REFUND-1005", "已核对演示凭证"); err != nil {
				t.Fatal(err)
			}
			// A restored historical record can refer to a prior recovery generation.
			if err := st.DB().Model(&model.CancellationReview{}).Where("order_id=?", order.ID).Update("review_generation", "previous-demo-generation").Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	settling := selectOrder("1006", 30000000)
	if err := st.DB().Model(settling).Update("expires_at", now.Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	// Model an exchange receipt arriving between the transfer form's initial GET
	// and the browser's first status poll. Both HTTP responses use the normal routes.
	var paidReceipt sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		engine.ServeHTTP(w, r)
		if r.URL.Path == "/pay/"+paid.TradeNo {
			paidReceipt.Do(func() {
				if err := receive(paid); err != nil {
					t.Error(err)
				}
			})
		}
	}))
	defer server.Close()
	cmd := exec.CommandContext(t.Context(), "node", "../../scripts/visual-review.cjs", server.URL, output, longOrder.TradeNo, longOrder.OutTradeNo)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}
