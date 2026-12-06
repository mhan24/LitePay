package server

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) AdminIntegration(c *gin.Context) {
	cfg := h.C()
	h.renderApp(c, http.StatusOK, "admin_integration", "商城接入 · LitePay", gin.H{
		"base":                 h.adminBase(c, "integration", "商城接入"),
		"base_url":             cfg.Server.BaseURL,
		"token_mask":           maskSecret(cfg.BEpusdt.APIToken),
		"token":                "",
		"pending_notify_count": h.pendingNotifyCount(c),
		"can_rotate_token":     !cfg.Server.Production || cfg.Server.MerchantKeyVersions,
	})
}

func (h *Handlers) AdminIntegrationReveal(c *gin.Context) {
	cfg := h.C()
	operator := c.GetString("admin_user")
	h.logger().Warn("管理员查看完整 BEpusdt API Token", "operator", operator, "ip", c.ClientIP())
	h.renderApp(c, http.StatusOK, "admin_integration", "商城接入 · LitePay", gin.H{
		"base":                 h.adminBase(c, "integration", "商城接入"),
		"base_url":             cfg.Server.BaseURL,
		"token_mask":           maskSecret(cfg.BEpusdt.APIToken),
		"token":                cfg.BEpusdt.APIToken,
		"pending_notify_count": h.pendingNotifyCount(c),
		"can_rotate_token":     !cfg.Server.Production || cfg.Server.MerchantKeyVersions,
	})
}
