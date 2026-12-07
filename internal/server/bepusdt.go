package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	money "litepay/internal/amount"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/sign"
	"litepay/internal/store"
)

const bepusdtSigFailLimit = 10

func (h *Handlers) acceptSignedRequest(endpoint string, body map[string]any, now time.Time) bool {
	if h.replays == nil {
		return true
	}
	sig, _ := body["signature"].(string)
	nonce, _ := body["nonce"].(string)
	if sig = strings.ToLower(strings.TrimSpace(sig)); sig == "" {
		return false
	}
	ok, _ := h.replays.allow(endpoint+"\x00"+sig+"\x00"+strings.TrimSpace(nonce), 1, now)
	return ok
}

type bepusdtCreateRequest struct {
	OrderID, NotifyURL, RedirectURL, Name, Fiat, Currencies string
	Timeout                                                 int64
	Reselect                                                *bool
}

type bepusdtCancelRequest struct{ OrderID, TradeID string }

type bepusdtResponse struct {
	StatusCode int    `json:"status_code"`
	Message    string `json:"message"`
	Data       any    `json:"data,omitempty"`
	RequestID  string `json:"request_id"`
}

func (h *Handlers) BEpusdtCancelOrder(c *gin.Context) {
	generic := h.readOrderRequest(c)
	if generic == nil {
		return
	}
	if !sign.BEpusdtVerifyGeneric(generic, h.C().BEpusdt.APIToken) {
		h.bepusdtSigFail(c, "invalid_signature", "signature verification failed")
		return
	}
	req, err := parseBEpusdtCancelRequest(generic)
	if err != nil {
		h.bepusdtFail(c, "request error: "+err.Error())
		return
	}
	if len(req.TradeID) > maxOrderIDBytes || len(req.OrderID) > maxOrderIDBytes {
		h.bepusdtFail(c, "trade_id and order_id must each be 128 bytes or fewer")
		return
	}
	if req.TradeID == "" && req.OrderID == "" {
		h.bepusdtFail(c, "trade_id or order_id is required")
		return
	}
	o, err := h.st.CancelReference(c.Request.Context(), req.TradeID, req.OrderID)
	if err != nil {
		if isInternalDBError(err) {
			h.logger().Error("BEpusdt 取消订单数据库错误", "err", err)
			h.bepusdtFail(c, "database temporarily unavailable")
		} else {
			h.bepusdtFail(c, err.Error())
		}
		return
	}
	h.logger().Info("BEpusdt 订单已取消", "order_db_id", o.ID, "trade_ref", tradeLogRef(o.TradeNo))
	c.JSON(http.StatusOK, bepusdtResponse{StatusCode: 200, Message: "success", Data: gin.H{"trade_id": o.TradeNo, "order_id": o.OutTradeNo}})
}

func (h *Handlers) BEpusdtCreateOrder(c *gin.Context) {
	generic := h.readOrderRequest(c)
	if generic == nil {
		return
	}
	cfg := h.C()
	if !sign.BEpusdtVerifyGeneric(generic, cfg.BEpusdt.APIToken) {
		h.bepusdtSigFail(c, "invalid_signature", "signature verification failed")
		return
	}
	amount, ok := generic["amount"].(json.Number)
	if !ok {
		h.bepusdtFail(c, "amount must be a JSON number")
		return
	}
	units, err := money.Parse(amount.String())
	if err != nil || units <= 0 {
		h.bepusdtFail(c, "amount must be a positive exact decimal with at most six significant fractional digits")
		return
	}
	if !money.MallCompatible(units) {
		h.bepusdtFail(c, "amount outside the upstream mall interoperable range [0.0001, 1000000)")
		return
	}
	req, err := parseBEpusdtCreateRequest(generic)
	if err != nil {
		h.bepusdtFail(c, "request error: "+err.Error())
		return
	}
	if req.OrderID == "" || req.NotifyURL == "" || req.RedirectURL == "" {
		h.bepusdtFail(c, "order_id, notify_url, redirect_url and amount are required")
		return
	}
	if len(req.OrderID) > maxOrderIDBytes || len(req.Name) > 255 || len(req.Currencies) > 64 || len(req.Fiat) > 16 || len(req.NotifyURL) > 512 || len(req.RedirectURL) > 512 {
		h.bepusdtFail(c, "field too long: order_id allows 128 bytes, name 255, currencies 64, fiat 16, notify_url and redirect_url 512 each")
		return
	}
	if err := cfg.ValidateNotifyURL(req.NotifyURL); err != nil {
		h.bepusdtFail(c, err.Error())
		return
	}
	if externalURL(req.RedirectURL) == "" {
		h.bepusdtFail(c, "redirect_url must be an absolute http(s) URL")
		return
	}
	fiat := strings.ToUpper(strings.TrimSpace(req.Fiat))
	if fiat != "" && fiat != "USD" {
		h.bepusdtFail(c, "unsupported fiat: "+fiat+" (supported: USD)")
		return
	}
	merchantReselect := req.Reselect == nil || *req.Reselect
	reselect := cfg.BEpusdt.Reselect && merchantReselect
	ttl := time.Duration(cfg.Order.ExpireMinutes) * time.Minute
	if req.Timeout != 0 && (req.Timeout < 120 || req.Timeout > 86400) {
		h.bepusdtFail(c, "timeout must be 0 or between 120 and 86400 seconds")
		return
	}
	if req.Timeout >= 120 {
		ttl = time.Duration(req.Timeout) * time.Second
	}
	tradeNo, err := generateTradeNo()
	if err != nil {
		h.bepusdtFail(c, "order create failed: "+err.Error())
		return
	}
	providers, providerErr := h.bepusdtProviders(c, cfg, req.Currencies)
	order, err := h.cfg.CreateOrder(c.Request.Context(), cfg, model.Order{
		SigningKeyID: cfg.BEpusdt.TokenVersion, TradeNo: tradeNo, OutTradeNo: req.OrderID,
		Name: req.Name, OriginUnits: units, NotifyURL: req.NotifyURL, ReturnURL: req.RedirectURL,
		ExpiresAt: time.Now().Add(ttl), CurrencyLimit: req.Currencies, Reselect: reselect, MerchantReselect: &merchantReselect,
	}, providerErr)
	if err != nil {
		if errors.Is(err, providerErr) || errors.Is(err, store.ErrCancelSyncPaused) {
			h.bepusdtFail(c, err.Error())
		} else if isInternalDBError(err) {
			h.logger().Error("BEpusdt 创建订单数据库错误", "err", err)
			h.bepusdtFail(c, "database temporarily unavailable")
		} else {
			h.bepusdtFail(c, "order create failed: "+err.Error())
		}
		return
	}
	h.logger().Info("BEpusdt 收银台订单已处理", "order_db_id", order.ID, "trade_ref", tradeLogRef(order.TradeNo))
	h.bepusdtCreated(c, cfg, order, reselect, providers)
}

func (h *Handlers) bepusdtProviders(c *gin.Context, cfg *config.Config, currencies string) ([]providerOption, error) {
	if !cfg.AnyProviderEnabled() {
		return nil, errors.New("no payment provider is configured")
	}
	var ready []providerOption
	eligible := false
	for _, option := range providerOptions(cfg, &model.Order{CurrencyLimit: currencies}) {
		if option.Enabled {
			eligible = true
			if h.providerAccepting(c, cfg, option.Key) {
				ready = append(ready, option)
			}
		}
	}
	if !eligible {
		return nil, fmt.Errorf("no supported currency matches %q", currencies)
	}
	if len(ready) == 0 {
		return nil, errors.New("收款扫描尚未就绪，已暂停接单。请在收款概览中检查支持该币种的平台")
	}
	return ready, nil
}

func (h *Handlers) bepusdtCreated(c *gin.Context, cfg *config.Config, order *model.Order, reselect bool, providers []providerOption) {
	now := time.Now()
	accepting := order.PaymentPhase(now) == "accepting_payment"
	reselect = accepting && reselect && order.Reselect && order.SelectionChanges < store.MaxSelectionChanges
	methods := []gin.H{}
	if accepting {
		if methods = bepusdtPaymentMethods(cfg, order, providers, reselect); len(methods) == 0 {
			h.bepusdtFail(c, "这笔订单暂无可用的付款方式，请核对开放币种和平台状态后再试")
			return
		}
	}
	c.JSON(http.StatusOK, bepusdtResponse{
		StatusCode: 200, Message: "success",
		Data: gin.H{
			"fiat": "USD", "trade_id": order.TradeNo, "order_id": order.OutTradeNo,
			"name": order.Name, "status": orderStatusNumber(order), "amount": order.Original(),
			"expiration_time": max(0, int(order.ExpiresAt.Sub(now).Seconds())),
			"payment_url": cfg.Server.BaseURL + "/pay/" + order.TradeNo,
			"reselect": reselect, "network": methods,
		},
	})
}

func bepusdtPaymentMethods(cfg *config.Config, order *model.Order, providers []providerOption, reselect bool) []gin.H {
	out := make([]gin.H, 0, 8)
	for _, option := range providers {
		for _, currency := range cfg.Checkout.Currencies {
			if !cfg.ProviderCurrency(option.Key, currency) || !currencyAllowedByLimit(order.CurrencyLimit, currency) {
				continue
			}
			actual, selected := order.Original(), option.Key == order.Provider && currency == order.Currency
			if order.Provider != "" && !reselect && !selected {
				continue
			}
			if selected {
				if !money.MallCompatible(order.PayUnits) || cfg.ProviderUID(option.Key) != order.Receiver {
					continue
				}
				actual = order.PayAmount()
			}
			out = append(out, gin.H{
				"amount": order.Original(), "actual_amount": actual, "fiat": "USD", "exchange_rate": "1",
				"currency": currency, "network": option.Name, "token_net_name": option.Name,
				"token_custom_name": "", "is_popular": false,
			})
		}
	}
	return out
}

func orderStatusNumber(order *model.Order) int {
	switch order.Status {
	case model.Paid:
		return 2
	case model.Expired:
		return 3
	case model.Canceled:
		return 4
	default:
		return 1
	}
}

func (h *Handlers) bepusdtSigFail(c *gin.Context, reason, message string) {
	now := time.Now()
	if h.selectionLimit == nil {
		h.logger().Warn("BEpusdt API 签名校验被拒", "ip", c.ClientIP(), "path", c.Request.URL.Path, "reason", reason, "message", message)
	} else {
		if ok, _ := h.selectionLimit.allow("order-sig-log:"+c.ClientIP(), 1, now); ok {
			h.logger().Warn("BEpusdt API 签名校验被拒", "ip", c.ClientIP(), "path", c.Request.URL.Path, "reason", reason, "message", message)
		}
		if ok, retry := h.selectionLimit.allow("order-sig-fail:"+c.ClientIP(), bepusdtSigFailLimit, now); !ok {
			waitForRequest(c, 100*time.Millisecond)
			c.Header("Retry-After", strconv.Itoa(retry))
			c.JSON(http.StatusTooManyRequests, bepusdtResponse{StatusCode: http.StatusTooManyRequests, Message: message})
			return
		}
	}
	c.JSON(http.StatusOK, bepusdtResponse{StatusCode: 400, Message: message})
}

func (h *Handlers) bepusdtFail(c *gin.Context, message string) {
	h.logger().Warn("BEpusdt API 返回业务错误", "ip", c.ClientIP(), "message", message)
	c.JSON(http.StatusOK, bepusdtResponse{StatusCode: 400, Message: message})
}

func (h *Handlers) readOrderRequest(c *gin.Context) map[string]any {
	raw, err := readBoundedBody(c, 1<<20)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.bepusdtFail(c, "request body too large")
		} else {
			h.bepusdtFail(c, "request error")
		}
		return nil
	}
	generic, err := decodeBEpusdtJSON(raw)
	if err != nil {
		h.bepusdtFail(c, "request json error: "+err.Error())
		return nil
	}
	return generic
}

func readBoundedBody(c *gin.Context, limit int64) ([]byte, error) {
	if c.Request == nil || c.Request.Body == nil {
		return nil, io.EOF
	}
	return io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, limit))
}

func parseBEpusdtCreateRequest(generic map[string]any) (bepusdtCreateRequest, error) {
	var req bepusdtCreateRequest
	for _, f := range []struct {
		key string
		dst *string
	}{
		{"order_id", &req.OrderID}, {"notify_url", &req.NotifyURL}, {"redirect_url", &req.RedirectURL},
		{"name", &req.Name}, {"fiat", &req.Fiat}, {"currencies", &req.Currencies},
	} {
		v, err := jsonStringField(generic, f.key)
		if err != nil {
			return req, err
		}
		*f.dst = strings.TrimSpace(v)
	}
	var err error
	if req.Timeout, err = jsonInt64Field(generic, "timeout"); err != nil {
		return req, err
	}
	req.Reselect, err = jsonBoolPtrField(generic, "reselect")
	return req, err
}

func parseBEpusdtCancelRequest(generic map[string]any) (bepusdtCancelRequest, error) {
	var req bepusdtCancelRequest
	for key := range generic {
		if key != "order_id" && key != "trade_id" && key != "signature" {
			return req, fmt.Errorf("unexpected cancellation field")
		}
	}
	var err error
	if req.OrderID, err = jsonStringField(generic, "order_id"); err != nil {
		return req, err
	}
	if req.TradeID, err = jsonStringField(generic, "trade_id"); err != nil {
		return req, err
	}
	req.OrderID, req.TradeID = strings.TrimSpace(req.OrderID), strings.TrimSpace(req.TradeID)
	return req, nil
}

func jsonStringField(m map[string]any, key string) (string, error) {
	v, ok := m[key]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", key)
	}
	return s, nil
}

func jsonInt64Field(m map[string]any, key string) (int64, error) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, nil
	}
	num, ok := v.(json.Number)
	if !ok {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	n, err := strconv.ParseInt(num.String(), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	return n, nil
}

func jsonBoolPtrField(m map[string]any, key string) (*bool, error) {
	v, ok := m[key]
	if !ok || v == nil {
		return nil, nil
	}
	b, ok := v.(bool)
	if !ok {
		return nil, fmt.Errorf("%s must be a boolean", key)
	}
	return &b, nil
}

func decodeBEpusdtJSON(raw []byte) (map[string]any, error) {
	var generic map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&generic); err != nil {
		return nil, err
	}
	if generic == nil {
		return nil, fmt.Errorf("expected JSON object")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("unexpected trailing JSON")
	}
	return generic, nil
}

func waitForRequest(c *gin.Context, delay time.Duration) {
	if delay <= 0 {
		return
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-c.Request.Context().Done():
	}
}
