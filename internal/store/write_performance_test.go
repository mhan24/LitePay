package store

import (
	"fmt"
	"testing"
	"time"

	"litepay/internal/model"
)

// A merchant outage can leave many notifications eligible at the same instant.
// Reserve a different order on each iteration without timing fixture creation.
func BenchmarkReserveCallbackBacklog(b *testing.B) {
	for _, n := range []int{1000, 100000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s, err := Open(":memory:")
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			if err := s.DB().Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
				INSERT INTO orders(id,trade_no,out_trade_no,origin_units,status)
				SELECT i,'trade-'||i,'out-'||i,10000000,'PAID' FROM seq`, n).Error; err != nil {
				b.Fatal(err)
			}
			if err := s.DB().Exec(`INSERT INTO callbacks(order_id,state,attempts,next_at)
				SELECT id,'queued',0,? FROM orders`, time.Now().Add(-time.Hour)).Error; err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				if i == n {
					b.StopTimer()
					if err := s.DB().Exec("UPDATE callbacks SET attempts=0,state='queued',next_at=?", time.Now().Add(-time.Hour)).Error; err != nil {
						b.Fatal(err)
					}
					i = 0
					b.StartTimer()
				}
				i++
				task, order, err := s.ReserveCallback(b.Context(), 5, 60)
				if err != nil || order.ID != uint(i) || task.OrderID != order.ID || task.Attempts != 1 {
					b.Fatal(i, task, order, err)
				}
			}
		})
	}
}

func BenchmarkScanResult(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	b.ReportAllocs()
	for b.Loop() {
		if err := s.ScanResult(b.Context(), "binance", time.Now(), nil); err != nil {
			b.Fatal(err)
		}
	}
}

// Recheck for additional receipts when a merchant closes an order.
func BenchmarkUnclaimedReceipts(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	order, err := s.Create(b.Context(), model.Order{TradeNo: "closing", OutTradeNo: "closing", OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		b.Fatal(err)
	}
	order, err = s.Select(b.Context(), order.TradeNo, "okx", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		b.Fatal(err)
	}
	if err := s.Cancel(b.Context(), order.TradeNo); err != nil {
		b.Fatal(err)
	}
	order, err = s.GetByTradeNo(b.Context(), order.TradeNo)
	if err != nil {
		b.Fatal(err)
	}
	within := order.SelectedAt.Add(time.Second)
	outside := order.SelectedAt.Add(-time.Hour)
	if err := s.DB().Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<100000)
		INSERT INTO transactions(provider,event_id,state,receiver,currency,units,occurred_at)
		SELECT 'okx','ev-'||i,'confirmed','receiver','USDT',?,
			CASE WHEN i%10000=0 THEN ? ELSE ? END FROM seq`, order.PayUnits, within, outside).Error; err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := collectUnclaimedCancellationReceipts(s.DB(), *order); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	var attached, reviews int64
	if err := s.DB().Raw(`SELECT count(*) FROM transactions
		WHERE event_id LIKE 'ev-%' AND attempt_id IS NOT NULL`).Scan(&attached).Error; err != nil {
		b.Fatal(err)
	}
	if err := s.DB().Model(&model.CancellationReview{}).Where("order_id=?", order.ID).Count(&reviews).Error; err != nil {
		b.Fatal(err)
	}
	if attached != 10 || reviews != 10 {
		b.Fatalf("expected 10 matched receipts and reviews, got attached=%d reviews=%d", attached, reviews)
	}
}

// A batch import can leave a whole priority queue with the same update time.
// Complete each selected job so every timed dispatch must find a new one.
func BenchmarkHistoricalDispatch(b *testing.B) {
	for _, n := range []int{1000, 100000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s, err := Open(":memory:")
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			if err := s.DB().Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
				INSERT INTO historical_scans(id,provider,state,priority,updated_at)
				SELECT i,'okx','pending',1,? FROM seq`, n, time.Now()).Error; err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				if i == n {
					b.StopTimer()
					if err := s.DB().Exec("UPDATE historical_scans SET state='pending'").Error; err != nil {
						b.Fatal(err)
					}
					i = 0
					b.StartTimer()
				}
				i++
				job, err := s.NextHistoricalScan(b.Context(), "okx")
				if err != nil || job.ID != uint(i) {
					b.Fatal(i, job, err)
				}
				if err := s.DB().Exec("UPDATE historical_scans SET state='completed' WHERE id=?", job.ID).Error; err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkRepeatHistoricalRequest(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	order, err := s.Create(b.Context(), model.Order{TradeNo: "request", OutTradeNo: "request", OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		b.Fatal(err)
	}
	if _, err = s.Select(b.Context(), order.TradeNo, "okx", "USDT", "receiver", 2, 10000, 10000, 99, 120); err != nil {
		b.Fatal(err)
	}
	if err := s.DB().Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<100000)
		INSERT INTO historical_scans(provider,attempt_id,state,priority,updated_at)
		SELECT 'okx',i,'completed',1,? FROM seq`, time.Now()).Error; err != nil {
		b.Fatal(err)
	}
	if err := s.RequestHistoricalScan(b.Context(), order.TradeNo, "operator", "first request"); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := s.RequestHistoricalScan(b.Context(), order.TradeNo, "operator", "repeated request"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReplayByReference(b *testing.B) {
	f := setupBenchStore(b, 1000)
	var t model.Transaction
	if err := f.st.DB().First(&t, "order_id=?", f.paidOrderID).Error; err != nil {
		b.Fatal(err)
	}
	t.OrderID, t.Reason = nil, ""
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		i++
		t.EventID = fmt.Sprintf("repeat-%d", i)
		if reason, err := f.st.Process(b.Context(), t, f.paidTrade); err != nil || reason != model.Ambiguous {
			b.Fatal(reason, err)
		}
	}
	var count int64
	if err := f.st.DB().Raw("SELECT count(*) FROM transactions WHERE provider=? AND reference=? AND reason='duplicate_reference'", t.Provider, t.Reference).Scan(&count).Error; err != nil || count != int64(b.N) {
		b.Fatalf("expected %d repeats by reference, got %d err=%v", b.N, count, err)
	}
}

func BenchmarkRepairLegacyAttempts(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	for _, stmt := range []string{
		`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<1000)
		INSERT INTO orders(id,trade_no,out_trade_no,origin_units,status,expires_at)
		SELECT i,'trade-'||i,'out-'||i,10000000,'READY','2024-01-02' FROM seq`,
		`INSERT INTO transactions(provider,event_id,receiver,currency,units,state,occurred_at)
		SELECT 'okx',trade_no,'receiver','USDT',origin_units+id,'pending','2024-01-01' FROM orders`,
		`INSERT INTO confirmation_tasks(provider,event_id,order_id,deadline,state)
		SELECT 'okx',trade_no,id,'2024-01-04','pending' FROM orders`,
	} {
		if err := s.DB().Exec(stmt).Error; err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		if err := s.DB().Exec("DELETE FROM payment_attempts").Error; err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := migratePaymentAttempts(s.DB()); err != nil {
			b.Fatal(err)
		}
	}
	var count int64
	if err := s.DB().Model(&model.PaymentAttempt{}).Count(&count).Error; err != nil || count != 1000 {
		b.Fatal(count, err)
	}
}

func BenchmarkCallbackDelivery(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	if err := s.DB().Exec("INSERT INTO orders(id,trade_no,out_trade_no,origin_units,status) VALUES(1,'trade','out',10000000,'PAID')").Error; err != nil {
		b.Fatal(err)
	}
	if err := s.DB().Exec("INSERT INTO callbacks(order_id,state,attempts,next_at) VALUES(1,'queued',0,?)", time.Now()).Error; err != nil {
		b.Fatal(err)
	}
	ctx := b.Context()
	for b.Loop() {
		task, _, err := s.ReserveCallback(ctx, 100000000, 10)
		if err != nil {
			b.Fatal(err)
		}
		if ok, err := s.CallbackCanSend(ctx, *task); err != nil || !ok {
			b.Fatal(ok, err)
		}
		if err := s.FinishCallback(ctx, *task, 503, false, "retry", 0); err != nil {
			b.Fatal(err)
		}
	}
}
