package server

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"litepay/internal/amount"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/provider"
	"litepay/internal/store"
)

// CashierData is the JSON view model for the buyer cashier and result pages.
type CashierData struct {
	Nonce              string           `json:"-"`
	ReviewAmounts      []string         `json:"review_amounts,omitempty"`
	CancellationReview bool             `json:"cancellation_review"`
	RefundRecorded     bool             `json:"refund_recorded"`
	RefundRecheck      bool             `json:"refund_recheck"`
	NotifyStatus       string           `json:"notify_status,omitempty"`
	SettlementPending  bool             `json:"settlement_pending"`
	MerchantReview     bool             `json:"merchant_review"`
	Title              string           `json:"title,omitempty"`
	Provider           string           `json:"provider"`
	ProviderName       string           `json:"provider_name"`
	ProviderLogo       string           `json:"provider_logo"`
	TradeNo            string           `json:"trade_no"`
	OutTradeNo         string           `json:"out_trade_no"`
	Name               string           `json:"name"`
	Amount             string           `json:"amount"`
	Currency           string           `json:"currency"`
	OriginMoney        string           `json:"origin_money"`
	UID                string           `json:"uid"`
	HasPayee           bool             `json:"has_payee"`
	Note               string           `json:"note"`
	RemainSeconds      int              `json:"remain_seconds"`
	TotalSeconds       int              `json:"total_seconds"`
	ReturnURL          string           `json:"return_url"`
	Status             string           `json:"status"`
	CreatedAt          string           `json:"created_at"`
	ExpiredAt          string           `json:"expired_at"`
	Providers          []providerOption `json:"providers,omitempty"`
	CurrencyOptions    []currencyOption `json:"currency_options,omitempty"`
	CanReselect        bool             `json:"can_reselect"`
	NeedsProvider      bool             `json:"needs_provider"`
	NeedsCurrency      bool             `json:"needs_currency"`
}

type providerOption struct {
	Key            string           `json:"key"`
	Name           string           `json:"name"`
	Currencies     []currencyOption `json:"currencies"`
	Logo           string           `json:"logo"`
	Enabled        bool             `json:"enabled"`
	Selected       bool             `json:"selected"`
	RegisterURL    string           `json:"register_url,omitempty"`
	SuccessLabel   string           `json:"success_label,omitempty"`
	HasSuccessRate bool             `json:"has_success_rate"`
}

type currencyOption struct {
	Currency string `json:"currency"`
	Icon     string `json:"icon"`
	Enabled  bool   `json:"enabled"`
	Selected bool   `json:"selected"`
}

func (h *Handlers) CashierPage(c *gin.Context) {
	o, err := h.st.GetByTradeNo(c.Request.Context(), c.Param("trade_no"))
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			h.renderError(c, http.StatusServiceUnavailable, "暂时无法获取订单状态", "请稍后刷新页面；如已转账，请勿重复付款。")
			return
		}
		h.renderError(c, http.StatusNotFound, "找不到这笔订单", "请从商城订单页重新打开付款链接；如仍无法打开，请联系商户。")
		return
	}
	if o.Status == model.Paid || o.Status == model.Expired || o.Status == model.Canceled || !time.Now().Before(o.ExpiresAt) {
		h.renderResult(c, o)
		return
	}
	if h.paymentOperationsBlocked(c) {
		h.renderError(c, http.StatusServiceUnavailable, "收款已暂停", "订单状态尚未核实，请勿转账。可稍后刷新页面；如已付款，请凭转账凭证联系商户核对。")
		return
	}
	h.renderCashier(c, o)
}

func (h *Handlers) renderCashier(c *gin.Context, o *model.Order) {
	cfg := h.C()
	remain := max(0, int(time.Until(o.ExpiresAt).Seconds()))
	total := int(o.ExpiresAt.Sub(o.CreatedAt).Seconds())
	if total <= 0 {
		total = cfg.Order.ExpireMinutes * 60
	}

	prov := strings.ToLower(o.Provider)
	var providerName, providerLogo string
	uid := o.Receiver
	note := cfg.Checkout.Note

	reselectable := cfg.BEpusdt.Reselect && o.Reselect && o.SelectionChanges < store.MaxSelectionChanges &&
		(o.Status == model.Pending || o.Status == model.Ready)
	reselectRequested := reselectable && c.Query("reselect") == "1"
	selectedProvider := strings.ToLower(strings.TrimSpace(c.Query("provider")))
	if !provider.IsValid(selectedProvider) {
		selectedProvider = ""
	}

	needsProvider := o.Provider == "" || reselectRequested
	needsCurrency := !needsProvider && o.Currency == ""
	if selectedProvider != "" && (o.Provider == "" || reselectRequested) {
		needsProvider = false
		needsCurrency = true
		prov = selectedProvider
	}
	if !needsProvider && !needsCurrency && !amount.MallCompatible(o.PayUnits) {
		h.renderError(c, http.StatusConflict, "应付金额超出自动核对范围", "请勿付款。请联系商户核对订单后重新下单。")
		return
	}

	var options []providerOption
	var accepting bool
	switch {
	case needsProvider:
		options = providerOptions(cfg, o)
		var stats map[string]store.ProviderStat
		if h.st != nil {
			var err error
			stats, err = h.st.ProviderSuccessStats(c.Request.Context())
			if err != nil {
				h.logger().Warn("查询收款平台成功率失败", "err", err)
				stats = nil
			}
		}
		for i := range options {
			option := &options[i]
			option.Enabled = option.Enabled && h.providerAccepting(c, cfg, option.Key)
			accepting = accepting || option.Enabled
			stat := stats[option.Key]
			totalOrders := stat.Paid + stat.Failed
			if totalOrders > 0 {
				pct := math.Round(float64(stat.Paid) * 100 / float64(totalOrders))
				option.SuccessLabel = fmt.Sprintf("成功率 %.0f%%（%d 笔）", pct, totalOrders)
				option.HasSuccessRate = true
			} else {
				option.SuccessLabel = "暂无统计"
			}
		}
	case needsCurrency:
		accepting = h.providerAccepting(c, cfg, prov)
	default:
		accepting = h.orderProviderAccepting(c, cfg, o)
	}

	if !accepting {
		if !needsProvider && !needsCurrency && reselectable && h.otherProviderAccepting(c, cfg, o) {
			h.renderApp(c, http.StatusServiceUnavailable, "buyer_error", "当前平台暂时无法收款 · LitePay", gin.H{
				"title":        "当前平台暂时无法收款",
				"detail":       "如果已经转账，请保留凭证并联系商户核对，不要更换平台重复付款。",
				"can_reselect": true,
				"trade_no":     o.TradeNo,
			})
			return
		}
		h.renderError(c, http.StatusServiceUnavailable, "暂时无法收款", "请停止转账。尚未付款可稍后刷新页面，或返回商城选用其他付款方式；如已转账，请保留凭证并联系商户核对。")
		return
	}

	currencyOptions := currencyOptionsFor(cfg, o, prov)
	if needsCurrency && len(currencyOptions) == 0 {
		h.renderError(c, http.StatusServiceUnavailable, "当前平台不支持订单指定的币种", "请返回重选其他付款平台；如无其他平台可选，请联系商户。")
		return
	}
	if needsProvider || needsCurrency {
		uid = ""
		note = ""
	}
	if !needsProvider {
		if spec, ok := provider.Lookup(prov); ok {
			providerName = spec.TransferLabel
			providerLogo = spec.Logo
		}
	}

	hasPayee := uid != ""
	canReselect := reselectable && prov != "" && !reselectRequested && cfg.ProviderEnabled(prov)
	stageTitle := "核对并转账"
	if needsProvider {
		stageTitle = "选择付款方式"
	} else if needsCurrency {
		stageTitle = "选择付款币种"
	}

	h.renderApp(c, http.StatusOK, "cashier", stageTitle+" · "+o.Original()+" USD", CashierData{
		Provider:        prov,
		ProviderName:    providerName,
		ProviderLogo:    providerLogo,
		TradeNo:         o.TradeNo,
		OutTradeNo:      o.OutTradeNo,
		Name:            o.Name,
		Amount:          o.PayAmount(),
		Currency:        o.Currency,
		OriginMoney:     o.Original(),
		UID:             uid,
		HasPayee:        hasPayee,
		Note:            note,
		RemainSeconds:   remain,
		TotalSeconds:    total,
		ReturnURL:       externalURL(o.ReturnURL),
		Status:          o.Status,
		CreatedAt:       o.CreatedAt.Format("2006-01-02 15:04:05 -07:00"),
		ExpiredAt:       o.ExpiresAt.Format("2006-01-02 15:04:05 -07:00"),
		Providers:       options,
		CurrencyOptions: currencyOptions,
		CanReselect:     canReselect,
		NeedsProvider:   needsProvider,
		NeedsCurrency:   needsCurrency,
	})
}

func providerOptions(cfg *config.Config, o *model.Order) []providerOption {
	ordered := cfg.OrderedProviders()
	out := make([]providerOption, 0, len(ordered))
	for _, key := range ordered {
		spec, ok := provider.Lookup(key)
		if !ok {
			continue
		}
		rc, _ := provider.ConfigOf(cfg, key)
		currencies := currencyOptionsFor(cfg, o, key)
		out = append(out, providerOption{
			Key:         spec.Key,
			Name:        spec.Name,
			Logo:        spec.Logo,
			Currencies:  currencies,
			Enabled:     rc.Enabled && len(currencies) > 0,
			Selected:    strings.EqualFold(o.Provider, spec.Key),
			RegisterURL: externalURL(rc.RegisterURL),
		})
	}
	return out
}

func currencyOptionsFor(cfg *config.Config, o *model.Order, key string) []currencyOption {
	var out []currencyOption
	for _, currency := range cfg.Checkout.Currencies {
		if cfg.ProviderCurrency(key, currency) && currencyAllowedByLimit(o.CurrencyLimit, currency) {
			out = append(out, currencyOption{
				Currency: currency,
				Icon:     currencyIcon(currency),
				Enabled:  cfg.ProviderEnabled(key),
				Selected: strings.EqualFold(o.Provider, key) && o.Currency == currency,
			})
		}
	}
	return out
}

func currencyIcon(currency string) string {
	switch strings.ToUpper(strings.TrimSpace(currency)) {
	case "USDT":
		return "/assets/brand/usdt.svg"
	case "USDC":
		return "/assets/brand/usdc.svg"
	default:
		return ""
	}
}

func currencyAllowedByLimit(limit string, currency string) bool {
	limit = strings.TrimSpace(limit)
	if limit == "" {
		return true
	}
	include := make(map[string]bool)
	exclude := make(map[string]bool)
	for _, raw := range strings.FieldsFunc(strings.ToUpper(limit), func(r rune) bool {
		return r == ',' || r == '，' || r == ' ' || r == '/' || r == '|' || r == ';'
	}) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if strings.HasPrefix(raw, "-") {
			exclude[strings.TrimPrefix(raw, "-")] = true
		} else {
			include[raw] = true
		}
	}
	if exclude[currency] {
		return false
	}
	return len(include) == 0 || include[currency]
}

func (h *Handlers) SelectPayment(c *gin.Context) {
	h.cfg.WithPaymentConfig(func() {
		if h.paymentOperationsBlocked(c) {
			c.JSON(http.StatusServiceUnavailable, gin.H{"code": 1, "msg": "订单状态尚未核实，请暂停付款并稍后刷新页面"})
			return
		}
		cfg := h.C()
		no := strings.TrimSpace(c.PostForm("trade_no"))
		prov := strings.ToLower(strings.TrimSpace(c.PostForm("provider")))
		currency := strings.ToUpper(strings.TrimSpace(c.PostForm("currency")))
		o, err := h.st.GetByTradeNo(c.Request.Context(), no)
		if err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusServiceUnavailable, gin.H{"code": 1, "msg": "暂时无法获取订单状态，请稍后刷新"})
				return
			}
			c.JSON(http.StatusBadRequest, gin.H{"code": 1, "msg": "找不到这笔订单，请从商城订单页重新打开付款链接"})
			return
		}
		if !cfg.ProviderEnabled(prov) || !cfg.CurrencyEnabled(currency) || !cfg.ProviderCurrency(prov, currency) || !currencyAllowedByLimit(o.CurrencyLimit, currency) {
			c.JSON(http.StatusBadRequest, gin.H{"code": 1, "msg": "该平台或币种暂不可用，请刷新页面重选付款方式"})
			return
		}
		if o.Provider != "" && (!cfg.BEpusdt.Reselect || !o.Reselect) && !(o.Provider == prov && o.Currency == currency) {
			c.JSON(http.StatusBadRequest, gin.H{"code": 1, "msg": "这笔订单不允许更换付款方式，请返回收银台核对原转账信息"})
			return
		}
		if !h.providerAccepting(c, cfg, prov) {
			c.JSON(http.StatusServiceUnavailable, gin.H{"code": 1, "msg": "该平台暂时无法收款，请稍后重试或改选其他平台"})
			return
		}
		receiver := cfg.ProviderUID(prov)
		step, e := amount.Parse(cfg.Order.AmountStep)
		minimum, me := amount.Parse(cfg.Order.MinAmount)
		if e != nil || me != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"code": 1, "msg": "无法计算应付金额，请联系商户检查金额设置"})
			return
		}
		_, err = h.st.SelectIfAvailable(c.Request.Context(), no, prov, currency, receiver, cfg.Order.AmountPrecision, step, minimum, cfg.Order.MaxOffset, cfg.Order.SlotGraceSeconds, cfg.Server.CancelSyncRequired)
		if err != nil {
			if isInternalDBError(err) {
				c.JSON(http.StatusServiceUnavailable, gin.H{"code": 1, "msg": "未能保存本次付款方式，请刷新收银台查看当前状态"})
				return
			}
			status := http.StatusBadRequest
			if errors.Is(err, store.ErrCancelSyncPaused) {
				status = http.StatusServiceUnavailable
			}
			if errors.Is(err, store.ErrSelectionThrottled) {
				status = http.StatusTooManyRequests
				c.Header("Retry-After", "2")
			}
			c.JSON(status, gin.H{"code": 1, "msg": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"code": 0})
	})
}

func (h *Handlers) renderResult(c *gin.Context, o *model.Order) {
	ctx := c.Request.Context()
	cb, err := h.st.OrderCallbackState(ctx, o.ID)
	if err != nil {
		h.renderError(c, http.StatusServiceUnavailable, "暂时无法查询商户通知状态", "请稍后刷新页面；如已付款，请保留转账凭证并联系商户核对，勿重复转账。")
		return
	}
	ack := "PENDING"
	if cb.DeliveredAt != nil {
		ack = "SUCCESS"
	}
	review, reviewErr := h.st.CancellationReviewSummary(ctx, o.ID)
	if reviewErr != nil {
		h.renderError(c, http.StatusServiceUnavailable, "暂时无法查询转账核对记录", "请稍后刷新页面；如已付款，请保留转账凭证并联系商户核对，勿重复转账。")
		return
	}
	var reviewAmounts []string
	if review.Present() {
		receipts, err := h.st.ConfirmedCancellationReceipts(ctx, o.ID)
		if err != nil {
			h.renderError(c, http.StatusServiceUnavailable, "暂时无法查询转账核对记录", "请稍后刷新页面；如已付款，请保留转账凭证并联系商户核对，勿重复转账。")
			return
		}
		for _, receipt := range receipts {
			reviewAmounts = append(reviewAmounts, amount.String(receipt.Units)+" "+receipt.Currency)
		}
	}

	payAmount := o.PayAmount()
	if o.PayUnits <= 0 {
		payAmount = ""
	}
	h.renderApp(c, http.StatusOK, "result", "付款结果 · LitePay", CashierData{
		ReviewAmounts:      reviewAmounts,
		CancellationReview: review.Present(),
		RefundRecorded:     review.Current(),
		RefundRecheck:      review.Status() == "recheck_required",
		Title:              "付款结果",
		TradeNo:            o.TradeNo,
		OutTradeNo:         o.OutTradeNo,
		Name:               o.Name,
		Amount:             payAmount,
		Currency:           o.Currency,
		OriginMoney:        o.Original(),
		ReturnURL:          externalURL(o.ReturnURL),
		Status:             o.Status,
		SettlementPending:  o.PaymentPhase(time.Now()) == "settling",
		MerchantReview:     cb.State == "merchant_review",
		CreatedAt:          o.CreatedAt.Format("2006-01-02 15:04:05 -07:00"),
		NotifyStatus:       ack,
	})
}

type orderStatusPayload struct {
	Status                        string `json:"status"`
	CancellationReviewStatus      string `json:"cancellation_review_status"`
	RefundReviewGenerationCurrent bool   `json:"refund_review_generation_current"`
	Amount                        string `json:"amount"`
	Currency                      string `json:"currency"`
	Provider                      string `json:"provider"`
	RemainSeconds                 int    `json:"remain_seconds"`
	ReturnURL                     string `json:"return_url"`
	MerchantConfirmed             bool   `json:"merchant_confirmed"`
	PaymentPhase                  string `json:"payment_phase"`
	AcceptingPayment              bool   `json:"accepting_payment"`
	MerchantReviewRequired        bool   `json:"merchant_review_required"`
}

type orderStatusResponse struct {
	Code int                `json:"code"`
	Data orderStatusPayload `json:"data"`
}

func (h *Handlers) OrderStatus(c *gin.Context) {
	ctx := c.Request.Context()
	snap, err := h.st.OrderStatusSnapshot(ctx, c.Query("order_id"))
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusServiceUnavailable, gin.H{"code": 1, "msg": "暂时无法获取订单状态，请稍后刷新"})
			return
		}
		c.JSON(http.StatusNotFound, gin.H{"code": 1, "msg": "找不到这笔订单，请从商城订单页重新打开付款链接"})
		return
	}
	o, cb, review := &snap.Order, snap.Callback, snap.Review
	now := time.Now()
	phase := o.PaymentPhase(now)
	accepting := phase == "accepting_payment" && !h.paymentOperationsBlocked(c) && h.orderProviderAccepting(c, h.C(), o)
	if !accepting && phase == "accepting_payment" {
		phase = "settling"
	}
	payAmount := o.PayAmount()
	if o.PayUnits <= 0 || (o.Status == model.Ready && !amount.MallCompatible(o.PayUnits)) {
		payAmount = ""
	}
	c.JSON(http.StatusOK, orderStatusResponse{
		Code: 0,
		Data: orderStatusPayload{
			Status:                        o.Status,
			CancellationReviewStatus:      review.Status(),
			RefundReviewGenerationCurrent: review.Current(),
			Amount:                        payAmount,
			Currency:                      o.Currency,
			Provider:                      o.Provider,
			RemainSeconds:                 max(0, int(o.ExpiresAt.Sub(now).Seconds())),
			ReturnURL:                     externalURL(o.ReturnURL),
			MerchantConfirmed:             cb.DeliveredAt != nil,
			PaymentPhase:                  phase,
			AcceptingPayment:              accepting,
			MerchantReviewRequired:        cb.State == "merchant_review",
		},
	})
}
