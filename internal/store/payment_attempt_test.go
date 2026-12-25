package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"litepay/internal/model"
)

func TestProcessMatchesPersistedPaymentWindowAcrossTimezones(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	_, localOffset := now.Zone()
	delta := 6 * time.Hour
	if localOffset > 0 {
		delta = -delta
	}
	previousZone := time.FixedZone("previous", localOffset+int(delta.Seconds()))
	start, end := now.Add(-time.Minute+123*time.Nanosecond), now.Add(time.Minute+456*time.Nanosecond)
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
	}{
		{"only wall clocks match", now.Add(delta), "no_match"},
		{"before selection", start.Add(-time.Nanosecond), "no_match"},
		{"selection instant", start, "paid"},
		{"expiry instant", end, "paid"},
		{"after expiry", end.Add(time.Nanosecond), "no_match"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			o := readyOrder(t, s, "persisted")
			// These timestamps were written before a restore in another timezone.
			window := map[string]any{"selected_at": start.In(previousZone), "expires_at": end.In(previousZone)}
			if err := s.DB().Model(o).Updates(window).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).Updates(window).Error; err != nil {
				t.Fatal(err)
			}
			tx := evidence(o, "receipt")
			tx.OccurredAt = tc.at
			result, err := s.Process(t.Context(), tx, "")
			if err != nil || result != tc.want {
				t.Fatalf("got %q, want %q, err=%v", result, tc.want, err)
			}
		})
	}
}

func TestClaimWithLegacyOrderAndAttemptTimes(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	const token = "restored-test-key"
	if _, err := s.InstallSigningKey(ctx, token, "test", false); err != nil {
		t.Fatal(err)
	}
	o := readyOrder(t, s, "legacy-claim")
	start := time.Now().Add(-time.Minute).In(time.FixedZone("historic-east", 19800))
	end := start.Add(2 * time.Minute)
	if err := s.DB().Exec(`UPDATE orders SET created_at=?,updated_at=?,selected_at=?,last_selection_at=?,
		rate_at=?,expires_at=?,next_expiry_check_at=? WHERE id=?`, start.String(), start.String(), start.String(),
		start.String(), start.String(), end.String(), end.String(), o.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec(`UPDATE payment_attempts SET created_at=?,selected_at=?,expires_at=?,settle_until=?,rate_at=? WHERE order_id=?`,
		start.String(), start.String(), end.String(), end.Add(time.Hour).String(), start.String(), o.ID).Error; err != nil {
		t.Fatal(err)
	}
	before, err := s.GetByTradeNo(ctx, o.TradeNo)
	if err != nil || before.PaidAt != nil || before.SelectedAt == nil || !before.SelectedAt.Equal(start) {
		t.Errorf("restored order: %+v, %v", before, err)
	}
	tx := evidence(o, "outside")
	tx.OccurredAt = end.Add(time.Nanosecond)
	if got, err := s.Process(ctx, tx, ""); err != nil || got != "no_match" {
		t.Fatal("out-of-window receipt", got, err)
	}
	tx = evidence(o, "at-expiry")
	tx.OccurredAt = end
	if got, err := s.Process(ctx, tx, ""); err != nil || got != "paid" {
		t.Fatal("receipt at expiry", got, err)
	}
	if err := s.DB().Exec("UPDATE orders SET paid_at=? WHERE id=?", end.String(), o.ID).Error; err != nil {
		t.Fatal(err)
	}
	paid, err := s.GetByTradeNo(ctx, o.TradeNo)
	if err != nil || paid.PaidAt == nil || !paid.PaidAt.Equal(end) || paid.RateAt == nil || !paid.RateAt.Equal(start) {
		t.Fatalf("restored payment: %+v, %v", paid, err)
	}
	if err := s.DB().Exec("UPDATE callbacks SET updated_at=? WHERE order_id=?", start.String(), o.ID).Error; err != nil {
		t.Fatal(err)
	}
	task, _, err := s.ReserveCallback(ctx, 3, 10)
	if err != nil {
		t.Fatal("reserve notification for restored order", err)
	}
	if err := s.DB().Exec("UPDATE signing_keys SET created_at=?, retired_at=? WHERE id=?", start.String(), end.String(), task.SigningKeyID).Error; err != nil {
		t.Fatal(err)
	}
	if key, err := s.CallbackKey(ctx, *task); err != nil || key != token {
		t.Fatal("load pinned key for restored notification", err)
	}
}

func TestRestoredSlotKeepsLatestAbsoluteDeadline(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "held")
	var a model.PaymentAttempt
	if err := s.DB().First(&a, "order_id=?", o.ID).Error; err != nil {
		t.Fatal(err)
	}
	early := time.Now().Add(time.Hour).In(time.FixedZone("east", 8*3600))
	late := early.Add(time.Hour).In(time.FixedZone("west", -5*3600))
	if err := s.DB().Model(&a).Update("settle_until", early).Error; err != nil {
		t.Fatal(err)
	}
	a.ID, a.SettleUntil = 0, late
	if err := s.DB().Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Where("order_id=?", o.ID).Delete(&model.Slot{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := migratePaymentAttempts(s.DB()); err != nil {
		t.Fatal(err)
	}
	var slot model.Slot
	if err := s.DB().First(&slot, "units=?", o.PayUnits).Error; err != nil || !slot.ExpiresAt.Equal(late) {
		t.Fatalf("restored deadline %v, want %v, err=%v", slot.ExpiresAt, late, err)
	}
}

func TestPendingConfirmationUsesStoredDeadlineAcrossTimezones(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "unconfirmed")
	tx := evidence(o, "receipt")
	tx.State = model.Unconfirmed
	if result, err := s.Process(t.Context(), tx, ""); err != nil || result != model.Unconfirmed {
		t.Fatal(result, err)
	}
	now := time.Now()
	_, offset := now.Zone()
	deadline := now.Add(time.Hour).In(time.FixedZone("previous", offset-6*3600))
	if err := s.DB().Model(&model.ConfirmationTask{}).Where("event_id=?", tx.EventID).Update("deadline", deadline).Error; err != nil {
		t.Fatal(err)
	}
	tx.State = model.Confirmed
	if result, err := s.Process(t.Context(), tx, ""); err != nil || result != "paid" {
		t.Fatal(result, err)
	}
}

func TestRestoredConfirmationTaskRecheckAndClaim(t *testing.T) {
	for _, tc := range []struct {
		name, state, want string
		remaining         time.Duration
	}{
		{"pending", "pending", "paid", time.Hour},
		{"expired", "pending", "confirmation_review_required", -time.Hour},
		{"held", "manual_review", "confirmation_review_required", time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			o := readyOrder(t, s, "restored")
			tx := evidence(o, "receipt")
			tx.State = model.Unconfirmed
			ctx := t.Context()
			if _, err := s.Process(ctx, tx, ""); err != nil {
				t.Fatal(err)
			}
			zone := time.FixedZone("historic-east", 5*3600+1800)
			at := tx.OccurredAt.In(zone).String()
			deadline := time.Now().Add(tc.remaining).In(zone).String()
			if err := s.DB().Exec("UPDATE confirmation_tasks SET occurred_at=?, deadline=?, state=? WHERE event_id=?", at, deadline, tc.state, tx.EventID).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Exec("UPDATE transactions SET occurred_at=?, updated_at=? WHERE event_id=?", at, at, tx.EventID).Error; err != nil {
				t.Fatal(err)
			}
			var restored model.ConfirmationTask
			if err := s.DB().First(&restored, "event_id=?", tx.EventID).Error; err != nil || !restored.OccurredAt.Equal(tx.OccurredAt) {
				t.Errorf("could not read restored task: %v", err)
			}
			if tc.want == "paid" {
				times, err := s.PendingTimes(ctx, tx.Provider, "", 10)
				if err != nil || len(times) != 1 || !times[0].Equal(tx.OccurredAt) {
					t.Errorf("recheck times %v, error %v", times, err)
				}
				if result, err := s.Process(ctx, tx, ""); err != nil || result != model.Unconfirmed {
					t.Errorf("duplicate pending observation: %q, %v", result, err)
				}
			}
			tx.State = model.Confirmed
			if result, err := s.Process(ctx, tx, ""); err != nil || result != tc.want {
				t.Fatalf("confirmation: %q, %v", result, err)
			}
		})
	}
}

func TestPendingTransferReferenceBackfill(t *testing.T) {
	for _, tc := range []struct {
		name, provider, firstRef, want string
		changeAmount, duplicate        bool
	}{
		{"bybit", "bybit", "event", "paid", false, false},
		{"bitget", "bitget", "event", "paid", false, false},
		{"actual reference changed", "bitget", "known-reference", model.Ambiguous, false, false},
		{"amount changed", "bybit", "event", model.Ambiguous, true, false},
		{"duplicate final reference", "bybit", "event", model.Ambiguous, false, true},
		{"other provider", "okx", "event", model.Ambiguous, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			ctx := t.Context()
			o, err := s.Create(ctx, model.Order{TradeNo: "order", OutTradeNo: "order", OriginUnits: 10_000_000, ExpiresAt: time.Now().Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			o, err = s.Select(ctx, o.TradeNo, tc.provider, "USDT", "receiver", 2, 10_000, 10_000, 99, 120)
			if err != nil {
				t.Fatal(err)
			}
			tx := evidence(o, "event")
			tx.Reference, tx.State = tc.firstRef, model.Unconfirmed
			if result, err := s.Process(ctx, tx, ""); err != nil || result != model.Unconfirmed {
				t.Fatal(result, err)
			}
			tx.Reference, tx.State = "final-reference", model.Confirmed
			if tc.duplicate {
				other := tx
				other.EventID, other.Receiver = "other", "other-receiver"
				if result, err := s.Process(ctx, other, ""); err != nil || result != "no_match" {
					t.Fatal(result, err)
				}
			}
			if tc.changeAmount {
				tx.Units++
			}
			if result, err := s.Process(ctx, tx, ""); err != nil || result != tc.want {
				t.Fatalf("result %q, want %q, err %v", result, tc.want, err)
			}
		})
	}
}

func TestPaymentAttemptReselectionKeepsOriginalClaim(t *testing.T) {
	for _, mode := range []string{"pending_before_reselect", "unseen_before_reselect", "cross_currency"} {
		t.Run(mode, func(t *testing.T) {
			s := testStore(t)
			ctx := context.Background()
			_, err := s.Create(ctx, model.Order{TradeNo: "attempts", OutTradeNo: "attempts", OriginUnits: 10_000_000, ExpiresAt: time.Now().Add(time.Hour), Reselect: true})
			if err != nil {
				t.Fatal(err)
			}
			old, err := s.Select(ctx, "attempts", "okx", "USDT", "old-receiver", 2, 10000, 10000, 99, 120)
			if err != nil {
				t.Fatal(err)
			}
			tx := evidence(old, "old-payment")
			tx.OccurredAt = time.Now()
			tx.State = model.Unconfirmed
			if mode == "pending_before_reselect" {
				if _, err = s.Process(ctx, tx, ""); err != nil {
					t.Fatal(err)
				}
			}
			currency := "USDT"
			if mode == "cross_currency" {
				currency = "USDC"
			}
			allowSelectionFixture(t, s, "attempts")
			next, err := s.Select(ctx, "attempts", "binance", currency, "new-receiver", 2, 10000, 10000, 99, 120)
			if err != nil {
				t.Fatal(err)
			}
			if next.Provider != "binance" {
				t.Fatal(next)
			}
			tx.State = model.Confirmed
			result, err := s.Process(ctx, tx, "")
			if err != nil || result != "paid" {
				t.Fatal(result, err)
			}
			paid, _ := s.GetByTradeNo(ctx, "attempts")
			if paid.Provider != "okx" || paid.Receiver != old.Receiver || paid.PayUnits != old.PayUnits {
				t.Fatal(paid)
			}
			var attempts []model.PaymentAttempt
			s.DB().Where("order_id = ?", paid.ID).Order("id").Find(&attempts)
			if len(attempts) != 2 || attempts[0].Provider != "okx" || attempts[1].Provider != "binance" {
				t.Fatal(attempts)
			}
			var ledger model.Transaction
			s.DB().First(&ledger, "event_id = ?", tx.EventID)
			if ledger.AttemptID == nil || *ledger.AttemptID != attempts[0].ID {
				t.Fatal(ledger)
			}
		})
	}
}

func TestOldAndNewPaymentsOnlySettleOneOrder(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	old := readyOrder(t, s, "double-payment")
	first := evidence(old, "old-deposit")
	first.OccurredAt = time.Now()
	allowSelectionFixture(t, s, old.TradeNo)
	next, err := s.Select(ctx, old.TradeNo, "okx", "USDC", "other-receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	second := evidence(next, "new-deposit")
	second.OccurredAt = time.Now()
	var wg sync.WaitGroup
	var mu sync.Mutex
	paid, additional := 0, 0
	for _, tx := range []model.Transaction{first, second} {
		wg.Go(func() {
			result, err := s.Process(ctx, tx, "")
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			switch result {
			case "paid":
				paid++
			case "additional_payment":
				additional++
			default:
				t.Error(result)
			}
		})
	}
	wg.Wait()
	var claims, callbacks int64
	s.DB().Model(&model.Transaction{}).Where("order_id = ?", old.ID).Count(&claims)
	s.DB().Model(&model.Callback{}).Count(&callbacks)
	if paid != 1 || additional != 1 || claims != 1 || callbacks != 1 {
		t.Fatal(paid, additional, claims, callbacks)
	}
}

func TestFirstVisibleLatePaymentAndAuditedRecovery(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	o := readyOrder(t, s, "late-index")
	selected, expires := time.Now().Add(-20*time.Minute), time.Now().Add(-10*time.Minute)
	s.DB().Model(o).Updates(map[string]any{"selected_at": selected, "expires_at": expires})
	syncAttemptFixture(t, s)
	s.DB().Model(&model.PaymentAttempt{}).Where("order_id = ?", o.ID).Update("settle_until", expires.Add(LateVisibilityWindow))
	if err := s.ScanResult(ctx, "binance", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Expire(ctx, 120); err != nil {
		t.Fatal(err)
	}
	ready, _ := s.GetByTradeNo(ctx, o.TradeNo)
	if ready.Status != model.Ready {
		t.Fatal("empty successful query closed settlement window")
	}
	tx := evidence(o, "late-first-visible")
	tx.OccurredAt = selected.Add(time.Minute)
	if result, err := s.Process(ctx, tx, ""); err != nil || result != "paid" {
		t.Fatal(result, err)
	}
	// Beyond the independent bound a fresh event is recorded but cannot auto-deliver.
	other := readyOrder(t, s, "manual-late")
	at := time.Now()
	s.DB().Model(&model.PaymentAttempt{}).Where("order_id = ?", other.ID).Update("settle_until", at.Add(-time.Second))
	tx = evidence(other, "manual-visible")
	tx.OccurredAt = at
	if result, err := s.Process(ctx, tx, ""); err != nil || result != "late_payment_review_required" {
		t.Fatal(result, err)
	}
	s.DB().Model(other).Update("status", model.Expired)
	if err := s.ReconcilePayment(ctx, other.TradeNo, "binance", tx.EventID, "operator", ""); err == nil {
		t.Fatal("unaudited recovery")
	}
	if err := s.ReconcilePayment(ctx, other.TradeNo, "binance", tx.EventID, "operator", "verified merchant unfulfilled and agreed"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcilePayment(ctx, other.TradeNo, "binance", tx.EventID, "operator", "duplicate"); err == nil {
		t.Fatal("double claim")
	}
	var n int64
	s.DB().Model(&model.PaymentRecovery{}).Count(&n)
	if n != 1 {
		t.Fatal(n)
	}
	for _, state := range []string{model.Canceled, model.Ready} {
		no := fmt.Sprint("reject-", state)
		v := readyOrder(t, s, no)
		s.DB().Model(v).Update("status", state)
		bad := evidence(v, "wrong-"+state)
		bad.Units++
		if _, err := s.Process(ctx, bad, ""); err != nil {
			t.Fatal(err)
		}
		if err := s.ReconcilePayment(ctx, no, bad.Provider, bad.EventID, "operator", "attempt mismatch"); err == nil {
			t.Fatal("invalid recovery", state)
		}
	}
}

func TestNaturalExpiryRequiresPostBoundFullWindowRescan(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	o := readyOrder(t, s, "final-pass")
	boundary := time.Now().Add(-time.Minute)
	s.DB().Model(&model.PaymentAttempt{}).Where("order_id = ?", o.ID).Update("settle_until", boundary)
	s.ScanResult(ctx, "binance", time.Now(), nil)
	var a model.PaymentAttempt
	s.DB().Where("order_id = ?", o.ID).First(&a)
	old := model.HistoricalScan{Automatic: true, OrderID: o.ID, AttemptID: a.ID, Provider: a.Provider, Receiver: a.Receiver, From: a.SelectedAt, To: a.ExpiresAt, Cursor: a.ExpiresAt, State: "completed", Operator: "system", Reason: "started before bound", CreatedAt: boundary.Add(-time.Minute)}
	if err := s.DB().Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Expire(ctx, 0); err != nil {
		t.Fatal(err)
	}
	fresh, _ := s.GetByTradeNo(ctx, o.TradeNo)
	if fresh.Status != model.Ready {
		t.Fatal("pre-bound pass was treated as stable visibility")
	}
	completedSettlementFixture(t, s, o.ID)
	if err := s.Expire(ctx, 0); err != nil {
		t.Fatal(err)
	}
	fresh, _ = s.GetByTradeNo(ctx, o.TradeNo)
	if fresh.Status != model.Expired {
		t.Fatal("final historical coverage did not release order")
	}
}

func TestUnsupportedAttemptDoesNotCompeteWithSupportedOrder(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	legacy := readyOrder(t, s, "unsupported-candidate")
	supported := readyOrder(t, s, "supported-candidate")
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", legacy.ID).
		Update("recovered_from_event", "disputed-source").Error; err != nil {
		t.Fatal(err)
	}
	receipt := evidence(supported, "unique-receipt")
	if result, err := s.Process(ctx, receipt, ""); err != nil || result != "paid" {
		t.Fatalf("supported receipt was rejected by unsupported attempt: result=%q err=%v", result, err)
	}
	paid, err := s.GetByTradeNo(ctx, supported.TradeNo)
	if err != nil || paid.Status != model.Paid {
		t.Fatalf("supported order was not paid: %+v err=%v", paid, err)
	}
}

func TestUnverifiedAttemptReceiptRemainsVisibleForCancellationReview(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name, slug := "live receipt", "live"
		if legacy {
			name, slug = "legacy confirmed receipt", "legacy"
		}
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			ctx := t.Context()
			o := readyOrder(t, s, "unverified-cancellation-"+slug)
			if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).
				Update("recovered_from_event", "disputed-source").Error; err != nil {
				t.Fatal(err)
			}
			receipt := evidence(o, "unverified-cancellation-"+slug)
			if legacy {
				receipt.Reason = "unverified_attempt"
				if err := s.DB().Create(&receipt).Error; err != nil {
					t.Fatal(err)
				}
			} else if result, err := s.Process(ctx, receipt, ""); err != nil || result != "unverified_attempt" {
				t.Fatalf("unverified receipt: result=%q err=%v", result, err)
			}
			if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err != nil {
				t.Fatal(err)
			}
			if !legacy {
				fresh, err := s.GetByTradeNo(ctx, o.TradeNo)
				if err != nil || fresh.PayUnits != 0 {
					t.Fatalf("unsupported instruction remained payable: %+v err=%v", fresh, err)
				}
			}
			var stored model.Transaction
			if err := s.DB().First(&stored, "provider=? AND event_id=?", receipt.Provider, receipt.EventID).Error; err != nil {
				t.Fatal(err)
			}
			if stored.State != model.Ambiguous || stored.Reason != "unverified_attempt" || stored.AttemptID == nil || stored.OrderID != nil {
				t.Fatalf("unverified evidence was not preserved as reviewable: %+v", stored)
			}
			var task model.ConfirmationTask
			if err := s.DB().First(&task, "provider=? AND event_id=?", receipt.Provider, receipt.EventID).Error; err != nil {
				t.Fatal(err)
			}
			if task.State != "manual_review" || task.OrderID == nil || *task.OrderID != o.ID {
				t.Fatalf("unverified receipt is not linked to manual review: %+v", task)
			}
			detail, err := s.OrderDetail(ctx, o.TradeNo)
			if err != nil || detail.CancellationSummary.Uncovered != 1 || len(detail.PendingDisputes) != 1 ||
				detail.PendingDisputes[0].EventID != receipt.EventID || len(detail.Transactions) != 1 ||
				detail.Transactions[0].EventID != receipt.EventID {
				t.Fatalf("unverified cancellation receipt disappeared: %+v err=%v", detail, err)
			}
			if err := s.RecordCancellationDispute(ctx, o.TradeNo, model.CancellationDisputeAudit{
				Provider: receipt.Provider, EventID: receipt.EventID,
				Generation: detail.CancellationSummary.Generation, Operator: "admin",
				Outcome: "refunded", Reference: "external-refund", Reason: "verified refund of unsupported instruction receipt",
			}); err != nil {
				t.Fatal(err)
			}
			summary, err := s.CancellationReviewSummary(ctx, o.ID)
			if err != nil || summary.Pending != 0 || summary.Uncovered != 0 {
				t.Fatalf("unverified receipt dispute did not converge: %+v err=%v", summary, err)
			}
		})
	}
}

func TestAmbiguousMatchWithholdsRecoveredSelection(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	first := readyOrder(t, s, "ambiguous-recovered")
	second := readyOrder(t, s, "ambiguous-competitor")
	base := time.Now().Add(-2 * time.Second)
	expires := base.Add(time.Hour)
	source := evidence(first, "ambiguous-source")
	source.OccurredAt, source.State = base, model.Unconfirmed
	second.PayUnits = first.PayUnits

	if err := s.DB().Model(&model.Order{}).Where("id IN ?", []uint{first.ID, second.ID}).
		Updates(map[string]any{"selected_at": base, "expires_at": expires}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(second).Update("pay_units", second.PayUnits).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id IN ?", []uint{first.ID, second.ID}).
		Updates(map[string]any{"units": second.PayUnits, "selected_at": base, "expires_at": expires, "settle_until": expires.Add(LateVisibilityWindow)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", first.ID).
		Update("recovered_from_event", source.EventID).Error; err != nil {
		t.Fatal(err)
	}
	if result, err := s.Process(ctx, source, ""); err != nil || result != model.Unconfirmed {
		t.Fatalf("pending source: result=%q err=%v", result, err)
	}
	source.State = model.Confirmed
	if result, err := s.Process(ctx, source, ""); err != nil || result != "multiple_orders" {
		t.Fatalf("conflicting source: result=%q err=%v", result, err)
	}
	firstAfter, err := s.GetByTradeNo(ctx, first.TradeNo)
	if err != nil {
		t.Fatal(err)
	}
	secondAfter, err := s.GetByTradeNo(ctx, second.TradeNo)
	if err != nil {
		t.Fatal(err)
	}
	if firstAfter.PayUnits != 0 {
		t.Fatalf("unsupported recovered selection remained payable: %+v", firstAfter)
	}
	if secondAfter.PayUnits <= 0 {
		t.Fatalf("independent selection was withheld: %+v", secondAfter)
	}
}

func TestTimePrecisionMatchWithholdsRecoveredSelection(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "time-precision-recovered")
	base := time.Now().Truncate(time.Second).Add(time.Second)
	expires := base.Add(500 * time.Millisecond)
	source := evidence(o, "time-precision-source")
	source.Provider, source.OccurredAt, source.State, source.SecondPrecision = "bybit", base, model.Confirmed, true
	if err := s.DB().Model(&model.Order{}).Where("id=?", o.ID).
		Updates(map[string]any{"provider": "bybit", "selected_at": base, "expires_at": expires}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).
		Updates(map[string]any{"provider": "bybit", "selected_at": base, "expires_at": expires,
			"settle_until": expires.Add(LateVisibilityWindow), "recovered_from_event": source.EventID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Create(&source).Error; err != nil {
		t.Fatal(err)
	}
	if result, err := s.Process(ctx, source, ""); err != nil || result != "time_precision" {
		t.Fatalf("time-precision source: result=%q err=%v", result, err)
	}
	after, err := s.GetByTradeNo(ctx, o.TradeNo)
	if err != nil {
		t.Fatal(err)
	}
	if after.PayUnits != 0 {
		t.Fatalf("partial-time recovered selection remained payable: %+v", after)
	}
}

func TestCancellationCollectionWithholdsRecoveredSelection(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	first := readyOrder(t, s, "cancel-withhold-first")
	second := readyOrder(t, s, "cancel-withhold-second")
	base := time.Now().Add(-2 * time.Second)
	expires := base.Add(time.Hour)
	second.PayUnits = first.PayUnits
	if err := s.DB().Model(&model.Order{}).Where("id IN ?", []uint{first.ID, second.ID}).
		Updates(map[string]any{"selected_at": base, "expires_at": expires}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(second).Update("pay_units", second.PayUnits).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id IN ?", []uint{first.ID, second.ID}).
		Updates(map[string]any{"units": second.PayUnits, "selected_at": base, "expires_at": expires,
			"settle_until": expires.Add(LateVisibilityWindow)}).Error; err != nil {
		t.Fatal(err)
	}
	var attempt model.PaymentAttempt
	if err := s.DB().First(&attempt, "order_id=?", first.ID).Error; err != nil {
		t.Fatal(err)
	}
	receipt := evidence(first, "cancel-withhold-source")
	receipt.OccurredAt = base
	receipt.AttemptID = &attempt.ID
	if err := s.DB().Create(&receipt).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&attempt).Update("recovered_from_event", receipt.EventID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", second.ID).
		Update("recovered_from_event", receipt.EventID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelReference(ctx, first.TradeNo, first.OutTradeNo); err != nil {
		t.Fatal(err)
	}
	var stored model.Transaction
	if err := s.DB().First(&stored, "provider=? AND event_id=?", receipt.Provider, receipt.EventID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.State != model.Ambiguous || stored.Reason != "multiple_orders" {
		t.Fatalf("overlapping receipt was not marked ambiguous: %+v", stored)
	}
	after, err := s.GetByTradeNo(ctx, second.TradeNo)
	if err != nil {
		t.Fatal(err)
	}
	if after.PayUnits != 0 {
		t.Fatalf("cancellation collection retained unsupported ready selection: %+v", after)
	}
}
