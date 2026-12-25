package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"litepay/internal/amount"
	"litepay/internal/model"
	"litepay/internal/provider"
	"litepay/internal/store"
)

type OrderStatusFilter struct {
	Value  string `json:"value"`
	Label  string `json:"label"`
	Active bool   `json:"active"`
}

var statusFilterSpec = []struct{ value, label string }{
	{"", "全部"}, {model.Pending, "未选方式"}, {model.Ready, "待核销"},
	{model.Paid, "已核销"}, {model.Expired, "已过期"}, {model.Canceled, "已取消"},
}

var statusFiltersJSON = func() map[string][]byte {
	m := make(map[string][]byte, len(statusFilterSpec))
	for _, cur := range statusFilterSpec {
		b, _ := json.Marshal(mapSlice(statusFilterSpec, func(it struct{ value, label string }) OrderStatusFilter {
			return OrderStatusFilter{Value: it.value, Label: it.label, Active: it.value == cur.value}
		}))
		m[cur.value] = b
	}
	return m
}()

func (h *Handlers) AdminOrders(c *gin.Context) {
	page, _ := strconv.Atoi(queryParam(c, "page"))
	page = min(max(page, 1), adminOrdersMaxPage)
	status, query := store.NormalizeOrderStatus(queryParam(c, "status")), queryParam(c, "q")
	filter := store.OrderFilter{Query: strings.TrimSpace(query), Status: status, Page: page, PageSize: 50}

	gen := h.st.WriteGen()
	var entry cachedOrdersJSON
	hit := false
	if gen != 0 {
		h.viewMu.RLock()
		if h.viewGen == gen {
			entry, hit = h.ordersJSON[filter]
		}
		h.viewMu.RUnlock()
	}
	if !hit {
		result, err := h.st.ListOrders(c.Request.Context(), store.OrderFilter{Query: query, Status: status, Page: page, PageSize: 50})
		if err != nil {
			h.renderAdminError(c, err)
			return
		}
		raw, err := json.Marshal(toOrderDTOs(result.Orders))
		if err != nil {
			h.renderAdminError(c, err)
			return
		}
		entry = cachedOrdersJSON{raw: escapeScriptJSONBytes(raw), hasNext: result.HasNext}
		h.storeViewCache(gen, func() {
			if len(h.ordersJSON) < 64 {
				h.ordersJSON[filter] = entry
			}
		})
	}

	next := 0
	if entry.hasNext && page < adminOrdersMaxPage {
		next = page + 1
	}
	base := h.adminBase(c, "orders", "订单管理")
	adminPath := h.C().AdminPath()
	sf := statusFiltersJSON[status]
	if sf == nil {
		sf = statusFiltersJSON[""]
	}
	h.writeAppJSON(c, http.StatusOK, "订单管理 · LitePay", func(w *jsonWriter) {
		w.kStr(`{"page":"admin_orders","title":"订单管理 · LitePay","admin_path":`, adminPath)
		w.WriteString(`,"data":{"base":`)
		w.adminBase(base)
		w.kInt(`,"page":`, int64(page))
		w.kInt(`,"prev":`, int64(page-1))
		w.kInt(`,"next":`, int64(next))
		w.kStr(`,"query":`, query)
		w.kStr(`,"status":`, status)
		w.kRaw(`,"status_filters":`, sf)
		w.kRaw(`,"orders":`, entry.raw)
		w.WriteString(`}}`)
	})
}

func (h *Handlers) AdminOrderDetail(c *gin.Context) {
	detail, err := h.st.OrderDetail(c.Request.Context(), c.Param("trade_no"))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		h.renderApp(c, http.StatusNotFound, "admin_error", "未找到订单 · LitePay", gin.H{
			"base": h.adminBase(c, "orders", "未找到订单"), "error": "请用完整的商户订单号或网关订单号重新查找。",
		})
		return
	}
	if err != nil {
		h.renderAdminError(c, err)
		return
	}

	reviews := make(map[uint]store.CancellationReviewDetail, len(detail.CancellationReviews))
	for _, r := range detail.CancellationReviews {
		reviews[r.ID] = r
	}
	h.renderApp(c, http.StatusOK, "admin_order", "订单详情 · LitePay", gin.H{
		"base":         h.adminBase(c, "orders", "订单详情"),
		"order":        toOrderDTO(*detail.Order),
		"transactions": mapSlice(detail.Transactions, toTransactionDTO),
		"callbacks":    mapSlice(detail.Callbacks, toCallbackDTO),
		"logs": mapSlice(detail.Logs, func(l model.NotifyLog) gin.H {
			return gin.H{"attempt": l.Attempt, "status_code": l.StatusCode, "success": l.Success, "error": l.Error, "error_label": adminRecordLabel(l.Error), "created_at": l.CreatedAt.Format(timeLayoutFull)}
		}),
		"recoveries": mapSlice(detail.Recoveries, func(r model.CallbackRecovery) gin.H {
			return gin.H{"operator": r.Operator, "reason": r.Reason, "previous_attempts": r.PreviousAttempts, "created_at": r.CreatedAt.Format(timeLayoutFull)}
		}),
		"confirmations": mapSlice(detail.Confirmations, func(cf model.ConfirmationTask) gin.H {
			return gin.H{"provider": cf.Provider, "provider_label": adminRecordLabel(cf.Provider), "event_id": cf.EventID,
				"state": cf.State, "state_label": adminPendingLabel(cf.State, "待确认"), "deadline": cf.Deadline.Format(timeLayoutFull)}
		}),
		"payment_attempts": mapSlice(detail.PaymentAttempts, func(a model.PaymentAttempt) gin.H {
			return gin.H{"provider": a.Provider, "provider_label": adminRecordLabel(a.Provider), "receiver": a.Receiver, "currency": a.Currency, "amount": a.Amount(), "selected_at": a.SelectedAt.Format(timeLayoutFull), "expires_at": a.ExpiresAt.Format(timeLayoutFull)}
		}),
		"payment_recoveries": mapSlice(detail.PaymentRecoveries, func(pr model.PaymentRecovery) gin.H {
			return gin.H{"provider": pr.Provider, "provider_label": adminRecordLabel(pr.Provider), "event_id": pr.EventID, "operator": pr.Operator, "reason": pr.Reason, "created_at": pr.CreatedAt.Format(timeLayoutFull)}
		}),
		"historical_scans": mapSlice(detail.HistoricalScans, func(hs model.HistoricalScan) gin.H {
			return gin.H{"automatic": hs.Automatic, "provider": hs.Provider, "provider_label": adminRecordLabel(hs.Provider), "state": hs.State, "state_label": adminPendingLabel(hs.State, "待补查"), "cursor": hs.Cursor.Format(timeLayoutFull), "operator": hs.Operator, "reason": hs.Reason, "last_error": hs.LastError}
		}),
		"cancellation_reviews": mapSlice(detail.CancellationReviews, func(rv store.CancellationReviewDetail) gin.H {
			return gin.H{"id": rv.ID, "provider": rv.Provider, "provider_label": adminRecordLabel(rv.Provider), "event_id": rv.EventID, "state": rv.State, "refund_reference": rv.RefundReference, "operator": rv.Operator, "amount": rv.Amount(), "currency": rv.Currency, "receiver": rv.Receiver, "evidence_state": rv.EvidenceState, "evidence_state_label": adminPendingLabel(rv.EvidenceState, "待确认"), "current": rv.Current}
		}),
		"cancellation_review_audits": mapSlice(detail.CancellationReviewAudits, func(ra model.CancellationReviewAudit) gin.H {
			r := reviews[ra.ReviewID]
			return gin.H{"provider": r.Provider, "provider_label": adminRecordLabel(r.Provider), "event_id": r.EventID,
				"current_generation": ra.Generation == detail.CancellationSummary.Generation, "operator": ra.Operator,
				"refund_reference": ra.RefundReference, "reason": ra.Reason, "created_at": ra.CreatedAt.Format(timeLayoutFull)}
		}),
		"refund_review_generation_current": detail.CancellationSummary.Current(),
		"review_generation":                detail.CancellationSummary.Generation,
		"pending_disputes":                 mapSlice(detail.PendingDisputes, toTransactionDTO),
		"shared_receipts": mapSlice(detail.SharedReceipts, func(r store.SharedReceipt) gin.H {
			return gin.H{"provider": r.Provider, "provider_label": adminRecordLabel(r.Provider), "event_id": r.EventID,
				"trade_no": r.TradeNo, "currency": r.Currency, "amount": amount.String(r.Units)}
		}),
		"dispute_audits": mapSlice(detail.DisputeAudits, func(d model.CancellationDisputeAudit) gin.H {
			return gin.H{"provider": d.Provider, "provider_label": adminRecordLabel(d.Provider), "event_id": d.EventID, "outcome": d.Outcome,
				"reference": d.Reference, "reason": d.Reason, "operator": d.Operator, "created_at": d.CreatedAt.Format(timeLayoutFull),
				"current": d.Generation == detail.CancellationSummary.Generation}
		}),
		"uncovered_cancellation_receipts": detail.CancellationSummary.Uncovered,
		"providers": mapSlice(provider.All(), func(spec provider.Spec) gin.H {
			return gin.H{"key": spec.Key, "name": spec.Name}
		}),
	})
}

func (h *Handlers) finishOrderAction(c *gin.Context, no, okMsg string, err error, onSuccess func()) {
	target := h.adminURL("/admin/orders/") + url.PathEscape(no) + "?msg="
	if err != nil {
		msg := h.adminOrderActionError(c, err)
		h.respondAdminAction(c, false, false, msg, target+url.QueryEscape(msg)+"&t=err", nil)
		return
	}
	if onSuccess != nil {
		onSuccess()
	}
	h.respondAdminAction(c, true, false, okMsg, target+url.QueryEscape(okMsg), nil)
}

func (h *Handlers) AdminCloseOrder(c *gin.Context) {
	no := c.Param("trade_no")
	err := h.st.Cancel(c.Request.Context(), no)
	h.finishOrderAction(c, no, "订单已关闭，后续到账不会自动核销", err, func() {
		h.logger().Info("管理员关闭订单", "trade_ref", tradeLogRef(no), "operator", adminUser(c), "ip", c.ClientIP())
	})
}

func (h *Handlers) AdminRetryNotify(c *gin.Context) {
	no := c.Param("trade_no")
	err := h.st.RetryCallback(c.Request.Context(), no, adminUser(c), c.PostForm("reason"), h.C().Notify.MaxAttempts)
	h.finishOrderAction(c, no, "已安排重发商户通知，商户订单号保持不变", err, func() {
		h.logger().Warn("管理员重新通知商城", "trade_ref", tradeLogRef(no), "operator", adminUser(c), "ip", c.ClientIP())
	})
}

func (h *Handlers) requireProviderEvent(c *gin.Context, no, emptyMsg string) (string, string, bool) {
	prov, eventID := strings.ToLower(strings.TrimSpace(c.PostForm("provider"))), strings.TrimSpace(c.PostForm("event_id"))
	if prov == "" || eventID == "" {
		h.finishOrderAction(c, no, "", errors.New(emptyMsg), nil)
		return "", "", false
	}
	return prov, eventID, true
}

func (h *Handlers) AdminReconcilePayment(c *gin.Context) {
	no := c.Param("trade_no")
	prov, eventID, ok := h.requireProviderEvent(c, no, "请选择到账流水所属的收款平台，并填写资金事件编号")
	if !ok {
		return
	}
	err := h.st.ReconcilePayment(c.Request.Context(), no, prov, eventID, adminUser(c), c.PostForm("reason"))
	h.finishOrderAction(c, no, "补单已核销，商户通知待发送", err, func() {
		h.logger().Warn("管理员按已验证到账证据补单", "trade_ref", tradeLogRef(no), "provider", prov, "event_id", eventID, "operator", adminUser(c), "ip", c.ClientIP())
	})
}

func (h *Handlers) AdminHistoricalScan(c *gin.Context) {
	no := c.Param("trade_no")
	err := h.st.RequestHistoricalScan(c.Request.Context(), no, adminUser(c), c.PostForm("reason"))
	h.finishOrderAction(c, no, "已提交补查申请，请在补查完成后核对到账流水；已取消订单的流水仅供核对退款", err, func() {
		h.logger().Info("管理员提交历史到账补扫", "trade_ref", tradeLogRef(no), "operator", adminUser(c), "ip", c.ClientIP())
	})
}

func (h *Handlers) AdminRecordRefund(c *gin.Context) {
	no := c.Param("trade_no")
	prov, eventID, ok := h.requireProviderEvent(c, no, "缺少收款平台或资金事件编号，请刷新订单详情后重试")
	if !ok {
		return
	}
	err := h.st.RecordCancellationRefundAtGeneration(c.Request.Context(), no, prov, eventID, adminUser(c), c.PostForm("reference"), c.PostForm("reason"), c.PostForm("generation"))
	h.finishOrderAction(c, no, "退款凭证已登记，请核对原付款账户的实际到账情况", err, func() {
		h.logger().Warn("管理员登记取消到账的外部退款凭证", "trade_ref", tradeLogRef(no), "provider", prov, "event_id", eventID, "operator", adminUser(c), "ip", c.ClientIP())
	})
}

func (h *Handlers) AdminReviewDispute(c *gin.Context) {
	no := c.Param("trade_no")
	prov, eventID, ok := h.requireProviderEvent(c, no, "缺少收款平台或资金事件编号，请刷新订单详情后重试")
	if !ok {
		return
	}
	d := model.CancellationDisputeAudit{
		Provider: prov, EventID: eventID, Generation: c.PostForm("generation"), Operator: adminUser(c),
		Outcome: c.PostForm("outcome"), Reference: c.PostForm("reference"), Reason: c.PostForm("reason"),
	}
	err := h.st.RecordCancellationDispute(c.Request.Context(), no, d)
	h.finishOrderAction(c, no, "冲突流水核对结果已记录，原始流水状态保持不变", err, func() {
		h.logger().Warn("管理员核对取消后的冲突流水", "trade_ref", tradeLogRef(no), "provider", prov, "event_id", eventID, "outcome", d.Outcome, "operator", d.Operator, "ip", c.ClientIP())
	})
}
