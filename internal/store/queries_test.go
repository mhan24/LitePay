package store

import (
	"context"
	"testing"
	"time"

	"litepay/internal/model"
)

func TestStoreQueriesEncapsulation(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	for _, tc := range []struct {
		tradeNo string
		status  string
	}{
		{"q-pending", model.Pending},
		{"q-ready", model.Ready},
		{"q-paid", model.Paid},
		{"q-canceled", model.Canceled},
	} {
		if _, err := st.Create(ctx, model.Order{
			TradeNo:     tc.tradeNo,
			OutTradeNo:  "out-" + tc.tradeNo,
			OriginUnits: 10_000_000,
			Reselect:    true,
			ExpiresAt:   time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		if tc.status != model.Pending {
			if _, err := st.Select(ctx, tc.tradeNo, "binance", "USDT", "uid-1", 2, 10000, 10000, 99, 120); err != nil {
				t.Fatal(err)
			}
		}
		if tc.status == model.Paid || tc.status == model.Canceled {
			if err := st.DB().Model(&model.Order{}).Where("trade_no = ?", tc.tradeNo).Update("status", tc.status).Error; err != nil {
				t.Fatal(err)
			}
		}
	}

	allPage, err := st.ListOrders(ctx, OrderFilter{Page: 1, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(allPage.Orders) != 2 || !allPage.HasNext {
		t.Fatalf("expected 2 orders with HasNext=true, got %d (HasNext=%v)", len(allPage.Orders), allPage.HasNext)
	}

	paidPage, err := st.ListOrders(ctx, OrderFilter{Status: "paid", Page: 1, PageSize: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(paidPage.Orders) != 1 || paidPage.Orders[0].TradeNo != "q-paid" {
		t.Fatalf("expected only q-paid, got %+v", paidPage.Orders)
	}

	searchPage, err := st.ListOrders(ctx, OrderFilter{Query: "out-q-ready", Page: 1, PageSize: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(searchPage.Orders) != 1 || searchPage.Orders[0].TradeNo != "q-ready" {
		t.Fatalf("expected out-q-ready match, got %+v", searchPage.Orders)
	}

	snap, err := st.DashboardSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Orders) != 4 || !snap.CancelHealthMissing {
		t.Fatalf("unexpected dashboard snapshot: orders=%d cancelMissing=%v", len(snap.Orders), snap.CancelHealthMissing)
	}

	detail, err := st.OrderDetail(ctx, "q-ready")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Order.TradeNo != "q-ready" || len(detail.PaymentAttempts) != 1 {
		t.Fatalf("unexpected order detail: %+v", detail)
	}
}
