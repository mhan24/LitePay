package server

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"litepay/internal/model"
	"litepay/internal/provider"
	"litepay/internal/store"
)

// OrderStatusFilter describes one filter pill in the admin orders toolbar.
type OrderStatusFilter struct {
	Value  string `json:"value"`
	Label  string `json:"label"`
	Active bool   `json:"active"`
}

func orderStatusFilters(active string) []OrderStatusFilter {
	items := []struct{ value, label string }{
		{"", "全部"},
		{model.Pending, "未选方式"},
		{model.Ready, "待核销"},
		{model.Paid, "已核销"},
		{model.Expired, "已过期"},
		{model.Canceled, "已取消"},
	}
	out := make([]OrderStatusFilter, 0, len(items))
	for _, it := range items {
		out = append(out, OrderStatusFilter{
			Value:  it.value,
			Label:  it.label,
			Active: it.value == active,
		})
	}
	return out
}

func (h *Handlers) AdminOrders(c *gin.Context) {
	page, _ := strconv.Atoi(c.Query("page"))
	if page < 1 {
		page = 1
	}
	if page > adminOrdersMaxPage {
		page = adminOrdersMaxPage
	}
	status := store.NormalizeOrderStatus(c.Query("status"))
	query := c.Query("q")

	const pageSize = 50
	result, err := h.st.ListOrders(c.Request.Context(), store.OrderFilter{
		Query:    query,
		Status:   status,
		Page:     page,
		PageSize: pageSize,
	})
	if err != nil {
		h.renderAdminError(c, err)
		return
	}
	next := 0
	if result.HasNext && page < adminOrdersMaxPage {
		next = page + 1
	}
	h.renderApp(c, http.StatusOK, "admin_orders", "订单管理 · LitePay", gin.H{
		"base":           h.adminBase(c, "orders", "订单管理"),
		"orders":         toOrderDTOs(result.Orders),
		"page":           page,
		"prev":           page - 1,
		"next":           next,
		"query":          query,
		"status":         status,
		"status_filters": orderStatusFilters(status),
	})
}

func (h *Handlers) AdminOrderDetail(c *gin.Context) {
	detail, err := h.st.OrderDetail(c.Request.Context(), c.Param("trade_no"))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		h.renderApp(c, http.StatusNotFound, "admin_error", "未找到订单 · LitePay", gin.H{
			"base":  h.adminBase(c, "orders", "未找到订单"),
			"error": "请用完整的商户订单号或网关订单号重新查找。",
		})
		return
	}
	if err != nil {
		h.renderAdminError(c, err)
		return
	}

	txs := make([]TransactionDTO, 0, len(detail.Transactions))
	for _, t := range detail.Transactions {
		txs = append(txs, toTransactionDTO(t))
	}
	cbs := make([]CallbackDTO, 0, len(detail.Callbacks))
	for _, cb := range detail.Callbacks {
		cbs = append(cbs, toCallbackDTO(cb))
	}
	logs := make([]gin.H, 0, len(detail.Logs))
	for _, l := range detail.Logs {
		logs = append(logs, gin.H{
			"attempt": l.Attempt, "status_code": l.StatusCode, "success": l.Success,
			"error": l.Error, "error_label": adminRecordLabel(l.Error), "created_at": l.CreatedAt.Format(timeLayoutFull),
		})
	}
	recoveries := make([]gin.H, 0, len(detail.Recoveries))
	for _, r := range detail.Recoveries {
		recoveries = append(recoveries, gin.H{
			"operator": r.Operator, "reason": r.Reason, "previous_attempts": r.PreviousAttempts, "created_at": r.CreatedAt.Format(timeLayoutFull),
		})
	}
	confirmations := make([]gin.H, 0, len(detail.Confirmations))
	for _, cf := range detail.Confirmations {
		confirmations = append(confirmations, gin.H{
			"state": cf.State, "state_label": adminPendingLabel(cf.State, "待确认"), "deadline": cf.Deadline.Format(timeLayoutFull),
		})
	}
	attempts := make([]gin.H, 0, len(detail.PaymentAttempts))
	for _, a := range detail.PaymentAttempts {
		attempts = append(attempts, gin.H{
			"provider": a.Provider, "provider_label": adminRecordLabel(a.Provider),
			"receiver": a.Receiver, "currency": a.Currency, "amount": a.Amount(),
			"selected_at": a.SelectedAt.Format(timeLayoutFull), "expires_at": a.ExpiresAt.Format(timeLayoutFull),
		})
	}
	payRecoveries := make([]gin.H, 0, len(detail.PaymentRecoveries))
	for _, pr := range detail.PaymentRecoveries {
		payRecoveries = append(payRecoveries, gin.H{
			"provider": pr.Provider, "provider_label": adminRecordLabel(pr.Provider),
			"event_id": pr.EventID, "operator": pr.Operator, "reason": pr.Reason, "created_at": pr.CreatedAt.Format(timeLayoutFull),
		})
	}
	scans := make([]gin.H, 0, len(detail.HistoricalScans))
	for _, hs := range detail.HistoricalScans {
		scans = append(scans, gin.H{
			"automatic": hs.Automatic, "provider": hs.Provider, "provider_label": adminRecordLabel(hs.Provider),
			"state": hs.State, "state_label": adminPendingLabel(hs.State, "待补查"),
			"cursor": hs.Cursor.Format(timeLayoutFull), "operator": hs.Operator, "reason": hs.Reason, "last_error": hs.LastError,
		})
	}
	reviews := make([]gin.H, 0, len(detail.CancellationReviews))
	for _, rv := range detail.CancellationReviews {
		reviews = append(reviews, gin.H{
			"id": rv.ID, "provider": rv.Provider, "provider_label": adminRecordLabel(rv.Provider),
			"event_id": rv.EventID, "state": rv.State, "refund_reference": rv.RefundReference, "operator": rv.Operator,
			"amount": rv.Amount(), "currency": rv.Currency, "receiver": rv.Receiver,
			"evidence_state": rv.EvidenceState, "evidence_state_label": adminPendingLabel(rv.EvidenceState, "待确认"), "current": rv.Current,
		})
	}
	reviewAudits := make([]gin.H, 0, len(detail.CancellationReviewAudits))
	for _, ra := range detail.CancellationReviewAudits {
		reviewAudits = append(reviewAudits, gin.H{
			"operator": ra.Operator, "refund_reference": ra.RefundReference, "reason": ra.Reason, "created_at": ra.CreatedAt.Format(timeLayoutFull),
		})
	}
	providers := make([]gin.H, 0, len(provider.All()))
	for _, spec := range provider.All() {
		providers = append(providers, gin.H{"key": spec.Key, "name": spec.Name})
	}

	h.renderApp(c, http.StatusOK, "admin_order", "订单详情 · LitePay", gin.H{
		"base":                             h.adminBase(c, "orders", "订单详情"),
		"order":                            toOrderDTO(*detail.Order),
		"transactions":                     txs,
		"callbacks":                        cbs,
		"logs":                             logs,
		"recoveries":                       recoveries,
		"confirmations":                    confirmations,
		"payment_attempts":                 attempts,
		"payment_recoveries":               payRecoveries,
		"historical_scans":                 scans,
		"cancellation_reviews":             reviews,
		"cancellation_review_audits":       reviewAudits,
		"refund_review_generation_current": detail.CancellationSummary.Current(),
		"uncovered_cancellation_receipts":  detail.CancellationSummary.Uncovered,
		"providers":                        providers,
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
		h.logger().Info("管理员关闭订单", "trade_ref", tradeLogRef(no), "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	})
}

func (h *Handlers) AdminRetryNotify(c *gin.Context) {
	no := c.Param("trade_no")
	err := h.st.RetryCallback(c.Request.Context(), no, c.GetString("admin_user"), c.PostForm("reason"), h.C().Notify.MaxAttempts)
	h.finishOrderAction(c, no, "已安排重发商户通知，商户订单号保持不变", err, func() {
		h.logger().Warn("管理员重新通知商城", "trade_ref", tradeLogRef(no), "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	})
}

func (h *Handlers) AdminReconcilePayment(c *gin.Context) {
	no := c.Param("trade_no")
	prov := strings.ToLower(strings.TrimSpace(c.PostForm("provider")))
	eventID := strings.TrimSpace(c.PostForm("event_id"))
	if prov == "" || eventID == "" {
		h.finishOrderAction(c, no, "", errors.New("请选择到账流水所属的收款平台，并填写资金事件编号"), nil)
		return
	}
	err := h.st.ReconcilePayment(c.Request.Context(), no, prov, eventID, c.GetString("admin_user"), c.PostForm("reason"))
	h.finishOrderAction(c, no, "补单已核销，商户通知待发送", err, func() {
		h.logger().Warn("管理员按已验证到账证据补单", "trade_ref", tradeLogRef(no), "provider", prov, "event_id", eventID, "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	})
}

func (h *Handlers) AdminHistoricalScan(c *gin.Context) {
	no := c.Param("trade_no")
	err := h.st.RequestHistoricalScan(c.Request.Context(), no, c.GetString("admin_user"), c.PostForm("reason"))
	h.finishOrderAction(c, no, "已提交补查申请，请在补查完成后核对到账流水；已取消订单的流水仅供核对退款", err, func() {
		h.logger().Info("管理员提交历史到账补扫", "trade_ref", tradeLogRef(no), "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	})
}

func (h *Handlers) AdminRecordRefund(c *gin.Context) {
	no := c.Param("trade_no")
	prov := strings.ToLower(strings.TrimSpace(c.PostForm("provider")))
	eventID := strings.TrimSpace(c.PostForm("event_id"))
	if prov == "" || eventID == "" {
		h.finishOrderAction(c, no, "", errors.New("缺少收款平台或资金事件编号，请刷新订单详情后重试"), nil)
		return
	}
	err := h.st.RecordCancellationRefund(c.Request.Context(), no, prov, eventID, c.GetString("admin_user"), c.PostForm("reference"), c.PostForm("reason"))
	h.finishOrderAction(c, no, "退款凭证已登记，请核对原付款账户的实际到账情况", err, func() {
		h.logger().Warn("管理员登记取消到账的外部退款凭证", "trade_ref", tradeLogRef(no), "provider", prov, "event_id", eventID, "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	})
}
