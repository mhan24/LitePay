package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func setupReviewedOrders(b *testing.B, n int) *Store {
	b.Helper()
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close() })
	for _, q := range []string{
		fmt.Sprintf(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<%d)
			INSERT INTO orders(id,trade_no,out_trade_no,origin_units,status)
			SELECT i,'trade-'||i,'out-'||i,10000000,'PAID' FROM seq`, n),
		`INSERT INTO transactions(provider,event_id,order_id,state,units)
			SELECT 'okx',trade_no,id,'confirmed',origin_units FROM orders`,
		`INSERT INTO cancellation_reviews(order_id,provider,event_id,state,review_generation,resolved_at,operator,reason,refund_reference)
			SELECT o.id,'okx',o.trade_no,'refund_recorded',g.generation,'2026-01-01','admin','checked',o.out_trade_no
			FROM orders o CROSS JOIN gateway_recoveries g WHERE g.id=1`,
		`INSERT INTO cancellation_review_audits(review_id,generation,operator,reason,refund_reference)
			SELECT id,review_generation,operator,reason,refund_reference FROM cancellation_reviews`,
	} {
		if err := s.DB().Exec(q).Error; err != nil {
			b.Fatal(err)
		}
	}
	return s
}

// Vary the order on each lookup. The merchant sync path always reads SQLite.
func BenchmarkCancellationReviewByReference(b *testing.B) {
	for _, n := range []int{10, 10000, 100000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := setupReviewedOrders(b, n)
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				i = i%n + 1
				summary, err := s.CancellationReviewByReference(b.Context(), fmt.Sprint("trade-", i), fmt.Sprint("out-", i))
				if err != nil || summary.Total != 1 || !summary.Current() {
					b.Fatal(summary, err)
				}
			}
		})
	}
}

func BenchmarkStoreQueueStats(b *testing.B) {
	f := setupBenchStore(b, 2000)
	b.ReportAllocs()
	for b.Loop() {
		stats, err := f.st.QueueStats(b.Context())
		if err != nil || stats.FinalReviewWaiting != 0 {
			b.Fatal(stats, err)
		}
	}
}

func BenchmarkStoreQueueStatsAfterWrite(b *testing.B) {
	f := setupBenchStore(b, 2000)
	b.ReportAllocs()
	for b.Loop() {
		if err := f.st.ScanResult(b.Context(), "binance", time.Now(), nil); err != nil {
			b.Fatal(err)
		}
		stats, err := f.st.QueueStats(b.Context())
		if err != nil || stats.FinalReviewWaiting != 0 {
			b.Fatal(stats, err)
		}
	}
}

// Workers keep polling even when all notifications have been delivered.
func BenchmarkIdleCallbackPoll(b *testing.B) {
	s := setupReviewedOrders(b, 1)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := s.ReserveCallback(b.Context(), 5, 10); !errors.Is(err, gorm.ErrRecordNotFound) {
			b.Fatal(err)
		}
	}
}

func BenchmarkQueueStatsBetweenPolls(b *testing.B) {
	s := setupReviewedOrders(b, 10000)
	if _, err := s.QueueStats(b.Context()); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := s.ReserveCallback(b.Context(), 5, 10); !errors.Is(err, gorm.ErrRecordNotFound) {
			b.Fatal(err)
		}
		if q, err := s.QueueStats(b.Context()); err != nil || q.CancellationReviewWaiting != 0 {
			b.Fatal(q, err)
		}
	}
}

func BenchmarkRecordRefund(b *testing.B) {
	s := setupReviewedOrders(b, 1000)
	for _, q := range []string{
		`UPDATE cancellation_reviews SET state='open' WHERE id=1`,
		`DELETE FROM cancellation_review_audits WHERE review_id=1`,
		`INSERT INTO payment_attempts(order_id,provider,receiver,currency,units,selected_at,expires_at,settle_until)
		 VALUES(1,'okx','receiver','USDT',10000000,'2026-01-01','2026-01-03','2026-01-05')`,
		`INSERT INTO transactions(provider,event_id,attempt_id,state,units,receiver,currency,occurred_at)
		 VALUES('okx','extra',1,'confirmed',10000000,'receiver','USDT','2026-01-02')`,
		`INSERT INTO cancellation_reviews(order_id,provider,event_id,state) VALUES(1,'okx','extra','open')`,
	} {
		if err := s.DB().Exec(q).Error; err != nil {
			b.Fatal(err)
		}
	}
	for _, id := range []string{"trade-1", "extra"} {
		b.Run(id, func(b *testing.B) {
			for b.Loop() {
				if err := s.RecordCancellationRefund(b.Context(), "trade-1", "okx", id, "admin", "voucher", "verified"); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				if err := s.DB().Exec(`UPDATE cancellation_reviews SET state='open' WHERE order_id=1;
					DELETE FROM cancellation_review_audits WHERE review_id IN (SELECT id FROM cancellation_reviews WHERE order_id=1)`).Error; err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}

func TestRefundMustStillOwnSavedAttempt(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "saved-owner")
	other := readyOrder(t, s, "other-owner")
	receipt := evidence(o, "late")
	if err := s.Cancel(ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if reason, err := s.Process(ctx, receipt, ""); err != nil || reason != "order_closed" {
		t.Fatal(reason, err)
	}
	for _, change := range []string{
		"UPDATE transactions SET attempt_id=NULL",
		"UPDATE transactions SET attempt_id=(SELECT id FROM payment_attempts WHERE order_id=?)",
		"UPDATE transactions SET order_id=?",
		"UPDATE payment_attempts SET recovered_from_event='missing'",
		"UPDATE payment_attempts SET units=(SELECT units FROM transactions), selected_at='2000-01-01' WHERE order_id=?",
	} {
		tx := s.DB().Begin()
		args := []any{}
		if strings.Contains(change, "?") {
			args = append(args, other.ID)
		}
		if err := tx.Exec(change, args...).Error; err != nil {
			t.Fatal(err)
		}
		st := &Store{db: tx}
		err := st.RecordCancellationRefund(ctx, o.TradeNo, receipt.Provider, receipt.EventID, "admin", "proof", "checked")
		var n int64
		if queryErr := tx.Table("cancellation_review_audits").Count(&n).Error; queryErr != nil || n != 0 || err == nil {
			t.Fatal(change, err, n, queryErr)
		}
		if err := tx.Rollback().Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, receipt.Provider, receipt.EventID, "admin", "proof", "checked"); err != nil {
		t.Fatal(err)
	}
}
