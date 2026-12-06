package server

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"litepay/internal/amount"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/provider"
)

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
		auth := strings.TrimSpace(c.GetHeader("Authorization"))
		if len(auth) >= 7 && strings.EqualFold(auth[:7], "bearer ") {
			got = strings.TrimSpace(auth[7:])
		}
	}
	if got == "" {
		return false
	}
	return constantTimeEqualSHA256(got, want)
}

func (h *Handlers) providerAccepting(c *gin.Context, cfg *config.Config, key string) bool {
	return h.providerState(c, cfg, key).Ready
}

func (h *Handlers) otherProviderAccepting(c *gin.Context, cfg *config.Config, o *model.Order) bool {
	for _, option := range providerOptions(cfg, o) {
		if option.Key != o.Provider && option.Enabled && h.providerAccepting(c, cfg, option.Key) {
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
		return h.otherProviderAccepting(c, cfg, o)
	}
	return cfg.ProviderCurrency(o.Provider, o.Currency) && cfg.ProviderUID(o.Provider) == o.Receiver && h.providerAccepting(c, cfg, o.Provider)
}

type providerHealth struct {
	Provider   string `json:"provider"`
	Configured bool   `json:"configured"`
	Ready      bool   `json:"ready"`
	Reason     string `json:"reason,omitempty"`
}

func (h *Handlers) providerState(c *gin.Context, cfg *config.Config, key string) providerHealth {
	state := providerHealth{Provider: key, Configured: cfg.ProviderEnabled(key)}
	if h.poller == nil {
		if state.Configured {
			state.Reason = "尚未开始查询到账流水"
		} else {
			state.Reason = "平台未启用"
		}
		return state
	}
	ready, err := h.poller.ProviderReady(c.Request.Context(), cfg, key)
	switch {
	case !state.Configured:
		state.Reason = "平台未启用"
	case err != nil || !ready:
		state.Reason = "暂时无法收款，请核对账户核验结果和最近的流水扫描记录"
	default:
		state.Ready = true
	}
	return state
}

func (h *Handlers) providerHealths(c *gin.Context) []providerHealth {
	cfg := h.C()
	specs := provider.All()
	out := make([]providerHealth, 0, len(specs))
	for _, spec := range specs {
		out = append(out, h.providerState(c, cfg, spec.Key))
	}
	return out
}

func (h *Handlers) ProviderReady(c *gin.Context) {
	detailed := h.canReadReadinessDetails(c)
	key := c.Param("provider")
	if provider.IsValid(key) {
		state := h.providerState(c, h.C(), key)
		status := http.StatusOK
		if !state.Ready {
			status = http.StatusServiceUnavailable
		}
		if !detailed {
			c.JSON(status, gin.H{"ready": state.Ready})
			return
		}
		c.JSON(status, state)
		return
	}
	if !detailed {
		c.JSON(http.StatusServiceUnavailable, gin.H{"ready": false})
		return
	}
	c.JSON(http.StatusNotFound, gin.H{"error": "unknown provider"})
}
