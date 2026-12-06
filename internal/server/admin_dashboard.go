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
	Key         string
	Name        string
	DisplayName string
	Logo        string
	Configured  bool
	Ready       bool
	Reason      string
	HasScan     bool
	Scan        model.ScanCursor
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
		channels = append(channels, ProviderChannelCard{
			Key:         spec.Key,
			Name:        spec.Name,
			DisplayName: spec.DisplayName,
			Logo:        spec.Logo,
			Configured:  ph.Configured,
			Ready:       ph.Ready,
			Reason:      ph.Reason,
			HasScan:     hasScan,
			Scan:        sc,
		})
	}

	var binanceUsage any
	if h.poller != nil {
		binanceUsage = h.poller.BinanceUsage()
	}

	renderHTML(c, http.StatusOK, "admin_dashboard.html", gin.H{
		"Base":                    h.adminBase(c, "dashboard", "收款概览"),
		"Orders":                  snap.Orders,
		"Evidence":                snap.Evidence,
		"Scans":                   snap.Scans,
		"Callbacks":               snap.Callbacks,
		"ExhaustedCallbacks":      snap.ExhaustedCallbacks,
		"Queues":                  snap.Queues,
		"CancelHealth":            snap.CancelHealth,
		"CancelWarning":           cancelWarning,
		"CancelRequired":          cfg.Server.CancelSyncRequired,
		"ProviderHealths":         healths,
		"Channels":                channels,
		"ActiveChannels":          activeChannels,
		"ReadyChannels":           readyChannels,
		"BinanceUsage":            binanceUsage,
		"MerchantReviewCallbacks": snap.Queues.CallbackReview,
		"ReviewConfirmations":     snap.ReviewConfirmations,
		"TONCheckpoints":          snap.TONCheckpoints,
		"ConfirmationReviews":     snap.ConfirmationReviews,
		"CancellationReviewQueue": snap.CancellationReviewQueue,
	})
}
