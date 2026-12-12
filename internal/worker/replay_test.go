package worker

import (
	"fmt"
	"testing"
	"time"

	"litepay/internal/model"
	"litepay/internal/store"
)

// A polling overlap often returns the previous page plus a few new receipts.
func BenchmarkScanReplay(b *testing.B) {
	for _, tc := range []struct {
		name        string
		paid, fresh int
	}{{"1", 1, 0}, {"100", 100, 0}, {"1000", 1000, 0}, {"mixed", 990, 10}, {"new", 0, 100}} {
		b.Run(tc.name, func(b *testing.B) {
			n := tc.paid
			st, err := store.Open(":memory:")
			if err != nil {
				b.Fatal(err)
			}
			defer st.Close()
			p := &Poller{st: st}
			now := time.Now()
			orders := make([]model.Order, n)
			events := make([]model.Transaction, n)
			for i := range orders {
				id := uint(i + 1)
				no := fmt.Sprint("order-", id)
				orders[i] = model.Order{ID: id, TradeNo: no, OutTradeNo: no, Status: model.Paid, Provider: "okx", Currency: "USDT", Receiver: "receiver", OriginUnits: 10000000, PayUnits: 10000000 + int64(i), PaidAt: &now}
				events[i] = model.Transaction{Provider: "okx", EventID: no, Reference: no, OrderID: &id, State: model.Confirmed, Currency: "USDT", Receiver: "receiver", Units: orders[i].PayUnits, OccurredAt: now}
			}
			if err := st.DB().CreateInBatches(&orders, 100).Error; err != nil {
				b.Fatal(err)
			}
			if err := st.DB().CreateInBatches(&events, 100).Error; err != nil {
				b.Fatal(err)
			}
			if err := st.DB().Exec("INSERT INTO callbacks(order_id,state,attempts,next_at) SELECT id,'queued',0,? FROM orders", now).Error; err != nil {
				b.Fatal(err)
			}
			for i := range events {
				events[i].OrderID = nil
			}
			for i := range tc.fresh {
				id := fmt.Sprint("new-", i)
				events = append(events, model.Transaction{Provider: "okx", EventID: id, Reference: id, State: model.Confirmed, Currency: "USDT", Receiver: "receiver", Units: 10000000, OccurredAt: now})
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := p.processRows(b.Context(), events); err != nil {
					b.Fatal(err)
				}
				if tc.fresh > 0 {
					b.StopTimer()
					res := st.DB().Exec("DELETE FROM transactions WHERE order_id IS NULL")
					if res.Error != nil || res.RowsAffected != int64(tc.fresh) {
						b.Fatal(res.RowsAffected, res.Error)
					}
					b.StartTimer()
				}
			}
		})
	}
}

func TestScanReplayPreservesDuplicateReferencesAcrossBatches(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := &Poller{st: st}
	now := time.Now()
	o := model.Order{TradeNo: "paid", OutTradeNo: "paid", OriginUnits: 10000000, Status: model.Paid, PaidAt: &now}
	if err := st.DB().Create(&o).Error; err != nil {
		t.Fatal(err)
	}
	old := model.Transaction{Provider: "okx", EventID: "claimed", OrderID: &o.ID, State: model.Confirmed, Receiver: "receiver", Currency: "USDT", Units: o.OriginUnits, OccurredAt: now}
	if err := st.DB().Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	// The exchange supplies the reference for the first time on this page.
	old.OrderID = nil
	page := make([]model.Transaction, 257)
	for i := range page {
		page[i] = old
	}
	page[0].Reference = "new-reference"
	page[256].EventID, page[256].Reference = "new", page[0].Reference
	if err := p.processRows(t.Context(), page); err != nil {
		t.Fatal(err)
	}
	var saved, fresh model.Transaction
	if err := st.DB().First(&saved, "event_id='claimed'").Error; err != nil || saved.State != model.Confirmed || saved.OrderID == nil || *saved.OrderID != o.ID {
		t.Fatal(saved, err)
	}
	if err := st.DB().First(&fresh, "event_id='new'").Error; err != nil || fresh.State != model.Ambiguous || fresh.Reason != "duplicate_reference" || fresh.OrderID != nil {
		t.Fatal(fresh, err)
	}
}
