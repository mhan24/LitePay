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
	Value  string
	Label  string
	Active bool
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
	renderHTML(c, http.StatusOK, "admin_orders.html", gin.H{
		"Base":          h.adminBase(c, "orders", "订单列表"),
		"Orders":        result.Orders,
		"Page":          page,
		"Prev":          page - 1,
		"Next":          next,
		"Query":         query,
		"Status":        status,
		"StatusFilters": orderStatusFilters(status),
	})
}

func (h *Handlers) AdminOrderDetail(c *gin.Context) {
	detail, err := h.st.OrderDetail(c.Request.Context(), c.Param("trade_no"))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		renderHTML(c, http.StatusNotFound, "admin_error.html", gin.H{
			"Base":  h.adminBase(c, "orders", "未找到订单"),
			"Error": "请用完整的商户订单号或网关订单号重新查找。",
		})
		return
	}
	if err != nil {
		h.renderAdminError(c, err)
		return
	}
	renderHTML(c, http.StatusOK, "admin_order.html", gin.H{
		"Base":                          h.adminBase(c, "orders", "订单详情"),
		"Order":                         detail.Order,
		"Transactions":                  detail.Transactions,
		"Callbacks":                     detail.Callbacks,
		"Logs":                          detail.Logs,
		"Recoveries":                    detail.Recoveries,
		"Confirmations":                 detail.Confirmations,
		"PaymentAttempts":               detail.PaymentAttempts,
		"PaymentRecoveries":             detail.PaymentRecoveries,
		"HistoricalScans":               detail.HistoricalScans,
		"CancellationReviews":           detail.CancellationReviews,
		"CancellationReviewAudits":      detail.CancellationReviewAudits,
		"RefundReviewGenerationCurrent": detail.CancellationSummary.Current(),
		"UncoveredCancellationReceipts": detail.CancellationSummary.Uncovered,
		"Providers":                     provider.All(),
	})
}

func (h *Handlers) AdminCloseOrder(c *gin.Context) {
	no := c.Param("trade_no")
	target := h.adminURL("/admin/orders/") + url.PathEscape(no) + "?msg="
	if err := h.st.Cancel(c.Request.Context(), no); err != nil {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape(h.adminOrderActionError(c, err))+"&t=err")
		return
	}
	h.logger().Info("管理员关闭订单", "trade_ref", tradeLogRef(no), "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	c.Redirect(http.StatusSeeOther, target+url.QueryEscape("订单已关闭，后续到账不会自动核销"))
}

func (h *Handlers) AdminRetryNotify(c *gin.Context) {
	no := c.Param("trade_no")
	target := h.adminURL("/admin/orders/") + url.PathEscape(no) + "?msg="
	if err := h.st.RetryCallback(c.Request.Context(), no, c.GetString("admin_user"), c.PostForm("reason"), h.C().Notify.MaxAttempts); err != nil {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape(h.adminOrderActionError(c, err))+"&t=err")
		return
	}
	h.logger().Warn("管理员重新通知商城", "trade_ref", tradeLogRef(no), "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	c.Redirect(http.StatusSeeOther, target+url.QueryEscape("已安排重发商户通知，商户订单号保持不变"))
}

func (h *Handlers) AdminReconcilePayment(c *gin.Context) {
	no := c.Param("trade_no")
	target := h.adminURL("/admin/orders/") + url.PathEscape(no) + "?msg="
	prov := strings.ToLower(strings.TrimSpace(c.PostForm("provider")))
	eventID := strings.TrimSpace(c.PostForm("event_id"))
	if prov == "" || eventID == "" {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape("请选择到账流水所属的收款平台，并填写资金事件编号")+"&t=err")
		return
	}
	err := h.st.ReconcilePayment(c.Request.Context(), no, prov, eventID, c.GetString("admin_user"), c.PostForm("reason"))
	if err != nil {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape(h.adminOrderActionError(c, err))+"&t=err")
		return
	}
	h.logger().Warn("管理员按已验证到账证据补单", "trade_ref", tradeLogRef(no), "provider", prov, "event_id", eventID, "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	c.Redirect(http.StatusSeeOther, target+url.QueryEscape("补单已核销，商户通知待发送"))
}

func (h *Handlers) AdminHistoricalScan(c *gin.Context) {
	no := c.Param("trade_no")
	target := h.adminURL("/admin/orders/") + url.PathEscape(no) + "?msg="
	if err := h.st.RequestHistoricalScan(c.Request.Context(), no, c.GetString("admin_user"), c.PostForm("reason")); err != nil {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape(h.adminOrderActionError(c, err))+"&t=err")
		return
	}
	h.logger().Info("管理员提交历史到账补扫", "trade_ref", tradeLogRef(no), "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	c.Redirect(http.StatusSeeOther, target+url.QueryEscape("已提交补查申请，请在补查完成后核对到账流水；已取消订单的流水仅供核对退款"))
}

func (h *Handlers) AdminRecordRefund(c *gin.Context) {
	no := c.Param("trade_no")
	target := h.adminURL("/admin/orders/") + url.PathEscape(no) + "?msg="
	prov := strings.ToLower(strings.TrimSpace(c.PostForm("provider")))
	eventID := strings.TrimSpace(c.PostForm("event_id"))
	if prov == "" || eventID == "" {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape("缺少收款平台或资金事件编号，请刷新订单详情后重试")+"&t=err")
		return
	}
	err := h.st.RecordCancellationRefund(c.Request.Context(), no, prov, eventID, c.GetString("admin_user"), c.PostForm("reference"), c.PostForm("reason"))
	if err != nil {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape(h.adminOrderActionError(c, err))+"&t=err")
		return
	}
	h.logger().Warn("管理员登记取消到账的外部退款凭证", "trade_ref", tradeLogRef(no), "provider", prov, "event_id", eventID, "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	c.Redirect(http.StatusSeeOther, target+url.QueryEscape("退款凭证已登记，请核对原付款账户的实际到账情况"))
}
