// Package testutil builds the same mix of historical orders for HTTP and store benchmarks.
package testutil

import (
	"fmt"
	"time"

	"litepay/internal/amount"
	"litepay/internal/model"
)

type OrderSeed struct {
	Prefix, OKXUID string
	Prices         int
	Visibility     time.Duration
}

func (s OrderSeed) Orders(now time.Time, count int) []model.Order {
	orders := make([]model.Order, count)
	for i := range orders {
		created := now.Add(-time.Duration(count-i) * time.Minute)
		o := &orders[i]
		*o = model.Order{
			TradeNo:    fmt.Sprintf("%strade-%06d", s.Prefix, i),
			OutTradeNo: fmt.Sprintf("%sout-%06d", s.Prefix, i),
			Name:       "Benchmark Product", OriginUnits: int64(10+i%s.Prices) * amount.Scale,
			NotifyURL: "https://shop.example/notify", ReturnURL: "https://shop.example/return",
			Reselect: true, CreatedAt: created, UpdatedAt: created, ExpiresAt: created.Add(30 * time.Minute),
		}
		switch i % 10 {
		case 0:
			o.Status, o.ExpiresAt = model.Ready, now.Add(25*time.Minute)
		case 1:
			o.Status = model.Expired
		case 2:
			o.Status = model.Canceled
		case 3:
			o.Status, o.ExpiresAt = model.Pending, now.Add(25*time.Minute)
			continue
		default:
			o.Status, o.PaidAt = model.Paid, new(created.Add(20*time.Second))
		}
		o.Provider, o.Receiver = "binance", "uid-1001"
		if i%2 == 1 {
			o.Provider, o.Receiver = "okx", s.OKXUID
		}
		o.Currency, o.Precision, o.PayUnits = "USDT", 3, o.OriginUnits+int64(i%900)*1000
		o.SelectedAt = new(created.Add(5 * time.Second))
		o.LastSelectionAt, o.SelectionChanges = o.SelectedAt, 1
		o.NextExpiryCheckAt = o.ExpiresAt.Add(s.Visibility)
	}
	return orders
}

func DeliveredCallback(o *model.Order) model.Callback {
	delivered := o.PaidAt.Add(2 * time.Second)
	return model.Callback{
		OrderID: o.ID, State: "delivered", Attempts: 1, AttemptLimit: 5,
		NextAt: *o.PaidAt, DeliveredAt: &delivered, UpdatedAt: delivered,
	}
}
