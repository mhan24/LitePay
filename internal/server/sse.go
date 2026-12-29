package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"litepay/internal/model"
)

type orderBroker struct {
	mu   sync.Mutex
	subs map[string]map[chan struct{}]struct{}
}

func newOrderBroker() *orderBroker {
	return &orderBroker{subs: make(map[string]map[chan struct{}]struct{})}
}

func (b *orderBroker) Subscribe(tradeNo string) (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	b.mu.Lock()
	m := b.subs[tradeNo]
	if m == nil {
		m = make(map[chan struct{}]struct{})
		b.subs[tradeNo] = m
	}
	m[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if m := b.subs[tradeNo]; m != nil {
			delete(m, ch)
			if len(m) == 0 {
				delete(b.subs, tradeNo)
			}
		}
		b.mu.Unlock()
	}
}

func (b *orderBroker) Publish(tradeNo string) {
	if b == nil || tradeNo == "" {
		return
	}
	b.mu.Lock()
	for ch := range b.subs[tradeNo] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	b.mu.Unlock()
}

func (b *orderBroker) PublishAll() {
	if b == nil {
		return
	}
	b.mu.Lock()
	for _, m := range b.subs {
		for ch := range m {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
	b.mu.Unlock()
}

func (b *orderBroker) Subscribers() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	total := 0
	for _, m := range b.subs {
		total += len(m)
	}
	return total
}

func (h *Handlers) notifyOrder(tradeNo string) {
	if h.broker != nil {
		h.broker.Publish(tradeNo)
	}
}

// OrderEvents streams lightweight SSE notifications whenever an order's
// payment phase, status, selection counter, or review status changes.
func (h *Handlers) OrderEvents(c *gin.Context) {
	tradeNo := strings.TrimSpace(queryParam(c, "order_id"))
	if tradeNo == "" || len(tradeNo) > maxOrderIDBytes {
		c.Status(http.StatusBadRequest)
		return
	}
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		c.Status(http.StatusInternalServerError)
		return
	}

	type snapshot struct {
		TradeNo            string `json:"trade_no"`
		Status             string `json:"status"`
		PaymentPhase       string `json:"payment_phase"`
		AcceptingPayment   bool   `json:"accepting_payment"`
		Provider           string `json:"provider"`
		Currency           string `json:"currency"`
		Amount             string `json:"amount"`
		SelectionChanges   int    `json:"selection_changes"`
		ReviewStatus       string `json:"cancellation_review_status"`
		RemainSeconds      int    `json:"remain_seconds"`
	}

	load := func(ctx context.Context) (snapshot, bool, error) {
		data, err := h.st.OrderStatusSnapshot(ctx, tradeNo)
		if err != nil {
			return snapshot{}, false, err
		}
		now := time.Now()
		o := data.Order
		phase := o.PaymentPhase(now)
		remain := 0
		if rem := int(o.ExpiresAt.Sub(now).Seconds()); rem > 0 {
			remain = rem
		}
		accepting := phase == "accepting_payment" && !h.paymentOperationsBlocked(c)
		review := "none"
		if data.PublicReview().Present() {
			review = "review"
		}
		terminal := o.Status == model.Paid || o.Status == model.Expired || o.Status == model.Canceled
		return snapshot{
			TradeNo:          o.TradeNo,
			Status:           o.Status,
			PaymentPhase:     phase,
			AcceptingPayment: accepting,
			Provider:         o.Provider,
			Currency:         o.Currency,
			Amount:           o.PayAmount(),
			SelectionChanges: o.SelectionChanges,
			ReviewStatus:     review,
			RemainSeconds:    remain,
		}, terminal, nil
	}

	initial, terminal, err := load(c.Request.Context())
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	writeEvent := func(s snapshot) bool {
		raw, err := json.Marshal(s)
		if err != nil {
			return false
		}
		if _, err := c.Writer.Write([]byte("event: status\ndata: " + string(raw) + "\n\n")); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	if !writeEvent(initial) || terminal {
		return
	}

	ch, unsub := h.broker.Subscribe(tradeNo)
	defer unsub()

	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Minute)
	defer cancel()

	check := time.NewTicker(1500 * time.Millisecond)
	defer check.Stop()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()

	last := initial
	changed := func(a, b snapshot) bool {
		return a.Status != b.Status || a.PaymentPhase != b.PaymentPhase ||
			a.AcceptingPayment != b.AcceptingPayment || a.Provider != b.Provider ||
			a.Currency != b.Currency || a.Amount != b.Amount ||
			a.SelectionChanges != b.SelectionChanges || a.ReviewStatus != b.ReviewStatus
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ch:
			next, done, err := load(ctx)
			if err != nil {
				return
			}
			if changed(last, next) {
				if !writeEvent(next) {
					return
				}
				last = next
			}
			if done {
				return
			}
		case <-check.C:
			next, done, err := load(ctx)
			if err != nil {
				return
			}
			if changed(last, next) {
				if !writeEvent(next) {
					return
				}
				last = next
			}
			if done {
				return
			}
		case <-ping.C:
			if _, err := c.Writer.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
