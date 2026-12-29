package server

import (
	"errors"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"litepay/internal/model"
	"litepay/internal/sign"
	"strconv"
	"strings"
	"time"
)

func bodyText(body map[string]any, key string) string {
	v, _ := body[key].(string)
	return strings.TrimSpace(v)
}

func (h *Handlers) readVerifiedSyncRequest(c *gin.Context, endpoint, readErr, staleErr, replayErr string, validate func(map[string]any) bool) (map[string]any, int64, bool) {
	raw, err := readBoundedBody(c, 4096)
	if err != nil {
		h.bepusdtFail(c, readErr)
		return nil, 0, false
	}
	body, err := decodeBEpusdtJSON(raw)
	if err != nil || !sign.BEpusdtVerifyGeneric(body, h.C().BEpusdt.APIToken) {
		h.bepusdtSigFail(c, "invalid_signature", "signature verification failed")
		return nil, 0, false
	}
	now := time.Now()
	stamp, err := strconv.ParseInt(bodyText(body, "timestamp"), 10, 64)
	if err != nil || stamp < now.Unix()-60 || stamp > now.Unix()+10 {
		h.bepusdtFail(c, staleErr)
		return nil, 0, false
	}
	if validate != nil && !validate(body) {
		return nil, 0, false
	}
	if !h.acceptSignedRequest(endpoint, body, now) {
		h.bepusdtFail(c, replayErr)
		return nil, 0, false
	}
	return body, stamp, true
}

func (h *Handlers) CancelSyncHeartbeat(c *gin.Context) {
	var source, generation string
	counts := make([]int64, 6)
	healthy := false
	body, stamp, ok := h.readVerifiedSyncRequest(c, "cancel-sync-status", "invalid health report", "stale health report", "replayed health report", func(body map[string]any) bool {
		source = bodyText(body, "source")
		if source != "sqlite" && source != "postgresql" {
			h.bepusdtFail(c, "invalid source")
			return false
		}
		for i, key := range []string{"pending", "failures", "conflicts", "missing", "discovery_pending", "discovery_lag_seconds"} {
			v, err := strconv.ParseInt(bodyText(body, key), 10, 64)
			limit := int64(100000000)
			if key == "discovery_lag_seconds" {
				limit = 1000000000000
			}
			if err != nil || v < 0 || v > limit || (key == "discovery_pending" && v > 1) {
				h.bepusdtFail(c, "invalid count")
				return false
			}
			counts[i] = v
		}
		healthy = bodyText(body, "healthy") == "true"
		if generation = bodyText(body, "generation"); generation == "" && healthy {
			h.bepusdtFail(c, "invalid generation")
			return false
		}
		return true
	})
	if !ok {
		return
	}
	report := model.IntegrationHealth{DiscoveryPending: counts[4], DiscoveryLagSeconds: counts[5], Generation: generation, Missing: counts[3], Name: "dujiao_cancel_sync", Source: source, ReportedAt: stamp, Healthy: healthy, Pending: counts[0], Failures: counts[1], Conflicts: counts[2]}
	if err := h.st.AcknowledgeRecovery(c.Request.Context(), generation, bodyText(body, "replay_complete") == "true", report); err != nil {
		h.bepusdtFail(c, "health write failed")
		return
	}
	if report.Failures > 0 || report.Conflicts > 0 {
		h.tg.SendAlert(h.C(), "cancel_sync_alert", 15*time.Minute,
			"LitePay 取消同步告警：failures="+strconv.FormatInt(report.Failures, 10)+
				" conflicts="+strconv.FormatInt(report.Conflicts, 10)+
				" missing="+strconv.FormatInt(report.Missing, 10))
	}
	c.JSON(200, bepusdtResponse{StatusCode: 200, Message: "success"})
}
func (h *Handlers) AdminOperations(c *gin.Context) {
	ctx := c.Request.Context()
	stats, err := h.st.QueueStats(ctx)
	if err != nil {
		c.JSON(503, gin.H{"error": "queue metrics unavailable"})
		return
	}
	recovery, recErr := h.st.Recovery(ctx)
	if recErr != nil {
		c.JSON(503, gin.H{"error": "recovery state unavailable"})
		return
	}
	health, healthErr := h.st.IntegrationHealth(ctx)
	if healthErr != nil && !errors.Is(healthErr, gorm.ErrRecordNotFound) {
		c.JSON(503, gin.H{"error": "integration health unavailable"})
		return
	}
	var binanceUsage any
	if h.poller != nil {
		binanceUsage = h.poller.BinanceUsage()
	}
	c.JSON(200, gin.H{"recovery": recovery, "payment_operations_ready": !h.paymentOperationsBlocked(c), "queues": stats, "cancel_sync": health, "binance": binanceUsage, "cancel_sync_required": h.C().Server.CancelSyncRequired, "production": h.C().Server.Production, "providers": h.providerHealths(c)})
}

func (h *Handlers) CancelSyncGeneration(c *gin.Context) {
	if _, _, ok := h.readVerifiedSyncRequest(c, "cancel-sync-generation", "invalid generation request", "stale generation request", "replayed generation request", nil); !ok {
		return
	}
	r, err := h.st.Recovery(c.Request.Context())
	if err != nil {
		h.bepusdtFail(c, "recovery state unavailable")
		return
	}
	c.JSON(200, bepusdtResponse{StatusCode: 200, Message: "success", Data: gin.H{"generation": r.Generation, "replay_required": !r.Acknowledged}})
}
func (h *Handlers) paymentOperationsBlocked(c *gin.Context) bool {
	if !h.C().Server.CancelSyncRequired {
		return false
	}
	ready, err := h.st.PaymentOperationsReady(c.Request.Context())
	return err != nil || !ready
}

func (h *Handlers) CancellationReviewStatus(c *gin.Context) {
	var tradeID, orderID string
	if _, _, ok := h.readVerifiedSyncRequest(c, "cancellation-review", "invalid review request", "invalid review request", "replayed review request", func(body map[string]any) bool {
		tradeID, orderID = bodyText(body, "trade_id"), bodyText(body, "order_id")
		if tradeID == "" || orderID == "" || len(tradeID) > maxOrderIDBytes || len(orderID) > maxOrderIDBytes {
			h.bepusdtFail(c, "invalid review request")
			return false
		}
		return true
	}); !ok {
		return
	}
	review, err := h.st.CancellationReviewByReference(c.Request.Context(), tradeID, orderID)
	if err != nil {
		h.bepusdtFail(c, "review unavailable")
		return
	}
	c.JSON(200, bepusdtResponse{StatusCode: 200, Message: "success", Data: gin.H{"trade_id": tradeID, "order_id": orderID, "generation": review.Generation, "refund_recorded": review.Current(), "cancellation_review_status": review.Status()}})
}
