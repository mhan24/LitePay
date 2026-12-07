package server

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"litepay/internal/model"
	"litepay/internal/provider"
	"litepay/internal/store"
)

type ProviderChannelCard struct {
	Key          string `json:"key"`
	Name         string `json:"name"`
	DisplayName  string `json:"display_name"`
	Logo         string `json:"logo"`
	Configured   bool   `json:"configured"`
	Ready        bool   `json:"ready"`
	Reason       string `json:"reason,omitempty"`
	HasScan      bool   `json:"has_scan"`
	LastSuccess  string `json:"last_success,omitempty"`
	ScannedUntil string `json:"scanned_until,omitempty"`
	LastError    string `json:"last_error,omitempty"`
	PendingError string `json:"pending_error,omitempty"`
}

func (h *Handlers) AdminDashboard(c *gin.Context) {
	snap, err := h.st.DashboardSnapshot(c.Request.Context())
	if err != nil {
		h.renderAdminError(c, err)
		return
	}
	cfg := h.C()
	cancelWarning := snap.CancelHealth.Conflicts > 0 ||
		snap.CancelHealth.DiscoveryPending > 0 ||
		(cfg.Server.CancelSyncRequired && (snap.CancelHealthMissing || h.paymentOperationsBlocked(c)))

	healthByKey := make(map[string]providerHealth, 4)
	for _, ph := range h.providerHealths(c) {
		healthByKey[ph.Provider] = ph
	}
	scanByKey := make(map[string]model.ScanCursor, len(snap.Scans))
	for _, sc := range snap.Scans {
		scanByKey[sc.Provider] = sc
	}
	activeChannels, readyChannels := 0, 0
	channels := mapSlice(provider.All(), func(spec provider.Spec) ProviderChannelCard {
		ph := healthByKey[spec.Key]
		sc, hasScan := scanByKey[spec.Key]
		if ph.Configured {
			activeChannels++
		}
		if ph.Ready {
			readyChannels++
		}
		card := ProviderChannelCard{
			Key: spec.Key, Name: spec.Name, DisplayName: spec.DisplayName, Logo: spec.Logo,
			Configured: ph.Configured, Ready: ph.Ready, Reason: ph.Reason, HasScan: hasScan,
		}
		if hasScan {
			card.LastSuccess, card.ScannedUntil = formatTimeShort(sc.LastSuccess), formatTimeShort(sc.ScannedUntil)
			card.LastError, card.PendingError = sc.LastError, sc.PendingError
		}
		return card
	})

	var binanceUsage any
	if h.poller != nil {
		u := h.poller.BinanceUsage()
		binanceUsage = gin.H{"requests": u.Requests, "minute_uid_weight": u.MinuteUIDWeight}
	}

	h.renderApp(c, http.StatusOK, "admin_dashboard", "收款概览 · LitePay", gin.H{
		"base":                h.adminBase(c, "dashboard", "收款概览"),
		"orders":              toOrderDTOs(snap.Orders),
		"evidence":            mapSlice(snap.Evidence, toTransactionDTO),
		"callbacks":           mapSlice(snap.Callbacks, toCallbackDTO),
		"exhausted_callbacks": snap.ExhaustedCallbacks,
		"queues":              snap.Queues,
		"cancel_warning":      cancelWarning,
		"cancel_required":     cfg.Server.CancelSyncRequired,
		"cancel_health": gin.H{
			"failures": snap.CancelHealth.Failures, "missing": snap.CancelHealth.Missing,
			"conflicts": snap.CancelHealth.Conflicts, "discovery_pending": snap.CancelHealth.DiscoveryPending,
			"discovery_lag_seconds": snap.CancelHealth.DiscoveryLagSeconds, "last_success": formatTimeShort(snap.CancelHealth.LastSuccessAt),
		},
		"channels":                  channels,
		"active_channels":           activeChannels,
		"ready_channels":            readyChannels,
		"binance_usage":             binanceUsage,
		"merchant_review_callbacks": snap.Queues.CallbackReview,
		"review_confirmations":      snap.ReviewConfirmations,
		"ton_checkpoints": mapSlice(snap.TONCheckpoints, func(tc model.TONScanCheckpoint) gin.H {
			return gin.H{"pages": tc.Pages, "lt": tc.LT, "from": tc.From.Format("01-02 15:04"), "to": tc.To.Format("01-02 15:04")}
		}),
		"confirmation_reviews": mapSlice(snap.ConfirmationReviews, func(cr model.ConfirmationTask) gin.H {
			return gin.H{"provider": cr.Provider, "provider_label": adminRecordLabel(cr.Provider), "event_id": cr.EventID, "deadline": cr.Deadline.Format("01-02 15:04"), "order_id": cr.OrderID}
		}),
		"cancellation_review_queue": mapSlice(snap.CancellationReviewQueue, func(it store.CancellationReviewQueueItem) gin.H {
			return gin.H{"trade_no": it.TradeNo, "provider": it.Provider, "provider_label": adminRecordLabel(it.Provider), "event_id": it.EventID}
		}),
	})
}
