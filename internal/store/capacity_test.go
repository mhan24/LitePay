package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"litepay/internal/amount"
	"litepay/internal/model"
)

func TestContinuousSamePriceCapacity(t *testing.T) {
	for _, n := range []int{100, 500, 1000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s := testStore(t)
			ctx := context.Background()
			used := map[int64]bool{}
			fine := 0
			start := time.Now()
			for i := 0; i < n; i++ {
				no := fmt.Sprintf("capacity-%d", i)
				o := readyOrder(t, s, no)
				if used[o.PayUnits] || o.PayUnits < 10*amount.Scale || o.PayUnits > 10*amount.Scale+990000 {
					t.Fatal("reused or enlarged price envelope", o.PayUnits)
				}
				used[o.PayUnits] = true
				if o.Precision == 6 {
					fine++
				}
				if _, err := s.Process(ctx, evidence(o, fmt.Sprintf("capacity-deposit-%d", i)), ""); err != nil {
					t.Fatal(err)
				}
			}
			var slots, claims, callbacks int64
			s.DB().Model(&model.Slot{}).Count(&slots)
			s.DB().Model(&model.Transaction{}).Where("order_id IS NOT NULL").Count(&claims)
			s.DB().Model(&model.Callback{}).Count(&callbacks)
			if slots != int64(n) || claims != int64(n) || callbacks != int64(n) || n > 100 && fine == 0 {
				t.Fatal(slots, claims, callbacks, fine)
			}
			t.Logf("%d paid same-price orders; %.1f ms/order; fine instructions=%d; 48-hour tiers retained=%d", n, float64(time.Since(start).Microseconds())/1000/float64(n), fine, slots)
		})
	}
}

func TestReselectionAbuseCannotGrowPool(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	o := readyOrder(t, s, "abuse")
	// Keep the entire burst inside the throttle window even on slow race runners.
	// allowSelectionFixture below explicitly advances the permitted-change phase.
	if err := s.DB().Model(&model.Order{}).Where("id = ?", o.ID).Update("last_selection_at", time.Now().Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	for range 1000 {
		if _, err := s.Select(ctx, o.TradeNo, "binance", "USDC", "receiver", 2, 10000, 10000, 99, 120); !errors.Is(err, ErrSelectionThrottled) {
			t.Fatal(err)
		}
	}
	var attempts, slots int64
	s.DB().Model(&model.PaymentAttempt{}).Count(&attempts)
	s.DB().Model(&model.Slot{}).Count(&slots)
	if attempts != 1 || slots != 1 {
		t.Fatal("burst consumed slots", attempts, slots)
	}
	var usdc int64
	for change := 1; change < MaxSelectionChanges; change++ {
		allowSelectionFixture(t, s, o.TradeNo)
		currency := "USDC"
		if change%2 == 0 {
			currency = "USDT"
		}
		next, err := s.Select(ctx, o.TradeNo, "binance", currency, "receiver", 2, 10000, 10000, 99, 120)
		if err != nil {
			t.Fatal(err)
		}
		if currency == "USDT" && next.PayUnits != o.PayUnits {
			t.Fatal("return to old method allocated again")
		}
		if currency == "USDC" {
			if usdc != 0 && usdc != next.PayUnits {
				t.Fatal("USDC instruction changed")
			}
			usdc = next.PayUnits
		}
	}
	allowSelectionFixture(t, s, o.TradeNo)
	if _, err := s.Select(ctx, o.TradeNo, "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120); !errors.Is(err, ErrSelectionLimit) {
		t.Fatal("lifetime switch limit missing", err)
	}
	s.DB().Model(&model.PaymentAttempt{}).Count(&attempts)
	s.DB().Model(&model.Slot{}).Count(&slots)
	if attempts != 2 || slots != 2 {
		t.Fatal("switch loop consumed tiers", attempts, slots)
	}
	// Idempotent retries of the current choice remain valid after hitting the switch limit.
	current, _ := s.GetByTradeNo(ctx, o.TradeNo)
	if _, err := s.Select(ctx, o.TradeNo, current.Provider, current.Currency, current.Receiver, 2, 10000, 10000, 99, 120); err != nil {
		t.Fatal(err)
	}
}

func TestPerOrderInstructionLimit(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "unique-limit")
	for i := 1; i < MaxPaymentAttempts; i++ {
		allowSelectionFixture(t, s, o.TradeNo)
		if _, err := s.Select(ctx, o.TradeNo, "binance", "USDT", fmt.Sprint("receiver-", i), 2, 10000, 10000, 99, 120); err != nil {
			t.Fatal(err)
		}
	}
	allowSelectionFixture(t, s, o.TradeNo)
	if _, err := s.Select(ctx, o.TradeNo, "binance", "USDT", "excess-receiver", 2, 10000, 10000, 99, 120); err == nil {
		t.Fatal("unique instruction cap missing")
	}
	var n int64
	s.DB().Model(&model.Slot{}).Where("order_id = ?", o.ID).Count(&n)
	if n != MaxPaymentAttempts {
		t.Fatal(n)
	}
}

func TestFiniteAmountEnvelopeFailsWithoutPartialReservation(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	for i := range 3 {
		no := fmt.Sprint("finite-", i)
		_, err := s.Create(ctx, model.Order{TradeNo: no, OutTradeNo: no, OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Select(ctx, no, "binance", "USDT", "receiver", 6, 1, 1, 1, 120)
		if (i < 2 && err != nil) || (i == 2 && err == nil) {
			t.Fatal(i, err)
		}
	}
	var slots, attempts int64
	s.DB().Model(&model.Slot{}).Count(&slots)
	s.DB().Model(&model.PaymentAttempt{}).Count(&attempts)
	o, err := s.GetByTradeNo(ctx, "finite-2")
	if err != nil || slots != 2 || attempts != 2 || o.Status != model.Pending || o.SelectionChanges != 0 {
		t.Fatal(slots, attempts, o, err)
	}
}

// 不同 (provider, currency) 的金额档位必须相互隔离：Slot 复合主键含 provider/currency，
// A 平台占用的金额不得顶高 B 平台、B 币种同额订单的应付金额。
func TestAllocationIsolatesProviderAndCurrency(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	base := int64(10 * amount.Scale) // 10.00
	step := int64(10000)             // 0.01

	createOrder(t, s, "iso-binance-usdt", base)
	first, err := s.Select(ctx, "iso-binance-usdt", "binance", "USDT", "receiver", 2, step, step, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	createOrder(t, s, "iso-okx-usdt", base)
	second, err := s.Select(ctx, "iso-okx-usdt", "okx", "USDT", "receiver", 2, step, step, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if second.PayUnits != first.PayUnits {
		t.Fatalf("跨平台档位污染：okx/USDT 分配到 %d，应为 %d", second.PayUnits, first.PayUnits)
	}
	createOrder(t, s, "iso-binance-usdc", base)
	third, err := s.Select(ctx, "iso-binance-usdc", "binance", "USDC", "receiver", 2, step, step, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if third.PayUnits != first.PayUnits {
		t.Fatalf("跨币种档位污染：binance/USDC 分配到 %d，应为 %d", third.PayUnits, first.PayUnits)
	}
}

func TestLegacyAmountPreservesCoarseStepAboveMallMinimum(t *testing.T) {
	s := testStore(t)
	expired := model.Slot{Provider: "binance", Currency: "USDT", Units: amount.MinMall, ExpiresAt: time.Now().Add(-time.Minute)}
	if err := s.DB().Create(&expired).Error; err != nil {
		t.Fatal(err)
	}
	for i, want := range []int64{120, 190, amount.MinMall} {
		no := fmt.Sprint("legacy-grid-", i)
		createOrder(t, s, no, 50)
		o, err := s.Select(t.Context(), no, "binance", "USDT", "receiver", 6, 70, 1, 2, 120)
		if err != nil || o.PayUnits != want {
			t.Fatalf("selection %d: got %v, want units %d: %v", i, o, want, err)
		}
	}
}

func TestAllocationPreservesUndatedReservations(t *testing.T) {
	const base = 10 * amount.Scale
	for _, tc := range []struct {
		name       string
		step, want int64
		offset     int
		held       []int64
	}{
		{"coarse", 10000, base + 10000, 2, []int64{base}},
		{"fine", 10000, base + 2, 1, []int64{base, base + 1, base + 10000}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			for _, units := range tc.held {
				if err := s.DB().Exec("INSERT INTO slots(provider,currency,units) VALUES('binance','USDT',?)", units).Error; err != nil {
					t.Fatal(err)
				}
			}
			createOrder(t, s, "undated-hold", base)
			o, err := s.Select(t.Context(), "undated-hold", "binance", "USDT", "receiver", 2, tc.step, base, tc.offset, 120)
			if err != nil || o.PayUnits != tc.want {
				t.Fatalf("want %d, got %+v, %v", tc.want, o, err)
			}
			var held int64
			if err := s.DB().Model(&model.Slot{}).Where("expires_at IS NULL AND order_id IS NULL").Count(&held).Error; err != nil || held != int64(len(tc.held)) {
				t.Fatal(held, err)
			}
		})
	}
}

func TestFineSlotFindsFirstGapAcrossFullPrefixes(t *testing.T) {
	s := testStore(t)
	db := s.DB()
	const base, size = int64(8000000), int64(600)
	now := time.Now()
	seed := `WITH RECURSIVE seq(n) AS (VALUES(0) UNION ALL SELECT n+1 FROM seq WHERE n+1<?)
		INSERT INTO slots(provider,currency,units,expires_at) SELECT 'okx','USDT',?+n,? FROM seq`
	if err := db.Exec(seed, size, base, now.Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	find := func(want int64) {
		t.Helper()
		got, err := firstFineSlot(db, "okx", "USDT", base, base+size-1, now)
		if want == 0 && !errors.Is(err, sql.ErrNoRows) || want != 0 && err != nil || got != want {
			t.Fatalf("first gap: got %d (%v), want %d", got, err, want)
		}
	}
	find(0)
	for _, offset := range []int64{size - 1, 191, 64, 63, 1, 0} {
		if err := db.Exec("DELETE FROM slots WHERE units=?", base+offset).Error; err != nil {
			t.Fatal(err)
		}
		find(base + offset)
	}
	// An expired detached key is reusable even when all smaller keys are held.
	if err := db.Exec("UPDATE slots SET expires_at=? WHERE units=?", now.Add(-time.Nanosecond), base+205).Error; err != nil {
		t.Fatal(err)
	}
	got, err := firstFineSlot(db, "okx", "USDT", base+200, base+220, now)
	if err != nil || got != base+205 {
		t.Fatal(got, err)
	}
}

func BenchmarkAllocateSlot(b *testing.B) {
	const base = 10 * amount.Scale
	for _, tc := range []struct {
		name       string
		first, end int
		fillCoarse bool
		want       int64
	}{
		{"free_base", 1, 100000, false, base},
		{"dense_prefix", 0, 100000, true, base + 100001},
		{"unrelated_expired", 0, 100000, true, base + 100001},
		{"expired_inside", 0, 100000, true, base + 99999},
		{"full_envelope", 0, 990000, false, 0},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s, err := Open(":memory:")
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			now := time.Now()
			if err := s.DB().Exec(`WITH RECURSIVE t(n) AS (
				VALUES(?) UNION ALL SELECT n+1 FROM t WHERE n<?
			) INSERT INTO slots(provider,currency,units,expires_at) SELECT 'binance','USDT',?+n,? FROM t`, tc.first, tc.end, base, now.Add(time.Hour)).Error; err != nil {
				b.Fatal(err)
			}
			if tc.fillCoarse {
				if err := s.DB().Exec(`WITH RECURSIVE t(n) AS (
					VALUES(0) UNION ALL SELECT n+10000 FROM t WHERE n<990000
				) INSERT OR IGNORE INTO slots(provider,currency,units,expires_at) SELECT 'binance','USDT',?+n,? FROM t`, base, now.Add(time.Hour)).Error; err != nil {
					b.Fatal(err)
				}
			}
			switch tc.name {
			case "unrelated_expired":
				err = s.DB().Exec("INSERT INTO slots(provider,currency,units,expires_at) VALUES('okx','USDT',?,?)", base, now.Add(-time.Hour)).Error
			case "expired_inside":
				err = s.DB().Exec("UPDATE slots SET expires_at=? WHERE provider='binance' AND currency='USDT' AND units=?", now.Add(-time.Nanosecond), tc.want).Error
			}
			if err != nil {
				b.Fatal(err)
			}
			order := model.Order{ID: 1, ExpiresAt: now.Add(time.Hour)}
			b.ReportAllocs()
			for b.Loop() {
				units, _, err := allocateSlot(s.DB(), order, "binance", "USDT", base, base+990000, 10000, 2, 120, now)
				if units != tc.want || (err != nil) != (tc.want == 0) {
					b.Fatalf("units=%d err=%v", units, err)
				}
				if tc.name == "expired_inside" {
					if err := s.DB().Exec("UPDATE slots SET order_id=NULL,expires_at=? WHERE order_id=1", now.Add(-time.Nanosecond)).Error; err != nil {
						b.Fatal(err)
					}
				} else if units > 0 {
					if err := s.DB().Delete(&model.Slot{}, "order_id=?", order.ID).Error; err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

func TestFineSlotExpiryProbeBoundaries(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second).Add(123 * time.Nanosecond)
	for _, backlog := range []int{0, 62, 63, 64, 100} {
		t.Run(fmt.Sprint(backlog), func(t *testing.T) {
			db := testStore(t).DB()
			if err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<100)
				INSERT INTO slots(provider,currency,units,expires_at)
				SELECT 'okx','USDT',i,? FROM n UNION ALL SELECT 'other','USDT',i,? FROM n WHERE i<=?`,
				now.Add(time.Hour), now.Add(-time.Hour), backlog).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(`UPDATE slots SET expires_at=CASE units WHEN 1 THEN NULL WHEN 2 THEN ? WHEN 3 THEN ? WHEN 4 THEN ? ELSE ? END,
				order_id=CASE WHEN units=3 THEN 1 END WHERE provider='okx' AND units<=5`,
				now, now.Add(-time.Hour), now.Add(time.Nanosecond), now.Add(-time.Nanosecond).In(time.FixedZone("historic", 19800)).String()).Error; err != nil {
				t.Fatal(err)
			}
			for _, want := range []int64{5, 4} {
				got, err := firstFineSlot(db, "okx", "USDT", 1, 100, now)
				if err != nil || got != want {
					t.Fatal(got, want, err)
				}
				if err := db.Exec("DELETE FROM slots WHERE provider='okx' AND units=4").Error; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestFineSlotProbeIgnoresUnrelatedExpiredBacklog(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	db := testStore(t).DB()
	if err := db.Exec(`WITH RECURSIVE n(i) AS (
		SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i<63
	) INSERT INTO slots(provider,currency,units,expires_at)
	SELECT 'other','USDT',1000+i,? FROM n`, now.Add(-2*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`WITH RECURSIVE n(i) AS (
		SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i<9
	) INSERT INTO slots(provider,currency,units,expires_at)
	SELECT 'okx','USDT',100+i,? FROM n`, now.Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	var probed int
	if err := db.Raw(`SELECT count(*) FROM (
		SELECT provider,currency,units,expires_at FROM slots INDEXED BY idx_detached_slot_day
		WHERE order_id IS NULL AND `+expiryKey+`<=julianday(?) LIMIT 64) WHERE provider='okx'`, now).Scan(&probed).Error; err != nil {
		t.Fatal(err)
	}
	if probed != 0 {
		t.Fatalf("test setup put %d target rows inside the bounded expiry probe", probed)
	}
	got, err := firstFineSlot(db, "okx", "USDT", 100, 109, now)
	if err != nil || got != 100 {
		t.Fatalf("expired target slot was hidden by unrelated backlog: got=%d err=%v", got, err)
	}
}
