package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"litepay/internal/amount"
	"litepay/internal/model"
)

type benchFixture struct {
	st          *Store
	readyTrade  string
	paidTrade   string
	paidOrderID uint
	readyOrder  model.Order
}

func setupBenchStore(b *testing.B, seedOrders int) *benchFixture {
	b.Helper()
	dbPath := filepath.Join(b.TempDir(), "bench.db")
	st, err := Open(dbPath)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })

	ctx := context.Background()
	now := time.Now()
	if err := st.ScanResult(ctx, "binance", now.Add(-2*time.Second), nil); err != nil {
		b.Fatal(err)
	}
	if err := st.ScanResult(ctx, "okx", now.Add(-2*time.Second), nil); err != nil {
		b.Fatal(err)
	}

	// Seed realistic historical orders, attempts, transactions, callbacks, and slots.
	f := &benchFixture{st: st}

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
		if i%2 == 1 {
			prov = "okx"
		}
		created := now.Add(-time.Duration(seedOrders-i) * time.Minute)
		exp := created.Add(30 * time.Minute)
		if status == model.Ready || status == model.Pending {
			exp = now.Add(25 * time.Minute)
		}
		o := model.Order{
			TradeNo:     fmt.Sprintf("trade-%06d", i),
			OutTradeNo:  fmt.Sprintf("out-%06d", i),
			Name:        "Benchmark Product",
			OriginUnits: int64(10+i) * amount.Scale,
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
			o.Receiver = "uid-1001"
			o.PayUnits = o.OriginUnits + int64(i%900)*1000
			o.Precision = 3
			o.SelectedAt = &sel
			o.SelectionChanges = 1
			o.LastSelectionAt = &sel
			o.NextExpiryCheckAt = exp.Add(LateVisibilityWindow)
		}
		if status == model.Paid {
			paidAt := created.Add(20 * time.Second)
			o.PaidAt = &paidAt
		}
		orders = append(orders, o)
	}

	if err := st.db.CreateInBatches(&orders, 200).Error; err != nil {
		b.Fatal(err)
	}

	attempts := make([]model.PaymentAttempt, 0, seedOrders)
	slots := make([]model.Slot, 0, seedOrders)
	txs := make([]model.Transaction, 0, seedOrders)
	callbacks := make([]model.Callback, 0, seedOrders)
	notifyLogs := make([]model.NotifyLog, 0, seedOrders)

	for i := range orders {
		o := &orders[i]
		if o.Status == model.Ready && f.readyTrade == "" {
			f.readyTrade = o.TradeNo
			f.readyOrder = *o
		}
		if o.Status == model.Paid && f.paidTrade == "" {
			f.paidTrade = o.TradeNo
			f.paidOrderID = o.ID
		}
		if o.SelectedAt != nil {
			attempts = append(attempts, model.PaymentAttempt{
				OrderID:     o.ID,
				Provider:    o.Provider,
				Receiver:    o.Receiver,
				Currency:    o.Currency,
				Units:       o.PayUnits,
				Precision:   o.Precision,
				SelectedAt:  *o.SelectedAt,
				ExpiresAt:   o.ExpiresAt,
				SettleUntil: o.ExpiresAt.Add(LateVisibilityWindow),
				CreatedAt:   *o.SelectedAt,
			})
			var owner *uint
			if o.Status == model.Ready {
				id := o.ID
				owner = &id
			}
			slots = append(slots, model.Slot{
				Provider:  o.Provider,
				Currency:  o.Currency,
				Units:     o.PayUnits,
				OrderID:   owner,
				ExpiresAt: o.ExpiresAt,
			})
		}
		if o.Status == model.Paid && o.PaidAt != nil {
			oid := o.ID
			txs = append(txs, model.Transaction{
				Provider:   o.Provider,
				EventID:    fmt.Sprintf("ev-%06d", i),
				Reference:  fmt.Sprintf("ref-%06d", i),
				Receiver:   o.Receiver,
				Currency:   o.Currency,
				Units:      o.PayUnits,
				OccurredAt: *o.PaidAt,
				State:      model.Confirmed,
				Reason:     "claimed",
				OrderID:    &oid,
				UpdatedAt:  *o.PaidAt,
			})
			deliv := o.PaidAt.Add(2 * time.Second)
			cb := model.Callback{
				OrderID:      o.ID,
				State:        "delivered",
				Attempts:     1,
				AttemptLimit: 5,
				NextAt:       *o.PaidAt,
				DeliveredAt:  &deliv,
				UpdatedAt:    deliv,
			}
			queued := len(callbacks)%10 == 0
			if queued {
				cb.State = "queued"
				cb.DeliveredAt = nil
				cb.Attempts = 0
			}
			callbacks = append(callbacks, cb)
			if !queued {
				notifyLogs = append(notifyLogs, model.NotifyLog{
					OrderID:    o.ID,
					Attempt:    1,
					StatusCode: 200,
					Success:    true,
					CreatedAt:  deliv,
				})
			}
		}
	}
	if err := st.db.CreateInBatches(&attempts, 200).Error; err != nil {
		b.Fatal(err)
	}
	if err := st.db.CreateInBatches(&slots, 200).Error; err != nil {
		b.Fatal(err)
	}
	if err := st.db.CreateInBatches(&txs, 200).Error; err != nil {
		b.Fatal(err)
	}
	if err := st.db.CreateInBatches(&callbacks, 200).Error; err != nil {
		b.Fatal(err)
	}
	if err := st.db.CreateInBatches(&notifyLogs, 200).Error; err != nil {
		b.Fatal(err)
	}
	var queued, slotCount int64
	if err := st.db.Model(&model.Callback{}).Where("state='queued' AND delivered_at IS NULL").Count(&queued).Error; err != nil || queued == 0 {
		b.Fatalf("benchmark fixture has no queued callbacks: count=%d err=%v", queued, err)
	}
	if err := st.db.Model(&model.Slot{}).Count(&slotCount).Error; err != nil || slotCount == 0 {
		b.Fatalf("benchmark fixture has no slots: count=%d err=%v", slotCount, err)
	}
	return f
}

func BenchmarkStoreGetByTradeNo(b *testing.B) {
	f := setupBenchStore(b, 2000)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := f.st.GetByTradeNo(ctx, f.readyTrade); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStoreGetByTradeNoParallel(b *testing.B) {
	f := setupBenchStore(b, 2000)
	ctx := context.Background()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := f.st.GetByTradeNo(ctx, f.readyTrade); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkStoreOrderStatusReads(b *testing.B) {
	f := setupBenchStore(b, 2000)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		o, err := f.st.GetByTradeNo(ctx, f.readyTrade)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := f.st.OrderCallbackState(ctx, o.ID); err != nil {
			b.Fatal(err)
		}
		if _, err := f.st.CancellationReviewSummary(ctx, o.ID); err != nil {
			b.Fatal(err)
		}
		if _, err := f.st.Cursor(ctx, o.Provider); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStoreOrderStatusReadsParallel(b *testing.B) {
	f := setupBenchStore(b, 2000)
	ctx := context.Background()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			o, err := f.st.GetByTradeNo(ctx, f.readyTrade)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := f.st.OrderCallbackState(ctx, o.ID); err != nil {
				b.Fatal(err)
			}
			if _, err := f.st.CancellationReviewSummary(ctx, o.ID); err != nil {
				b.Fatal(err)
			}
			if _, err := f.st.Cursor(ctx, o.Provider); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkStoreCreate(b *testing.B) {
	f := setupBenchStore(b, 500)
	ctx := context.Background()
	exp := time.Now().Add(30 * time.Minute)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := f.st.Create(ctx, model.Order{
			TradeNo:     fmt.Sprintf("bench-create-t-%d", i),
			OutTradeNo:  fmt.Sprintf("bench-create-o-%d", i),
			Name:        "Item",
			OriginUnits: 10 * amount.Scale,
			NotifyURL:   "https://shop.example/notify",
			ReturnURL:   "https://shop.example/return",
			ExpiresAt:   exp,
			Reselect:    true,
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStoreSelect(b *testing.B) {
	f := setupBenchStore(b, 500)
	ctx := context.Background()
	exp := time.Now().Add(30 * time.Minute)
	// Allocate a fresh slot on every iteration, even for long runs. Keep
	// setup outside the timer and vary the price range between batches.
	const batchSize = 2000
	b.ResetTimer()
	for start := 0; start < b.N; start += batchSize {
		b.StopTimer()
		trades := make([]string, min(batchSize, b.N-start))
		for j := range trades {
			i := start + j
			trades[j] = fmt.Sprintf("bench-sel-t-%d", i)
			if _, err := f.st.Create(ctx, model.Order{
				TradeNo:     trades[j],
				OutTradeNo:  fmt.Sprintf("bench-sel-o-%d", i),
				Name:        "Item",
				OriginUnits: int64(20+start/batchSize*50+j%50) * amount.Scale,
				NotifyURL:   "https://shop.example/notify",
				ReturnURL:   "https://shop.example/return",
				ExpiresAt:   exp,
				Reselect:    true,
			}); err != nil {
				b.Fatal(err)
			}
		}
		b.StartTimer()
		for _, tn := range trades {
			if _, err := f.st.Select(ctx, tn, "binance", "USDT", "uid-1001", 3, 1000, 1000, 900, 300); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.StopTimer()
	var count int64
	if err := f.st.DB().Raw("SELECT count(*) FROM payment_attempts a JOIN orders o ON o.id=a.order_id WHERE o.trade_no LIKE 'bench-sel-t-%'").Scan(&count).Error; err != nil || count != int64(b.N) {
		b.Fatalf("expected %d allocations, got %d err=%v", b.N, count, err)
	}
}

func BenchmarkStoreDashboardSnapshot(b *testing.B) {
	f := setupBenchStore(b, 2000)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := f.st.DashboardSnapshot(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStoreListOrders(b *testing.B) {
	f := setupBenchStore(b, 2000)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := f.st.ListOrders(ctx, OrderFilter{Status: model.Paid, Page: 1, PageSize: 50}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStoreOrderDetail(b *testing.B) {
	f := setupBenchStore(b, 2000)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := f.st.OrderDetail(ctx, f.paidTrade); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStoreProviderSuccessStats(b *testing.B) {
	f := setupBenchStore(b, 2000)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := f.st.ProviderSuccessStats(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStoreProcess(b *testing.B) {
	f := setupBenchStore(b, 1000)
	ctx := context.Background()
	now := time.Now()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tx := model.Transaction{
			Provider:   "binance",
			EventID:    fmt.Sprintf("bench-proc-%d", i),
			Reference:  fmt.Sprintf("bench-ref-%d", i),
			Receiver:   "uid-1001",
			Currency:   "USDT",
			Units:      999999999 + int64(i),
			OccurredAt: now,
			State:      model.Confirmed,
		}
		if _, err := f.st.Process(ctx, tx, ""); err != nil {
			b.Fatal(err)
		}
	}
}
