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
	SelectionChanges   int              `json:"selection_changes"`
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
	retained       bool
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
			h.renderRetryableError(c, http.StatusServiceUnavailable, "暂时无法获取订单状态", "请稍后刷新页面。如已转账，请勿重复付款。")
		} else {
			h.renderError(c, http.StatusNotFound, "找不到这笔订单", "请从商城订单页重新打开付款链接，若仍无法打开请联系商户。")
		}
		return
	}
	if o.Status == model.Paid || o.Status == model.Expired || o.Status == model.Canceled || !time.Now().Before(o.ExpiresAt) {
		h.renderResult(c, o.TradeNo)
		return
	}
	if h.paymentOperationsBlocked(c) {
		h.renderRetryableError(c, http.StatusServiceUnavailable, "收款已暂停", "订单状态尚未核实，请勿转账。请稍后刷新页面。如已付款，请凭转账凭证联系商户核对。")
		return
	}
	h.renderCashier(c, o)
}

func (h *Handlers) renderCashier(c *gin.Context, o *model.Order) {
	cfg := h.C()
	total := int(o.ExpiresAt.Sub(o.CreatedAt).Seconds())
	if total <= 0 {
		total = cfg.Order.ExpireMinutes * 60
	}

	prov, uid, note := strings.ToLower(o.Provider), o.Receiver, cfg.Checkout.Note
	var providerName, providerLogo string

	reselectable := cfg.BEpusdt.Reselect && o.Reselect && o.SelectionChanges < store.MaxSelectionChanges &&
		(o.Status == model.Pending || o.Status == model.Ready)
	reselectRequested := reselectable && queryParam(c, "reselect") == "1"
	selectedProvider := strings.ToLower(strings.TrimSpace(queryParam(c, "provider")))
	if !provider.IsValid(selectedProvider) {
		selectedProvider = ""
	}
	needsProvider := o.Provider == "" || reselectRequested
	needsCurrency := !needsProvider && o.Currency == ""
	if selectedProvider != "" && (o.Provider == "" || reselectRequested) {
		needsProvider, needsCurrency, prov = false, true, selectedProvider
	}
	if !needsProvider && !needsCurrency && !amount.MallCompatible(o.PayUnits) {
		h.renderError(c, http.StatusConflict, "应付金额超出自动核对范围", "请先暂停付款。联系商户核对订单后再重新下单。")
		return
	}

	var options []providerOption
	var accepting bool
	switch {
	case needsProvider:
		options = providerOptions(cfg, o)
		labels := h.providerSuccessLabels(c)
		for i := range options {
			opt := &options[i]
			opt.Enabled = opt.Enabled && h.providerAccepting(c, cfg, opt.Key)
			accepting = accepting || opt.Enabled
			if lbl, ok := labels[opt.Key]; ok {
				opt.SuccessLabel, opt.HasSuccessRate = lbl, true
			} else {
				opt.SuccessLabel = "暂无统计"
			}
		}
	case needsCurrency:
		accepting = h.providerAccepting(c, cfg, prov)
	default:
		accepting = h.orderProviderAccepting(c, cfg, o)
	}

	// A provider in the URL is only a preview. Returning to the list
	// before the first selection does not change an existing instruction.
	canChoose := o.Provider == "" || reselectable
	if !accepting {
		if !needsProvider && canChoose && h.anyMethodAccepting(c, cfg, o) {
			h.renderApp(c, http.StatusServiceUnavailable, "buyer_error", "当前平台暂时无法收款 · LitePay", gin.H{
				"title": "当前平台暂时无法收款", "detail": "如已转账，请保留凭证并联系商户核对，切勿更换交易所重复付款。",
				"can_reselect": true, "trade_no": o.TradeNo,
			})
			return
		}
		h.renderRetryableError(c, http.StatusServiceUnavailable, "暂时无法收款", "请停止转账。尚未付款可稍后刷新页面，或返回商城选择其他付款方式。如已转账，请保留凭证并联系商户核对。")
		return
	}

	currencyOptions := currencyOptionsFor(cfg, o, prov)
	if needsCurrency && len(currencyOptions) == 0 {
		if canChoose && h.anyMethodAccepting(c, cfg, o) {
			h.renderApp(c, http.StatusServiceUnavailable, "buyer_error", "当前平台不支持订单指定的币种 · LitePay", gin.H{
				"title": "当前平台不支持订单指定的币种", "detail": "尚未转账时，可切换至支持该币种的其他交易所。如无其他交易所可选，请联系商户。",
				"can_reselect": true, "trade_no": o.TradeNo,
			})
			return
		}
		h.renderError(c, http.StatusServiceUnavailable, "当前平台不支持订单指定的币种", "请返回并选择其他交易所。若没有可用的交易所，请联系商户。")
		return
	}
	if needsProvider || needsCurrency {
		uid, note = "", ""
	}
	if !needsProvider {
		if spec, ok := provider.Lookup(prov); ok {
			providerName, providerLogo = spec.TransferLabel, spec.Logo
			if needsCurrency {
				providerName = spec.Name
			}
		}
	}

	stageTitle := "核对并转账"
	if needsProvider {
		stageTitle = "选择付款方式"
	} else if needsCurrency {
		stageTitle = "选择付款币种"
	}
	origMoney := o.Original()
	title := stageTitle + " · " + origMoney + " USD"
	payAmt := o.PayAmount()
	retURL := externalURL(o.ReturnURL)
	canReselect := !needsProvider && canChoose && cfg.ProviderEnabled(prov)
	adminPath := cfg.AdminPath()
	remain := remainingPaymentSeconds(time.Until(o.ExpiresAt))
	if remain == 0 {
		h.renderResult(c, o.TradeNo)
		return
	}
	h.writeAppJSON(c, http.StatusOK, title, func(w *jsonWriter) {
		w.kStr(`{"page":"cashier","title":`, title)
		w.kStr(`,"admin_path":`, adminPath)
		w.WriteString(`,"data":{"cancellation_review":false,"refund_recorded":false,"refund_recheck":false,"settlement_pending":false,"merchant_review":false`)
		w.kStr(`,"provider":`, prov)
		w.kStr(`,"provider_name":`, providerName)
		w.kStr(`,"provider_logo":`, providerLogo)
		w.kStr(`,"trade_no":`, o.TradeNo)
		w.kStr(`,"out_trade_no":`, o.OutTradeNo)
		w.kStr(`,"name":`, o.Name)
		w.kStr(`,"amount":`, payAmt)
		w.kStr(`,"currency":`, o.Currency)
		w.kStr(`,"origin_money":`, origMoney)
		w.kStr(`,"uid":`, uid)
		w.kBool(`,"has_payee":`, uid != "")
		w.kStr(`,"note":`, note)
		w.kInt(`,"remain_seconds":`, remain)
		w.kInt(`,"total_seconds":`, int64(total))
		w.kStr(`,"return_url":`, retURL)
		w.kStr(`,"status":`, o.Status)
		w.kTime(`,"created_at":`, o.CreatedAt, timeLayoutFull)
		w.kTime(`,"expired_at":`, o.ExpiresAt, timeLayoutFull)
		if len(options) > 0 {
			w.WriteString(`,"providers":[`)
			for i, p := range options {
				if i > 0 {
					w.WriteByte(',')
				}
				w.kStr(`{"key":`, p.Key)
				w.kStr(`,"name":`, p.Name)
				w.WriteString(`,"currencies":[`)
				writeCurrencyOptionsJSON(w, p.Currencies)
				w.kStr(`],"logo":`, p.Logo)
				w.kBool(`,"enabled":`, p.Enabled)
				w.kBool(`,"selected":`, p.Selected)
				w.optStr(`,"register_url":`, p.RegisterURL)
				w.optStr(`,"success_label":`, p.SuccessLabel)
				w.kBool(`,"has_success_rate":`, p.HasSuccessRate)
				w.WriteByte('}')
			}
			w.WriteByte(']')
		}
		if len(currencyOptions) > 0 {
			w.WriteString(`,"currency_options":[`)
			writeCurrencyOptionsJSON(w, currencyOptions)
			w.WriteByte(']')
		}
		w.kInt(`,"selection_changes":`, int64(o.SelectionChanges))
		w.kBool(`,"can_reselect":`, canReselect)
		w.kBool(`,"needs_provider":`, needsProvider)
		w.kBool(`,"needs_currency":`, needsCurrency)
		w.WriteString(`}}`)
	})
}

func writeCurrencyOptionsJSON(w *jsonWriter, list []currencyOption) {
	for i, cur := range list {
		if i > 0 {
			w.WriteByte(',')
		}
		w.kStr(`{"currency":`, cur.Currency)
		w.kStr(`,"icon":`, cur.Icon)
		w.kBool(`,"enabled":`, cur.Enabled)
		w.kBool(`,"selected":`, cur.Selected)
		w.WriteByte('}')
	}
}

func (h *Handlers) providerSuccessLabels(c *gin.Context) map[string]string {
	if h.st == nil {
		return nil
	}
	labels, gen := cachedView(h, func() map[string]string { return h.provLabels })
	if labels != nil {
		return labels
	}
	stats, err := h.st.ProviderSuccessStats(c.Request.Context())
	if err != nil {
		h.logger().Warn("查询收款平台成功率失败", "err", err)
		return nil
	}
	labels = make(map[string]string, len(stats))
	for k, st := range stats {
		if tot := st.Paid + st.Failed; tot > 0 {
			pct := int64(math.Round(float64(st.Paid) * 100 / float64(tot)))
			var sb [48]byte
			b := append(sb[:0], "成功率 "...)
			b = strconv.AppendInt(b, pct, 10)
			b = append(b, "%（"...)
			b = strconv.AppendInt(b, tot, 10)
			b = append(b, " 笔）"...)
			labels[k] = string(b)
		}
	}
	h.storeViewCache(gen, func() { h.provLabels = labels })
	return labels
}

func providerOptions(cfg *config.Config, o *model.Order) []providerOption {
	ordered := cfg.OrderedProviders()
	out := make([]providerOption, 0, len(ordered))
	for _, key := range ordered {
		spec, ok := provider.Lookup(key)
		if !ok {
			continue
		}
		m, _ := cfg.ProviderSettings(key)
		enabled := m.Enabled()
		currencies := currencyOptions(cfg, o, m, enabled)
		out = append(out, providerOption{
			Key: spec.Key, Name: spec.Name, Logo: spec.Logo, Currencies: currencies,
			Enabled: enabled && len(currencies) > 0, Selected: strings.EqualFold(o.Provider, spec.Key),
			RegisterURL: externalURL(m.RegisterURL),
		})
	}
	return out
}

func currencyOptionsFor(cfg *config.Config, o *model.Order, key string) []currencyOption {
	m, _ := cfg.ProviderSettings(key)
	return currencyOptions(cfg, o, m, m.Enabled())
}

func currencyOptions(cfg *config.Config, o *model.Order, m config.ProviderSettings, enabled bool) []currencyOption {
	var out []currencyOption
	for _, cur := range cfg.Checkout.Currencies {
		if m.SupportsCurrency(cur) && currencyAllowedByLimit(o.CurrencyLimit, cur) {
			if out == nil {
				out = make([]currencyOption, 0, len(cfg.Checkout.Currencies))
			}
			out = append(out, currencyOption{
				Currency: cur, Icon: currencyIcon(cur),
				Enabled: enabled, Selected: strings.EqualFold(o.Provider, m.Key) && o.Currency == cur,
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
	var restricted, included bool
	for raw := range strings.FieldsFuncSeq(strings.ToUpper(limit), func(r rune) bool {
		return strings.ContainsRune(",， /|;", r)
	}) {
		if rest, neg := strings.CutPrefix(strings.TrimSpace(raw), "-"); neg {
			if rest == currency {
				return false
			}
		} else if rest != "" {
			restricted = true
			included = included || rest == currency
		}
	}
	return !restricted || included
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
		m, ok := cfg.ProviderSettings(prov)
		if !ok || !m.Enabled() || !cfg.CurrencyEnabled(currency) || !m.SupportsCurrency(currency) || !currencyAllowedByLimit(o.CurrencyLimit, currency) {
			jsonCodeErr(c, http.StatusBadRequest, "该交易所或币种暂不可用，请刷新页面重选付款方式")
			return
		}
		sameMethod := o.Provider == prov && (o.Currency == currency || o.Status == model.Pending && o.Currency == "")
		if o.Provider != "" && (!cfg.BEpusdt.Reselect || !o.Reselect) && !sameMethod {
			jsonCodeErr(c, http.StatusBadRequest, "这笔订单不允许更换付款方式，请返回收银台核对原转账信息")
			return
		}
		if !h.providerAccepting(c, cfg, prov) {
			jsonCodeErr(c, http.StatusServiceUnavailable, "该交易所暂时无法收款，请稍后重试或改选其他交易所")
			return
		}
		step, e := amount.Parse(cfg.Order.AmountStep)
		minimum, me := amount.Parse(cfg.Order.MinAmount)
		if e != nil || me != nil {
			jsonCodeErr(c, http.StatusInternalServerError, "无法计算应付金额，请联系商户检查金额设置")
			return
		}
		policy := store.SelectionPolicy{RequireSync: cfg.Server.CancelSyncRequired, AllowReselect: cfg.BEpusdt.Reselect}
		if value, present := c.GetPostForm("selection_changes"); present {
			count, err := strconv.Atoi(value)
			if err != nil || count < 0 {
				jsonCodeErr(c, http.StatusBadRequest, "付款方式信息无效，请刷新收银台")
				return
			}
			policy.ExpectedChanges = &count
		}
		if _, err = h.st.SelectWithPolicy(c.Request.Context(), no, prov, currency, m.UID, cfg.Order.AmountPrecision, step, minimum, cfg.Order.MaxOffset, cfg.Order.SlotGraceSeconds, policy); err != nil {
			if isInternalDBError(err) {
				jsonCodeErr(c, http.StatusServiceUnavailable, "未能保存本次付款方式，请刷新收银台查看当前状态")
				return
			}
			status := http.StatusBadRequest
			if errors.Is(err, store.ErrCancelSyncPaused) {
				status = http.StatusServiceUnavailable
			} else if errors.Is(err, store.ErrSelectionChanged) {
				status = http.StatusConflict
			} else if errors.Is(err, store.ErrSelectionThrottled) {
				status = http.StatusTooManyRequests
				c.Header("Retry-After", "2")
			}
			jsonCodeErr(c, status, err.Error())
			return
		}
		h.broker.Publish(no)
		c.JSON(http.StatusOK, gin.H{"code": 0})
	})
}

// Zero makes the checkout reload the order. Never emit it for a live quote.
func remainingPaymentSeconds(d time.Duration) int64 {
	return max(0, int64(math.Ceil(d.Seconds())))
}

func (h *Handlers) renderResult(c *gin.Context, tradeNo string) {
	const resultErrDetail = "请稍后刷新页面。如已付款，请勿重复付款。请保留转账凭证并联系商户核对。"
	snap, err := h.st.OrderStatusSnapshot(c.Request.Context(), tradeNo)
	if err != nil {
		h.renderRetryableError(c, http.StatusServiceUnavailable, "暂时无法查询付款结果", resultErrDetail)
		return
	}
	o, cb, review := &snap.Order, snap.Callback, snap.PublicReview()
	ack := "PENDING"
	if cb.DeliveredAt != nil {
		ack = "SUCCESS"
	} else if cb.State == "exhausted" {
		ack = "EXHAUSTED"
	}
	var reviewAmounts []string
	if review.Present() {
		for _, r := range snap.Receipts {
			reviewAmounts = append(reviewAmounts, amount.String(r.Units)+" "+r.Currency)
		}
	}
	// A quote is not evidence of funds received. Review amounts come from
	// confirmed receipts and can differ from the last selected instruction.
	payAmount := ""
	if o.Status == model.Paid && o.PayUnits > 0 && !review.Present() {
		payAmount = o.PayAmount()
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

func (h *Handlers) OrderStatus(c *gin.Context) {
	snap, err := h.st.OrderStatusSnapshot(c.Request.Context(), queryParam(c, "order_id"))
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			jsonCodeErr(c, http.StatusServiceUnavailable, "暂时无法获取订单状态，请稍后刷新")
		} else {
			jsonCodeErr(c, http.StatusNotFound, "找不到这笔订单，请从商城订单页重新打开付款链接")
		}
		return
	}
	o, cb, review, now := &snap.Order, snap.Callback, snap.PublicReview(), time.Now()
	phase := o.PaymentPhase(now)
	cfg := h.C()
	open := phase == "accepting_payment" && !h.paymentOperationsBlocked(c)
	accepting := open && h.orderProviderAccepting(c, cfg, o)
	// The buyer may already be choosing an alternative to an unavailable
	// provider. That does not make the old transfer instruction valid.
	replaceable := (o.Status == model.Ready && amount.MallCompatible(o.PayUnits)) ||
		(o.Status == model.Pending && o.Provider != "" && o.Currency == "")
	alternative := open && !accepting && replaceable && cfg.BEpusdt.Reselect &&
		o.Reselect && o.SelectionChanges < store.MaxSelectionChanges && h.anyMethodAccepting(c, cfg, o)
	if !accepting && phase == "accepting_payment" {
		phase = "settling"
	}
	payAmount := o.PayAmount()
	if o.PayUnits <= 0 || o.Status == model.Canceled || o.Status == model.Expired ||
		(o.Status == model.Ready && (phase != "accepting_payment" || !amount.MallCompatible(o.PayUnits) || review.Present())) {
		payAmount = ""
	}
	retURL := externalURL(o.ReturnURL)
	remain := remainingPaymentSeconds(o.ExpiresAt.Sub(now))
	h.writeJSON(c, http.StatusOK, func(w *jsonWriter) {
		w.kStr(`{"code":0,"data":{"status":`, o.Status)
		w.kStr(`,"trade_no":`, o.TradeNo)
		w.kStr(`,"cancellation_review_status":`, review.Status())
		w.kBool(`,"refund_review_generation_current":`, review.Current())
		w.kStr(`,"amount":`, payAmount)
		w.kStr(`,"currency":`, o.Currency)
		w.kStr(`,"provider":`, o.Provider)
		w.kInt(`,"remain_seconds":`, remain)
		w.kStr(`,"return_url":`, retURL)
		w.kBool(`,"merchant_confirmed":`, cb.DeliveredAt != nil)
		w.kStr(`,"payment_phase":`, phase)
		w.kBool(`,"accepting_payment":`, accepting)
		w.kInt(`,"selection_changes":`, int64(o.SelectionChanges))
		w.kBool(`,"reselection_available":`, alternative)
		w.kBool(`,"merchant_review_required":`, cb.State == "merchant_review")
		w.WriteString(`}}`)
	})
}
