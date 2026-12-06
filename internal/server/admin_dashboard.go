package server

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"litepay/internal/model"
	"litepay/internal/provider"
)

// ProviderChannelCard combines static brand metadata, live readiness, and scan cursor
// for rendering a unified exchange health card on the dashboard.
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

	healths := h.providerHealths(c)
	healthByKey := make(map[string]providerHealth, len(healths))
	for _, ph := range healths {
		healthByKey[ph.Provider] = ph
	}
	scanByKey := make(map[string]model.ScanCursor, len(snap.Scans))
	for _, sc := range snap.Scans {
		scanByKey[sc.Provider] = sc
	}
	channels := make([]ProviderChannelCard, 0, len(provider.All()))
	activeChannels := 0
	readyChannels := 0
	for _, spec := range provider.All() {
		ph := healthByKey[spec.Key]
		sc, hasScan := scanByKey[spec.Key]
		if ph.Configured {
			activeChannels++
		}
		if ph.Ready {
			readyChannels++
		}
		card := ProviderChannelCard{
			Key:         spec.Key,
			Name:        spec.Name,
			DisplayName: spec.DisplayName,
			Logo:        spec.Logo,
			Configured:  ph.Configured,
			Ready:       ph.Ready,
			Reason:      ph.Reason,
			HasScan:     hasScan,
		}
		if hasScan {
			if !sc.LastSuccess.IsZero() {
				card.LastSuccess = sc.LastSuccess.Format("01-02 15:04:05")
			}
			if !sc.ScannedUntil.IsZero() {
				card.ScannedUntil = sc.ScannedUntil.Format("01-02 15:04:05")
			}
			card.LastError = sc.LastError
			card.PendingError = sc.PendingError
		}
		channels = append(channels, card)
	}

	evidence := make([]TransactionDTO, 0, len(snap.Evidence))
	for _, tx := range snap.Evidence {
		evidence = append(evidence, toTransactionDTO(tx))
	}
	callbacks := make([]CallbackDTO, 0, len(snap.Callbacks))
	for _, cb := range snap.Callbacks {
		callbacks = append(callbacks, toCallbackDTO(cb))
	}
	tonList := make([]gin.H, 0, len(snap.TONCheckpoints))
	for _, tc := range snap.TONCheckpoints {
		tonList = append(tonList, gin.H{
			"pages": tc.Pages,
			"lt":    tc.LT,
			"from":  tc.From.Format("01-02 15:04"),
			"to":    tc.To.Format("01-02 15:04"),
		})
	}
	confirmReviews := make([]gin.H, 0, len(snap.ConfirmationReviews))
	for _, cr := range snap.ConfirmationReviews {
		confirmReviews = append(confirmReviews, gin.H{
			"provider":       cr.Provider,
			"provider_label": adminRecordLabel(cr.Provider),
			"event_id":       cr.EventID,
			"deadline":       cr.Deadline.Format("01-02 15:04"),
			"order_id":       cr.OrderID,
		})
	}
	cancelQueue := make([]gin.H, 0, len(snap.CancellationReviewQueue))
	for _, item := range snap.CancellationReviewQueue {
		cancelQueue = append(cancelQueue, gin.H{
			"trade_no":       item.TradeNo,
			"provider":       item.Provider,
			"provider_label": adminRecordLabel(item.Provider),
			"event_id":       item.EventID,
		})
	}

	cancelLastSuccess := ""
	if !snap.CancelHealth.LastSuccessAt.IsZero() {
		cancelLastSuccess = snap.CancelHealth.LastSuccessAt.Format("01-02 15:04:05")
	}

	var binanceUsage any
	if h.poller != nil {
		u := h.poller.BinanceUsage()
		binanceUsage = gin.H{
			"requests":          u.Requests,
			"minute_uid_weight": u.MinuteUIDWeight,
		}
	}

	h.renderApp(c, http.StatusOK, "admin_dashboard", "收款概览 · LitePay", gin.H{
		"base":                      h.adminBase(c, "dashboard", "收款概览"),
		"orders":                    toOrderDTOs(snap.Orders),
		"evidence":                  evidence,
		"callbacks":                 callbacks,
		"exhausted_callbacks":       snap.ExhaustedCallbacks,
		"queues":                    snap.Queues,
		"cancel_warning":            cancelWarning,
		"cancel_required":           cfg.Server.CancelSyncRequired,
		"cancel_health": gin.H{
			"failures":              snap.CancelHealth.Failures,
			"missing":               snap.CancelHealth.Missing,
			"conflicts":             snap.CancelHealth.Conflicts,
			"discovery_pending":     snap.CancelHealth.DiscoveryPending,
			"discovery_lag_seconds": snap.CancelHealth.DiscoveryLagSeconds,
			"last_success":          cancelLastSuccess,
		},
		"channels":                  channels,
		"active_channels":           activeChannels,
		"ready_channels":            readyChannels,
		"binance_usage":             binanceUsage,
		"merchant_review_callbacks": snap.Queues.CallbackReview,
		"review_confirmations":      snap.ReviewConfirmations,
		"ton_checkpoints":           tonList,
		"confirmation_reviews":      confirmReviews,
		"cancellation_review_queue": cancelQueue,
	})
}
