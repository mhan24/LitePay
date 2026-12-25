package store

import (
	"context"
	"errors"
	"gorm.io/gorm"
	"litepay/internal/amount"
	"litepay/internal/model"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCanceledDepositRefundRecordPreservesEvidenceAndRequiresNewRecoveryReview(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "cancel-refund")
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err != nil {
		t.Fatal(err)
	}
	event := evidence(o, "canceled-real-deposit")
	if result, err := s.Process(ctx, event, ""); err != nil || result != "order_closed" {
		t.Fatal(result, err)
	}
	var stored model.Transaction
	if err := s.DB().First(&stored, "provider=? AND event_id=?", event.Provider, event.EventID).Error; err != nil || stored.OrderID != nil || stored.AttemptID == nil {
		t.Fatal(stored, err)
	}
	stats, statsErr := s.QueueStats(ctx)
	if statsErr != nil || stats.CancellationReviewWaiting != 1 {
		t.Fatal("open review not shown in operations", stats, statsErr)
	}
	var n int64
	s.DB().Model(&model.CancellationReview{}).Count(&n)
	if n != 1 {
		t.Fatal(n)
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, event.Provider, event.EventID, "operator", "", "checked"); err == nil {
		t.Fatal("empty refund reference accepted")
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, event.Provider, "unknown", "operator", "refund-1", "checked"); err == nil {
		t.Fatal("typed evidence accepted")
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, event.Provider, event.EventID, "operator", "refund-1", "actual external refund verified"); err != nil {
		t.Fatal(err)
	}
	if summary, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo); err != nil || !summary.Current() {
		t.Fatal(summary.Current(), err)
	}
	if summary, err := s.CancellationReviewByReference(ctx, o.TradeNo, "another-merchant"); err != nil || summary.Current() {
		t.Fatal("wrong identity reviewed", summary.Current(), err)
	}
	for _, tc := range []struct {
		field string
		value any
	}{
		{"operator", "different from audit"}, {"reason", "different from audit"},
		{"resolved_at", nil}, {"resolved_at", "invalid date"}, {"review_generation", nil},
		{"refund_reference", "\t\u3000"},
	} {
		t.Run("incomplete audit "+tc.field, func(t *testing.T) {
			// Isolate each damaged historical record from the original refund.
			tx := s.DB().Begin()
			defer tx.Rollback()
			if err := tx.Model(&model.CancellationReview{}).Where("event_id=?", event.EventID).Update(tc.field, tc.value).Error; err != nil {
				t.Fatal(err)
			}
			if tc.field == "refund_reference" {
				if err := tx.Model(&model.CancellationReviewAudit{}).Where("refund_reference=?", "refund-1").Update(tc.field, tc.value).Error; err != nil {
					t.Fatal(err)
				}
			}
			summary, err := cancellationReviewSummary(tx, "o.id=?", o.ID)
			if err != nil || summary.Status() != "recheck_required" || summary.Current() {
				t.Errorf("refund with changed %s: %+v, %v", tc.field, summary, err)
			}
			st := &Store{db: tx}
			queue, _, err := st.cancellationReviewQueueWithCount(ctx)
			if err != nil || len(queue) != 1 || queue[0].EventID != event.EventID {
				t.Errorf("refund missing from review queue: %v, %v", queue, err)
			}
			if err := st.RecordCancellationRefund(ctx, o.TradeNo, event.Provider, event.EventID, "operator", "verified-ref", "rechecked external refund"); err != nil {
				t.Fatalf("could not re-register reviewed evidence: %v", err)
			}
		})
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, event.Provider, event.EventID, "operator", "refund-2", "again"); err == nil {
		t.Fatal("duplicate refund record accepted")
	}
	// Replaying source evidence must neither lose the review nor create a second refund audit.
	if _, err := s.Process(ctx, event, ""); err != nil {
		t.Fatal(err)
	}
	s.DB().Model(&model.CancellationReviewAudit{}).Count(&n)
	if n != 1 {
		t.Fatal(n)
	}
	if err := s.BeginRecovery(ctx, "test restored snapshot"); err != nil {
		t.Fatal(err)
	}
	if summary, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo); err != nil || summary.Current() {
		t.Fatal("old generation refund approval replayed", summary.Current(), err)
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, event.Provider, event.EventID, "operator", "refund-1", "rechecked existing refund after restore; no second transfer"); err != nil {
		t.Fatal(err)
	}
	s.DB().Model(&model.CancellationReviewAudit{}).Count(&n)
	if n != 2 {
		t.Fatal(n)
	}
	fresh, _ := s.GetByTradeNo(ctx, o.TradeNo)
	if fresh.Status != model.Canceled {
		t.Fatal(fresh)
	}
	var after model.Transaction
	s.DB().First(&after, "provider=? AND event_id=?", event.Provider, event.EventID)
	if after.OrderID != nil || after.Units != stored.Units || after.State != model.Confirmed {
		t.Fatal("refund record mutated incoming funds", after)
	}
	s.DB().Model(&model.Callback{}).Count(&n)
	if n != 0 {
		t.Fatal("canceled funds generated delivery")
	}
}

func TestMerchantCancelAfterPaidHoldsCallbackAndRefundClosesNotificationQueue(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "paid-refund")
	event := evidence(o, "paid-cancel-event")
	if _, err := s.Process(ctx, event, ""); err != nil {
		t.Fatal(err)
	}
	task, _, err := s.ReserveCallback(ctx, 5, 15)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("paid order falsely canceled")
	}
	fresh, _ := s.GetByTradeNo(ctx, o.TradeNo)
	if fresh.Status != model.Paid {
		t.Fatal(fresh)
	}
	if allowed, e := s.CallbackCanSend(ctx, *task); e != nil || allowed {
		t.Fatal("cancellation did not fence unsent delivery", allowed, e)
	}
	if err = s.RecordCancellationRefund(ctx, o.TradeNo, event.Provider, event.EventID, "operator", "refund-1", "checked"); err == nil {
		t.Fatal("refund recorded during in-flight delivery")
	}
	if err = s.ReleaseCallbackAt(ctx, *task, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, e := s.ReserveCallback(ctx, 5, 15); !errors.Is(e, gorm.ErrRecordNotFound) {
		t.Fatal("held callback reserved", e)
	}
	if err = s.RetryCallback(ctx, o.TradeNo, "operator", "retry", 5); err == nil {
		t.Fatal("manual retry bypassed cancellation review")
	}
	if err = s.RecordCancellationRefund(ctx, o.TradeNo, event.Provider, event.EventID, "operator", "refund-proof", "actual refund completed"); err != nil {
		t.Fatal(err)
	}
	var cb model.Callback
	s.DB().First(&cb, "order_id=?", o.ID)
	if cb.State != "canceled_refunded" || cb.DeliveredAt != nil || cb.Attempts != 0 {
		t.Fatal(cb)
	}
	stats, e := s.QueueStats(ctx)
	if e != nil || stats.CallbackWaiting != 0 || stats.CancellationReviewWaiting != 0 {
		t.Fatal(stats, e)
	}
	var proof model.Transaction
	s.DB().First(&proof, "provider=? AND event_id=?", event.Provider, event.EventID)
	if proof.OrderID == nil || *proof.OrderID != o.ID || proof.State != model.Confirmed {
		t.Fatal("original payment ownership changed", proof)
	}
}

func TestAdminCannotTurnPaidOrderIntoMerchantCancellation(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "admin-cancel-paid")
	if _, err := s.Process(ctx, evidence(o, "admin-paid-event"), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, o.TradeNo); err == nil {
		t.Fatal("paid admin cancel accepted")
	}
	var n int64
	s.DB().Model(&model.CancellationReview{}).Count(&n)
	if n != 0 {
		t.Fatal("admin close manufactured merchant cancellation")
	}
	if _, _, err := s.ReserveCallback(ctx, 5, 15); err != nil {
		t.Fatal(err)
	}
}

func TestAdditionalDepositAfterCancellationRequiresItsOwnRefundAudit(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "cancel-extra-funds")
	first := evidence(o, "first-cancel-funds")
	if _, err := s.Process(ctx, first, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("paid cancellation accepted")
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, first.Provider, first.EventID, "operator", "refund-one", "first actual refund"); err != nil {
		t.Fatal(err)
	}
	second := evidence(o, "second-cancel-funds")
	if result, err := s.Process(ctx, second, ""); err != nil || result != "additional_payment" {
		t.Fatal(result, err)
	}
	if summary, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo); err != nil || summary.Current() {
		t.Fatal("first refund hid second deposit", summary.Current(), err)
	}
	stats, err := s.QueueStats(ctx)
	if err != nil || stats.CancellationReviewWaiting != 1 {
		t.Fatal(stats, err)
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, second.Provider, second.EventID, "operator", "refund-two", "second actual refund"); err != nil {
		t.Fatal(err)
	}
	if summary, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo); err != nil || !summary.Current() {
		t.Fatal(summary.Current(), err)
	}
	var n int64
	s.DB().Model(&model.Transaction{}).Where("order_id=?", o.ID).Count(&n)
	if n != 1 {
		t.Fatal("second deposit changed unique claim", n)
	}
	s.DB().Model(&model.CancellationReviewAudit{}).Count(&n)
	if n != 2 {
		t.Fatal(n)
	}
}

func TestMerchantCancellationCollectsAllEarlierDepositsBeforeRefundCompletes(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "cancel-two-earlier-deposits")
	first, second := evidence(o, "earlier-A"), evidence(o, "earlier-B")
	for i, e := range []model.Transaction{first, second} {
		want := []string{"paid", "additional_payment"}[i]
		if result, err := s.Process(ctx, e, ""); err != nil || result != want {
			t.Fatal(result, err)
		}
	}
	for i := 0; i < 2; i++ {
		if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
			t.Fatal("paid order was canceled")
		}
	}
	var reviews int64
	if err := s.DB().Model(&model.CancellationReview{}).Where("order_id=?", o.ID).Count(&reviews).Error; err != nil || reviews != 2 {
		t.Fatal("earlier additional receipt missing or duplicated", reviews, err)
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, first.Provider, first.EventID, "operator", "refund-A", "verified actual refund A"); err != nil {
		t.Fatal(err)
	}
	if summary, err := s.CancellationReviewSummary(ctx, o.ID); err != nil || summary.Current() || summary.Status() != "pending" || summary.Pending != 1 {
		t.Fatal("A refund prematurely completed B", summary, err)
	}
	if summary, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo); err != nil || summary.Current() {
		t.Fatal(summary.Current(), err)
	}
	var cb model.Callback
	s.DB().First(&cb, "order_id=?", o.ID)
	if cb.State != "merchant_review" {
		t.Fatal("partial refund terminated notification hold", cb)
	}
	if _, _, err := s.ReserveCallback(ctx, 5, 15); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("partial refund allowed callback", err)
	}
	stats, err := s.QueueStats(ctx)
	if err != nil || stats.CancellationReviewWaiting != 1 {
		t.Fatal(stats, err)
	}
	if err = s.RecordCancellationRefund(ctx, o.TradeNo, second.Provider, second.EventID, "operator", "refund-B", "verified actual refund B"); err != nil {
		t.Fatal(err)
	}
	if summary, err := s.CancellationReviewSummary(ctx, o.ID); err != nil || !summary.Current() || summary.Status() != "refund_recorded" {
		t.Fatal(summary, err)
	}
	s.DB().First(&cb, "order_id=?", o.ID)
	if cb.State != "canceled_refunded" {
		t.Fatal(cb)
	}
	var stored model.Transaction
	s.DB().First(&stored, "provider=? AND event_id=?", second.Provider, second.EventID)
	if stored.OrderID != nil || stored.AttemptID == nil || stored.Reason != "additional_payment" || stored.State != model.Confirmed {
		t.Fatal("extra payment evidence mutated", stored)
	}
	fresh, _ := s.GetByTradeNo(ctx, o.TradeNo)
	if fresh.Status != model.Paid {
		t.Fatal("original paid status lost", fresh)
	}
}

func TestCancellationCannotTreatAmbiguousAdditionalReceiptAsRefunded(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "cancel-uncertain-extra")
	first, extra := evidence(o, "unique-A"), evidence(o, "uncertain-B")
	for _, e := range []model.Transaction{first, extra} {
		if _, err := s.Process(ctx, e, ""); err != nil {
			t.Fatal(err)
		}
	}
	// A separately imported instruction makes the extra receipt's ownership uncertain.
	other := readyOrder(t, s, "other-uncertain-extra")
	var a model.PaymentAttempt
	s.DB().Where("order_id=?", o.ID).First(&a)
	a.ID = 0
	a.OrderID = other.ID
	if err := s.DB().Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("paid order was canceled")
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, first.Provider, first.EventID, "operator", "refund-A", "claimed payment refunded"); err != nil {
		t.Fatal(err)
	}
	summary, err := s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || summary.Current() || summary.Uncovered != 1 || summary.Status() != "pending" {
		t.Fatal("uncertain receipt silently considered refunded", summary, err)
	}
	stats, statsErr := s.QueueStats(ctx)
	queue, _, queueErr := s.cancellationReviewQueueWithCount(ctx)
	if statsErr != nil || queueErr != nil || stats.CancellationReviewWaiting != 1 || len(queue) != 1 || queue[0].EventID != extra.EventID {
		t.Fatal("uncertain receipt disappeared from operations", stats, queue, statsErr, queueErr)
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, extra.Provider, extra.EventID, "operator", "fake", "uncertain"); err == nil {
		t.Fatal("uncertain evidence approved")
	}
	detail, err := s.OrderDetail(ctx, o.TradeNo)
	if err != nil || len(detail.PendingDisputes) != 1 || detail.PendingDisputes[0].Reason != "multiple_orders" {
		t.Fatal("an overlapping payment needs a separate audit", detail.PendingDisputes, err)
	}
	d := model.CancellationDisputeAudit{Generation: summary.Generation, Operator: "admin", Provider: extra.Provider,
		EventID: extra.EventID, Outcome: "refunded", Reference: "platform-proof", Reason: "checked original and duplicate deposits with platform"}
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, d); err != nil {
		t.Fatal(err)
	}
	if after, err := s.CancellationReviewSummary(ctx, o.ID); err != nil || !after.Current() || after.Total != 1 {
		t.Fatal(after, err)
	}
}

func TestCancellationCollectsUnlinkedSecondPrecisionReceipt(t *testing.T) {
	for _, paid := range []bool{false, true} {
		t.Run(map[bool]string{false: "canceled", true: "paid-cancel-refund"}[paid], func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "bybit.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { s.Close() }()
			base := time.Now().Truncate(time.Second).Add(time.Minute)
			expires := base.Add(time.Hour)
			// An order without a payment instruction separates the two ID sequences.
			if _, err := s.Create(ctx, model.Order{TradeNo: "unselected", OutTradeNo: "unselected",
				OriginUnits: amount.Scale, ExpiresAt: expires, NotifyURL: "https://merchant.example/callback"}); err != nil {
				t.Fatal(err)
			}
			no := map[bool]string{false: "cancel-second-precision", true: "paid-cancel-second-precision"}[paid]
			created, err := s.Create(ctx, model.Order{
				TradeNo: no, OutTradeNo: no, OriginUnits: 10 * amount.Scale, ExpiresAt: expires,
				NotifyURL: "https://merchant.example/callback",
			})
			if err != nil {
				t.Fatal(err)
			}
			receipt := model.Transaction{
				Provider: "bybit", EventID: "second-precision-" + no, Reference: "second-precision-" + no,
				Receiver: "receiver", Currency: "USDT", Units: created.OriginUnits,
				OccurredAt: base, SecondPrecision: true, State: model.Confirmed,
			}
			if result, err := s.Process(ctx, receipt, ""); err != nil || result != "no_match" {
				t.Fatalf("receipt before allocation: result=%q err=%v", result, err)
			}
			o, err := s.Select(ctx, no, "bybit", "USDT", "receiver", 2, 10_000, 10_000, 99, 120)
			if err != nil {
				t.Fatal(err)
			}
			selected := base.Add(300 * time.Millisecond)
			if err := s.DB().Model(&model.Order{}).Where("id=?", o.ID).
				Updates(map[string]any{"selected_at": selected}).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).
				Updates(map[string]any{"selected_at": selected}).Error; err != nil {
				t.Fatal(err)
			}

			var attempt model.PaymentAttempt
			if err := s.DB().Where("order_id=?", o.ID).Take(&attempt).Error; err != nil || attempt.ID == o.ID {
				t.Fatalf("expected distinct order and instruction IDs: %+v err=%v", attempt, err)
			}
			// Make an order-ID lookup point at someone else's instruction.
			other := readyOrder(t, s, "unrelated")
			mainReceipt := receipt
			if paid {
				mainReceipt.EventID, mainReceipt.Reference = "main-payment", "main-payment"
				mainReceipt.OccurredAt, mainReceipt.SecondPrecision = base.Add(time.Second), false
				if result, err := s.Process(ctx, mainReceipt, ""); err != nil || result != "paid" {
					t.Fatalf("main payment: result=%q err=%v", result, err)
				}
				if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
					t.Fatal("paid order was canceled")
				}
			} else if err := s.Cancel(ctx, no); err != nil {
				t.Fatal(err)
			}

			var saved model.Transaction
			if err := s.DB().Where("provider=? AND event_id=?", receipt.Provider, receipt.EventID).Take(&saved).Error; err != nil ||
				saved.AttemptID == nil || *saved.AttemptID != attempt.ID {
				t.Fatalf("wrong payment instruction for seconds-only receipt: %+v err=%v", saved, err)
			}
			// Recreate the old on-disk link, including the manual task
			// attached to the unrelated instruction by the old writer.
			if err := s.DB().Model(&saved).Update("attempt_id", o.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Model(&model.ConfirmationTask{}).Where("provider=? AND event_id=?", receipt.Provider, receipt.EventID).
				Update("order_id", other.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			s = reopened
			var task model.ConfirmationTask
			if err := s.DB().Where("provider=? AND event_id=?", receipt.Provider, receipt.EventID).Take(&task).Error; err != nil ||
				task.OrderID == nil || *task.OrderID != o.ID || task.State != "manual_review" {
				t.Fatalf("restart did not restore manual review ownership: %+v err=%v", task, err)
			}
			if err := s.DB().Take(&saved).Error; err != nil || saved.AttemptID == nil || *saved.AttemptID != attempt.ID ||
				saved.State != model.Ambiguous || saved.OrderID != nil {
				t.Fatalf("restart altered evidence or kept the invalid instruction: %+v err=%v", saved, err)
			}
			detail, err := s.OrderDetail(ctx, o.TradeNo)
			if err != nil || detail.CancellationSummary.Uncovered != 1 ||
				len(detail.PendingDisputes) != 1 || detail.PendingDisputes[0].EventID != receipt.EventID {
				t.Fatalf("second-precision receipt missing from cancellation review: %+v err=%v", detail, err)
			}
			if paid {
				if err := s.RecordCancellationRefund(ctx, o.TradeNo, mainReceipt.Provider, mainReceipt.EventID,
					"operator", "refund-main", "main payment was actually refunded"); err != nil {
					t.Fatal(err)
				}
				detail, err = s.OrderDetail(ctx, o.TradeNo)
				if err != nil || detail.CancellationSummary.Current() ||
					len(detail.Callbacks) != 1 || detail.Callbacks[0].State != "merchant_review" {
					t.Fatalf("partial refund released callback: %+v err=%v", detail, err)
				}
			}
			if err := s.RecordCancellationDispute(ctx, o.TradeNo, model.CancellationDisputeAudit{
				Provider: receipt.Provider, EventID: receipt.EventID,
				Generation: detail.CancellationSummary.Generation, Operator: "admin",
				Outcome: "refunded", Reference: "refund-second", Reason: "verified the partial-second deposit",
			}); err != nil {
				t.Fatal(err)
			}
			summary, err := s.CancellationReviewSummary(ctx, o.ID)
			if err != nil || !summary.Current() || summary.Uncovered != 0 {
				t.Fatalf("conflict audit did not close the second-precision receipt: %+v err=%v", summary, err)
			}
		})
	}
}

func TestLateReceiptConflictStillRequiresReviewAfterCancellation(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	o := readyOrder(t, s, "late-receipt-conflict")
	if err := s.DB().Model(o).Update("status", model.Expired).Error; err != nil {
		t.Fatal(err)
	}
	original := evidence(o, "late-receipt")
	if result, err := s.Process(ctx, original, ""); err != nil || result != "order_closed" {
		t.Fatal(result, err)
	}
	changed := original
	changed.Units++
	if result, err := s.Process(ctx, changed, ""); err != nil || result != model.Ambiguous {
		t.Fatal(result, err)
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err != nil {
		t.Fatal(err)
	}

	var stored model.Transaction
	if err := s.DB().First(&stored, "provider=? AND event_id=?", original.Provider, original.EventID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Units != original.Units || stored.OrderID != nil || stored.AttemptID == nil || stored.State != model.Ambiguous || stored.Reason != "conflicting_evidence" {
		t.Fatalf("late receipt lost its original evidence or link: %+v", stored)
	}
	summary, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo)
	if err != nil || summary.Uncovered != 1 || summary.Status() != "pending" {
		t.Fatal(summary, err)
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, original.Provider, original.EventID, "operator", "refund-proof", "verify"); err == nil {
		t.Fatal("ambiguous payment accepted for refund")
	}
	decision := model.CancellationDisputeAudit{Provider: o.Provider, EventID: original.EventID, Generation: summary.Generation,
		Operator: "admin", Outcome: "excluded", Reference: "platform-case", Reason: "no deposit received"}
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, decision); err != nil {
		t.Fatal(err)
	}
	if v, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo); err != nil || v.Current() || v.Status() != "none" {
		t.Fatal("dispute alone was treated as a refund", v, err)
	}
}

func TestEveryRefundReviewRequiresItsOwnAuditInCurrentGeneration(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	o := readyOrder(t, s, "cancel-every-audit")
	first, second := evidence(o, "audit-A"), evidence(o, "audit-B")
	for _, e := range []model.Transaction{first, second} {
		if _, err := s.Process(ctx, e, ""); err != nil {
			t.Fatal(err)
		}
	}
	s.CancelReference(ctx, o.TradeNo, o.OutTradeNo)
	for _, e := range []model.Transaction{first, second} {
		if err := s.RecordCancellationRefund(ctx, o.TradeNo, e.Provider, e.EventID, "operator", "refund-"+e.EventID, "actual refund checked"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB().Where("review_id IN (SELECT id FROM cancellation_reviews WHERE event_id=?)", second.EventID).Delete(&model.CancellationReviewAudit{}).Error; err != nil {
		t.Fatal(err)
	}
	if summary, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo); err != nil || summary.Current() {
		t.Fatal("one audit incorrectly validated both receipts", summary.Current(), err)
	}
	if summary, err := s.CancellationReviewSummary(ctx, o.ID); err != nil || summary.Status() != "recheck_required" || summary.Stale != 1 {
		t.Fatal(summary, err)
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, second.Provider, second.EventID, "operator", "refund-"+second.EventID, "existing actual refund rechecked"); err != nil {
		t.Fatal(err)
	}
	if summary, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo); err != nil || !summary.Current() {
		t.Fatal(summary.Current(), err)
	}
}

func TestCancellationCollectsCrossPlatformHistoricalAttemptWithoutOtherOrderFunds(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	old := readyOrder(t, s, "cancel-cross-platform")
	allowSelectionFixture(t, s, old.TradeNo)
	newChoice, err := s.Select(ctx, old.TradeNo, "okx", "USDC", "other-receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	other := readyOrder(t, s, "not-canceled-order")
	for _, e := range []model.Transaction{evidence(old, "binance-A"), evidence(newChoice, "okx-B"), evidence(other, "unrelated-C")} {
		if _, err = s.Process(ctx, e, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.CancelReference(ctx, old.TradeNo, old.OutTradeNo); err == nil {
		t.Fatal("paid cancellation accepted")
	}
	var rows []model.CancellationReview
	if err = s.DB().Order("id").Find(&rows).Error; err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	for _, r := range rows {
		if r.OrderID != old.ID || r.EventID == "unrelated-C" {
			t.Fatal("other order included in refund review", r)
		}
	}
	if rows[0].Provider == rows[1].Provider {
		t.Fatal("historical platform omitted", rows)
	}
}

func TestRefundReviewRechecksSourceOfRecoveredInstruction(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "refund-source")
	source := evidence(o, "legacy-source")
	source.Currency, source.State = "USDC", model.Unconfirmed
	if _, err := s.Process(ctx, source, ""); err != nil {
		t.Fatal(err)
	}
	a := model.PaymentAttempt{OrderID: o.ID, Provider: source.Provider, Receiver: source.Receiver,
		Currency: source.Currency, Units: source.Units, SelectedAt: source.OccurredAt,
		ExpiresAt: o.ExpiresAt, SettleUntil: o.ExpiresAt.Add(LateVisibilityWindow), RecoveredFromEvent: source.EventID}
	if err := s.DB().Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err != nil {
		t.Fatal(err)
	}
	receipt := evidence(o, "late-refund")
	receipt.Currency = source.Currency
	if result, err := s.Process(ctx, receipt, ""); err != nil || result != "order_closed" {
		t.Fatal(result, err)
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, receipt.Provider, receipt.EventID, "admin", "external-reference", "refund verified"); err != nil {
		t.Fatal(err)
	}
	source.Units++
	if result, err := s.Process(ctx, source, ""); err != nil || result != model.Ambiguous {
		t.Fatal(result, err)
	}
	summary, err := s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || summary.Stale != 1 || summary.Current() {
		t.Fatalf("refund review after supporting evidence changed: %+v, %v", summary, err)
	}
	// An independent issued instruction can still establish the same ownership.
	a.ID, a.RecoveredFromEvent = 0, ""
	if err := s.DB().Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	summary, err = s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || !summary.Current() {
		t.Fatalf("refund review with independent support: %+v, %v", summary, err)
	}
}

func TestOpenRefundReviewCanBeResolvedByCurrentConflictAuditAfterSupportChanges(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "open-refund-source")
	source := evidence(o, "open-refund-legacy-source")
	source.Currency, source.State = "USDC", model.Unconfirmed
	if _, err := s.Process(ctx, source, ""); err != nil {
		t.Fatal(err)
	}
	a := model.PaymentAttempt{OrderID: o.ID, Provider: source.Provider, Receiver: source.Receiver,
		Currency: source.Currency, Units: source.Units, SelectedAt: source.OccurredAt,
		ExpiresAt: o.ExpiresAt, SettleUntil: o.ExpiresAt.Add(LateVisibilityWindow), RecoveredFromEvent: source.EventID}
	if err := s.DB().Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err != nil {
		t.Fatal(err)
	}
	receipt := evidence(o, "open-refund-receipt")
	receipt.Currency = source.Currency
	if result, err := s.Process(ctx, receipt, ""); err != nil || result != "order_closed" {
		t.Fatalf("receipt: result=%q err=%v", result, err)
	}
	source.Units++
	if result, err := s.Process(ctx, source, ""); err != nil || result != model.Ambiguous {
		t.Fatalf("support contradiction: result=%q err=%v", result, err)
	}
	detail, err := s.OrderDetail(ctx, o.TradeNo)
	if err != nil || detail.CancellationSummary.Pending != 1 || detail.CancellationSummary.Uncovered != 1 ||
		len(detail.PendingDisputes) != 1 || detail.PendingDisputes[0].EventID != receipt.EventID {
		t.Fatalf("open review was not exposed for dispute: %+v err=%v", detail, err)
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, receipt.Provider, receipt.EventID,
		"admin", "not-owned", "must not bypass ownership"); err == nil {
		t.Fatal("refund recorded despite contradicted ownership")
	}
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, model.CancellationDisputeAudit{
		Provider: receipt.Provider, EventID: receipt.EventID, Generation: detail.CancellationSummary.Generation,
		Operator: "admin", Outcome: "refunded", Reference: "platform-owner-check",
		Reason: "refunded the deposit after its original ownership support changed",
	}); err != nil {
		t.Fatal(err)
	}
	summary, err := s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || !summary.Current() || summary.Pending != 0 || summary.Uncovered != 0 {
		t.Fatalf("open review did not converge after dispute: %+v err=%v", summary, err)
	}
	var review model.CancellationReview
	if err := s.DB().Where("order_id=? AND provider=? AND event_id=?", o.ID, receipt.Provider, receipt.EventID).Take(&review).Error; err != nil {
		t.Fatal(err)
	}
	if review.State != "refund_recorded" || review.ReviewGeneration != detail.CancellationSummary.Generation ||
		review.RefundReference != "platform-owner-check" || review.ResolvedAt == nil {
		t.Fatalf("open dispute did not promote the refund review: %+v", review)
	}
	var audits int64
	if err := s.DB().Model(&model.CancellationReviewAudit{}).Where("review_id=? AND generation=? AND refund_reference=?",
		review.ID, detail.CancellationSummary.Generation, "platform-owner-check").Count(&audits).Error; err != nil || audits != 1 {
		t.Fatalf("open dispute refund audit count=%d err=%v", audits, err)
	}
}

func TestStaleRefundReviewCanBeResolvedByCurrentConflictAudit(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "stale-refund-audit")
	source := evidence(o, "stale-refund-source")
	source.Currency, source.State = "USDC", model.Unconfirmed
	if _, err := s.Process(ctx, source, ""); err != nil {
		t.Fatal(err)
	}
	a := model.PaymentAttempt{OrderID: o.ID, Provider: source.Provider, Receiver: source.Receiver,
		Currency: source.Currency, Units: source.Units, SelectedAt: source.OccurredAt,
		ExpiresAt: o.ExpiresAt, SettleUntil: o.ExpiresAt.Add(LateVisibilityWindow), RecoveredFromEvent: source.EventID}
	if err := s.DB().Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err != nil {
		t.Fatal(err)
	}
	receipt := evidence(o, "stale-refund-receipt")
	receipt.Currency = source.Currency
	if result, err := s.Process(ctx, receipt, ""); err != nil || result != "order_closed" {
		t.Fatalf("receipt: result=%q err=%v", result, err)
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, receipt.Provider, receipt.EventID,
		"admin", "external-refund", "refund verified"); err != nil {
		t.Fatal(err)
	}
	source.Units++
	if result, err := s.Process(ctx, source, ""); err != nil || result != model.Ambiguous {
		t.Fatalf("stale-support replay: result=%q err=%v", result, err)
	}
	summary, err := s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || summary.Current() || summary.Stale != 1 || summary.Uncovered != 1 {
		t.Fatalf("stale refund review: %+v err=%v", summary, err)
	}
	detail, err := s.OrderDetail(ctx, o.TradeNo)
	if err != nil || len(detail.PendingDisputes) != 1 ||
		detail.PendingDisputes[0].EventID != receipt.EventID || detail.PendingDisputes[0].State != model.Confirmed {
		t.Fatalf("reviewed receipt not exposed for dispute: %+v err=%v", detail, err)
	}
	recovery, err := s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	decision := model.CancellationDisputeAudit{
		Provider: receipt.Provider, EventID: receipt.EventID, Generation: recovery.Generation,
		Operator: "admin", Outcome: "refunded", Reference: "external-refund", Reason: "rechecked original refund",
	}
	excluded := decision
	excluded.Outcome = "excluded"
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, excluded); err == nil {
		t.Fatal("confirmed reviewed receipt accepted an exclusion conclusion")
	}
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, decision); err != nil {
		t.Fatal(err)
	}
	summary, err = s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || !summary.Current() || summary.Uncovered != 0 {
		t.Fatalf("reviewed receipt did not resolve: %+v err=%v", summary, err)
	}
	if err := s.BeginRecovery(ctx, "verify old dispute is invalidated"); err != nil {
		t.Fatal(err)
	}
	summary, err = s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || summary.Current() || summary.Uncovered != 1 {
		t.Fatalf("old-generation dispute remained authoritative: %+v err=%v", summary, err)
	}
	detail, err = s.OrderDetail(ctx, o.TradeNo)
	if err != nil || len(detail.PendingDisputes) != 1 {
		t.Fatalf("stale dispute did not reopen review: %+v err=%v", detail, err)
	}
	recovery, err = s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	decision.Generation = recovery.Generation
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, decision); err != nil {
		t.Fatal(err)
	}
	summary, err = s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || !summary.Current() {
		t.Fatalf("current-generation dispute did not resolve review: %+v err=%v", summary, err)
	}
}

func TestDisputeDecisionsAreScopedToTheReceiptOrderAndGeneration(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	o := readyOrder(t, s, "cancel-disputed-extra")
	other := readyOrder(t, s, "cancel-wrong-order")
	first, second, third := evidence(o, "A"), evidence(o, "B"), evidence(o, "C")
	for _, e := range []model.Transaction{first, second, third} {
		if _, err := s.Process(ctx, e, ""); err != nil {
			t.Fatal(err)
		}
		if e.EventID != first.EventID {
			e.Units++
			if r, err := s.Process(ctx, e, ""); err != nil || r != model.Ambiguous {
				t.Fatal(r, err)
			}
		}
	}
	r, err := s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := model.CancellationDisputeAudit{Provider: o.Provider, EventID: second.EventID, Generation: r.Generation,
		Operator: "admin", Outcome: "excluded", Reference: "case-B", Reason: "confirmed duplicate event"}
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, d); err == nil {
		t.Fatal("no cancellation")
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("expected a paid conflict")
	}
	if err := s.RecordCancellationDispute(ctx, other.TradeNo, d); err == nil {
		t.Fatal("wrong order")
	}
	for _, change := range []func(*model.CancellationDisputeAudit){
		func(b *model.CancellationDisputeAudit) { b.EventID = first.EventID },
		func(b *model.CancellationDisputeAudit) { b.Provider = "okx" },
		func(b *model.CancellationDisputeAudit) { b.Generation = "" },
		func(b *model.CancellationDisputeAudit) { b.Outcome = "approved" },
		func(b *model.CancellationDisputeAudit) { b.Operator = " " },
		func(b *model.CancellationDisputeAudit) { b.Reference = "\u3000" },
		func(b *model.CancellationDisputeAudit) { b.Reason = "\n" },
	} {
		bad := d
		change(&bad)
		if err := s.RecordCancellationDispute(ctx, o.TradeNo, bad); err == nil {
			t.Fatal("invalid dispute was accepted", bad)
		}
	}
	if err := s.DB().Exec("UPDATE callbacks SET state='in_flight',lease_until=?", time.Now().Add(time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, d); err == nil {
		t.Fatal("ignored live callback")
	}
	if err := s.DB().Exec("UPDATE callbacks SET state='merchant_review',lease_until=?", time.Time{}).Error; err != nil {
		t.Fatal(err)
	}
	record := func(d model.CancellationDisputeAudit) {
		t.Helper()
		if err := s.RecordCancellationDispute(ctx, o.TradeNo, d); err != nil {
			t.Fatal(err)
		}
	}
	assert := func(want int64, current bool, state string) {
		t.Helper()
		v, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo)
		if err != nil || v.Total != 1 || v.Uncovered != want || v.Current() != current {
			t.Fatal(v, err)
		}
		q, err := s.QueueStats(ctx)
		if err != nil || q.CancellationReviewWaiting != want+v.Pending+v.Stale {
			t.Fatal(q, err)
		}
		detail, err := s.OrderDetail(ctx, o.TradeNo)
		if err != nil || int64(len(detail.PendingDisputes)) != want || detail.Callbacks[0].State != state {
			t.Fatal(detail, err)
		}
	}
	assert(2, false, "merchant_review")
	task := model.ConfirmationTask{Provider: d.Provider, EventID: d.EventID, OrderID: &o.ID, State: "manual_review", Deadline: o.ExpiresAt}
	if err := s.DB().Where("provider=? AND event_id=?", d.Provider, d.EventID).First(&task).Error; err != nil {
		t.Fatal(err)
	}
	record(d)
	if err := backfillConfirmationTasks(s.DB()); err != nil {
		t.Fatal(err)
	}
	checkConfirmation := func(want string) {
		t.Helper()
		var q model.ConfirmationTask
		if err := s.DB().Where("event_id=?", second.EventID).First(&q).Error; err != nil || q.State != want {
			t.Fatal(q, err)
		}
	}
	checkConfirmation("resolved")
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, d); err == nil {
		t.Fatal("duplicate disposition accepted")
	}
	assert(1, false, "merchant_review")
	d.EventID, d.Outcome, d.Reference, d.Reason = third.EventID, "refunded", "proof-C", "separate external refund checked"
	record(d)
	assert(0, false, "merchant_review")
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, first.Provider, first.EventID, "operator", "refund-A", "claimed payment refunded"); err != nil {
		t.Fatal(err)
	}
	assert(0, true, "canceled_refunded")
	if err := s.RetryCallback(ctx, o.TradeNo, "admin", "retry", 3); err == nil {
		t.Fatal("dispute settlement allowed delivery on canceled goods")
	}
	if err := s.BeginRecovery(ctx, "restore"); err != nil {
		t.Fatal(err)
	}
	checkConfirmation("manual_review")
	assert(2, false, "merchant_review")
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, d); err == nil {
		t.Fatal("previous generation accepted")
	}
	r, err = s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d.Generation = r.Generation
	record(d)
	assert(1, false, "merchant_review")
	detail, err := s.OrderDetail(ctx, o.TradeNo)
	if err != nil || len(detail.DisputeAudits) != 3 || len(detail.CancellationReviews) != 1 || detail.PendingDisputes[0].EventID != second.EventID {
		t.Fatal(detail, err)
	}
	for _, tx := range detail.Transactions {
		if tx.EventID != first.EventID && (tx.State != model.Ambiguous || tx.OrderID != nil || tx.AttemptID == nil || tx.Units != o.PayUnits) {
			t.Fatal("dispute resolution changed evidence", tx)
		}
	}
}

func TestCancellationHoldsDisputedConfirmationWithOnlyTaskOwnership(t *testing.T) {
	for _, scenario := range []string{"conflicting", "legacy", "late", "duplicate"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			o := readyOrder(t, s, "pending-dispute")
			receipt := evidence(o, "pending")
			receipt.State = model.Unconfirmed
			if result, err := s.Process(ctx, receipt, ""); err != nil || result != model.Unconfirmed {
				t.Fatal(result, err)
			}
			if result, err := s.Process(ctx, evidence(o, "main"), ""); err != nil || result != "paid" {
				t.Fatal(result, err)
			}
			if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
				t.Fatal("expected paid conflict")
			}
			if err := s.RecordCancellationRefund(ctx, o.TradeNo, o.Provider, "main", "admin", "external-refund", "verified"); err != nil {
				t.Fatal(err)
			}
			conflict := receipt
			conflict.State = model.Confirmed
			conflict.Units++
			if scenario == "late" {
				conflict.OccurredAt = o.ExpiresAt.Add(time.Hour)
			}
			if scenario == "duplicate" {
				conflict.Reference = "app-main"
			}
			if result, err := s.Process(ctx, conflict, ""); err != nil || result != model.Ambiguous {
				t.Fatal(result, err)
			}
			if scenario == "legacy" {
				// A v17 installation could retain only the conflicting version
				// with its original confirmation task. Never invent an attempt.
				if err := s.DB().Exec("UPDATE transactions SET units=?,attempt_id=NULL WHERE event_id='pending'", conflict.Units).Error; err != nil {
					t.Fatal(err)
				}
			}
			d, err := s.OrderDetail(ctx, o.TradeNo)
			if err != nil || d.CancellationSummary.Current() || d.CancellationSummary.Uncovered != 1 || len(d.PendingDisputes) != 1 || d.Callbacks[0].State != "merchant_review" {
				t.Fatalf("missing conflict after refund: summary=%+v disputes=%+v callback=%+v err=%v", d.CancellationSummary, d.PendingDisputes, d.Callbacks, err)
			}
			if tx := d.PendingDisputes[0]; tx.EventID != receipt.EventID || tx.OrderID != nil || tx.State != model.Ambiguous || scenario != "legacy" && (tx.Units != receipt.Units || !tx.OccurredAt.Equal(receipt.OccurredAt)) {
				t.Fatal("missing original evidence", tx)
			}
			q, n, err := s.cancellationReviewQueueWithCount(ctx)
			if err != nil || n != 1 || q[0].EventID != receipt.EventID {
				t.Fatal(q, n, err)
			}
			decision := model.CancellationDisputeAudit{Provider: o.Provider, EventID: receipt.EventID, Generation: d.CancellationSummary.Generation, Operator: "operator", Outcome: "excluded", Reference: "case", Reason: "checked"}
			if err := s.RecordCancellationDispute(ctx, o.TradeNo, decision); err != nil {
				t.Fatal(err)
			}
			if err := backfillConfirmationTasks(s.DB()); err != nil {
				t.Fatal(err)
			}
			d, err = s.OrderDetail(ctx, o.TradeNo)
			if err != nil || !d.CancellationSummary.Current() || len(d.PendingDisputes) != 0 || len(d.DisputeAudits) != 1 || d.Callbacks[0].State != "canceled_refunded" || d.Confirmations[0].State != "resolved" {
				t.Fatal("disposition not durable", d, err)
			}
			if err := s.BeginRecovery(ctx, "restore"); err != nil {
				t.Fatal(err)
			}
			if r, err := s.CancellationReviewSummary(ctx, o.ID); err != nil || r.Uncovered != 1 || r.Current() {
				t.Fatal(r, err)
			}
		})
	}
}

func TestRefundedAmbiguousOnlyDisputeCountsAsCurrentRefund(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	o := readyOrder(t, s, "refunded-ambiguous-only")
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).
		Update("recovered_from_event", "unsupported-source").Error; err != nil {
		t.Fatal(err)
	}
	receipt := evidence(o, "ambiguous-only")
	if result, err := s.Process(ctx, receipt, ""); err != nil || result != "unverified_attempt" {
		t.Fatalf("ambiguous receipt: result=%q err=%v", result, err)
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err != nil {
		t.Fatal(err)
	}
	detail, err := s.OrderDetail(ctx, o.TradeNo)
	if err != nil || detail.CancellationSummary.Uncovered != 1 || detail.CancellationSummary.Current() ||
		len(detail.CancellationReviews) != 0 {
		t.Fatalf("ambiguous receipt was not awaiting dispute: %+v err=%v", detail, err)
	}
	decision := model.CancellationDisputeAudit{
		Provider: receipt.Provider, EventID: receipt.EventID,
		Generation: detail.CancellationSummary.Generation, Operator: "admin", Outcome: "refunded",
		Reference: "external-refund", Reason: "verified that the ambiguous deposit was refunded",
	}
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, decision); err != nil {
		t.Fatal(err)
	}
	summary, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo)
	if err != nil || !summary.Current() || summary.Status() != "refund_recorded" || summary.Uncovered != 0 {
		t.Fatalf("audited external refund did not complete: %+v err=%v", summary, err)
	}

	if err := s.BeginRecovery(ctx, "restore"); err != nil {
		t.Fatal(err)
	}
	summary, err = s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || summary.Current() || summary.Uncovered != 1 {
		t.Fatalf("old-generation dispute stayed authoritative: %+v err=%v", summary, err)
	}
	decision.Generation = summary.Generation
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, decision); err != nil {
		t.Fatal(err)
	}
	summary, err = s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || !summary.Current() || summary.Status() != "refund_recorded" {
		t.Fatalf("rechecked external refund did not complete: %+v err=%v", summary, err)
	}
}

func TestFirstSharedDepositKeepsOneUnassignedDispute(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(map[bool]string{false: "confirmed", true: "pending-first"}[pending], func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			a, b := readyOrder(t, s, "shared-a"), readyOrder(t, s, "shared-b")
			other := readyOrder(t, s, "not-a-candidate")
			if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", b.ID).Update("units", a.PayUnits).Error; err != nil {
				t.Fatal(err)
			}
			tx := evidence(a, "unassigned")
			if pending {
				tx.State = model.Unconfirmed
				if _, err := s.Process(ctx, tx, ""); err != nil {
					t.Fatal(err)
				}
				tx.State = model.Confirmed
			}
			if result, err := s.Process(ctx, tx, ""); err != nil || result != "multiple_orders" {
				t.Fatal(result, err)
			}
			dash, err := s.DashboardSnapshot(ctx)
			if err != nil || len(dash.ConfirmationReviews) != 1 || dash.ConfirmationReviews[0].OrderID != nil ||
				dash.ConfirmationReviews[0].CandidateTradeNo != a.TradeNo || dash.ConfirmationReviews[0].TradeNo != "" {
				t.Fatalf("missing unassigned review: %+v err=%v", dash.ConfirmationReviews, err)
			}
			for range 2 {
				detail, err := s.OrderDetail(ctx, a.TradeNo)
				if err != nil || len(detail.SharedReceipts) != 1 || detail.SharedReceipts[0].TradeNo != b.TradeNo ||
					detail.SharedReceipts[0].EventID != tx.EventID {
					t.Fatal("missing or misattributed candidate", detail, err)
				}
				detail.SharedReceipts[0].TradeNo = "mutated"
			}
			for _, o := range []*model.Order{a, b, other} {
				if err := s.Cancel(ctx, o.TradeNo); err != nil {
					t.Fatal(err)
				}
			}
			check := func(pending bool, audits int) string {
				t.Helper()
				var generation string
				for _, o := range []*model.Order{a, b} {
					detail, err := s.OrderDetail(ctx, o.TradeNo)
					if err != nil {
						t.Fatal(err)
					}
					summary := detail.CancellationSummary
					generation = summary.Generation
					if (len(detail.PendingDisputes) == 1) != pending || (summary.Uncovered == 1) != pending ||
						summary.Total != 0 || summary.Current() != (!pending && audits > 0) ||
						len(detail.DisputeAudits) != audits || len(detail.Transactions) != 0 {
						t.Fatalf("%s: summary=%+v pending=%v audits=%v transactions=%v", o.TradeNo, summary, detail.PendingDisputes, detail.DisputeAudits, detail.Transactions)
					}
				}
				if detail, err := s.OrderDetail(ctx, other.TradeNo); err != nil || detail.CancellationSummary.Present() || len(detail.DisputeAudits) != 0 {
					t.Fatal("unrelated order affected", err)
				}
				return generation
			}
			d := model.CancellationDisputeAudit{Generation: check(true, 0), Provider: tx.Provider, EventID: tx.EventID, Operator: "admin",
				Outcome: "refunded", Reference: "refund-once", Reason: "checked the same deposit across both candidates"}
			if err := s.RecordCancellationDispute(ctx, other.TradeNo, d); err == nil {
				t.Fatal("unrelated order resolved shared dispute")
			}
			if err := s.RecordCancellationDispute(ctx, a.TradeNo, d); err != nil {
				t.Fatal(err)
			}
			if err := s.RecordCancellationDispute(ctx, b.TradeNo, d); err == nil {
				t.Fatal("same event reviewed twice")
			}
			if err := backfillConfirmationTasks(s.DB()); err != nil {
				t.Fatal(err)
			}
			check(false, 1)
			if snap, err := s.DashboardSnapshot(ctx); err != nil || snap.ReviewConfirmations != 0 || len(snap.CancellationReviewQueue) != 0 {
				t.Fatal("audited event reopened", err)
			}
			if err := s.BeginRecovery(ctx, "drill"); err != nil {
				t.Fatal(err)
			}
			d.Generation = check(true, 1)
			if err := s.RecordCancellationDispute(ctx, b.TradeNo, d); err != nil {
				t.Fatal(err)
			}
			check(false, 2)
			var saved model.Transaction
			if err := s.DB().First(&saved, "event_id=?", tx.EventID).Error; err != nil || saved.OrderID != nil || saved.AttemptID != nil || saved.State != model.Ambiguous {
				t.Fatal(saved, err)
			}
		})
	}
}

func TestPendingSharedDepositFreezesEveryCandidateBeforeConfirmation(t *testing.T) {
	for _, dispute := range []string{"multiple_orders", "conflicting_evidence", "duplicate_reference"} {
		t.Run(dispute, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			a, b := readyOrder(t, s, "pending-shared-a"), readyOrder(t, s, "pending-shared-b")
			tx := evidence(a, "pending-shared")
			tx.State = model.Unconfirmed
			if result, err := s.Process(ctx, tx, ""); err != nil || result != "pending" {
				t.Fatal(result, err)
			}
			var task model.ConfirmationTask
			if err := s.DB().First(&task, "provider=? AND event_id=?", tx.Provider, tx.EventID).Error; err != nil || task.OrderID == nil || *task.OrderID != a.ID {
				t.Fatalf("setup did not bind the pending receipt to A: %+v err=%v", task, err)
			}
			if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", b.ID).Update("units", a.PayUnits).Error; err != nil {
				t.Fatal(err)
			}

			switch dispute {
			case "conflicting_evidence":
				tx.Units++
			}
			baseline := evidence(b, "existing-reference")
			if _, err := s.Process(ctx, baseline, ""); err != nil {
				t.Fatal(err)
			}
			if dispute == "duplicate_reference" {
				tx.Reference = baseline.Reference
			}
			tx.State = model.Confirmed
			result, err := s.Process(ctx, tx, "")
			if err != nil || result == "paid" {
				t.Fatalf("shared pending receipt was claimed: %q err=%v", result, err)
			}
			if dispute == "multiple_orders" && result != dispute {
				t.Fatalf("got %q, want %q", result, dispute)
			}

			if err := s.DB().First(&task, "provider=? AND event_id=?", tx.Provider, tx.EventID).Error; err != nil || task.OrderID != nil || task.State != "manual_review" {
				t.Fatalf("shared pending task kept a false owner: %+v err=%v", task, err)
			}
			var candidates []uint
			if err := s.DB().Model(&model.DisputeCandidate{}).Where("provider=? AND event_id=?", tx.Provider, tx.EventID).
				Order("order_id").Pluck("order_id", &candidates).Error; err != nil || !slices.Equal(candidates, []uint{a.ID, b.ID}) {
				t.Fatalf("candidate snapshot=%v err=%v", candidates, err)
			}
			for _, o := range []*model.Order{a, b} {
				detail, err := s.OrderDetail(ctx, o.TradeNo)
				if err != nil || len(detail.SharedReceipts) != 1 || detail.SharedReceipts[0].EventID != tx.EventID ||
					detail.Order.Status != model.Ready {
					t.Fatalf("%s lost shared dispute or gained ownership: %+v err=%v", o.TradeNo, detail, err)
				}
			}
		})
	}
}

func TestCancellationRescanPreservesReviewedReceiptsAfterSupportChanges(t *testing.T) {
	for _, refunded := range []bool{false, true} {
		name := map[bool]string{false: "open-review", true: "refund-recorded"}[refunded]
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			o := readyOrder(t, s, "review-rescan-"+name)
			source := evidence(o, "review-rescan-source-"+name)
			source.Currency, source.State = "USDC", model.Unconfirmed
			if result, err := s.Process(ctx, source, ""); err != nil || result != "pending" {
				t.Fatalf("pending source: result=%q err=%v", result, err)
			}
			a := model.PaymentAttempt{
				OrderID: o.ID, Provider: source.Provider, Receiver: source.Receiver,
				Currency: source.Currency, Units: source.Units, SelectedAt: source.OccurredAt,
				ExpiresAt: o.ExpiresAt, SettleUntil: o.ExpiresAt.Add(LateVisibilityWindow),
				RecoveredFromEvent: source.EventID,
			}
			if err := s.DB().Create(&a).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err != nil {
				t.Fatal(err)
			}
			receipt := evidence(o, "review-rescan-receipt-"+name)
			receipt.Currency = source.Currency
			if result, err := s.Process(ctx, receipt, ""); err != nil || result != "order_closed" {
				t.Fatalf("canceled receipt: result=%q err=%v", result, err)
			}
			if refunded {
				if err := s.RecordCancellationRefund(ctx, o.TradeNo, receipt.Provider, receipt.EventID,
					"admin", "external-refund", "refund verified before support changed"); err != nil {
					t.Fatal(err)
				}
			}
			source.Units++
			if result, err := s.Process(ctx, source, ""); err != nil || result != model.Ambiguous {
				t.Fatalf("changed supporting evidence: result=%q err=%v", result, err)
			}
			if err := backfillConfirmationTasks(s.DB()); err != nil {
				t.Fatal(err)
			}
			var stored model.Transaction
			if err := s.DB().First(&stored, "provider=? AND event_id=?", receipt.Provider, receipt.EventID).Error; err != nil ||
				stored.State != model.Confirmed || stored.OrderID != nil || stored.AttemptID == nil {
				t.Fatalf("reviewed receipt was rewritten: %+v err=%v", stored, err)
			}
			summary, err := s.CancellationReviewSummary(ctx, o.ID)
			if err != nil || summary.Current() || summary.Total != 1 || summary.Uncovered != 1 {
				t.Fatalf("review did not require recheck: %+v err=%v", summary, err)
			}
			if refunded && summary.Stale != 1 || !refunded && summary.Pending != 1 {
				t.Fatalf("review state was not preserved: %+v", summary)
			}
		})
	}
}

func TestPendingSharedDepositDoesNotFreezeCandidatesBeforeConflict(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	a, b := readyOrder(t, s, "pending-clean-a"), readyOrder(t, s, "pending-clean-b")
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", b.ID).Update("units", a.PayUnits).Error; err != nil {
		t.Fatal(err)
	}
	tx := evidence(a, "pending-clean")
	tx.State = model.Unconfirmed
	if result, err := s.Process(ctx, tx, ""); err != nil || result != "pending" {
		t.Fatal(result, err)
	}
	countCandidates := func() int64 {
		t.Helper()
		var count int64
		if err := s.DB().Model(&model.DisputeCandidate{}).
			Where("provider=? AND event_id=?", tx.Provider, tx.EventID).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		return count
	}
	if count := countCandidates(); count != 0 {
		t.Fatalf("pending receipt froze %d dispute candidates", count)
	}
	// Startup repair removes candidate rows left by earlier unreleased builds.
	if err := s.DB().Create(&model.DisputeCandidate{Provider: tx.Provider, EventID: tx.EventID, OrderID: a.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := backfillConfirmationTasks(s.DB()); err != nil {
		t.Fatal(err)
	}
	if count := countCandidates(); count != 0 {
		t.Fatalf("startup repair left %d pending dispute candidates", count)
	}
	if err := s.DB().Create(&model.DisputeCandidate{Provider: tx.Provider, EventID: tx.EventID, OrderID: a.ID}).Error; err != nil {
		t.Fatal(err)
	}
	tx.State = model.Rejected
	if result, err := s.Process(ctx, tx, ""); err != nil || result != "rejected" {
		t.Fatal(result, err)
	}
	if count := countCandidates(); count != 0 {
		t.Fatalf("rejected receipt retained %d dispute candidates", count)
	}
	var task model.ConfirmationTask
	if err := s.DB().First(&task, "provider=? AND event_id=?", tx.Provider, tx.EventID).Error; err != nil || task.State != "resolved" {
		t.Fatalf("rejected receipt task=%+v err=%v", task, err)
	}
}

func TestManualReviewSharedDisputeClearsStaleOwner(t *testing.T) {
	for _, dispute := range []string{"multiple_orders", "conflicting_evidence"} {
		t.Run(dispute, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			a, b := readyOrder(t, s, "manual-shared-a"), readyOrder(t, s, "manual-shared-b")
			if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", a.ID).
				Update("settle_until", time.Now().Add(-time.Second)).Error; err != nil {
				t.Fatal(err)
			}
			tx := evidence(a, "manual-shared")
			tx.State = model.Unconfirmed
			if result, err := s.Process(ctx, tx, ""); err != nil || result != "pending" {
				t.Fatal(result, err)
			}
			var task model.ConfirmationTask
			if err := s.DB().First(&task, "provider=? AND event_id=?", tx.Provider, tx.EventID).Error; err != nil ||
				task.State != "manual_review" || task.OrderID == nil || *task.OrderID != a.ID {
				t.Fatalf("setup task=%+v err=%v", task, err)
			}
			if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", b.ID).
				Update("units", a.PayUnits).Error; err != nil {
				t.Fatal(err)
			}
			if dispute == "conflicting_evidence" {
				tx.Units++
			} else {
				tx.State = model.Confirmed
			}
			result, err := s.Process(ctx, tx, "")
			if err != nil || (dispute == "multiple_orders" && result != dispute) ||
				(dispute == "conflicting_evidence" && result != model.Ambiguous) {
				t.Fatalf("result=%q err=%v", result, err)
			}
			if err := s.DB().First(&task, "provider=? AND event_id=?", tx.Provider, tx.EventID).Error; err != nil ||
				task.State != "manual_review" || task.OrderID != nil {
				t.Fatalf("stale owner survived: task=%+v err=%v", task, err)
			}
			var candidates []uint
			if err := s.DB().Model(&model.DisputeCandidate{}).
				Where("provider=? AND event_id=?", tx.Provider, tx.EventID).
				Order("order_id").Pluck("order_id", &candidates).Error; err != nil ||
				!slices.Equal(candidates, []uint{a.ID, b.ID}) {
				t.Fatalf("candidates=%v err=%v", candidates, err)
			}
			for _, o := range []*model.Order{a, b} {
				if err := s.Cancel(ctx, o.TradeNo); err != nil {
					t.Fatal(err)
				}
			}
			detail, err := s.OrderDetail(ctx, b.TradeNo)
			if err != nil {
				t.Fatal(err)
			}
			decision := model.CancellationDisputeAudit{
				Provider: tx.Provider, EventID: tx.EventID, Generation: detail.CancellationSummary.Generation,
				Operator: "admin", Outcome: "excluded", Reference: "manual-shared-case", Reason: "checked both candidates",
			}
			if err := s.RecordCancellationDispute(ctx, b.TradeNo, decision); err != nil {
				t.Fatal(err)
			}
			if err := s.DB().First(&task, "provider=? AND event_id=?", tx.Provider, tx.EventID).Error; err != nil ||
				task.State != "resolved" || task.OrderID != nil {
				t.Fatalf("shared task did not resolve: task=%+v err=%v", task, err)
			}
		})
	}
}

func TestConflictReplayWithAttemptIDFreezesEverySharedCandidate(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	a, b := readyOrder(t, s, "conflict-shared-a"), readyOrder(t, s, "conflict-shared-b")
	first := evidence(a, "conflict-shared-first")
	if result, err := s.Process(ctx, first, ""); err != nil || result != "paid" {
		t.Fatalf("first payment result=%q err=%v", result, err)
	}
	extra := evidence(a, "conflict-shared-extra")
	if result, err := s.Process(ctx, extra, ""); err != nil || result != "additional_payment" {
		t.Fatalf("extra payment result=%q err=%v", result, err)
	}
	var original model.PaymentAttempt
	if err := s.DB().Where("order_id=?", a.ID).First(&original).Error; err != nil {
		t.Fatal(err)
	}
	overlap := original
	overlap.ID, overlap.OrderID = 0, b.ID
	if err := s.DB().Create(&overlap).Error; err != nil {
		t.Fatal(err)
	}

	// A changed replay retains the original attempt as evidence. It must still
	// freeze both saved instructions before conflicting evidence is reviewed.
	conflicting := extra
	conflicting.Units++
	if result, err := s.Process(ctx, conflicting, ""); err != nil || result != model.Ambiguous {
		t.Fatalf("conflicting replay result=%q err=%v", result, err)
	}
	var stored model.Transaction
	if err := s.DB().First(&stored, "provider=? AND event_id=?", extra.Provider, extra.EventID).Error; err != nil {
		t.Fatalf("conflicting replay lost stored evidence: %+v err=%v", stored, err)
	}
	if stored.AttemptID == nil || stored.State != model.Ambiguous || stored.Reason != "conflicting_evidence" {
		t.Fatalf("conflicting replay did not preserve its evidence link: %+v", stored)
	}
	var candidates []uint
	if err := s.DB().Model(&model.DisputeCandidate{}).
		Where("provider=? AND event_id=?", extra.Provider, extra.EventID).
		Order("order_id").Pluck("order_id", &candidates).Error; err != nil ||
		!slices.Equal(candidates, []uint{a.ID, b.ID}) {
		t.Fatalf("conflict candidates=%v err=%v", candidates, err)
	}
	var task model.ConfirmationTask
	if err := s.DB().First(&task, "provider=? AND event_id=?", extra.Provider, extra.EventID).Error; err != nil ||
		task.State != "manual_review" || task.OrderID != nil {
		t.Fatalf("shared confirmation task=%+v err=%v", task, err)
	}

	if err := s.Cancel(ctx, b.TradeNo); err != nil {
		t.Fatal(err)
	}
	detail, err := s.OrderDetail(ctx, b.TradeNo)
	if err != nil || len(detail.SharedReceipts) != 1 || len(detail.PendingDisputes) != 1 ||
		detail.CancellationSummary.Uncovered != 1 {
		t.Fatalf("other candidate cannot review the conflict: detail=%+v err=%v", detail, err)
	}
	decision := model.CancellationDisputeAudit{
		Provider: extra.Provider, EventID: extra.EventID, Generation: detail.CancellationSummary.Generation,
		Operator: "admin", Outcome: "excluded", Reference: "conflict-shared-case", Reason: "checked both matching orders",
	}
	if err := s.RecordCancellationDispute(ctx, b.TradeNo, decision); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCancellationDispute(ctx, a.TradeNo, decision); err == nil {
		t.Fatal("same shared event reviewed twice")
	}
	detail, err = s.OrderDetail(ctx, b.TradeNo)
	if err != nil || len(detail.PendingDisputes) != 0 || detail.CancellationSummary.Uncovered != 0 ||
		len(detail.DisputeAudits) != 1 {
		t.Fatalf("conflict disposition did not converge: detail=%+v err=%v", detail, err)
	}
}

func TestUnsupportedOverlappingInstructionsRemainReviewable(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	a, b := readyOrder(t, s, "unsupported-shared-a"), readyOrder(t, s, "unsupported-shared-b")
	base := time.Now().Add(-time.Minute)
	expires := base.Add(time.Hour)
	units := a.PayUnits
	if err := s.DB().Model(&model.Order{}).Where("id IN ?", []uint{a.ID, b.ID}).
		Updates(map[string]any{"selected_at": base, "expires_at": expires, "pay_units": units}).Error; err != nil {
		t.Fatal(err)
	}
	for i, o := range []*model.Order{a, b} {
		source := evidence(o, "unsupported-shared-source-"+string(rune('a'+i)))
		source.Provider, source.Receiver, source.Currency, source.Units = a.Provider, a.Receiver, a.Currency, units
		source.OccurredAt, source.State = base, model.Ambiguous
		if err := s.DB().Create(&source).Error; err != nil {
			t.Fatal(err)
		}
		if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).
			Updates(map[string]any{"provider": a.Provider, "receiver": a.Receiver, "currency": a.Currency,
				"units": units, "selected_at": base, "expires_at": expires,
				"settle_until": expires.Add(LateVisibilityWindow), "recovered_from_event": source.EventID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	receipt := evidence(a, "unsupported-shared-receipt")
	receipt.Provider, receipt.Receiver, receipt.Currency, receipt.Units = a.Provider, a.Receiver, a.Currency, units
	receipt.OccurredAt = base
	if result, err := s.Process(ctx, receipt, ""); err != nil || result != "multiple_orders" {
		t.Fatalf("overlapping unsupported receipt result=%q err=%v", result, err)
	}
	var stored model.Transaction
	if err := s.DB().First(&stored, "provider=? AND event_id=?", receipt.Provider, receipt.EventID).Error; err != nil ||
		stored.State != model.Ambiguous || stored.Reason != "multiple_orders" {
		t.Fatalf("overlapping unsupported receipt=%+v err=%v", stored, err)
	}
	var candidates []uint
	if err := s.DB().Model(&model.DisputeCandidate{}).
		Where("provider=? AND event_id=?", receipt.Provider, receipt.EventID).
		Order("order_id").Pluck("order_id", &candidates).Error; err != nil ||
		!slices.Equal(candidates, []uint{a.ID, b.ID}) {
		t.Fatalf("unsupported review candidates=%v err=%v", candidates, err)
	}
	var task model.ConfirmationTask
	if err := s.DB().First(&task, "provider=? AND event_id=?", receipt.Provider, receipt.EventID).Error; err != nil ||
		task.State != "manual_review" || task.OrderID != nil {
		t.Fatalf("unsupported shared task=%+v err=%v", task, err)
	}
	if err := s.Cancel(ctx, b.TradeNo); err != nil {
		t.Fatal(err)
	}
	detail, err := s.OrderDetail(ctx, b.TradeNo)
	if err != nil || len(detail.SharedReceipts) != 1 || len(detail.PendingDisputes) != 1 ||
		detail.CancellationSummary.Uncovered != 1 {
		t.Fatalf("unsupported instruction receipt is not reviewable: detail=%+v err=%v", detail, err)
	}
	if err := s.RecordCancellationDispute(ctx, b.TradeNo, model.CancellationDisputeAudit{
		Provider: receipt.Provider, EventID: receipt.EventID, Generation: detail.CancellationSummary.Generation,
		Operator: "admin", Outcome: "refunded", Reference: "unsupported-shared-refund", Reason: "verified refund across instructions",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCancellationDispute(ctx, a.TradeNo, model.CancellationDisputeAudit{
		Provider: receipt.Provider, EventID: receipt.EventID, Generation: detail.CancellationSummary.Generation,
		Operator: "admin", Outcome: "refunded", Reference: "unsupported-shared-refund-again", Reason: "reviewed the other instruction",
	}); err == nil {
		t.Fatal("same unsupported shared event reviewed twice")
	}
	detail, err = s.OrderDetail(ctx, b.TradeNo)
	if err != nil || len(detail.PendingDisputes) != 0 || detail.CancellationSummary.Uncovered != 0 ||
		len(detail.DisputeAudits) != 1 {
		t.Fatalf("unsupported shared dispute did not close: detail=%+v err=%v", detail, err)
	}
}

func TestSecondPrecisionSharedReceiptIncludesCandidateSelectedWithinOccurrence(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	first, second := readyOrder(t, s, "second-shared-first"), readyOrder(t, s, "second-shared-second")
	base := time.Now().Truncate(time.Second).Add(time.Minute)
	expires := base.Add(time.Hour)
	units := first.PayUnits

	if err := s.DB().Model(&model.Order{}).Where("id=?", first.ID).Updates(map[string]any{
		"provider": "bybit", "pay_units": units, "selected_at": base.Add(-100 * time.Millisecond), "expires_at": expires,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.Order{}).Where("id=?", second.ID).Updates(map[string]any{
		"provider": "bybit", "pay_units": units, "selected_at": base.Add(100 * time.Millisecond), "expires_at": expires,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", first.ID).Updates(map[string]any{
		"provider": "bybit", "units": units, "selected_at": base.Add(-100 * time.Millisecond),
		"expires_at": expires, "settle_until": expires.Add(LateVisibilityWindow),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", second.ID).Updates(map[string]any{
		"provider": "bybit", "units": units, "selected_at": base.Add(100 * time.Millisecond),
		"expires_at": expires, "settle_until": expires.Add(LateVisibilityWindow),
	}).Error; err != nil {
		t.Fatal(err)
	}
	receipt := model.Transaction{
		Provider: "bybit", EventID: "second-shared", Reference: "second-shared",
		Receiver: first.Receiver, Currency: first.Currency, Units: units, OccurredAt: base,
		SecondPrecision: true, State: model.Confirmed,
	}
	if result, err := s.Process(ctx, receipt, ""); err != nil || result != "multiple_orders" {
		t.Fatalf("result=%q err=%v", result, err)
	}
	var candidates []uint
	if err := s.DB().Model(&model.DisputeCandidate{}).
		Where("provider=? AND event_id=?", receipt.Provider, receipt.EventID).
		Order("order_id").Pluck("order_id", &candidates).Error; err != nil ||
		!slices.Equal(candidates, []uint{first.ID, second.ID}) {
		t.Fatalf("candidates=%v err=%v", candidates, err)
	}

	for _, order := range []*model.Order{first, second} {
		if err := s.Cancel(ctx, order.TradeNo); err != nil {
			t.Fatal(err)
		}
	}
	detail, err := s.OrderDetail(ctx, second.TradeNo)
	if err != nil || len(detail.PendingDisputes) != 1 || len(detail.SharedReceipts) != 1 ||
		detail.CancellationSummary.Uncovered != 1 {
		t.Fatalf("shared second-precision receipt is hidden: detail=%+v err=%v", detail, err)
	}
	decision := model.CancellationDisputeAudit{
		Provider: receipt.Provider, EventID: receipt.EventID, Generation: detail.CancellationSummary.Generation,
		Operator: "admin", Outcome: "excluded", Reference: "second-shared-case", Reason: "checked both matching orders",
	}
	if err := s.RecordCancellationDispute(ctx, second.TradeNo, decision); err != nil {
		t.Fatal(err)
	}
	for _, order := range []*model.Order{first, second} {
		detail, err := s.OrderDetail(ctx, order.TradeNo)
		if err != nil || len(detail.PendingDisputes) != 0 || detail.CancellationSummary.Uncovered != 0 ||
			len(detail.DisputeAudits) != 1 {
			t.Fatalf("%s did not receive the shared decision: detail=%+v err=%v", order.TradeNo, detail, err)
		}
	}
}

func TestCancellationCollectsConfirmedUnlinkedOverlap(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	a := readyOrder(t, s, "unlinked-overlap-a")
	tx := evidence(a, "unlinked-overlap")
	tx.OccurredAt = a.SelectedAt.Add(time.Second)
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", a.ID).
		Update("settle_until", time.Now().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if result, err := s.Process(ctx, tx, ""); err != nil || result != "late_payment_review_required" {
		t.Fatalf("late receipt result=%q err=%v", result, err)
	}

	b := readyOrder(t, s, "unlinked-overlap-b")
	if err := s.DB().Model(&model.Order{}).Where("id=?", b.ID).Updates(map[string]any{
		"pay_units": a.PayUnits, "selected_at": a.SelectedAt, "expires_at": a.ExpiresAt,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", b.ID).Updates(map[string]any{
		"units": a.PayUnits, "selected_at": a.SelectedAt, "expires_at": a.ExpiresAt,
		"settle_until": a.ExpiresAt.Add(LateVisibilityWindow),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, a.TradeNo); err != nil {
		t.Fatal(err)
	}
	var stored model.Transaction
	if err := s.DB().First(&stored, "provider=? AND event_id=?", tx.Provider, tx.EventID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.State != model.Ambiguous || stored.Reason != "multiple_orders" || stored.AttemptID != nil {
		t.Fatalf("overlapping receipt was not frozen for review: %+v", stored)
	}
	var candidates []uint
	if err := s.DB().Model(&model.DisputeCandidate{}).
		Where("provider=? AND event_id=?", tx.Provider, tx.EventID).
		Order("order_id").Pluck("order_id", &candidates).Error; err != nil ||
		!slices.Equal(candidates, []uint{a.ID, b.ID}) {
		t.Fatalf("candidates=%v err=%v", candidates, err)
	}
	var task model.ConfirmationTask
	if err := s.DB().First(&task, "provider=? AND event_id=?", tx.Provider, tx.EventID).Error; err != nil ||
		task.State != "manual_review" || task.OrderID != nil {
		t.Fatalf("task=%+v err=%v", task, err)
	}
	if err := s.Cancel(ctx, b.TradeNo); err != nil {
		t.Fatal(err)
	}
	for _, o := range []*model.Order{a, b} {
		detail, err := s.OrderDetail(ctx, o.TradeNo)
		if err != nil || len(detail.PendingDisputes) != 1 || len(detail.SharedReceipts) != 1 ||
			detail.CancellationSummary.Uncovered != 1 {
			t.Fatalf("%s missing shared receipt: detail=%+v err=%v", o.TradeNo, detail, err)
		}
	}
	queue, _, err := s.cancellationReviewQueueWithCount(ctx)
	if err != nil || len(queue) != 2 {
		t.Fatalf("queue=%+v err=%v", queue, err)
	}
	detail, err := s.OrderDetail(ctx, b.TradeNo)
	if err != nil {
		t.Fatal(err)
	}
	decision := model.CancellationDisputeAudit{
		Provider: tx.Provider, EventID: tx.EventID, Generation: detail.CancellationSummary.Generation,
		Operator: "admin", Outcome: "excluded", Reference: "case-1", Reason: "checked both matching orders",
	}
	if err := s.RecordCancellationDispute(ctx, b.TradeNo, decision); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().First(&decision, "provider=? AND event_id=?", tx.Provider, tx.EventID).Error; err != nil ||
		decision.AttemptID != 0 {
		t.Fatalf("shared audit retained a false owner: %+v err=%v", decision, err)
	}
	for _, o := range []*model.Order{a, b} {
		detail, err := s.OrderDetail(ctx, o.TradeNo)
		if err != nil || len(detail.PendingDisputes) != 0 || detail.CancellationSummary.Uncovered != 0 ||
			len(detail.DisputeAudits) != 1 {
			t.Fatalf("%s did not receive the shared decision: detail=%+v err=%v", o.TradeNo, detail, err)
		}
	}
}

func TestDuplicateReferenceReceiptAfterRefundStillRequiresDisputeReview(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	o := readyOrder(t, s, "duplicate-after-refund")
	first := evidence(o, "first-refunded")
	if result, err := s.Process(ctx, first, ""); err != nil || result != "paid" {
		t.Fatal(result, err)
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("paid order was canceled without review")
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, first.Provider, first.EventID, "operator", "refund-1", "refunded first receipt"); err != nil {
		t.Fatal(err)
	}
	summary, err := s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || !summary.Current() {
		t.Fatalf("first refund did not complete: %+v err=%v", summary, err)
	}
	detail, err := s.OrderDetail(ctx, o.TradeNo)
	if err != nil || len(detail.Callbacks) != 1 || detail.Callbacks[0].State != "canceled_refunded" {
		t.Fatalf("first refund did not close callback: %+v err=%v", detail, err)
	}

	duplicate := evidence(o, "duplicate-receipt")
	duplicate.Reference = first.Reference
	if result, err := s.Process(ctx, duplicate, ""); err != nil || result != model.Ambiguous {
		t.Fatalf("duplicate reference result=%q err=%v", result, err)
	}
	detail, err = s.OrderDetail(ctx, o.TradeNo)
	if err != nil || detail.CancellationSummary.Current() || detail.CancellationSummary.Uncovered != 1 ||
		len(detail.PendingDisputes) != 1 || detail.PendingDisputes[0].EventID != duplicate.EventID ||
		len(detail.Confirmations) != 1 || detail.Confirmations[0].State != "manual_review" ||
		detail.Confirmations[0].OrderID == nil || *detail.Confirmations[0].OrderID != o.ID ||
		len(detail.Transactions) != 2 || len(detail.Callbacks) != 1 || detail.Callbacks[0].State != "merchant_review" {
		t.Fatalf("duplicate receipt was not reviewable: %+v err=%v", detail, err)
	}
	queue, total, err := s.cancellationReviewQueueWithCount(ctx)
	if err != nil || total != 1 || len(queue) != 1 || queue[0].EventID != duplicate.EventID {
		t.Fatalf("queue=%+v total=%d err=%v", queue, total, err)
	}

	decision := model.CancellationDisputeAudit{Generation: detail.CancellationSummary.Generation,
		Provider: duplicate.Provider, EventID: duplicate.EventID, Operator: "admin", Outcome: "excluded",
		Reference: "platform-case", Reason: "confirmed duplicate notification was not a second deposit"}
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, decision); err != nil {
		t.Fatal(err)
	}
	summary, err = s.CancellationReviewSummary(ctx, o.ID)
	if err != nil || !summary.Current() || summary.Uncovered != 0 {
		t.Fatalf("dispute review did not resolve: %+v err=%v", summary, err)
	}
	detail, err = s.OrderDetail(ctx, o.TradeNo)
	if err != nil || len(detail.DisputeAudits) != 1 || len(detail.Callbacks) != 1 || detail.Callbacks[0].State != "canceled_refunded" {
		t.Fatalf("resolved callback state not restored: %+v err=%v", detail, err)
	}
}

func TestMismatchedDuplicateReferenceReceiptStaysLinkedToRefundReview(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*model.Transaction)
	}{
		{name: "different_amount", mutate: func(tx *model.Transaction) { tx.Units++ }},
		{name: "outside_window", mutate: func(tx *model.Transaction) { tx.OccurredAt = tx.OccurredAt.Add(-30 * 24 * time.Hour) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			o := readyOrder(t, s, "mismatched-duplicate")
			first := evidence(o, "first-refunded")
			if result, err := s.Process(ctx, first, ""); err != nil || result != "paid" {
				t.Fatal(result, err)
			}
			if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
				t.Fatal("paid order was canceled without review")
			}
			duplicate := evidence(o, "duplicate-receipt")
			duplicate.Reference = first.Reference
			tc.mutate(&duplicate)
			if result, err := s.Process(ctx, duplicate, ""); err != nil || result != model.Ambiguous {
				t.Fatalf("duplicate reference result=%q err=%v", result, err)
			}
			var stored model.Transaction
			if err := s.DB().First(&stored, "provider=? AND event_id=?", duplicate.Provider, duplicate.EventID).Error; err != nil ||
				stored.State != model.Ambiguous || stored.Reason != "duplicate_reference" || stored.OrderID != nil || stored.AttemptID != nil {
				t.Fatalf("duplicate was claimed or misclassified: %+v err=%v", stored, err)
			}

			detail, err := s.OrderDetail(ctx, o.TradeNo)
			if err != nil || detail.CancellationSummary.Current() || detail.CancellationSummary.Uncovered != 1 ||
				len(detail.PendingDisputes) != 1 || detail.PendingDisputes[0].EventID != duplicate.EventID ||
				len(detail.Confirmations) != 1 || detail.Confirmations[0].OrderID == nil ||
				*detail.Confirmations[0].OrderID != o.ID || len(detail.Transactions) != 2 ||
				len(detail.Callbacks) != 1 || detail.Callbacks[0].State != "merchant_review" {
				t.Fatalf("mismatched duplicate was not reviewable: %+v err=%v", detail, err)
			}
			// Reproduce an orphan written by an earlier release and verify the
			// restart repair restores the same review link.
			if err := s.DB().Exec(`UPDATE confirmation_tasks SET order_id=NULL WHERE provider=? AND event_id=?`,
				duplicate.Provider, duplicate.EventID).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Exec(`UPDATE callbacks SET state='canceled_refunded' WHERE order_id=?`,
				o.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := backfillAdditionalCancellationReviews(s.DB()); err != nil {
				t.Fatal(err)
			}
			detail, err = s.OrderDetail(ctx, o.TradeNo)
			if err != nil || len(detail.Confirmations) != 1 || detail.Confirmations[0].OrderID == nil ||
				*detail.Confirmations[0].OrderID != o.ID || detail.Callbacks[0].State != "merchant_review" {
				t.Fatalf("restart repair did not restore the review link: %+v err=%v", detail, err)
			}
			if err := s.RecordCancellationRefund(ctx, o.TradeNo, first.Provider, first.EventID, "operator", "refund-1", "refunded first receipt"); err != nil {
				t.Fatal(err)
			}
			summary, err := s.CancellationReviewSummary(ctx, o.ID)
			if err != nil || summary.Current() || summary.Uncovered != 1 {
				t.Fatalf("refund hid the duplicate conflict: %+v err=%v", summary, err)
			}
			detail, err = s.OrderDetail(ctx, o.TradeNo)
			if err != nil || len(detail.Callbacks) != 1 || detail.Callbacks[0].State != "merchant_review" {
				t.Fatalf("refund released the callback: %+v err=%v", detail, err)
			}
			queue, total, err := s.cancellationReviewQueueWithCount(ctx)
			if err != nil || total != 1 || len(queue) != 1 || queue[0].EventID != duplicate.EventID {
				t.Fatalf("queue=%+v total=%d err=%v", queue, total, err)
			}

			decision := model.CancellationDisputeAudit{Generation: detail.CancellationSummary.Generation,
				Provider: duplicate.Provider, EventID: duplicate.EventID, Operator: "admin", Outcome: "excluded",
				Reference: "platform-case", Reason: "confirmed duplicate notification matched the refunded receipt"}
			if err := s.RecordCancellationDispute(ctx, o.TradeNo, decision); err != nil {
				t.Fatal(err)
			}
			summary, err = s.CancellationReviewSummary(ctx, o.ID)
			if err != nil || !summary.Current() || summary.Uncovered != 0 {
				t.Fatalf("dispute review did not resolve: %+v err=%v", summary, err)
			}
			detail, err = s.OrderDetail(ctx, o.TradeNo)
			if err != nil || len(detail.DisputeAudits) != 1 || len(detail.Callbacks) != 1 || detail.Callbacks[0].State != "canceled_refunded" {
				t.Fatalf("resolved callback state not restored: %+v err=%v", detail, err)
			}
		})
	}
}

func TestOrphanedDuplicateReferenceIsLinkedBeforePaidOrderRefund(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	o := readyOrder(t, s, "duplicate-before-refund")
	first := evidence(o, "first-receipt")
	if result, err := s.Process(ctx, first, ""); err != nil || result != "paid" {
		t.Fatal(result, err)
	}
	duplicate := evidence(o, "duplicate-before-cancel")
	duplicate.Reference = first.Reference
	duplicate.Units++
	if result, err := s.Process(ctx, duplicate, ""); err != nil || result != model.Ambiguous {
		t.Fatal(result, err)
	}
	var task model.ConfirmationTask
	if err := s.DB().First(&task, "provider=? AND event_id=?", duplicate.Provider, duplicate.EventID).Error; err != nil ||
		task.OrderID != nil || task.State != "manual_review" {
		t.Fatalf("duplicate task=%+v err=%v", task, err)
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("paid order was canceled without review")
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, first.Provider, first.EventID, "operator", "refund-1", "refunded first receipt"); err != nil {
		t.Fatal(err)
	}
	detail, err := s.OrderDetail(ctx, o.TradeNo)
	if err != nil || detail.CancellationSummary.Current() || detail.CancellationSummary.Uncovered != 1 ||
		len(detail.PendingDisputes) != 1 || detail.PendingDisputes[0].EventID != duplicate.EventID ||
		len(detail.Callbacks) != 1 || detail.Callbacks[0].State != "merchant_review" {
		t.Fatalf("refund hid duplicate receipt: %+v err=%v", detail, err)
	}
}

func TestSharedRefundOnlyMarksCandidatesInCancellationReview(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	a, b := readyOrder(t, s, "shared-canceled"), readyOrder(t, s, "shared-active")
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", b.ID).Update("units", a.PayUnits).Error; err != nil {
		t.Fatal(err)
	}
	tx := evidence(a, "refunded-shared")
	if result, err := s.Process(ctx, tx, ""); err != nil || result != "multiple_orders" {
		t.Fatal(result, err)
	}
	if err := s.Cancel(ctx, a.TradeNo); err != nil {
		t.Fatal(err)
	}
	r, err := s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCancellationDispute(ctx, a.TradeNo, model.CancellationDisputeAudit{
		Provider: tx.Provider, EventID: tx.EventID, Generation: r.Generation, Operator: "admin",
		Outcome: "refunded", Reference: "refund-shared", Reason: "external refund verified",
	}); err != nil {
		t.Fatal(err)
	}
	check := func(o *model.Order, status string) {
		t.Helper()
		review, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo)
		if err != nil || review.Status() != status {
			t.Errorf("merchant %s review=%+v want=%s err=%v", o.TradeNo, review, status, err)
		}
		snap, err := s.OrderStatusSnapshot(ctx, o.TradeNo)
		if err != nil || snap.PublicReview().Status() != status {
			t.Errorf("checkout %s review=%+v want=%s err=%v", o.TradeNo, snap.Review, status, err)
		}
	}
	check(a, "refund_recorded")
	check(b, "none")
	if err := s.Cancel(ctx, b.TradeNo); err != nil {
		t.Fatal(err)
	}
	check(b, "refund_recorded")
}

func TestCancellationLinksEarlierDuplicateReference(t *testing.T) {
	for _, state := range []string{model.Ready, model.Expired} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			o := readyOrder(t, s, "duplicate-unclaimed")
			first := evidence(o, "original")
			if state == model.Ready {
				first.State = model.Unconfirmed
			} else if err := s.DB().Model(o).Update("status", state).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := s.Process(ctx, first, ""); err != nil {
				t.Fatal(err)
			}
			duplicate := evidence(o, "duplicate")
			duplicate.Reference = first.Reference
			duplicate.Units++
			if result, err := s.Process(ctx, duplicate, ""); err != nil || result != model.Ambiguous {
				t.Fatal(result, err)
			}
			if err := s.Cancel(ctx, o.TradeNo); err != nil {
				t.Fatal(err)
			}
			check := func() {
				t.Helper()
				detail, err := s.OrderDetail(ctx, o.TradeNo)
				if err != nil || detail.CancellationSummary.Uncovered != 1 || len(detail.PendingDisputes) != 1 ||
					detail.PendingDisputes[0].EventID != duplicate.EventID {
					t.Errorf("unlinked dispute: %+v err=%v", detail, err)
				}
			}
			check()
			// Restart repairs must also find old canceled orders without refund records.
			if err := s.DB().Model(&model.ConfirmationTask{}).Where("event_id=?", duplicate.EventID).Update("order_id", nil).Error; err != nil {
				t.Fatal(err)
			}
			if err := backfillConfirmationTasks(s.DB()); err != nil {
				t.Fatal(err)
			}
			check()
		})
	}
}
