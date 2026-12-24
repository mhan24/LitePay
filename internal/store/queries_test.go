package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
)

func TestDashboardReadsCountsAndRowsFromOneSnapshot(t *testing.T) {
	ctx := t.Context()
	st, err := Open(filepath.Join(t.TempDir(), "dashboard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	o := readyOrder(t, st, "dashboard")
	if _, err := st.Process(ctx, evidence(o, "receipt"), ""); err != nil {
		t.Fatal(err)
	}
	// Commit delivery between the queue count and the dashboard list queries.
	changed := false
	if err := st.DB().Callback().Query().Before("gorm:query").Register("test:dashboard_delivery", func(db *gorm.DB) {
		if changed || db.Statement.Table != "integration_healths" {
			return
		}
		changed = true
		if err := st.DB().Exec("UPDATE callbacks SET state='delivered', delivered_at=? WHERE order_id=?", time.Now(), o.ID).Error; err != nil {
			t.Fatal(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	first, err := st.DashboardSnapshot(ctx)
	if err != nil || !changed || first.Queues.CallbackWaiting != 1 || len(first.Callbacks) != 1 {
		t.Fatalf("mixed callback count and list: %+v, changed=%t, err=%v", first, changed, err)
	}
	next, err := st.DashboardSnapshot(ctx)
	if err != nil || next.Queues.CallbackWaiting != 0 || len(next.Callbacks) != 0 {
		t.Fatalf("delivery missing on next read: %+v, err=%v", next, err)
	}
}

func TestDashboardOmitsCallbacksHeldForRefund(t *testing.T) {
	ctx := t.Context()
	st := testStore(t)
	o := readyOrder(t, st, "refund-alert")
	if _, err := st.Process(ctx, evidence(o, "early-deposit"), ""); err != nil {
		t.Fatal(err)
	}
	task, _, err := st.ReserveCallback(ctx, 1, 15)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishCallback(ctx, *task, 503, false, "unavailable", 0); err != nil {
		t.Fatal(err)
	}
	snap, err := st.DashboardSnapshot(ctx)
	if err != nil || snap.ExhaustedCallbacks != 1 || len(snap.Callbacks) != 1 {
		t.Fatalf("ordinary exhausted callback missing: %+v, %v", snap, err)
	}
	if _, err := st.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("paid cancellation accepted")
	}
	checkHeld := func() {
		t.Helper()
		snap, err := st.DashboardSnapshot(ctx)
		if err != nil || snap.Queues.CancellationReviewWaiting != 1 || snap.Queues.CallbackReview != 0 ||
			snap.Queues.CallbackWaiting != 0 || snap.ExhaustedCallbacks != 0 || len(snap.Callbacks) != 0 {
			t.Errorf("held callback visible as pending notification or retry: %+v, %v", snap, err)
		}
	}
	checkHeld()
	// An older journal may retain the exhausted state. The cancellation
	// review still fences both automatic delivery and manual retry.
	if err := st.DB().Exec("UPDATE callbacks SET state='exhausted' WHERE order_id=?", o.ID).Error; err != nil {
		t.Fatal(err)
	}
	checkHeld()
}

func TestOrderDetailReadsPaymentAndOrderFromOneSnapshot(t *testing.T) {
	ctx := t.Context()
	st, err := Open(filepath.Join(t.TempDir(), "detail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	o := readyOrder(t, st, "detail")
	changed := false
	if err := st.DB().Callback().Query().Before("gorm:query").Register("test:detail_payment", func(db *gorm.DB) {
		if changed || db.Statement.Table != "transactions" {
			return
		}
		changed = true
		if _, err := st.Process(ctx, evidence(o, "concurrent-receipt"), ""); err != nil {
			t.Fatal(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	first, err := st.OrderDetail(ctx, o.TradeNo)
	if err != nil || !changed || first.Order.Status != model.Ready || len(first.Transactions) != 0 || len(first.Callbacks) != 0 {
		t.Fatalf("detail crossed payment commit: %+v, changed=%t, err=%v", first, changed, err)
	}
	next, err := st.OrderDetail(ctx, o.TradeNo)
	if err != nil || next.Order.Status != model.Paid || len(next.Transactions) != 1 || len(next.Callbacks) != 1 {
		t.Fatalf("payment missing on next read: %+v, err=%v", next, err)
	}
}

func TestOrderStatusReadsCallbackAndOrderFromOneSnapshot(t *testing.T) {
	ctx := t.Context()
	st, err := Open(filepath.Join(t.TempDir(), "status.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	o := readyOrder(t, st, "status")
	changed := false
	if err := st.DB().Callback().Query().Before("gorm:query").Register("test:status_payment", func(db *gorm.DB) {
		if changed || db.Statement.Table != "callbacks" {
			return
		}
		changed = true
		if _, err := st.Process(ctx, evidence(o, "status-receipt"), ""); err != nil {
			t.Fatal(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	first, err := st.OrderStatusSnapshot(ctx, o.TradeNo)
	if err != nil || !changed || first.Order.Status != model.Ready || first.Callback.State != "" {
		t.Fatalf("status crossed payment commit: %+v, changed=%t, err=%v", first, changed, err)
	}
	next, err := st.OrderStatusSnapshot(ctx, o.TradeNo)
	if err != nil || next.Order.Status != model.Paid || next.Callback.State == "" {
		t.Fatalf("payment missing on next status read: %+v, err=%v", next, err)
	}
}

func TestOrderStatusKeepsRefundAndReceiptAmountsTogether(t *testing.T) {
	ctx := t.Context()
	st, err := Open(filepath.Join(t.TempDir(), "refund-status.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	o := readyOrder(t, st, "status-review")
	first := evidence(o, "first")
	if _, err := st.Process(ctx, first, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("paid order canceled")
	}
	if err := st.RecordCancellationRefund(ctx, o.TradeNo, first.Provider, first.EventID, "admin", "refund-first", "verified first refund"); err != nil {
		t.Fatal(err)
	}
	changed := false
	if err := st.DB().Callback().Query().Before("gorm:query").Register("test:additional_receipt", func(db *gorm.DB) {
		if _, ok := db.Statement.Dest.(*[]ReceiptAmount); !ok || changed {
			return
		}
		changed = true
		if result, err := st.Process(ctx, evidence(o, "second"), ""); err != nil || result != "additional_payment" {
			t.Fatal(result, err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	prev, err := st.OrderStatusSnapshot(ctx, o.TradeNo)
	if err != nil || !changed || !prev.Review.Current() || len(prev.Receipts) != 1 || prev.Receipts[0].Units != first.Units {
		t.Fatalf("refunded status included the later receipt: %+v, changed=%t, err=%v", prev, changed, err)
	}
	next, err := st.OrderStatusSnapshot(ctx, o.TradeNo)
	if err != nil || next.Review.Current() || len(next.Receipts) != 2 {
		t.Fatalf("additional deposit missing on next read: %+v, err=%v", next, err)
	}
	receipts, err := st.ConfirmedCancellationReceipts(ctx, o.ID)
	if err != nil || len(receipts) != 2 || receipts[0].EventID != first.EventID || receipts[1].EventID != "second" {
		t.Fatalf("full receipt list disagrees with status: %+v, err=%v", receipts, err)
	}
}

func TestReportCacheDoesNotExposeMutableFields(t *testing.T) {
	ctx := t.Context()
	st := testStore(t)
	o := readyOrder(t, st, "cached")
	if _, err := st.Process(ctx, evidence(o, "receipt"), ""); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Exec("UPDATE callbacks SET state='delivered', delivered_at=? WHERE order_id=?", time.Now(), o.ID).Error; err != nil {
		t.Fatal(err)
	}
	if st.WriteGen() == 0 {
		t.Fatal("test requires the read cache")
	}
	// A caller may modify its own copy. A second read must still see the
	// database values, including nested nullable fields.
	for i := 0; i < 2; i++ {
		page, err := st.ListOrders(ctx, OrderFilter{})
		if err != nil || len(page.Orders) != 1 {
			t.Fatal(page, err)
		}
		dashboard, err := st.DashboardSnapshot(ctx)
		if err != nil || len(dashboard.Orders) != 1 {
			t.Fatal(dashboard, err)
		}
		detail, err := st.OrderDetail(ctx, o.TradeNo)
		if err != nil || len(detail.Transactions) != 1 || len(detail.Callbacks) != 1 {
			t.Fatal(detail, err)
		}
		status, err := st.OrderStatusSnapshot(ctx, o.TradeNo)
		if err != nil {
			t.Fatal(err)
		}
		cb, err := st.OrderCallbackState(ctx, o.ID)
		if err != nil {
			t.Fatal(err)
		}
		for name, order := range map[string]model.Order{
			"page": page.Orders[0], "dashboard": dashboard.Orders[0], "detail": *detail.Order, "status": status.Order,
		} {
			if order.PaidAt == nil || order.PaidAt.IsZero() {
				t.Errorf("%s lost its payment time on read %d", name, i)
			} else {
				*order.PaidAt = time.Time{}
			}
		}
		for name, callback := range map[string]CallbackView{"callback": cb, "status": status.Callback, "detail": detail.Callbacks[0]} {
			if callback.DeliveredAt == nil || callback.DeliveredAt.IsZero() {
				t.Errorf("%s lost its delivery time on read %d", name, i)
			} else {
				callback.DeliveredAt.Time = time.Time{}
			}
		}
		if id := detail.Transactions[0].OrderID; id == nil || *id != o.ID {
			t.Errorf("cached receipt lost its order on read %d", i)
		} else {
			*id = 0
		}
	}
}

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
