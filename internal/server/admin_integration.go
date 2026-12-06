package server

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) AdminIntegration(c *gin.Context) {
	cfg := h.C()
	renderHTML(c, http.StatusOK, "admin_integration.html", gin.H{
		"Base":               h.adminBase(c, "integration", "商城接入"),
		"BaseURL":            cfg.Server.BaseURL,
		"TokenMask":          maskSecret(cfg.BEpusdt.APIToken),
		"Token":              "",
		"PendingNotifyCount": h.pendingNotifyCount(c),
		"CanRotateToken":     !cfg.Server.Production || cfg.Server.MerchantKeyVersions,
	})
}

func (h *Handlers) AdminIntegrationReveal(c *gin.Context) {
	cfg := h.C()
	operator := c.GetString("admin_user")
	h.logger().Warn("管理员查看完整 BEpusdt API Token", "operator", operator, "ip", c.ClientIP())
	renderHTML(c, http.StatusOK, "admin_integration.html", gin.H{
		"Base":               h.adminBase(c, "integration", "商城接入"),
		"BaseURL":            cfg.Server.BaseURL,
		"TokenMask":          maskSecret(cfg.BEpusdt.APIToken),
		"Token":              cfg.BEpusdt.APIToken,
		"PendingNotifyCount": h.pendingNotifyCount(c),
		"CanRotateToken":     !cfg.Server.Production || cfg.Server.MerchantKeyVersions,
	})
}
