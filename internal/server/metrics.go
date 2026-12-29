package server

import (
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"litepay/internal/model"
	"litepay/internal/provider"
)

func (h *Handlers) canReadMetrics(c *gin.Context) bool {
	if h.canReadReadinessDetails(c) {
		return true
	}
	if c.GetHeader("X-Forwarded-For") != "" || c.GetHeader("X-Real-IP") != "" {
		return false
	}
	host, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	if err != nil {
		host = c.Request.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

func boolInt64(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

func writePromGauge(b *strings.Builder, name, help string, val int64) {
	b.WriteString("# HELP ")
	b.WriteString(name)
	b.WriteByte(' ')
	b.WriteString(help)
	b.WriteString("\n# TYPE ")
	b.WriteString(name)
	b.WriteString(" gauge\n")
	b.WriteString(name)
	b.WriteByte(' ')
	b.WriteString(strconv.FormatInt(val, 10))
	b.WriteByte('\n')
}

func (h *Handlers) Metrics(c *gin.Context) {
	if !h.canReadMetrics(c) {
		c.String(http.StatusForbidden, "forbidden")
		return
	}
	ctx := c.Request.Context()
	dbOK := h.st.Ping(ctx) == nil
	cfg := h.C()
	activeChannels, readyChannels := 0, 0
	provider.ForEach(func(spec provider.Spec) {
		st := h.providerState(c, cfg, spec.Key)
		if st.Configured {
			activeChannels++
		}
		if st.Ready {
			readyChannels++
		}
	})
	ready := dbOK && !h.paymentOperationsBlocked(c) && readyChannels > 0

	counts, _ := h.st.OrderStatusCounts(ctx)
	summary, _, _ := h.dashboardData(ctx)
	sseSubs := 0
	if h.broker != nil {
		sseSubs = h.broker.Subscribers()
	}

	var b strings.Builder
	b.Grow(1280)
	writePromGauge(&b, "litepay_up", "Database connectivity (1=up, 0=down).", boolInt64(dbOK))
	writePromGauge(&b, "litepay_ready", "Gateway readiness (1=ready, 0=not ready).", boolInt64(ready))
	writePromGauge(&b, "litepay_channels_active", "Configured payment channels.", int64(activeChannels))
	writePromGauge(&b, "litepay_channels_ready", "Ready payment channels.", int64(readyChannels))
	writePromGauge(&b, "litepay_sse_subscribers", "Active cashier SSE connections.", int64(sseSubs))
	writePromGauge(&b, "litepay_callback_waiting", "Pending merchant callbacks.", summary.Queues.CallbackWaiting)
	writePromGauge(&b, "litepay_callback_exhausted", "Exhausted merchant callbacks.", summary.ExhaustedCallbacks)
	writePromGauge(&b, "litepay_historical_pending", "Pending historical rescan jobs.", summary.Queues.HistoricalPending)
	writePromGauge(&b, "litepay_cancellation_review_waiting", "Pending cancellation refund reviews.", summary.Queues.CancellationReviewWaiting)
	writePromGauge(&b, "litepay_cancel_sync_failures", "Merchant cancel sync failures.", summary.CancelHealth.Failures)
	writePromGauge(&b, "litepay_cancel_sync_conflicts", "Merchant cancel sync paid conflicts.", summary.CancelHealth.Conflicts)
	b.WriteString("# HELP litepay_orders_total Orders by status.\n# TYPE litepay_orders_total gauge\n")
	for _, st := range []string{model.Pending, model.Ready, model.Paid, model.Expired, model.Canceled} {
		b.WriteString(`litepay_orders_total{status="`)
		b.WriteString(st)
		b.WriteString(`"} `)
		b.WriteString(strconv.Itoa(counts[st]))
		b.WriteByte('\n')
	}

	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/plain; version=0.0.4; charset=utf-8", []byte(b.String()))
}
