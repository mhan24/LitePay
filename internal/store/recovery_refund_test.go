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
