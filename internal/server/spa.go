package server

import (
	"encoding/json"
	"html/template"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// AppBootstrap is the JSON payload injected into the initial HTML shell so the
// React SPA renders immediately with zero client-side loading waterfall.
type AppBootstrap struct {
	Page      string `json:"page"`
	Title     string `json:"title"`
	AdminPath string `json:"admin_path"`
	Data      any    `json:"data"`
}

func wantsJSON(c *gin.Context) bool {
	if c.GetHeader("X-Requested-With") == "fetch" {
		return true
	}
	accept := c.GetHeader("Accept")
	return strings.Contains(accept, "application/json")
}

func (h *Handlers) renderApp(c *gin.Context, status int, page, title string, data any) {
	if wantsJSON(c) {
		c.JSON(status, AppBootstrap{
			Page:      page,
			Title:     title,
			AdminPath: h.C().AdminPath(),
			Data:      data,
		})
		return
	}
	payload := AppBootstrap{
		Page:      page,
		Title:     title,
		AdminPath: h.C().AdminPath(),
		Data:      data,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		c.String(http.StatusInternalServerError, "render error")
		return
	}
	// Prevent premature </script> termination inside JSON script tag.
	safe := strings.ReplaceAll(string(raw), "</", "<\\/")
	c.HTML(status, "app.html", gin.H{
		"Title":         title,
		"Nonce":         c.GetString(cspNonceKey),
		"CSSPath":       appCSSURL,
		"JSPath":        appJSURL,
		"BootstrapJSON": template.JS(safe), // #nosec G203 -- JSON-encoded and escaped against </script>.
	})
}

func (h *Handlers) respondAdminAction(c *gin.Context, ok bool, warn bool, message, redirect string, extra map[string]any) {
	if wantsJSON(c) {
		status := http.StatusOK
		if !ok {
			status = http.StatusBadRequest
		}
		resp := gin.H{
			"ok":       ok,
			"warn":     warn,
			"message":  message,
			"redirect": redirect,
		}
		for k, v := range extra {
			resp[k] = v
		}
		c.JSON(status, resp)
		return
	}
	c.Redirect(http.StatusSeeOther, redirect)
}
