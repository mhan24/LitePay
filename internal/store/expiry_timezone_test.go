package store

import (
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"litepay/internal/model"
)

// Restore a file with the same offset-bearing timestamps the gateway wrote on
// its previous host, without changing the test process's local clock.
func TestRestoredExpiryAndDetachedAmountHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		path := filepath.Join(t.TempDir(), "restored.db")
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		_, offset := time.Now().Zone()
		oldZone := time.FixedZone("previous", offset-4*3600)
		pending := model.Order{TradeNo: "future", OutTradeNo: "future", OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour), Reselect: true}
		if _, err = s.Create(ctx, pending); err != nil {
			t.Fatal(err)
		}
		if err = s.DB().Exec("UPDATE orders SET expires_at=? WHERE trade_no=?", pending.ExpiresAt.In(oldZone), pending.TradeNo).Error; err != nil {
			t.Fatal(err)
		}
		old := readyOrder(t, s, "canceled")
		if _, err = s.CancelReference(ctx, old.TradeNo, old.OutTradeNo); err != nil {
			t.Fatal(err)
		}
		holdUntil := old.ExpiresAt.Add(LateVisibilityWindow)
		if err = s.DB().Exec("UPDATE slots SET expires_at=?", holdUntil.In(oldZone)).Error; err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		s, err = OpenExisting(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err = s.Expire(ctx, 0); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetByTradeNo(ctx, pending.TradeNo)
		if err != nil || got.Status != model.Pending {
			t.Fatalf("future order after restore: %v, %v", got, err)
		}
		time.Sleep(time.Until(holdUntil) - time.Hour)
		// The base is still within its hold. Fill the other coarse price to exercise fine allocation too.
		if next := readyOrder(t, s, "coarse"); next.PayUnits == old.PayUnits {
			t.Fatal("coarse allocation reused a held amount")
		}
		order := model.Order{TradeNo: "fine", OutTradeNo: "fine", OriginUnits: old.OriginUnits, ExpiresAt: time.Now().Add(time.Minute)}
		if _, err = s.Create(ctx, order); err != nil {
			t.Fatal(err)
		}
		fine, err := s.Select(ctx, order.TradeNo, "binance", "USDT", "receiver", 2, 10000, 10000, 1, 120)
		if err != nil || fine.PayUnits != old.PayUnits+1 {
			t.Fatalf("fine allocation: %v, %v", fine, err)
		}
		if err = s.Expire(ctx, 0); err != nil {
			t.Fatal(err)
		}
		var count int64
		if err = s.DB().Model(&model.Slot{}).Where("units=? AND order_id IS NULL", old.PayUnits).Count(&count).Error; err != nil || count != 1 {
			t.Fatal("cleanup removed an active cooldown", count, err)
		}
		time.Sleep(time.Until(holdUntil) - time.Nanosecond)
		if next := readyOrder(t, s, "last-nanosecond"); next.PayUnits == old.PayUnits {
			t.Fatal("amount released within the last millisecond")
		}
		time.Sleep(time.Nanosecond)
		if err = s.Expire(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if next := readyOrder(t, s, "at-deadline"); next.PayUnits == old.PayUnits {
			t.Fatal("amount released at its inclusive hold boundary")
		}
		time.Sleep(time.Nanosecond)
		if next := readyOrder(t, s, "released"); next.PayUnits != old.PayUnits {
			t.Fatal("expired amount remains unavailable")
		}
	})
}

func TestExpiryAtSameSecondAcrossLegacyFormats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		ctx := t.Context()
		time.Sleep(100 * time.Millisecond)
		target := time.Now().UTC()
		for name, raw := range map[string]string{
			"utc-short-fraction": target.Format("2006-01-02 15:04:05.999999999Z07:00"),
			"go-time-string":     target.In(time.FixedZone("CST", 8*3600)).String(),
			"rfc3339":            target.In(time.FixedZone("PST", -8*3600)).Format(time.RFC3339Nano),
		} {
			o := model.Order{TradeNo: name, OutTradeNo: name, OriginUnits: 10000000, ExpiresAt: target}
			if _, err = s.Create(ctx, o); err != nil {
				t.Fatal(err)
			}
			if err = s.DB().Exec("UPDATE orders SET expires_at=? WHERE trade_no=?", raw, name).Error; err != nil {
				t.Fatal(err)
			}
		}
		for _, want := range []int64{0, 3} {
			if err = s.Expire(ctx, 0); err != nil {
				t.Fatal(err)
			}
			var expired int64
			if err = s.DB().Model(&model.Order{}).Where("status=?", model.Expired).Count(&expired).Error; err != nil || expired != want {
				t.Fatalf("at %s, expired %d, want %d: %v", time.Now(), expired, want, err)
			}
			time.Sleep(time.Nanosecond)
		}
	})
}

func TestExpiryPlansSeekBothColdAndAnalyzedIndexes(t *testing.T) {
	s := testStore(t)
	seedFutureOrders(t, s, 100)
	now := time.Now()
	for _, analyze := range []bool{false, true} {
		if analyze {
			if err := s.DB().Exec("ANALYZE").Error; err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range []struct{ table, field, condition, key, index string }{
			{"orders", "expires_at", "status='PENDING'", expiryKey, "idx_pending_expiry_day"},
			{"orders", "next_expiry_check_at", "status='READY'", readyCheckKey, "idx_ready_check_day"},
			{"confirmation_tasks", "deadline", "state='pending'", confirmationKey, "idx_confirmation_deadline_day"},
			{"history_coverages", "observed_at", "1=1", coverageKey, "idx_coverage_observed_day"},
			{"slots", "expires_at", "order_id IS NULL", expiryKey, "idx_detached_slot_day"},
		} {
			query := "EXPLAIN QUERY PLAN SELECT rowid FROM " + tc.table + " INDEXED BY " + tc.index + " WHERE " + tc.condition + " AND " + tc.key + "<=julianday(?) AND litepay_instant(" + tc.field + ")<=litepay_instant(?) ORDER BY " + tc.key + ",rowid LIMIT 100"
			var plan []struct{ Detail string }
			if err := s.DB().Raw(query, now, now).Scan(&plan).Error; err != nil {
				t.Fatal(err)
			}
			if len(plan) != 1 || !strings.Contains(plan[0].Detail, tc.index) || !strings.Contains(plan[0].Detail, "<expr><?") {
				t.Fatalf("analyzed=%v %s: %+v", analyze, tc.index, plan)
			}
		}
	}
}

func TestRestoredFinalityRequiresFullCoverage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		ctx := t.Context()
		o := readyOrder(t, s, "finality")
		var a model.PaymentAttempt
		if err = s.DB().Where("order_id=?", o.ID).First(&a).Error; err != nil {
			t.Fatal(err)
		}
		_, offset := time.Now().Zone()
		oldEast := time.FixedZone("east", offset+3*3600)
		oldWest := time.FixedZone("west", offset-3*3600)
		time.Sleep(time.Until(a.SettleUntil))
		cursor := model.ScanCursor{Provider: a.Provider, ScannedUntil: a.SettleUntil.Add(-time.Nanosecond).In(oldEast)}
		if err = s.DB().Create(&cursor).Error; err != nil {
			t.Fatal(err)
		}
		scan := model.HistoricalScan{OrderID: o.ID, AttemptID: a.ID, Automatic: true, Provider: a.Provider, Receiver: a.Receiver, From: a.SelectedAt.In(oldWest), To: a.ExpiresAt.Add(-time.Nanosecond).In(oldEast), State: "completed", CoverageAfter: a.SettleUntil.In(oldWest)}
		if err = s.DB().Create(&scan).Error; err != nil {
			t.Fatal(err)
		}
		check := func(want string) {
			t.Helper()
			if err := s.Expire(ctx, 0); err != nil {
				t.Fatal(err)
			}
			current, err := s.GetByTradeNo(ctx, o.TradeNo)
			if err != nil || current.Status != want {
				t.Fatalf("got %v err %v, want %s", current, err, want)
			}
			stats, err := s.QueueStats(ctx)
			waiting := int64(0)
			if want == model.Ready {
				waiting = 1
			}
			if err != nil || stats.FinalReviewWaiting != waiting {
				t.Fatalf("final review queue %d, want %d: %v", stats.FinalReviewWaiting, waiting, err)
			}
			time.Sleep(ExpiryRecheckInterval)
		}
		check(model.Ready)
		if err = s.DB().Model(&cursor).Update("scanned_until", a.SettleUntil.In(oldWest)).Error; err != nil {
			t.Fatal(err)
		}
		check(model.Ready)
		if err = s.DB().Model(&scan).Update("to", a.ExpiresAt.In(oldWest)).Error; err != nil {
			t.Fatal(err)
		}
		check(model.Expired)
	})
}
