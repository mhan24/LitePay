package store

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
)

func BenchmarkReturnToSelection(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	ctx := b.Context()
	o, err := s.Create(ctx, model.Order{TradeNo: "reselect", OutTradeNo: "reselect", OriginUnits: 10_000_000, Reselect: true, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		b.Fatal(err)
	}
	choose := func(curr string) *model.Order {
		b.Helper()
		got, err := s.Select(ctx, o.TradeNo, "okx", curr, "receiver", 2, 10000, 10000, 99, 120)
		if err != nil || got.Currency != curr {
			b.Fatal(got, err)
		}
		return got
	}
	reset := func() {
		if err := s.DB().Exec("UPDATE orders SET selection_changes=2,last_selection_at=NULL WHERE id=?", o.ID).Error; err != nil {
			b.Fatal(err)
		}
	}
	choose("USDT")
	reset()
	choose("USDC")
	curr := "USDT"
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		reset()
		b.StartTimer()
		choose(curr)
		if curr == "USDT" {
			curr = "USDC"
		} else {
			curr = "USDT"
		}
	}
}

func BenchmarkNewReceipt(b *testing.B) {
	for _, state := range []string{model.Confirmed, model.Unconfirmed} {
		b.Run(state, func(b *testing.B) {
			s, err := Open(":memory:")
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			tx := model.Transaction{Provider: "okx", Receiver: "receiver", Currency: "USDT", Units: 10_000_000, OccurredAt: time.Now(), State: state}
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				i++
				tx.EventID = fmt.Sprint(i)
				tx.Reference = tx.EventID
				if _, err := s.Process(b.Context(), tx, ""); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkRequeueCallback(b *testing.B) {
	f := setupBenchStore(b, 1000)
	ctx := b.Context()
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		if err := f.st.DB().Exec("UPDATE callbacks SET state='exhausted',delivered_at=NULL,lease_until=NULL WHERE order_id=?", f.paidOrderID).Error; err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := f.st.RetryCallback(ctx, f.paidTrade, "operator", "verified timeout", 5); err != nil {
			b.Fatal(err)
		}
	}
}

func TestReturnToSelectionRestoresQuoteAndKeepsExpiryCheck(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "restore-quote")
	ctx := t.Context()
	quoted := o.SelectedAt.Add(-time.Minute)
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Updates(map[string]any{"rate_usd": "7.1123", "rate_at": quoted}).Error; err != nil {
		t.Fatal(err)
	}
	allowSelectionFixture(t, s, o.TradeNo)
	if _, err := s.Select(ctx, o.TradeNo, "okx", "USDC", "other", 2, 10000, 10000, 99, 120); err != nil {
		t.Fatal(err)
	}
	recheck := o.ExpiresAt.Add(time.Hour)
	if err := s.DB().Model(o).Update("next_expiry_check_at", recheck).Error; err != nil {
		t.Fatal(err)
	}
	allowSelectionFixture(t, s, o.TradeNo)
	got, err := s.Select(ctx, o.TradeNo, o.Provider, o.Currency, o.Receiver, 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.GetByTradeNo(ctx, o.TradeNo)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []*model.Order{got, stored} {
		if row.RateUSD != "7.1123" || row.RateAt == nil || !row.RateAt.Equal(quoted) || row.PayUnits != o.PayUnits || row.SelectedAt == nil || !row.SelectedAt.Equal(*o.SelectedAt) || !row.NextExpiryCheckAt.Equal(recheck) || row.SelectionChanges != 3 {
			t.Fatal(row)
		}
	}
}

func TestRequeueMissingCallbackLeavesNoAudit(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "missing-callback")
	if got, err := s.Process(t.Context(), evidence(o, "payment"), ""); err != nil || got != "paid" {
		t.Fatal(got, err)
	}
	if err := s.DB().Delete(&model.Callback{}, "order_id=?", o.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RetryCallback(t.Context(), o.TradeNo, "operator", "missing delivery", 5); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal(err)
	}
	var n int64
	if err := s.DB().Model(&model.CallbackRecovery{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func BenchmarkReusedAmount(b *testing.B) {
	for _, n := range []int{1, 1000, 100000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s, err := Open(":memory:")
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			now := time.Now().UTC().Truncate(time.Second)
			if err := s.DB().Exec(`INSERT INTO orders(id,trade_no,out_trade_no,origin_units,status) VALUES(1,'t','o',10000000,'READY')`).Error; err != nil {
				b.Fatal(err)
			}
			if err := s.DB().Exec(`WITH RECURSIVE seq(i) AS (VALUES(0) UNION ALL SELECT i+1 FROM seq WHERE i+1<?)
				INSERT INTO payment_attempts(order_id,provider,receiver,currency,units,selected_at,expires_at,settle_until)
				SELECT i+1,'okx','receiver','USDT',10000000,datetime(?,'-'||i||' hours'),datetime(?,'-'||i||' hours'),? FROM seq`, n, now.Add(-time.Minute), now.Add(time.Minute), now.Add(time.Hour)).Error; err != nil {
				b.Fatal(err)
			}
			for _, reason := range []string{"matched", "no_match"} {
				b.Run(reason, func(b *testing.B) {
					tx := model.Transaction{Provider: "okx", Receiver: "receiver", Currency: "USDT", Units: 10000000, OccurredAt: now}
					if reason == "no_match" {
						tx.OccurredAt = now.Add(2 * time.Minute)
					}
					for b.Loop() {
						_, o, got, err := matchAttemptAt(s.DB(), tx, false, now)
						if err != nil || (reason == "matched" && (got != "" || o.ID != 1)) || (reason == "no_match" && got != reason) {
							b.Fatal(o.ID, got, err)
						}
					}
				})
			}
		})
	}
}

func BenchmarkIdleProvider(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	ctx := b.Context()
	if err := s.DB().Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<100000)
		INSERT INTO orders(trade_no,out_trade_no,origin_units,status,provider) SELECT 't'||i,'o'||i,10000000,'READY','okx' FROM seq`).Error; err != nil {
		b.Fatal(err)
	}
	if err := s.DB().Exec(`INSERT INTO payment_attempts(order_id,provider,receiver,currency,units,selected_at,expires_at,settle_until)
		SELECT id,provider,'receiver','USDT',10000000+id,datetime('now'),datetime('now','+1 hour'),datetime('now','+49 hours') FROM orders`).Error; err != nil {
		b.Fatal(err)
	}
	if err := s.ScanResult(ctx, "binance", time.Now(), nil); err != nil {
		b.Fatal(err)
	}
	b.Run("due", func(b *testing.B) {
		for b.Loop() {
			if due, err := s.ScanDue(ctx, "binance"); err != nil || due {
				b.Fatal(due, err)
			}
		}
	})
	b.Run("earliest", func(b *testing.B) {
		for b.Loop() {
			if t, err := s.EarliestReadySelection(ctx, "binance"); err != nil || !t.IsZero() {
				b.Fatal(t, err)
			}
		}
	})
	b.Run("queue", func(b *testing.B) {
		for b.Loop() {
			if err := s.QueueSettlementScan(ctx, "binance", "receiver", time.Minute); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestPollingFollowsAllIssuedInstructions(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "switch-platform")
	if err := s.ScanResult(ctx, "binance", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.ScanResult(ctx, "bybit", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	allowSelectionFixture(t, s, o.TradeNo)
	if _, err := s.Select(ctx, o.TradeNo, "okx", "USDT", "new-receiver", 2, 10000, 10000, 99, 120); err != nil {
		t.Fatal(err)
	}
	gen := s.WriteGen()
	if err := s.QueueSettlementScan(ctx, "binance", "different", 0); err != nil || s.WriteGen() != gen {
		t.Fatal(err, gen, s.WriteGen())
	}
	if due, err := s.ScanDue(ctx, "bybit"); err != nil || due {
		t.Fatal(due, err)
	}
	if due, err := s.ScanDue(ctx, o.Provider); err != nil || !due {
		t.Fatal(due, err)
	}
	if earliest, err := s.EarliestReadySelection(ctx, o.Provider); err != nil || !earliest.Equal(*o.SelectedAt) {
		t.Fatal(earliest, err)
	}
	if err := s.QueueSettlementScan(ctx, o.Provider, o.Receiver, 0); err != nil {
		t.Fatal(err)
	}
	if job, err := s.NextHistoricalScan(ctx, o.Provider); err != nil || job.OrderID != o.ID || job.Receiver != o.Receiver {
		t.Fatal(job, err)
	}
}
