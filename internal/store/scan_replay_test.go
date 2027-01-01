package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
	"litepay/internal/amount"
	"litepay/internal/model"
)

func TestScanMatchesPartialCommit(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "partial")
	row := evidence(o, "event")
	matches, err := s.ProcessScanMatches(t.Context(), []model.Transaction{row, {}})
	if err == nil || len(matches) != 1 || matches[0] != o.TradeNo {
		t.Fatal("missing committed payment before invalid row", matches, err)
	}
	if matches, err = s.ProcessScanMatches(t.Context(), []model.Transaction{row}); err != nil || len(matches) != 0 {
		t.Fatal("replayed payment", matches, err)
	}
}

func TestProcessScanReplayAndMixedEvidence(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	paid := readyOrder(t, s, "paid")
	next := readyOrder(t, s, "pending")
	receipt := evidence(paid, "same-id")
	if got, err := s.Process(ctx, receipt, ""); err != nil || got != "paid" {
		t.Fatal(got, err)
	}
	batch := make([]model.Transaction, 257)
	for i := range batch {
		batch[i] = receipt
	}
	gen := s.WriteGen()
	if err := s.ProcessScan(ctx, batch); err != nil || gen == 0 || s.WriteGen() != gen {
		t.Fatal("replay invalidated cache", gen, s.WriteGen(), err)
	}
	for _, bad := range []model.Transaction{
		{Provider: receipt.Provider, EventID: receipt.EventID, OccurredAt: time.Now()},
		{Provider: receipt.Provider, EventID: receipt.EventID, State: model.Confirmed},
	} {
		batch[256] = bad
		if err := s.ProcessScan(ctx, batch); err == nil {
			t.Fatal("accepted invalid evidence on replay")
		}
	}
	other := receipt
	other.Provider, other.OrderID = "okx", &paid.ID
	pending := evidence(next, "confirm")
	pending.State = model.Unconfirmed
	confirmed := pending
	confirmed.State = model.Confirmed
	if err := s.ProcessScan(ctx, []model.Transaction{receipt, other, pending, confirmed}); err != nil {
		t.Fatal(err)
	}
	var stored model.Transaction
	if err := s.DB().First(&stored, "provider=? AND event_id=?", other.Provider, other.EventID).Error; err != nil || stored.OrderID != nil || stored.Reason != "no_match" {
		t.Fatal(stored, err)
	}
	for _, tc := range []struct {
		event model.Transaction
		trade string
	}{{receipt, paid.TradeNo}, {confirmed, next.TradeNo}} {
		if got, err := s.Process(ctx, tc.event, tc.trade); err != nil || got != "already_claimed" {
			t.Fatal(got, err)
		}
	}
	var count int64
	if err := s.DB().Model(&model.Callback{}).Count(&count).Error; err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestRejectedReceiptThenPositiveEvidenceRequiresReview(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pending   bool
		cancel    bool
		duplicate bool
	}{
		{name: "direct"},
		{name: "resolved task", pending: true, cancel: true},
		{name: "duplicate reference", cancel: true, duplicate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			ctx := t.Context()
			o := readyOrder(t, s, "replay")
			row := evidence(o, "contradiction")
			pending, failed := row, row
			pending.State = model.Unconfirmed
			failed.State, failed.Reason = model.Rejected, "deposit_failed"
			if tc.pending {
				if _, err := s.Process(ctx, pending, ""); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.ProcessScan(ctx, []model.Transaction{failed, failed, pending}); err != nil {
				t.Fatal(err)
			}
			if got, err := s.Process(ctx, failed, ""); err != nil || got != model.Rejected {
				t.Fatal("stale or repeated observation reopened a rejection", got, err)
			}
			if tc.cancel {
				if err := s.Cancel(ctx, o.TradeNo); err != nil {
					t.Fatal(err)
				}
			}
			wantReason := "conflicting_evidence"
			if tc.duplicate {
				row.State, row.Reason = model.Ambiguous, "duplicate_reference"
				wantReason = row.Reason
			}
			if err := s.ProcessScan(ctx, []model.Transaction{row, failed, row}); err != nil {
				t.Fatal(err)
			}
			d, err := s.OrderDetail(ctx, o.TradeNo)
			if err != nil {
				t.Fatal(err)
			}
			if len(d.Confirmations) != 1 || d.Confirmations[0].State != "manual_review" ||
				d.Confirmations[0].EventID != row.EventID || len(d.Transactions) != 1 {
				t.Fatalf("conflict not linked to order: tasks=%+v receipts=%+v", d.Confirmations, d.Transactions)
			}
			got := d.Transactions[0]
			if got.State != model.Ambiguous || got.Reason != wantReason || got.OrderID != nil || d.Order.Status == model.Paid || len(d.Callbacks) != 0 {
				t.Fatalf("incorrect disposition: %+v, order=%s, callbacks=%+v", got, d.Order.Status, d.Callbacks)
			}
			if tc.cancel {
				if review, err := s.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo); err != nil || review.Uncovered != 1 || review.Complete() {
					t.Fatalf("undisclosed cancellation conflict: %+v, %v", review, err)
				}
			}
		})
	}
}

func TestRejectedInvalidReceiptCanBeReviewedAfterCorrection(t *testing.T) {
	for _, missing := range []string{"amount", "receiver", "currency"} {
		t.Run(missing, func(t *testing.T) {
			s := testStore(t)
			ctx := t.Context()
			o := readyOrder(t, s, "correction")
			if err := s.Cancel(ctx, o.TradeNo); err != nil {
				t.Fatal(err)
			}
			row := evidence(o, "corrected")
			failed := row
			failed.State, failed.Reason = model.Rejected, "not_incoming_payment"
			switch missing {
			case "amount":
				failed.Units, failed.RawAmount, failed.Reason = 0, "10.00000001", "invalid_amount"
			case "receiver":
				failed.Receiver = ""
			case "currency":
				failed.Currency = ""
			}
			if err := s.ProcessScan(ctx, []model.Transaction{failed, row, failed}); err != nil {
				t.Fatal(err)
			}
			d, err := s.OrderDetail(ctx, o.TradeNo)
			if err != nil || d.CancellationSummary.Uncovered != 1 || len(d.PendingDisputes) != 1 || len(d.Transactions) != 1 {
				t.Fatalf("corrected receipt not reviewable on canceled order: %+v, %v", d.CancellationSummary, err)
			}
			got := d.Transactions[0]
			if got.State != model.Ambiguous || got.Reason != "conflicting_evidence" || got.RawAmount != failed.RawAmount ||
				got.OrderID != nil || got.AttemptID != nil || got.Units != row.Units || got.Receiver != row.Receiver || got.Currency != row.Currency {
				t.Fatalf("lost original amount, assigned ownership or lost correction: %+v", got)
			}
			if err := s.RecordCancellationDispute(ctx, o.TradeNo, model.CancellationDisputeAudit{
				Provider: row.Provider, EventID: row.EventID, Generation: d.CancellationSummary.Generation,
				Operator: "admin", Outcome: "excluded", Reference: "case", Reason: "verified with provider",
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Process(ctx, row, ""); err != nil {
				t.Fatal(err)
			}
			if summary, err := s.CancellationReviewSummary(ctx, o.ID); err != nil || !summary.Complete() || summary.Current() {
				t.Fatalf("reopened adjudicated receipt or credited an exclusion: %+v %v", summary, err)
			}
		})
	}
}

func TestCorrectedReceiptKeepsPriorRefundAndBlocksDelivery(t *testing.T) {
	ctx, s := t.Context(), testStore(t)
	o, err := s.Create(ctx, model.Order{TradeNo: "refunded-order", OutTradeNo: "merchant-order",
		OriginUnits: 10 * amount.Scale, ExpiresAt: time.Now().Add(time.Minute), NotifyURL: "https://merchant.example/callback"})
	if err != nil {
		t.Fatal(err)
	}
	o, err = s.Select(ctx, o.TradeNo, "bybit", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	first := evidence(o, "first-paid")
	if got, err := s.Process(ctx, first, ""); err != nil || got != "paid" {
		t.Fatal(got, err)
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("missing cancellation review on paid order")
	}
	if err := s.RecordCancellationRefund(ctx, o.TradeNo, first.Provider, first.EventID, "ops", "proof-1", "refunded first deposit"); err != nil {
		t.Fatal(err)
	}
	check := func(state string, disputes int) {
		t.Helper()
		d, err := s.OrderDetail(ctx, o.TradeNo)
		if err != nil || len(d.CancellationReviewAudits) != 1 || d.CancellationReviewAudits[0].RefundReference != "proof-1" ||
			len(d.Callbacks) != 1 || d.Callbacks[0].State != state || d.Callbacks[0].DeliveredAt != nil ||
			len(d.PendingDisputes) != disputes || d.CancellationSummary.Current() != (disputes == 0) {
			t.Fatalf("expected %s with original refund and %d open disputes, got %+v err=%v", state, disputes, d, err)
		}
		if _, _, err := s.ReserveCallback(ctx, 5, 15); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatal("delivery became eligible after refund", err)
		}
	}
	row := evidence(o, "second-disputed")
	row.OccurredAt, row.SecondPrecision = first.OccurredAt.Truncate(time.Second), true
	failed := row
	failed.State, failed.Reason, failed.Units, failed.RawAmount = model.Rejected, "invalid_amount", 0, "bad"
	if err := s.ProcessScan(ctx, []model.Transaction{failed}); err != nil {
		t.Fatal(err)
	}
	check("canceled_refunded", 0)
	if err := s.ProcessScan(ctx, []model.Transaction{row, row}); err != nil {
		t.Fatal(err)
	}
	check("merchant_review", 1)
	summary, err := s.CancellationReviewSummary(ctx, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, model.CancellationDisputeAudit{
		Provider: row.Provider, EventID: row.EventID, Generation: summary.Generation,
		Operator: "ops", Outcome: "excluded", Reference: "case-2", Reason: "no additional deposit",
	}); err != nil {
		t.Fatal(err)
	}
	check("canceled_refunded", 0)
}

func TestDuplicateReferenceReviewIndependentOfReceiptOrder(t *testing.T) {
	for _, sequence := range []string{"matched first", "unmatched first", "separate pages"} {
		t.Run(sequence, func(t *testing.T) {
			s := testStore(t)
			ctx := t.Context()
			o := readyOrder(t, s, "duplicate")
			if err := s.Cancel(ctx, o.TradeNo); err != nil {
				t.Fatal(err)
			}
			matched := evidence(o, "match")
			matched.State, matched.Reason = model.Ambiguous, "duplicate_reference"
			other := matched
			other.EventID, other.Units = "other", matched.Units+1
			rows := []model.Transaction{other, matched}
			if sequence == "matched first" {
				rows[0], rows[1] = rows[1], rows[0]
			}
			if sequence == "separate pages" {
				if err := s.ProcessScan(ctx, rows[:1]); err != nil {
					t.Fatal(err)
				}
				rows = rows[1:]
			}
			if err := s.ProcessScan(ctx, rows); err != nil {
				t.Fatal(err)
			}
			for _, event := range []model.Transaction{matched, other} {
				d, err := s.OrderDetail(ctx, o.TradeNo)
				if err != nil || len(d.Confirmations) != 2 || d.CancellationSummary.Uncovered != 2-int64(len(d.DisputeAudits)) {
					t.Fatalf("receipt left out of manual review: tasks=%+v summary=%+v err=%v", d.Confirmations, d.CancellationSummary, err)
				}
				if err := s.RecordCancellationDispute(ctx, o.TradeNo, model.CancellationDisputeAudit{
					Provider: event.Provider, EventID: event.EventID, Generation: d.CancellationSummary.Generation,
					Operator: "admin", Outcome: "excluded", Reference: "case", Reason: "verified independently",
				}); err != nil {
					t.Fatal(err)
				}
			}
			if summary, err := s.CancellationReviewSummary(ctx, o.ID); err != nil || !summary.Complete() {
				t.Fatal(summary, err)
			}
		})
	}
}

func TestPendingTimestampWideningRechecksOnlyItsTask(t *testing.T) {
	for _, scenario := range []string{"partial", "full", "second owner", "earlier deadline", "manual"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			o := readyOrder(t, s, "bybit")
			at := time.Now().Truncate(time.Second)
			a := model.PaymentAttempt{OrderID: o.ID, Provider: "bybit", Receiver: o.Receiver, Currency: o.Currency,
				Units: o.PayUnits, SelectedAt: at.Add(-time.Minute), ExpiresAt: at.Add(500 * time.Millisecond)}
			if scenario == "full" || scenario == "second owner" {
				a.ExpiresAt = at.Add(time.Second)
			}
			a.SettleUntil = a.ExpiresAt.Add(LateVisibilityWindow)
			if err := s.DB().Create(&a).Error; err != nil {
				t.Fatal(err)
			}
			if scenario == "second owner" {
				b := a
				b.ID, b.OrderID, b.SelectedAt = 0, readyOrder(t, s, "overlap").ID, at.Add(500*time.Millisecond)
				if err := s.DB().Create(&b).Error; err != nil {
					t.Fatal(err)
				}
			}
			row := evidence(o, "widened")
			row.Provider, row.State, row.OccurredAt = a.Provider, model.Unconfirmed, at
			other := row
			other.EventID, other.Reference = "untouched", "untouched"
			if err := s.ProcessScan(ctx, []model.Transaction{row, other}); err != nil {
				t.Fatal(err)
			}
			check := func(id string, linked bool, deadline time.Time, state string) {
				t.Helper()
				var q model.ConfirmationTask
				if err := s.DB().First(&q, "provider=? AND event_id=?", row.Provider, id).Error; err != nil ||
					linked != (q.OrderID != nil) || linked && *q.OrderID != o.ID || !q.Deadline.Equal(deadline) || q.State != state {
					t.Fatalf("task %s: %+v want linked=%v deadline=%v state=%s, err=%v", id, q, linked, deadline, state, err)
				}
			}
			check(row.EventID, true, a.SettleUntil, "pending")
			deadline, state := at.Add(ConfirmationWait), "pending"
			switch scenario {
			case "full":
				deadline = a.SettleUntil
			case "earlier deadline":
				deadline = at.Add(time.Hour)
				if err := s.DB().Exec("UPDATE confirmation_tasks SET deadline=? WHERE event_id=?", deadline, row.EventID).Error; err != nil {
					t.Fatal(err)
				}
			case "manual":
				deadline, state = a.SettleUntil, "manual_review"
				if err := s.DB().Exec("UPDATE confirmation_tasks SET state=? WHERE event_id=?", state, row.EventID).Error; err != nil {
					t.Fatal(err)
				}
			}
			coarse := row
			coarse.SecondPrecision = true
			if err := s.ProcessScan(ctx, []model.Transaction{coarse, row}); err != nil {
				t.Fatal(err)
			}
			check(row.EventID, scenario == "full" || scenario == "manual", deadline, state)
			check(other.EventID, true, a.SettleUntil, "pending")
			if err := backfillConfirmationTasks(s.DB()); err != nil {
				t.Fatal(err)
			}
			check(row.EventID, scenario == "full" || scenario == "manual", deadline, state)
		})
	}
}

func TestHistoricalReplayRollsBackWholePage(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "historic")
	receipt := evidence(o, "claimed")
	if got, err := s.Process(ctx, receipt, ""); err != nil || got != "paid" {
		t.Fatal(got, err)
	}
	if err := s.RequestHistoricalScan(ctx, o.TradeNo, "operator", "check"); err != nil {
		t.Fatal(err)
	}
	job, err := s.NextHistoricalScan(ctx, o.Provider)
	if err != nil {
		t.Fatal(err)
	}
	done := job
	done.State, done.Cursor = "completed", job.To
	newEvent := receipt
	newEvent.EventID, newEvent.Reference = "second", "second"
	bad := receipt
	bad.State = "invalid"
	outside := receipt
	outside.OccurredAt = job.To.Add(time.Nanosecond)
	for _, invalid := range []model.Transaction{bad, outside} {
		if err := s.SaveHistoricalScan(ctx, job, done, []model.Transaction{receipt, newEvent, invalid}); err == nil {
			t.Fatal("invalid page accepted")
		}
		var count int64
		if err := s.DB().Model(&model.Transaction{}).Count(&count).Error; err != nil || count != 1 {
			t.Fatal("partial commit", count, err)
		}
	}
	if err := s.SaveHistoricalScan(ctx, job, done, []model.Transaction{receipt, newEvent}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NextHistoricalScan(ctx, o.Provider); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("checkpoint not committed", err)
	}
}

func TestMigrationRecoversOnlyUncoveredTaskWindows(t *testing.T) {
	s := testStore(t)
	o := readyOrder(t, s, "legacy")
	base := o.ExpiresAt.Add(-time.Minute).In(time.FixedZone("west", -7*3600))
	deadline := o.ExpiresAt.Add(time.Hour)
	for i, delta := range []time.Duration{0, time.Second, -time.Second, 0, 2 * time.Minute} {
		tx := evidence(o, string(rune('a'+i)))
		tx.Receiver, tx.OccurredAt = "old", base.Add(delta)
		q := model.ConfirmationTask{Provider: tx.Provider, EventID: tx.EventID, OrderID: &o.ID, Deadline: deadline, State: "pending"}
		if i == 2 {
			q.Deadline = base
		}
		if err := s.DB().Create(&tx).Error; err != nil {
			t.Fatal(err)
		}
		if err := s.DB().Create(&q).Error; err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := migratePaymentAttempts(s.DB()); err != nil {
			t.Fatal(err)
		}
		var rows []model.PaymentAttempt
		if err := s.DB().Where("receiver=?", "old").Order("id").Find(&rows).Error; err != nil || len(rows) != 2 {
			t.Fatal(rows, err)
		}
		if rows[0].RecoveredFromEvent != "a" || !rows[0].SelectedAt.Equal(base) || !rows[0].SettleUntil.Equal(deadline) ||
			rows[1].RecoveredFromEvent != "c" || !rows[1].SelectedAt.Equal(base.Add(-time.Second)) || !rows[1].SettleUntil.Equal(o.ExpiresAt.Add(LateVisibilityWindow)) {
			t.Fatal(rows)
		}
	}
	if err := s.DB().Exec("DELETE FROM payment_attempts").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE confirmation_tasks SET order_id=999 WHERE event_id='b'").Error; err != nil {
		t.Fatal(err)
	}
	if err := migratePaymentAttempts(s.DB()); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("missing order", err)
	}
	var count int64
	if err := s.DB().Model(&model.PaymentAttempt{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("partial repair", count, err)
	}
}

func TestScanGenerationFencesCheckpointsAfterRecovery(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	o := readyOrder(t, s, "restore-collection")
	row := evidence(o, "deposit")
	if err := s.RequestHistoricalScan(ctx, o.TradeNo, "ops", "review"); err != nil {
		t.Fatal(err)
	}
	job, err := s.NextHistoricalScan(ctx, o.Provider)
	if err != nil {
		t.Fatal(err)
	}
	done := job
	done.Cursor, done.State = done.To, "completed"
	begin := func() context.Context {
		t.Helper()
		r, err := s.Recovery(ctx)
		if err != nil {
			t.Fatal(err)
		}
		h := model.IntegrationHealth{Name: "dujiao_cancel_sync", Generation: r.Generation, ReportedAt: time.Now().Unix(), Healthy: true}
		if err := s.AcknowledgeRecovery(ctx, r.Generation, true, h); err != nil {
			t.Fatal(err)
		}
		pass, err := s.ScanContext(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		return pass
	}
	old := begin()
	if err := s.BeginRecovery(ctx, "restore"); err != nil {
		t.Fatal(err)
	}
	fresh := begin()
	if err := s.ProcessScan(old, []model.Transaction{row}); !errors.Is(err, ErrScanPaused) {
		t.Fatal("old evidence was accepted", err)
	}
	if err := s.SaveHistoricalScan(old, job, done, []model.Transaction{row}); !errors.Is(err, ErrScanPaused) {
		t.Fatal("old checkpoint was accepted", err)
	}
	if err := s.ScanResult(old, o.Provider, row.OccurredAt, nil); !errors.Is(err, ErrScanPaused) {
		t.Fatal("old cursor was accepted", err)
	}
	if cursor, err := s.Cursor(ctx, o.Provider); err != nil || !cursor.ScannedUntil.IsZero() {
		t.Fatal("advanced cursor after recovery", cursor, err)
	}
	if matches, err := s.ProcessScanMatches(fresh, []model.Transaction{row, {}}); err == nil || len(matches) != 0 {
		t.Fatal("reported a rolled-back payment", matches, err)
	}
	var count int64
	if err := s.DB().Model(&model.Transaction{}).Where("event_id=?", row.EventID).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("generation-fenced page partially committed", count, err)
	}
	if err := s.SaveHistoricalScan(fresh, job, done, []model.Transaction{row}); err != nil {
		t.Fatal("failed to resume", err)
	}
	paid, err := s.GetByTradeNo(ctx, o.TradeNo)
	if err != nil || paid.Status != model.Paid {
		t.Fatal("new generation did not collect the receipt", paid, err)
	}
}
