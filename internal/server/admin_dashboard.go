package server

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"

	"litepay/internal/model"
	"litepay/internal/provider"
	"litepay/internal/store"
)

type tonCheckpointDTO struct {
	Pages int    `json:"pages"`
	LT    string `json:"lt"`
	From  string `json:"from"`
	To    string `json:"to"`
}
type confirmReviewDTO struct {
	Provider         string `json:"provider"`
	ProviderLabel    string `json:"provider_label"`
	EventID          string `json:"event_id"`
	Deadline         string `json:"deadline"`
	OrderID          *uint  `json:"order_id"`
	TradeNo          string `json:"trade_no,omitempty"`
	CandidateTradeNo string `json:"candidate_trade_no,omitempty"`
}
type cancelQueueDTO struct {
	TradeNo       string `json:"trade_no"`
	Provider      string `json:"provider"`
	ProviderLabel string `json:"provider_label"`
	EventID       string `json:"event_id"`
}

func marshalDashCollections(snap *store.DashboardSnapshot) *cachedDashJSON {
	must := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	scans := make(map[string]cachedScanFmt, len(snap.Scans))
	for _, sc := range snap.Scans {
		scans[sc.Provider] = cachedScanFmt{formatTimeShort(sc.LastSuccess), formatTimeShort(sc.ScannedUntil), sc.LastError, sc.PendingError}
	}
	return &cachedDashJSON{
		scans:             scans,
		cancelLastSuccess: formatTimeShort(snap.CancelHealth.LastSuccessAt),
		orders:            must(toOrderDTOs(snap.Orders)),
		evidence:          must(mapSlice(snap.Evidence, toTransactionDTO)),
		callbacks:         must(mapSlice(snap.Callbacks, toCallbackDTO)),
		ton: must(mapSlice(snap.TONCheckpoints, func(tc model.TONScanCheckpoint) tonCheckpointDTO {
			return tonCheckpointDTO{tc.Pages, tc.LT, tc.From.Format("01-02 15:04"), tc.To.Format("01-02 15:04")}
		})),
		confirm: must(mapSlice(snap.ConfirmationReviews, func(cr store.ConfirmationReview) confirmReviewDTO {
			return confirmReviewDTO{cr.Provider, adminRecordLabel(cr.Provider), cr.EventID, cr.Deadline.Format("01-02 15:04"), cr.OrderID, cr.TradeNo, cr.CandidateTradeNo}
		})),
		cancelQ: must(mapSlice(snap.CancellationReviewQueue, func(it store.CancellationReviewQueueItem) cancelQueueDTO {
			return cancelQueueDTO{it.TradeNo, it.Provider, adminRecordLabel(it.Provider), it.EventID}
		})),
	}
}

func (h *Handlers) dashboardData(ctx context.Context) (store.DashboardSummary, *cachedDashJSON, error) {
	cols, gen := cachedView(h, func() *cachedDashJSON { return h.dashJSON })
	if cols != nil {
		if summary, ok := h.st.CachedDashboardSummary(ctx, gen); ok {
			return summary, cols, nil
		}
	}
	snap, err := h.st.DashboardSnapshot(ctx)
	if err != nil {
		return store.DashboardSummary{}, nil, err
	}
	cols = marshalDashCollections(snap)
	h.storeViewCache(gen, func() { h.dashJSON = cols })
	return snap.DashboardSummary, cols, nil
}

func (h *Handlers) AdminDashboard(c *gin.Context) {
	snap, cols, err := h.dashboardData(c.Request.Context())
	if err != nil {
		h.renderAdminError(c, err)
		return
	}
	cfg := h.C()
	cancelWarning := snap.CancelHealth.Conflicts > 0 || snap.CancelHealth.DiscoveryPending > 0 ||
		(cfg.Server.CancelSyncRequired && (snap.CancelHealthMissing || h.paymentOperationsBlocked(c)))
	base := h.adminBase(c, "dashboard", "收款概览")
	q, ch := snap.Queues, snap.CancelHealth

	daily, _ := h.st.DailyPaidStats(c.Request.Context(), 14)
	dailyRaw, _ := json.Marshal(daily)
	if len(dailyRaw) == 0 {
		dailyRaw = []byte("[]")
	}

	h.writeAppJSON(c, http.StatusOK, "收款概览 · LitePay", func(w *jsonWriter) {
		w.kStr(`{"page":"admin_dashboard","title":"收款概览 · LitePay","admin_path":`, cfg.AdminPath())
		w.WriteString(`,"data":{"base":`)
		w.adminBase(base)
		w.kInt(`,"exhausted_callbacks":`, snap.ExhaustedCallbacks)
		w.kInt(`,"queues":{"cancellation_review_waiting":`, q.CancellationReviewWaiting)
		w.kInt(`,"final_review_waiting":`, q.FinalReviewWaiting)
		w.kInt(`,"oldest_final_window_seconds":`, q.OldestFinalWindowSeconds)
		w.kInt(`,"callback_waiting":`, q.CallbackWaiting)
		w.kInt(`,"callback_in_flight":`, q.CallbackInFlight)
		w.kInt(`,"callback_review":`, q.CallbackReview)
		w.kInt(`,"oldest_callback_seconds":`, q.OldestCallbackSeconds)
		w.kInt(`,"historical_pending":`, q.HistoricalPending)
		w.kInt(`,"historical_remaining_seconds":`, q.HistoricalRemainingSeconds)
		w.kInt(`,"oldest_historical_seconds":`, q.OldestHistoricalSeconds)
		w.kBool(`},"cancel_warning":`, cancelWarning)
		w.kBool(`,"cancel_required":`, cfg.Server.CancelSyncRequired)
		w.kInt(`,"cancel_health":{"failures":`, ch.Failures)
		w.kInt(`,"missing":`, ch.Missing)
		w.kInt(`,"conflicts":`, ch.Conflicts)
		w.kInt(`,"discovery_pending":`, ch.DiscoveryPending)
		w.kInt(`,"discovery_lag_seconds":`, ch.DiscoveryLagSeconds)
		w.kStr(`,"last_success":`, cols.cancelLastSuccess)
		w.WriteString(`},"channels":[`)
		active, ready, idx := 0, 0, 0
		provider.ForEach(func(spec provider.Spec) {
			if idx > 0 {
				w.WriteByte(',')
			}
			idx++
			ph := h.providerState(c, cfg, spec.Key)
			sc, hasScan := cols.scans[spec.Key]
			if ph.Configured {
				active++
			}
			if ph.Ready {
				ready++
			}
			w.kStr(`{"key":`, spec.Key)
			w.kStr(`,"name":`, spec.Name)
			w.kStr(`,"display_name":`, spec.DisplayName)
			w.kStr(`,"logo":`, spec.Logo)
			w.kBool(`,"configured":`, ph.Configured)
			w.kBool(`,"ready":`, ph.Ready)
			w.optStr(`,"reason":`, ph.Reason)
			w.kBool(`,"has_scan":`, hasScan)
			if hasScan {
				w.optStr(`,"last_success":`, sc.lastSuccess)
				w.optStr(`,"scanned_until":`, sc.scannedUntil)
				w.optStr(`,"last_error":`, sc.lastError)
				w.optStr(`,"pending_error":`, sc.pendingError)
			}
			w.WriteByte('}')
		})
		w.kInt(`],"active_channels":`, int64(active))
		w.kInt(`,"ready_channels":`, int64(ready))
		if h.poller != nil {
			u := h.poller.BinanceUsage()
			w.kUint(`,"binance_usage":{"requests":`, u.Requests)
			w.kUint(`,"minute_uid_weight":`, u.MinuteUIDWeight)
			w.WriteByte('}')
		} else {
			w.WriteString(`,"binance_usage":null`)
		}
		w.kInt(`,"merchant_review_callbacks":`, q.CallbackReview)
		w.kInt(`,"review_confirmations":`, snap.ReviewConfirmations)
		w.kRaw(`,"orders":`, cols.orders)
		w.kRaw(`,"evidence":`, cols.evidence)
		w.kRaw(`,"callbacks":`, cols.callbacks)
		w.kRaw(`,"ton_checkpoints":`, cols.ton)
		w.kRaw(`,"confirmation_reviews":`, cols.confirm)
		w.kRaw(`,"cancellation_review_queue":`, cols.cancelQ)
		w.kRaw(`,"daily":`, dailyRaw)
		w.WriteString(`}}`)
	})
}
