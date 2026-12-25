package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"

	"litepay/internal/amount"
	"litepay/internal/model"
)

func TestFastReadCacheLinearizability(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "linearizable.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now()
	o, err := st.Create(ctx, model.Order{
		TradeNo:     "lin-trade-1",
		OutTradeNo:  "lin-out-1",
		Name:        "Item",
		OriginUnits: 10 * amount.Scale,
		NotifyURL:   "https://shop.example/notify",
		ReturnURL:   "https://shop.example/return",
		ExpiresAt:   now.Add(time.Hour),
		Reselect:    true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Prime all read caches.
	if got, err := st.GetByTradeNo(ctx, o.TradeNo); err != nil || got.Status != model.Pending {
		t.Fatalf("primed GetByTradeNo: %+v, %v", got, err)
	}
	if snap, err := st.OrderStatusSnapshot(ctx, o.TradeNo); err != nil || snap.Order.Status != model.Pending {
		t.Fatalf("primed OrderStatusSnapshot: %+v, %v", snap, err)
	}
	if page, err := st.ListOrders(ctx, OrderFilter{Page: 1, PageSize: 10}); err != nil || len(page.Orders) != 1 {
		t.Fatalf("primed ListOrders: %+v, %v", page, err)
	}
	if detail, err := st.OrderDetail(ctx, o.TradeNo); err != nil || detail.Order.Status != model.Pending {
		t.Fatalf("primed OrderDetail: %+v, %v", detail, err)
	}
	if stats, err := st.ProviderSuccessStats(ctx); err != nil || stats["binance"].Paid != 0 {
		t.Fatalf("primed ProviderSuccessStats: %+v, %v", stats, err)
	}

	// 1. Store write method must immediately invalidate cached reads.
	if _, err := st.Select(ctx, o.TradeNo, "binance", "USDT", "uid-1", 2, 10000, 10000, 99, 120); err != nil {
		t.Fatal(err)
	}
	if snap, err := st.OrderStatusSnapshot(ctx, o.TradeNo); err != nil || snap.Order.Status != model.Ready || snap.Order.Provider != "binance" {
		t.Fatalf("after Select: %+v, %v", snap, err)
	}

	// 2. Direct s.DB().Exec and s.DB().Transaction mutations must immediately invalidate cache.
	if err := st.DB().Transaction(func(tx *gorm.DB) error {
		return tx.Model(&model.Order{}).Where("id = ?", o.ID).Update("name", "Updated-In-Tx").Error
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetByTradeNo(ctx, o.TradeNo); err != nil || got.Name != "Updated-In-Tx" {
		t.Fatalf("after direct tx update: %+v, %v", got, err)
	}
	if err := st.DB().Exec("UPDATE orders SET name = ? WHERE id = ?", "Updated-Direct-Exec", o.ID).Error; err != nil {
		t.Fatal(err)
	}
	if snap, err := st.OrderStatusSnapshot(ctx, o.TradeNo); err != nil || snap.Order.Name != "Updated-Direct-Exec" {
		t.Fatalf("after direct exec update: %+v, %v", snap, err)
	}

	// 3. ScanResult immediately invalidates Cursor cache.
	if cur, err := st.Cursor(ctx, "binance"); err != nil || !cur.LastSuccess.IsZero() {
		t.Fatalf("initial cursor: %+v, %v", cur, err)
	}
	if err := st.ScanResult(ctx, "binance", time.Now().Add(-time.Second), nil); err != nil {
		t.Fatal(err)
	}
	if cur, err := st.Cursor(ctx, "binance"); err != nil || cur.LastSuccess.IsZero() {
		t.Fatalf("updated cursor: %+v, %v", cur, err)
	}

	// 4. Close must invalidate cache so reads fail instead of serving stale data.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetByTradeNo(ctx, o.TradeNo); err == nil {
		t.Fatal("expected error after Close, got nil")
	}
	if _, err := st.OrderStatusSnapshot(ctx, o.TradeNo); err == nil {
		t.Fatal("expected error after Close, got nil")
	}
}

func TestFastOrderStatusIncludesSharedRefundedDisputeReview(t *testing.T) {
	ctx := t.Context()
	st, err := Open(filepath.Join(t.TempDir(), "shared-refund-review.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if !st.useFastRead() {
		t.Fatal("file-backed store did not enable its fast read path")
	}
	first, second := readyOrder(t, st, "shared-status-first"), readyOrder(t, st, "shared-status-second")
	receipt := model.Transaction{
		Provider: first.Provider, EventID: "shared-status-refund", Reference: "shared-status-refund",
		Receiver: first.Receiver, Currency: first.Currency, Units: first.PayUnits,
		OccurredAt: *first.SelectedAt, State: model.Ambiguous, Reason: "multiple_orders",
	}
	if err := st.DB().Create(&receipt).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&[]model.DisputeCandidate{
		{Provider: receipt.Provider, EventID: receipt.EventID, OrderID: first.ID},
		{Provider: receipt.Provider, EventID: receipt.EventID, OrderID: second.ID},
	}).Error; err != nil {
		t.Fatal(err)
	}
	recovery, err := st.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&model.CancellationDisputeAudit{
		OrderID: first.ID, Provider: receipt.Provider, EventID: receipt.EventID,
		Generation: recovery.Generation, Outcome: "refunded", Operator: "admin",
		Reference: "external-refund", Reason: "verified the shared receipt",
	}).Error; err != nil {
		t.Fatal(err)
	}
	want, err := st.CancellationReviewSummary(ctx, second.ID)
	if err != nil || !want.Current() || want.Status() != "refund_recorded" {
		t.Fatalf("shared refund summary: %+v err=%v", want, err)
	}
	status, err := st.OrderStatusSnapshot(ctx, second.TradeNo)
	if err != nil || status.Order.Status != model.Ready || status.Review != want || !status.Review.Current() {
		t.Fatalf("fast order status disagreed with the review summary: status=%+v want=%+v err=%v", status.Review, want, err)
	}
}
