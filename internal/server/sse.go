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

const (
	maxSSESubscribers = 2000
	sseWriteTimeout   = 10 * time.Second
)

type orderBroker struct {
	mu    sync.Mutex
	subs  map[string]map[chan struct{}]struct{}
	total int
}

func newOrderBroker() *orderBroker {
	return &orderBroker{subs: make(map[string]map[chan struct{}]struct{})}
}

func (b *orderBroker) TrySubscribe(tradeNo string) (chan struct{}, func(), bool) {
	ch := make(chan struct{}, 1)
	b.mu.Lock()
	if b.total >= maxSSESubscribers {
		b.mu.Unlock()
		return nil, nil, false
	}
	m := b.subs[tradeNo]
	if m == nil {
		m = make(map[chan struct{}]struct{})
		b.subs[tradeNo] = m
	}
	m[ch] = struct{}{}
	b.total++
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if m := b.subs[tradeNo]; m != nil {
			if _, ok := m[ch]; ok {
				delete(m, ch)
				b.total--
				if len(m) == 0 {
					delete(b.subs, tradeNo)
				}
			}
		}
		b.mu.Unlock()
	}, true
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
	return b.total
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
	if _, ok := c.Writer.(http.Flusher); !ok {
		c.Status(http.StatusInternalServerError)
		return
	}

	type snapshot struct {
		TradeNo          string `json:"trade_no"`
		Status           string `json:"status"`
		PaymentPhase     string `json:"payment_phase"`
		AcceptingPayment bool   `json:"accepting_payment"`
		Provider         string `json:"provider"`
		Currency         string `json:"currency"`
		Amount           string `json:"amount"`
		SelectionChanges int    `json:"selection_changes"`
		ReviewStatus     string `json:"cancellation_review_status"`
		RemainSeconds    int    `json:"remain_seconds"`
	}

	load := func(ctx context.Context) (snapshot, bool, error) {
		data, err := h.st.OrderStatusSnapshot(ctx, tradeNo)
		if err != nil {
			return snapshot{}, false, err
		}
		now := time.Now()
		o := data.Order
		phase := o.PaymentPhase(now)
		remain := max(int(o.ExpiresAt.Sub(now).Seconds()), 0)
		accepting := phase == "accepting_payment" && !h.paymentOperationsBlocked(c)
		review := "none"
		if data.PublicReview().Present() {
			review = "review"
		}
		terminal := o.Status == model.Paid || o.Status == model.Expired || o.Status == model.Canceled
		return snapshot{
			TradeNo: o.TradeNo, Status: o.Status, PaymentPhase: phase,
			AcceptingPayment: accepting, Provider: o.Provider, Currency: o.Currency,
			Amount: o.PayAmount(), SelectionChanges: o.SelectionChanges,
			ReviewStatus: review, RemainSeconds: remain,
		}, terminal, nil
	}

	initial, terminal, err := load(c.Request.Context())
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	var ch chan struct{}
	if !terminal {
		var unsub func()
		var ok bool
		ch, unsub, ok = h.broker.TrySubscribe(tradeNo)
		if !ok {
			c.Header("Retry-After", "30")
			c.Status(http.StatusTooManyRequests)
			return
		}
		defer unsub()
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	rc := http.NewResponseController(c.Writer)
	writeChunk := func(buf []byte) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
		_, werr := c.Writer.Write(buf)
		if werr == nil {
			werr = rc.Flush()
		}
		_ = rc.SetWriteDeadline(time.Time{})
		return werr == nil
	}
	writeEvent := func(s snapshot) bool {
		raw, err := json.Marshal(s)
		if err != nil {
			return false
		}
		buf := make([]byte, 0, len("event: status\ndata: \n\n")+len(raw))
		buf = append(buf, "event: status\ndata: "...)
		buf = append(buf, raw...)
		buf = append(buf, "\n\n"...)
		return writeChunk(buf)
	}

	if !writeEvent(initial) || terminal {
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Minute)
	defer cancel()

	// All server mutations and poller matches wake ch immediately; the 10s
	// ticker is only a low-overhead fallback for deadline/clock transitions.
	check := time.NewTicker(10 * time.Second)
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
	pushIfChanged := func() bool {
		next, done, err := load(ctx)
		if err != nil {
			return false
		}
		if changed(last, next) {
			if !writeEvent(next) {
				return false
			}
			last = next
		}
		return !done
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ch:
			if !pushIfChanged() {
				return
			}
		case <-check.C:
			if !pushIfChanged() {
				return
			}
		case <-ping.C:
			if !writeChunk([]byte(": ping\n\n")) {
				return
			}
		}
	}
}
