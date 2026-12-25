package store

import (
	"path/filepath"
	"testing"

	"litepay/internal/model"
)

func TestRecoveryReopensUndeliveredRefundsForReview(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "restored"}[restart], func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "gateway.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if s != nil {
					s.Close()
				}
			}()
			delivered := readyOrder(t, s, "delivered")
			pending := readyOrder(t, s, "pending")
			for _, o := range []*model.Order{delivered, pending} {
				if _, err := s.Process(ctx, evidence(o, o.TradeNo), ""); err != nil {
					t.Fatal(err)
				}
				if o == delivered {
					task, _, err := s.ReserveCallback(ctx, 5, 15)
					if err != nil {
						t.Fatal(err)
					}
					if err := s.FinishCallback(ctx, *task, 200, true, "", 0); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
					t.Fatal("paid order was canceled")
				}
				if err := s.RecordCancellationRefund(ctx, o.TradeNo, o.Provider, o.TradeNo, "operator", "ref-"+o.TradeNo, "verified"); err != nil {
					t.Fatal(err)
				}
			}
			check := func(o *model.Order, want string) {
				t.Helper()
				var cb model.Callback
				if err := s.DB().First(&cb, "order_id=?", o.ID).Error; err != nil || cb.State != want || (cb.DeliveredAt != nil) != (o == delivered) {
					t.Fatalf("%s callback = %+v, want %s (err %v)", o.TradeNo, cb, want, err)
				}
			}
			check(pending, "canceled_refunded")
			if restart {
				// An offline restore only rotates the generation, preserving all business rows.
				if err := s.DB().Exec("UPDATE gateway_recoveries SET generation=lower(hex(randomblob(16))), acknowledged=0").Error; err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				s, err = OpenExisting(path)
				if err != nil {
					t.Fatal(err)
				}
			} else if err := s.BeginRecovery(ctx, "online rotation"); err != nil {
				t.Fatal(err)
			}
			check(delivered, "delivered")
			check(pending, "merchant_review")
			if got, err := s.CancellationReviewSummary(ctx, pending.ID); err != nil || got.Status() != "recheck_required" {
				t.Fatal(got, err)
			}
			if err := s.RecordCancellationRefund(ctx, pending.TradeNo, pending.Provider, pending.TradeNo, "operator", "ref-pending", "rechecked"); err != nil {
				t.Fatal(err)
			}
			check(pending, "canceled_refunded")
		})
	}
}

func TestRestartPreservesCurrentDisputeRefund(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "restart.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	o := readyOrder(t, s, "paid-with-extra")
	other := readyOrder(t, s, "overlap")
	for _, id := range []string{"primary", "extra"} {
		if _, err := s.Process(ctx, evidence(o, id), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("paid cancellation should require review")
	}
	refund := func(id string) {
		t.Helper()
		if err := s.RecordCancellationRefund(ctx, o.TradeNo, o.Provider, id, "ops", "refund-"+id, "verified"); err != nil {
			t.Fatal(err)
		}
	}
	refund("primary")
	refund("extra")
	// The extra receipt can no longer be uniquely attributed after recovery.
	if err := s.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", other.ID).Update("units", o.PayUnits).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.BeginRecovery(ctx, "restore"); err != nil {
		t.Fatal(err)
	}
	refund("primary")
	r, err := s.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCancellationDispute(ctx, o.TradeNo, model.CancellationDisputeAudit{
		Provider: o.Provider, EventID: "extra", Generation: r.Generation, Operator: "ops",
		Outcome: "refunded", Reference: "refund-extra", Reason: "confirmed original refund",
	}); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		snap, err := s.OrderStatusSnapshot(ctx, o.TradeNo)
		if err != nil || !snap.Review.Current() || snap.Callback.State != "canceled_refunded" {
			t.Fatalf("review=%+v callback=%+v err=%v", snap.Review, snap.Callback, err)
		}
	}
	check()
	for _, legacy := range []bool{false, true} {
		if legacy {
			// The previous startup repair reopened this fully audited
			// callback just because the original receipt used an older generation.
			if err := s.DB().Model(&model.Callback{}).Where("order_id=?", o.ID).Update("state", "merchant_review").Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s, err = OpenExisting(path)
		if err != nil {
			t.Fatal(err)
		}
		check()
	}
	if err := s.BeginRecovery(ctx, "next restore"); err != nil {
		t.Fatal(err)
	}
	snap, err := s.OrderStatusSnapshot(ctx, o.TradeNo)
	if err != nil || snap.Review.Current() || snap.Callback.State != "merchant_review" {
		t.Fatal("previous-generation refund bypassed a new recovery", snap, err)
	}
}
