package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	sqlite "github.com/glebarez/go-sqlite"
	"gorm.io/gorm"

	"litepay/internal/amount"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/notify"
	"litepay/internal/provider"
	"litepay/internal/settings"
	"litepay/internal/store"
	"litepay/internal/worker"
)

type Handlers struct {
	readLimit, selectionLimit, replays *windowLimiter
	cfg                                *settings.Manager
	st                                 *store.Store
	log                                *slog.Logger
	proxyWarnOnce                      sync.Once
	adminMu                            sync.Mutex
	admin                              *adminAuth
	poller                             *worker.Poller
	broker                             *orderBroker
	tg                                 *notify.Telegram
	viewMu                             sync.RWMutex
	viewGen                            uint64
	ordersJSON                         map[store.OrderFilter]cachedOrdersJSON
	dashJSON                           *cachedDashJSON
	provLabels                         map[string]string
}

type cachedOrdersJSON struct {
	raw     json.RawMessage
	hasNext bool
}
type cachedScanFmt struct{ lastSuccess, scannedUntil, lastError, pendingError string }
type cachedDashJSON struct {
	orders, evidence, callbacks, ton, confirm, cancelQ json.RawMessage
	scans                                              map[string]cachedScanFmt
	cancelLastSuccess                                  string
}
type providerHealth struct {
	Provider   string `json:"provider"`
	Configured bool   `json:"configured"`
	Ready      bool   `json:"ready"`
	Reason     string `json:"reason,omitempty"`
}

func cachedView[T any](h *Handlers, get func() T) (value T, gen uint64) {
	if gen = h.st.WriteGen(); gen != 0 {
		h.viewMu.RLock()
		if h.viewGen == gen {
			value = get()
		}
		h.viewMu.RUnlock()
	}
	return value, gen
}

func (h *Handlers) storeViewCache(gen uint64, fn func()) {
	if gen == 0 {
		return
	}
	h.viewMu.Lock()
	defer h.viewMu.Unlock()
	if h.st.WriteGen() != gen || h.viewGen > gen {
		return
	}
	if h.viewGen != gen {
		h.viewGen = gen
		clear(h.ordersJSON)
		h.dashJSON, h.provLabels = nil, nil
	}
	fn()
}

func (h *Handlers) C() *config.Config { return h.cfg.Get() }
func (h *Handlers) logger() *slog.Logger {
	if h.log != nil {
		return h.log
	}
	return slog.Default()
}

func (h *Handlers) renderError(c *gin.Context, status int, title, detail string) {
	h.renderApp(c, status, "buyer_error", title+" · LitePay", gin.H{"title": title, "detail": detail, "can_reselect": false})
}

func (h *Handlers) renderRetryableError(c *gin.Context, status int, title, detail string) {
	h.renderApp(c, status, "buyer_error", title+" · LitePay", gin.H{
		"title": title, "detail": detail, "can_reselect": false, "retryable": true,
	})
}

func (h *Handlers) Health(c *gin.Context) {
	if err := h.st.Ping(c.Request.Context()); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"ok": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *Handlers) Ready(c *gin.Context) {
	ctx, cfg, detailed := c.Request.Context(), h.C(), h.canReadReadinessDetails(c)
	unready := func(reason string, providers []providerHealth) {
		if !detailed {
			c.JSON(http.StatusServiceUnavailable, gin.H{"ready": false})
			return
		}
		body := gin.H{"ready": false, "reason": reason}
		if providers != nil {
			body["providers"] = providers
		}
		c.JSON(http.StatusServiceUnavailable, body)
	}
	if err := h.st.Ping(ctx); err != nil {
		unready("数据库暂不可用", nil)
		return
	}
	if cfg.Server.CancelSyncRequired {
		if h.paymentOperationsBlocked(c) {
			unready("商城取消同步异常或心跳过期", nil)
			return
		}
	} else if health, err := h.st.IntegrationHealth(ctx); err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			unready("取消同步健康状态暂不可用", nil)
			return
		}
	} else if health.Conflicts > 0 {
		unready("商城取消同步存在未解决的已支付冲突", nil)
		return
	}
	states := h.providerHealths(c)
	available, failed := 0, 0
	for _, s := range states {
		if s.Ready {
			available++
		} else if s.Configured {
			failed++
		}
	}
	if available == 0 {
		unready("无可用收款平台", states)
		return
	}
	if !detailed {
		c.JSON(http.StatusOK, gin.H{"ready": true})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "ready": true, "degraded": failed > 0, "providers": states})
}

func (h *Handlers) canReadReadinessDetails(c *gin.Context) bool {
	cfg := h.C()
	if cfg.AdminEnabled() && h.hasValidAdminSession(c) {
		return true
	}
	want := cfg.Server.ProbeTokenValue()
	if want == "" {
		return false
	}
	got := strings.TrimSpace(c.GetHeader("X-Readiness-Token"))
	if got == "" {
		got = strings.TrimSpace(c.GetHeader("X-Probe-Token"))
	}
	if got == "" {
		if auth := strings.TrimSpace(c.GetHeader("Authorization")); len(auth) >= 7 && strings.EqualFold(auth[:7], "bearer ") {
			got = strings.TrimSpace(auth[7:])
		}
	}
	return got != "" && constantTimeEqualSHA256(got, want)
}

func (h *Handlers) providerAccepting(c *gin.Context, cfg *config.Config, key string) bool {
	if h.poller == nil {
		return false
	}
	ready, err := h.poller.ProviderReady(c.Request.Context(), cfg, key)
	return err == nil && ready
}

func hasPaymentCurrency(cfg *config.Config, o *model.Order, key string) bool {
	m, ok := cfg.ProviderSettings(key)
	return ok && slices.ContainsFunc(cfg.Checkout.Currencies, func(cur string) bool {
		return m.SupportsCurrency(cur) && currencyAllowedByLimit(o.CurrencyLimit, cur)
	})
}

func (h *Handlers) anyMethodAccepting(c *gin.Context, cfg *config.Config, o *model.Order) bool {
	for _, key := range cfg.OrderedProviders() {
		if hasPaymentCurrency(cfg, o, key) && h.providerAccepting(c, cfg, key) {
			return true
		}
	}
	return false
}

func (h *Handlers) orderProviderAccepting(c *gin.Context, cfg *config.Config, o *model.Order) bool {
	if o.Status == model.Ready && !amount.MallCompatible(o.PayUnits) {
		return false
	}
	if o.Provider == "" {
		return h.anyMethodAccepting(c, cfg, o)
	}
	if o.Status == model.Pending && o.Currency == "" {
		return hasPaymentCurrency(cfg, o, o.Provider) && h.providerAccepting(c, cfg, o.Provider)
	}
	m, ok := cfg.ProviderSettings(o.Provider)
	return ok && m.UID == o.Receiver && m.SupportsCurrency(o.Currency) && h.providerAccepting(c, cfg, o.Provider)
}

func (h *Handlers) providerState(c *gin.Context, cfg *config.Config, key string) providerHealth {
	state := providerHealth{Provider: key, Configured: cfg.ProviderEnabled(key)}
	if !state.Configured {
		state.Reason = "平台未启用"
		return state
	}
	if h.poller == nil {
		state.Reason = "尚未开始查询到账流水"
		return state
	}
	state.Ready = h.providerAccepting(c, cfg, key)
	if !state.Ready {
		state.Reason = "暂时无法收款，请核对账户核验结果和最近的流水扫描记录"
	}
	return state
}

func (h *Handlers) providerHealths(c *gin.Context) []providerHealth {
	cfg, out := h.C(), make([]providerHealth, 0, 4)
	provider.ForEach(func(spec provider.Spec) { out = append(out, h.providerState(c, cfg, spec.Key)) })
	return out
}

func (h *Handlers) ProviderReady(c *gin.Context) {
	detailed, key := h.canReadReadinessDetails(c), c.Param("provider")
	if !provider.IsValid(key) {
		if !detailed {
			c.JSON(http.StatusServiceUnavailable, gin.H{"ready": false})
			return
		}
		c.JSON(http.StatusNotFound, gin.H{"error": "unknown provider"})
		return
	}
	state, status := h.providerState(c, h.C(), key), http.StatusOK
	if !state.Ready {
		status = http.StatusServiceUnavailable
	}
	if !detailed {
		c.JSON(status, gin.H{"ready": state.Ready})
		return
	}
	c.JSON(status, state)
}

func (h *Handlers) Index(c *gin.Context) {
	if target := externalURL(h.C().Server.StoreURL); target != "" {
		c.Redirect(http.StatusFound, target)
		return
	}
	c.Status(http.StatusNotFound)
}

func generateTradeNo() (string, error) {
	var b [20]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("生成订单号失败: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func isInternalDBError(err error) bool {
	var driverErr *sqlite.Error
	if errors.As(err, &driverErr) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite") || strings.Contains(msg, "database") || strings.Contains(msg, "sql:")
}
