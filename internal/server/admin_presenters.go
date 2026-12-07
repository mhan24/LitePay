package server

import (
	"errors"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/store"
)

// AdminBase holds common navigation, operator, CSRF, and flash state for admin pages.
type AdminBase struct {
	Active       string `json:"active"`
	User         string `json:"user"`
	CSRF         string `json:"csrf"`
	Flash        string `json:"flash,omitempty"`
	FlashOK      bool   `json:"flash_ok"`
	FlashWarn    bool   `json:"flash_warn"`
	ProxyWarning bool   `json:"proxy_warning"`
	ProxyNotice  string `json:"proxy_notice,omitempty"`
	Title        string `json:"title"`
}

// OrderItemDTO is the JSON projection of model.Order for React views.
type OrderItemDTO struct {
	ID         uint   `json:"id"`
	TradeNo    string `json:"trade_no"`
	OutTradeNo string `json:"out_trade_no"`
	Name       string `json:"name"`
	Original   string `json:"original"`
	PayAmount  string `json:"pay_amount"`
	HasPay     bool   `json:"has_pay"`
	Provider   string `json:"provider"`
	ProviderLb string `json:"provider_label"`
	Currency   string `json:"currency"`
	Receiver   string `json:"receiver"`
	Status     string `json:"status"`
	CreatedAt  string `json:"created_at"`
	CreatedDay string `json:"created_short"`
	SelectedAt string `json:"selected_at,omitempty"`
	ExpiresAt  string `json:"expires_at"`
	PaidAt     string `json:"paid_at,omitempty"`
}

const (
	timeLayoutFull  = "2006-01-02 15:04:05 -07:00"
	timeLayoutShort = "01-02 15:04:05"
)

func mapSlice[T, U any](in []T, fn func(T) U) []U {
	out := make([]U, len(in))
	for i, v := range in {
		out[i] = fn(v)
	}
	return out
}

func formatTimeShort(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(timeLayoutShort)
}

func formatTimePtr(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.Format(timeLayoutFull)
}

func adminPendingLabel(code, pending string) string {
	if code == "pending" {
		return pending
	}
	return adminRecordLabel(code)
}

func toOrderDTO(o model.Order) OrderItemDTO {
	return OrderItemDTO{
		ID: o.ID, TradeNo: o.TradeNo, OutTradeNo: o.OutTradeNo, Name: o.Name,
		Original: o.Original(), PayAmount: o.PayAmount(), HasPay: o.PayUnits > 0,
		Provider: o.Provider, ProviderLb: adminRecordLabel(o.Provider), Currency: o.Currency,
		Receiver: o.Receiver, Status: o.Status, CreatedAt: o.CreatedAt.Format(timeLayoutFull),
		CreatedDay: o.CreatedAt.Format(timeLayoutShort), SelectedAt: formatTimePtr(o.SelectedAt),
		ExpiresAt: o.ExpiresAt.Format(timeLayoutFull), PaidAt: formatTimePtr(o.PaidAt),
	}
}

func toOrderDTOs(rows []model.Order) []OrderItemDTO { return mapSlice(rows, toOrderDTO) }

type TransactionDTO struct {
	Provider    string `json:"provider"`
	ProviderLb  string `json:"provider_label"`
	EventID     string `json:"event_id"`
	Reference   string `json:"reference"`
	Receiver    string `json:"receiver"`
	Currency    string `json:"currency"`
	Amount      string `json:"amount"`
	AmountUncer bool   `json:"amount_uncertain"`
	State       string `json:"state"`
	StateLabel  string `json:"state_label"`
	Reason      string `json:"reason"`
	ReasonLabel string `json:"reason_label"`
	RawAmount   string `json:"raw_amount,omitempty"`
	Assets      string `json:"assets,omitempty"`
	Claimed     bool   `json:"claimed"`
	OccurredAt  string `json:"occurred_at"`
}

func toTransactionDTO(t model.Transaction) TransactionDTO {
	return TransactionDTO{
		Provider:    t.Provider,
		ProviderLb:  adminRecordLabel(t.Provider),
		EventID:     t.EventID,
		Reference:   t.Reference,
		Receiver:    t.Receiver,
		Currency:    t.Currency,
		Amount:      t.Amount(),
		AmountUncer: t.Units == 0 && (t.RawAmount != "" || t.Assets != ""),
		State:       t.State,
		StateLabel:  adminPendingLabel(t.State, "待确认"),
		Reason:      t.Reason,
		ReasonLabel: adminRecordLabel(t.Reason),
		RawAmount:   t.RawAmount,
		Assets:      t.Assets,
		Claimed:     t.OrderID != nil,
		OccurredAt:  t.OccurredAt.Format(timeLayoutFull),
	}
}

type CallbackDTO struct {
	State          string `json:"state"`
	StateLabel     string `json:"state_label"`
	LastError      string `json:"last_error,omitempty"`
	LastErrorLabel string `json:"last_error_label,omitempty"`
	TradeNo        string `json:"trade_no,omitempty"`
	OutTradeNo     string `json:"out_trade_no,omitempty"`
	Attempts       int    `json:"attempts"`
	NextAt         string `json:"next_at,omitempty"`
	Delivered      bool   `json:"delivered"`
	DeliveredAt    string `json:"delivered_at,omitempty"`
}

func toCallbackDTO(cb store.CallbackView) CallbackDTO {
	stLabel := "待商城确认"
	if cb.State != "" {
		stLabel = adminRecordLabel(cb.State)
	}
	dto := CallbackDTO{
		State:          cb.State,
		StateLabel:     stLabel,
		LastError:      cb.LastError,
		LastErrorLabel: adminRecordLabel(cb.LastError),
		TradeNo:        cb.TradeNo,
		OutTradeNo:     cb.OutTradeNo,
		Attempts:       cb.Attempts,
	}
	if !cb.NextAt.IsZero() {
		dto.NextAt = cb.NextAt.Format("01-02 15:04:05")
	}
	if cb.DeliveredAt != nil && !cb.DeliveredAt.IsZero() {
		dto.Delivered = true
		dto.DeliveredAt = cb.DeliveredAt.Format("2006-01-02 15:04:05 -07:00")
	}
	return dto
}

func (h *Handlers) adminBase(c *gin.Context, active, title string) AdminBase {
	flash := c.Query("msg")
	cfg := h.C()
	proxyWarn := cfg.Server.Production && len(cfg.Server.TrustedProxies) == 0
	proxyNotice := ""
	if proxyWarn {
		proxyNotice = "经同一代理登录的客户端将共用 IP 登录限额。如需按客户端限流，请在 config.yaml 中配置 server.trusted_proxies。"
	}
	return AdminBase{
		Active:       active,
		Title:        title,
		User:         c.GetString("admin_user"),
		CSRF:         c.GetString("admin_csrf"),
		Flash:        flash,
		FlashOK:      c.Query("t") != "err",
		FlashWarn:    c.Query("t") == "warn",
		ProxyWarning: proxyWarn,
		ProxyNotice:  proxyNotice,
	}
}

func (h *Handlers) renderAdminError(c *gin.Context, err error) {
	status := http.StatusInternalServerError
	message := "请刷新页面后重试；若仍无法读取，请检查网关运行日志。"
	if errors.Is(err, gorm.ErrRecordNotFound) {
		status = http.StatusNotFound
		message = "缺少关联记录，请结合网关日志核对订单与原始流水。"
	} else if isInternalDBError(err) {
		status = http.StatusServiceUnavailable
	}
	h.logger().Error("后台数据读取失败", "route", c.FullPath(), "err", err)
	h.renderApp(c, status, "admin_error", "后台数据读取失败 · LitePay", gin.H{
		"base":  h.adminBase(c, "orders", "后台数据读取失败"),
		"error": message,
	})
}

func (h *Handlers) adminOrderActionError(c *gin.Context, err error) string {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "未找到订单或关联记录，请刷新订单详情并核对原始记录"
	}
	if isInternalDBError(err) {
		h.logger().Error("后台订单操作失败", "route", c.FullPath(), "err", err)
		return "订单数据更新失败，请刷新订单详情确认当前状态后再试"
	}
	return err.Error()
}

func (h *Handlers) pendingNotifyCount(c *gin.Context) int64 {
	n, err := h.st.PendingCallbackCount(c.Request.Context())
	if err != nil {
		h.logger().Warn("查询待确认通知数量失败", "err", err)
		return -1
	}
	return n
}

var adminRecordLabels = map[string]string{
	"binance":                      "Binance",
	"okx":                          "OKX",
	"bybit":                        "Bybit",
	"bitget":                       "Bitget",
	"ton":                          "TON",
	"confirmed":                    "到账已确认",
	"ambiguous":                    "流水归属或明细不明确",
	"rejected":                     "流水不符合核销条件",
	"manual_review":                "待人工复核",
	"resolved":                     "已处理",
	"completed":                    "已完成",
	"blocked":                      "已暂停",
	"superseded":                   "已改由其他任务复核",
	"in_flight":                    "发送中",
	"queued":                       "待发送",
	"merchant_review":              "待核对商城订单",
	"exhausted":                    "已达重试上限",
	"invalid_amount":               "流水金额无效",
	"multiple_assets":              "同一流水含多种资产",
	"conflicting_currency":         "流水总额与明细币种不一致",
	"conflicting_amount":           "流水总额与明细金额不一致",
	"not_incoming_payment":         "不属于可核销的收款流水",
	"not_internal_deposit":         "不属于站内转账入账",
	"internal_transfer_unverified": "站内转账身份待核实",
	"deposit_failed":               "入账失败",
	"deposit_not_completed":        "尚未完成入账",
	"compliance_pending":           "待平台核查合规信息",
	"duplicate_reference":          "多笔流水的查询参考号相同",
	"conflicting_evidence":         "同一流水的到账记录不一致",
	"invalid_payment":              "不符合核销条件",
	"additional_payment":           "额外到账",
	"order_closed":                 "订单已关闭",
	"multiple_orders":              "同一流水匹配到多笔订单",
	"no_match":                     "未匹配到付款指令",
	"unverified_attempt":           "付款指令依据不足，需核对原始流水",
	"late_payment_review_required": "已过结算期，需人工核对到账",
	"confirmation_review_required": "需人工复核到账记录",
	"other_order":                  "流水匹配到其他订单",
	"callback_request_failed":      "回调请求失败，请检查回调地址和商城服务",
	"callback_policy_rejected":     "回调地址未通过校验，请核对地址及允许的域名",
	"merchant_not_acknowledged":    "未收到有效确认，请核对商城返回的 HTTP 状态码和正文",
}

func adminRecordLabel(code string) string {
	if label, ok := adminRecordLabels[code]; ok {
		return label
	}
	return code
}

func maskSecret(s string) string {
	if s == "" {
		return "（未配置）"
	}
	if len(s) <= 8 {
		return "********"
	}
	return s[:4] + "********" + s[len(s)-4:]
}

func (h *Handlers) adminURL(route string) string {
	return h.C().AdminPath() + strings.TrimPrefix(route, "/admin")
}

func safeAdminNext(raw, root string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.IsAbs() || u.Host != "" || u.Opaque != "" || strings.ContainsAny(raw, "\\\r\n") || strings.ContainsAny(u.Path, "\\\r\n") || path.Clean(u.Path) != u.Path {
		return false
	}
	return u.Path == root || strings.HasPrefix(u.Path, root+"/")
}

func isHTTPS(c *gin.Context, cfg *config.Config) bool {
	if cfg != nil && strings.HasPrefix(strings.ToLower(cfg.Server.BaseURL), "https://") {
		return true
	}
	return c != nil && c.Request != nil && c.Request.TLS != nil
}

func boundedLogText(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "...(truncated)"
}

func joinInts(v []int) string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}
