package server

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) AdminAudit(c *gin.Context) {
	items, err := h.st.GlobalAuditLog(c.Request.Context(), 200)
	if err != nil {
		h.renderAdminError(c, err)
		return
	}
	h.renderApp(c, http.StatusOK, "admin_audit", "操作审计 · LitePay", gin.H{
		"base":  h.adminBase(c, "audit", "操作审计"),
		"items": items,
	})
}
