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
	opsReady := !h.paymentOperationsBlocked(c)
	ready := dbOK && opsReady && readyChannels > 0

	counts, _ := h.st.OrderStatusCounts(ctx)
	queues, _ := h.st.QueueStats(ctx)
	health, _ := h.st.IntegrationHealth(ctx)
	var exhausted int64
	if summary, _, err := h.dashboardData(ctx); err == nil {
		exhausted = summary.ExhaustedCallbacks
	}
	sseSubs := 0
	if h.broker != nil {
		sseSubs = h.broker.Subscribers()
	}

	b2i := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	var b strings.Builder
	b.WriteString("# HELP litepay_up Database connectivity (1=up, 0=down).\n# TYPE litepay_up gauge\n")
	b.WriteString("litepay_up " + strconv.Itoa(b2i(dbOK)) + "\n")
	b.WriteString("# HELP litepay_ready Gateway readiness (1=ready, 0=not ready).\n# TYPE litepay_ready gauge\n")
	b.WriteString("litepay_ready " + strconv.Itoa(b2i(ready)) + "\n")
	b.WriteString("# HELP litepay_channels_active Configured payment channels.\n# TYPE litepay_channels_active gauge\n")
	b.WriteString("litepay_channels_active " + strconv.Itoa(activeChannels) + "\n")
	b.WriteString("# HELP litepay_channels_ready Ready payment channels.\n# TYPE litepay_channels_ready gauge\n")
	b.WriteString("litepay_channels_ready " + strconv.Itoa(readyChannels) + "\n")
	b.WriteString("# HELP litepay_sse_subscribers Active cashier SSE connections.\n# TYPE litepay_sse_subscribers gauge\n")
	b.WriteString("litepay_sse_subscribers " + strconv.Itoa(sseSubs) + "\n")
	b.WriteString("# HELP litepay_callback_waiting Pending merchant callbacks.\n# TYPE litepay_callback_waiting gauge\n")
	b.WriteString("litepay_callback_waiting " + strconv.FormatInt(queues.CallbackWaiting, 10) + "\n")
	b.WriteString("# HELP litepay_callback_exhausted Exhausted merchant callbacks.\n# TYPE litepay_callback_exhausted gauge\n")
	b.WriteString("litepay_callback_exhausted " + strconv.FormatInt(exhausted, 10) + "\n")
	b.WriteString("# HELP litepay_historical_pending Pending historical rescan jobs.\n# TYPE litepay_historical_pending gauge\n")
	b.WriteString("litepay_historical_pending " + strconv.FormatInt(queues.HistoricalPending, 10) + "\n")
	b.WriteString("# HELP litepay_cancellation_review_waiting Pending cancellation refund reviews.\n# TYPE litepay_cancellation_review_waiting gauge\n")
	b.WriteString("litepay_cancellation_review_waiting " + strconv.FormatInt(queues.CancellationReviewWaiting, 10) + "\n")
	b.WriteString("# HELP litepay_cancel_sync_failures Merchant cancel sync failures.\n# TYPE litepay_cancel_sync_failures gauge\n")
	b.WriteString("litepay_cancel_sync_failures " + strconv.FormatInt(health.Failures, 10) + "\n")
	b.WriteString("# HELP litepay_cancel_sync_conflicts Merchant cancel sync paid conflicts.\n# TYPE litepay_cancel_sync_conflicts gauge\n")
	b.WriteString("litepay_cancel_sync_conflicts " + strconv.FormatInt(health.Conflicts, 10) + "\n")
	b.WriteString("# HELP litepay_orders_total Orders by status.\n# TYPE litepay_orders_total gauge\n")
	for _, st := range []string{model.Pending, model.Ready, model.Paid, model.Expired, model.Canceled} {
		b.WriteString("litepay_orders_total{status=\"" + st + "\"} " + strconv.Itoa(counts[st]) + "\n")
	}

	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/plain; version=0.0.4; charset=utf-8", []byte(b.String()))
}
