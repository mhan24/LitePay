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

func (h *Handlers) readSignedOrderRequest(c *gin.Context) (map[string]any, *config.Config) {
	generic := h.readOrderRequest(c)
	if generic == nil {
		return nil, nil
	}
	cfg := h.C()
	if !sign.BEpusdtVerifyGeneric(generic, cfg.BEpusdt.APIToken) {
		h.bepusdtSigFail(c, "invalid_signature", "signature verification failed")
		return nil, nil
	}
	return generic, cfg
}

func (h *Handlers) BEpusdtCancelOrder(c *gin.Context) {
	generic, _ := h.readSignedOrderRequest(c)
	if generic == nil {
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
	h.broker.Publish(o.TradeNo)
	h.logger().Info("BEpusdt 订单已取消", "order_db_id", o.ID, "trade_ref", tradeLogRef(o.TradeNo))
	c.JSON(http.StatusOK, bepusdtResponse{StatusCode: 200, Message: "success", Data: gin.H{"trade_id": o.TradeNo, "order_id": o.OutTradeNo}})
}

func (h *Handlers) BEpusdtCreateOrder(c *gin.Context) {
	generic, cfg := h.readSignedOrderRequest(c)
	if generic == nil {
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

func forEachBEpusdtMethod(cfg *config.Config, order *model.Order, providers []providerOption, reselect bool, fn func(actual, currency, name string)) {
	for _, option := range providers {
		for _, currency := range cfg.Checkout.Currencies {
			if !cfg.ProviderCurrency(option.Key, currency) || !currencyAllowedByLimit(order.CurrencyLimit, currency) {
				continue
			}
			// Only a selected method has a reserved, payable amount.
			actual, selected := "", option.Key == order.Provider && currency == order.Currency
			if option.retained && !selected {
				continue
			}
			if order.Provider != "" && !reselect && !selected {
				continue
			}
			if selected {
				if !money.MallCompatible(order.PayUnits) || cfg.ProviderUID(option.Key) != order.Receiver {
					continue
				}
				actual = order.PayAmount()
			}
			fn(actual, currency, option.Name)
		}
	}
}

// Retain the reserved method when rebuilding an existing order response.
// Provider readiness is an admission check for accepting new payment. A
// temporary readiness failure must not erase the amount already reserved for
// this order while another provider keeps the store's create retry admissible.
func retainSelectedBEpusdtProvider(cfg *config.Config, order *model.Order, providers []providerOption) []providerOption {
	if order.Provider == "" || order.Currency == "" {
		return providers
	}
	for _, option := range providers {
		if option.Key == order.Provider {
			return providers
		}
	}
	for _, option := range providerOptions(cfg, order) {
		if option.Key == order.Provider && option.Enabled {
			option.retained = true
			return append(providers, option)
		}
	}
	return providers
}

func (h *Handlers) bepusdtCreated(c *gin.Context, cfg *config.Config, order *model.Order, reselect bool, providers []providerOption) {
	now := time.Now()
	accepting := order.PaymentPhase(now) == "accepting_payment"
	reselect = accepting && reselect && order.Reselect && order.SelectionChanges < store.MaxSelectionChanges
	providers = retainSelectedBEpusdtProvider(cfg, order, providers)
	orig := order.Original()
	hasMethod := false
	if accepting {
		forEachBEpusdtMethod(cfg, order, providers, reselect, func(_, _, _ string) { hasMethod = true })
		if !hasMethod {
			h.bepusdtFail(c, "这笔订单暂无可用的付款方式，请核对开放币种和平台状态后再试")
			return
		}
	}
	expSec := max(0, int64(order.ExpiresAt.Sub(now).Seconds()))
	h.writeJSON(c, http.StatusOK, func(w *jsonWriter) {
		w.WriteString(`{"status_code":200,"message":"success","data":{"fiat":"USD"`)
		w.kStr(`,"trade_id":`, order.TradeNo)
		w.kStr(`,"order_id":`, order.OutTradeNo)
		w.kStr(`,"name":`, order.Name)
		w.kInt(`,"status":`, int64(orderStatusNumber(order)))
		w.kStr(`,"amount":`, orig)
		w.kInt(`,"expiration_time":`, expSec)
		w.kStr(`,"payment_url":`, cfg.Server.BaseURL+"/pay/"+order.TradeNo)
		w.kBool(`,"reselect":`, reselect)
		w.WriteString(`,"network":[`)
		if accepting {
			i := 0
			forEachBEpusdtMethod(cfg, order, providers, reselect, func(actual, currency, name string) {
				if i > 0 {
					w.WriteByte(',')
				}
				i++
				w.kStr(`{"amount":`, orig)
				w.optStr(`,"actual_amount":`, actual)
				w.WriteString(`,"fiat":"USD","exchange_rate":"1"`)
				w.kStr(`,"currency":`, currency)
				w.kStr(`,"network":`, name)
				w.kStr(`,"token_net_name":`, name)
				w.WriteString(`,"token_custom_name":"","is_popular":false}`)
			})
		}
		w.WriteString(`]},"request_id":""}`)
	})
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
