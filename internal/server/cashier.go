package server

import (
	"errors"
	"math"
	"net/http"
	"strconv"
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
		} else {
			h.renderError(c, http.StatusNotFound, "找不到这笔订单", "请从商城订单页重新打开付款链接；如仍无法打开，请联系商户。")
		}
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

	prov, uid, note := strings.ToLower(o.Provider), o.Receiver, cfg.Checkout.Note
	var providerName, providerLogo string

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
		needsProvider, needsCurrency, prov = false, true, selectedProvider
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
			if stats, err = h.st.ProviderSuccessStats(c.Request.Context()); err != nil {
				h.logger().Warn("查询收款平台成功率失败", "err", err)
			}
		}
		for i := range options {
			opt := &options[i]
			opt.Enabled = opt.Enabled && h.providerAccepting(c, cfg, opt.Key)
			accepting = accepting || opt.Enabled
			if st := stats[opt.Key]; st.Paid+st.Failed > 0 {
				tot := st.Paid + st.Failed
				pct := int64(math.Round(float64(st.Paid) * 100 / float64(tot)))
				var sb [48]byte
				b := append(sb[:0], "成功率 "...)
				b = strconv.AppendInt(b, pct, 10)
				b = append(b, "%（"...)
				b = strconv.AppendInt(b, tot, 10)
				b = append(b, " 笔）"...)
				opt.SuccessLabel = string(b)
				opt.HasSuccessRate = true
			} else {
				opt.SuccessLabel = "暂无统计"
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
				"title": "当前平台暂时无法收款", "detail": "如果已经转账，请保留凭证并联系商户核对，不要更换平台重复付款。",
				"can_reselect": true, "trade_no": o.TradeNo,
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
		uid, note = "", ""
	}
	if !needsProvider {
		if spec, ok := provider.Lookup(prov); ok {
			providerName, providerLogo = spec.TransferLabel, spec.Logo
		}
	}

	stageTitle := "核对并转账"
	if needsProvider {
		stageTitle = "选择付款方式"
	} else if needsCurrency {
		stageTitle = "选择付款币种"
	}
	h.renderApp(c, http.StatusOK, "cashier", stageTitle+" · "+o.Original()+" USD", CashierData{
		Provider: prov, ProviderName: providerName, ProviderLogo: providerLogo,
		TradeNo: o.TradeNo, OutTradeNo: o.OutTradeNo, Name: o.Name, Amount: o.PayAmount(),
		Currency: o.Currency, OriginMoney: o.Original(), UID: uid, HasPayee: uid != "", Note: note,
		RemainSeconds: remain, TotalSeconds: total, ReturnURL: externalURL(o.ReturnURL), Status: o.Status,
		CreatedAt: o.CreatedAt.Format(timeLayoutFull), ExpiredAt: o.ExpiresAt.Format(timeLayoutFull),
		Providers: options, CurrencyOptions: currencyOptions,
		CanReselect: reselectable && prov != "" && !reselectRequested && cfg.ProviderEnabled(prov),
		NeedsProvider: needsProvider, NeedsCurrency: needsCurrency,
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
		enabled := cfg.ProviderEnabled(key)
		currencies := currencyOptionsFor(cfg, o, key)
		out = append(out, providerOption{
			Key: spec.Key, Name: spec.Name, Logo: spec.Logo, Currencies: currencies,
			Enabled: enabled && len(currencies) > 0, Selected: strings.EqualFold(o.Provider, spec.Key),
			RegisterURL: externalURL(cfg.ProviderRegisterURL(key)),
		})
	}
	return out
}

func currencyOptionsFor(cfg *config.Config, o *model.Order, key string) []currencyOption {
	enabled := cfg.ProviderEnabled(key)
	var out []currencyOption
	for _, cur := range cfg.Checkout.Currencies {
		if cfg.ProviderCurrency(key, cur) && currencyAllowedByLimit(o.CurrencyLimit, cur) {
			if out == nil {
				out = make([]currencyOption, 0, len(cfg.Checkout.Currencies))
			}
			out = append(out, currencyOption{
				Currency: cur, Icon: currencyIcon(cur),
				Enabled: enabled, Selected: strings.EqualFold(o.Provider, key) && o.Currency == cur,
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

func currencyAllowedByLimit(limit, currency string) bool {
	if limit = strings.TrimSpace(limit); limit == "" {
		return true
	}
	include, exclude := map[string]bool{}, map[string]bool{}
	for _, raw := range strings.FieldsFunc(strings.ToUpper(limit), func(r rune) bool {
		return strings.ContainsRune(",， /|;", r)
	}) {
		if rest, neg := strings.CutPrefix(strings.TrimSpace(raw), "-"); neg {
			exclude[rest] = true
		} else if rest != "" {
			include[rest] = true
		}
	}
	return !exclude[currency] && (len(include) == 0 || include[currency])
}

func jsonCodeErr(c *gin.Context, status int, msg string) {
	c.JSON(status, gin.H{"code": 1, "msg": msg})
}

func (h *Handlers) SelectPayment(c *gin.Context) {
	h.cfg.WithPaymentConfig(func() {
		if h.paymentOperationsBlocked(c) {
			jsonCodeErr(c, http.StatusServiceUnavailable, "订单状态尚未核实，请暂停付款并稍后刷新页面")
			return
		}
		cfg := h.C()
		no := strings.TrimSpace(c.PostForm("trade_no"))
		prov := strings.ToLower(strings.TrimSpace(c.PostForm("provider")))
		currency := strings.ToUpper(strings.TrimSpace(c.PostForm("currency")))
		o, err := h.st.GetByTradeNo(c.Request.Context(), no)
		if err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				jsonCodeErr(c, http.StatusServiceUnavailable, "暂时无法获取订单状态，请稍后刷新")
			} else {
				jsonCodeErr(c, http.StatusBadRequest, "找不到这笔订单，请从商城订单页重新打开付款链接")
			}
			return
		}
		if !cfg.ProviderEnabled(prov) || !cfg.CurrencyEnabled(currency) || !cfg.ProviderCurrency(prov, currency) || !currencyAllowedByLimit(o.CurrencyLimit, currency) {
			jsonCodeErr(c, http.StatusBadRequest, "该平台或币种暂不可用，请刷新页面重选付款方式")
			return
		}
		if o.Provider != "" && (!cfg.BEpusdt.Reselect || !o.Reselect) && !(o.Provider == prov && o.Currency == currency) {
			jsonCodeErr(c, http.StatusBadRequest, "这笔订单不允许更换付款方式，请返回收银台核对原转账信息")
			return
		}
		if !h.providerAccepting(c, cfg, prov) {
			jsonCodeErr(c, http.StatusServiceUnavailable, "该平台暂时无法收款，请稍后重试或改选其他平台")
			return
		}
		step, e := amount.Parse(cfg.Order.AmountStep)
		minimum, me := amount.Parse(cfg.Order.MinAmount)
		if e != nil || me != nil {
			jsonCodeErr(c, http.StatusInternalServerError, "无法计算应付金额，请联系商户检查金额设置")
			return
		}
		if _, err = h.st.SelectIfAvailable(c.Request.Context(), no, prov, currency, cfg.ProviderUID(prov), cfg.Order.AmountPrecision, step, minimum, cfg.Order.MaxOffset, cfg.Order.SlotGraceSeconds, cfg.Server.CancelSyncRequired); err != nil {
			if isInternalDBError(err) {
				jsonCodeErr(c, http.StatusServiceUnavailable, "未能保存本次付款方式，请刷新收银台查看当前状态")
				return
			}
			status := http.StatusBadRequest
			if errors.Is(err, store.ErrCancelSyncPaused) {
				status = http.StatusServiceUnavailable
			} else if errors.Is(err, store.ErrSelectionThrottled) {
				status = http.StatusTooManyRequests
				c.Header("Retry-After", "2")
			}
			jsonCodeErr(c, status, err.Error())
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
	review, err := h.st.CancellationReviewSummary(ctx, o.ID)
	if err != nil {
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
		for _, r := range receipts {
			reviewAmounts = append(reviewAmounts, amount.String(r.Units)+" "+r.Currency)
		}
	}
	payAmount := o.PayAmount()
	if o.PayUnits <= 0 {
		payAmount = ""
	}
	h.renderApp(c, http.StatusOK, "result", "付款结果 · LitePay", CashierData{
		ReviewAmounts: reviewAmounts, CancellationReview: review.Present(),
		RefundRecorded: review.Current(), RefundRecheck: review.Status() == "recheck_required",
		Title: "付款结果", TradeNo: o.TradeNo, OutTradeNo: o.OutTradeNo, Name: o.Name,
		Amount: payAmount, Currency: o.Currency, OriginMoney: o.Original(), ReturnURL: externalURL(o.ReturnURL),
		Status: o.Status, SettlementPending: o.PaymentPhase(time.Now()) == "settling",
		MerchantReview: cb.State == "merchant_review", CreatedAt: o.CreatedAt.Format(timeLayoutFull), NotifyStatus: ack,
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
	snap, err := h.st.OrderStatusSnapshot(c.Request.Context(), c.Query("order_id"))
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			jsonCodeErr(c, http.StatusServiceUnavailable, "暂时无法获取订单状态，请稍后刷新")
		} else {
			jsonCodeErr(c, http.StatusNotFound, "找不到这笔订单，请从商城订单页重新打开付款链接")
		}
		return
	}
	o, cb, review, now := &snap.Order, snap.Callback, snap.Review, time.Now()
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
			Status: o.Status, CancellationReviewStatus: review.Status(),
			RefundReviewGenerationCurrent: review.Current(), Amount: payAmount,
			Currency: o.Currency, Provider: o.Provider, RemainSeconds: max(0, int(o.ExpiresAt.Sub(now).Seconds())),
			ReturnURL: externalURL(o.ReturnURL), MerchantConfirmed: cb.DeliveredAt != nil,
			PaymentPhase: phase, AcceptingPayment: accepting, MerchantReviewRequired: cb.State == "merchant_review",
		},
	})
}
