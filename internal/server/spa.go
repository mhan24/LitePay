package server

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	cspNonceKey = "csp_nonce"
	cspPrefix   = "default-src 'self'; script-src 'self' 'nonce-"
	cspSuffix   = "'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; font-src 'self' data: https:; connect-src 'self'; form-action 'self'; base-uri 'self'; frame-ancestors 'none'; object-src 'none'"
)

var hdrJSONCSP = []string{"default-src 'none'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"}

func contentSecurityPolicy(c *gin.Context) {
	if wantsJSON(c) {
		c.Writer.Header()["Content-Security-Policy"] = hdrJSONCSP
		c.Next()
		return
	}
	var random [24]byte
	if _, err := rand.Read(random[:]); err != nil {
		slog.Error("生成页面安全随机数失败", "err", err)
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	var nonceBuf [32]byte
	base64.RawStdEncoding.Encode(nonceBuf[:], random[:])
	c.Set(cspNonceKey, string(nonceBuf[:]))
	var hdrBuf [len(cspPrefix) + 32 + len(cspSuffix)]byte
	n := copy(hdrBuf[:], cspPrefix)
	n += copy(hdrBuf[n:], nonceBuf[:])
	n += copy(hdrBuf[n:], cspSuffix)
	c.Writer.Header()["Content-Security-Policy"] = []string{string(hdrBuf[:n])}
	c.Next()
}

func queryParam(c *gin.Context, key string) string {
	raw := c.Request.URL.RawQuery
	for raw != "" {
		var part string
		part, raw, _ = strings.Cut(raw, "&")
		k, v, ok := strings.Cut(part, "=")
		if ok && k == key {
			if strings.ContainsAny(v, "%+") {
				if u, err := url.QueryUnescape(v); err == nil {
					return u
				}
			}
			return v
		}
	}
	return ""
}

func cookieValue(header, name string) string {
	for header != "" {
		var part string
		part, header, _ = strings.Cut(header, ";")
		part = strings.TrimSpace(part)
		k, v, ok := strings.Cut(part, "=")
		if ok && k == name {
			if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
				v = v[1 : len(v)-1]
			}
			return v
		}
	}
	return ""
}

type AppBootstrap struct {
	Page      string `json:"page"`
	Title     string `json:"title"`
	AdminPath string `json:"admin_path"`
	Data      any    `json:"data"`
}

var (
	htmlHead1 = []byte(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover"><meta name="robots" content="noindex,nofollow"><meta name="color-scheme" content="light dark"><link rel="icon" type="image/svg+xml" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 36 36'%3E%3Crect width='36' height='36' rx='10' fill='%23635BFF'/%3E%3Cpath fill='%23fff' d='M10.5 10h3.3v12.2h6.4v3.3h-9.7V10Z'/%3E%3Crect x='17.2' y='10' width='8.8' height='3.3' rx='1' fill='%23fff'/%3E%3Crect x='17.2' y='16.2' width='8.8' height='3.3' rx='1' fill='%23fff'/%3E%3Crect x='22.7' y='22.2' width='3.3' height='3.3' rx='1' fill='%2300D4B6'/%3E%3C/svg%3E"><title>`)
	htmlHead2 = []byte(`</title><script nonce="`)
	htmlHead3 = []byte(`">(function(){try{var s=localStorage.getItem('litepay-theme');var t=(s==='light'||s==='dark')?s:(window.matchMedia&&window.matchMedia('(prefers-color-scheme: dark)').matches?'dark':'light');document.documentElement.dataset.theme=t;if(t==='dark')document.documentElement.classList.add('dark');}catch(e){}})();</script><link rel="stylesheet" href="` + appCSSURL + `"></head><body><div id="root"></div><script id="litepay-bootstrap" type="application/json">`)
	htmlTail  = []byte(`</script><script type="module" src="` + appJSURL + `"></script></body></html>`)
	htmlPool  = sync.Pool{New: func() any {
		w := &jsonWriter{}
		w.Grow(16384)
		return w
	}}
)

func wantsJSON(c *gin.Context) bool {
	if c.GetHeader("X-Requested-With") == "fetch" {
		return true
	}
	// Keep HTML as the default for browser navigation. Only an explicit
	// JSON preference can switch a page or a form response to the SPA format.
	var jsonWeight, htmlWeight float64
	for _, value := range c.Request.Header.Values("Accept") {
		for entry := range strings.SplitSeq(value, ",") {
			name, q := weightedPreference(entry)
			switch name {
			case "application/json":
				jsonWeight = max(jsonWeight, q)
			case "text/html":
				htmlWeight = max(htmlWeight, q)
			}
		}
	}
	return jsonWeight > 0 && jsonWeight >= htmlWeight
}

func escapeScriptJSONBytes(raw []byte) []byte {
	if !bytes.Contains(raw, []byte("</")) {
		return raw
	}
	return bytes.ReplaceAll(raw, []byte("</"), []byte(`<\/`))
}

func (h *Handlers) renderApp(c *gin.Context, status int, page, title string, data any) {
	adminPath := ""
	if h.cfg != nil {
		adminPath = h.C().AdminPath()
	}
	raw, err := json.Marshal(AppBootstrap{Page: page, Title: title, AdminPath: adminPath, Data: data})
	if err != nil {
		c.String(http.StatusInternalServerError, "render error")
		return
	}
	h.writeAppJSON(c, status, title, func(w *jsonWriter) { w.Write(escapeScriptJSONBytes(raw)) })
}

func (h *Handlers) writePooled(c *gin.Context, status int, hdr []string, write func(*jsonWriter)) {
	w := htmlPool.Get().(*jsonWriter)
	w.Reset()
	write(w)
	c.Writer.Header()["Content-Type"] = hdr
	c.Writer.WriteHeader(status)
	_, _ = c.Writer.Write(w.Bytes())
	if w.Cap() <= 1<<20 {
		htmlPool.Put(w)
	}
}

func (h *Handlers) writeAppJSON(c *gin.Context, status int, title string, write func(*jsonWriter)) {
	if wantsJSON(c) {
		h.writePooled(c, status, hdrJSON, write)
		return
	}
	h.writePooled(c, status, hdrHTML, func(w *jsonWriter) {
		w.Write(htmlHead1)
		w.WriteString(html.EscapeString(title))
		w.Write(htmlHead2)
		w.WriteString(c.GetString(cspNonceKey))
		w.Write(htmlHead3)
		write(w)
		w.Write(htmlTail)
	})
}

func (h *Handlers) writeJSON(c *gin.Context, status int, write func(*jsonWriter)) {
	h.writePooled(c, status, hdrJSON, write)
}

type jsonWriter struct {
	bytes.Buffer
	nb [40]byte
}

func (w *jsonWriter) kTime(prefix string, t time.Time, layout string) {
	w.WriteString(prefix)
	w.WriteByte('"')
	w.Write(t.AppendFormat(w.nb[:0], layout))
	w.WriteByte('"')
}

func (w *jsonWriter) str(s string) {
	w.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch ch := s[i]; ch {
		case '"':
			w.WriteString(`\"`)
		case '\\':
			w.WriteString(`\\`)
		case '<':
			w.WriteString(`\u003c`)
		case '>':
			w.WriteString(`\u003e`)
		case '&':
			w.WriteString(`\u0026`)
		case '\n':
			w.WriteString(`\n`)
		case '\r':
			w.WriteString(`\r`)
		case '\t':
			w.WriteString(`\t`)
		default:
			if ch < 0x20 {
				const hx = "0123456789abcdef"
				w.WriteString(`\u00`)
				w.WriteByte(hx[ch>>4])
				w.WriteByte(hx[ch&0x0f])
			} else {
				w.WriteByte(ch)
			}
		}
	}
	w.WriteByte('"')
}

func (w *jsonWriter) kStr(prefix, v string) { w.WriteString(prefix); w.str(v) }
func (w *jsonWriter) optStr(prefix, v string) {
	if v != "" {
		w.kStr(prefix, v)
	}
}
func (w *jsonWriter) kInt(prefix string, v int64) {
	w.WriteString(prefix)
	w.Write(strconv.AppendInt(w.nb[:0], v, 10))
}
func (w *jsonWriter) kUint(prefix string, v uint64) {
	w.WriteString(prefix)
	w.Write(strconv.AppendUint(w.nb[:0], v, 10))
}
func (w *jsonWriter) kBool(prefix string, v bool) {
	w.WriteString(prefix)
	if v {
		w.WriteString("true")
	} else {
		w.WriteString("false")
	}
}
func (w *jsonWriter) kRaw(prefix string, v []byte) { w.WriteString(prefix); w.Write(v) }

func (w *jsonWriter) adminBase(b AdminBase) {
	w.kStr(`{"active":`, b.Active)
	w.kStr(`,"user":`, b.User)
	w.kStr(`,"csrf":`, b.CSRF)
	w.optStr(`,"flash":`, b.Flash)
	w.kBool(`,"flash_ok":`, b.FlashOK)
	w.kBool(`,"flash_warn":`, b.FlashWarn)
	w.kBool(`,"proxy_warning":`, b.ProxyWarning)
	w.optStr(`,"proxy_notice":`, b.ProxyNotice)
	w.kStr(`,"title":`, b.Title)
	w.WriteByte('}')
}

func (h *Handlers) respondAdminAction(c *gin.Context, ok, warn bool, message, redirect string, extra map[string]any) {
	if !wantsJSON(c) {
		c.Redirect(http.StatusSeeOther, redirect)
		return
	}
	status := http.StatusOK
	if !ok {
		status = http.StatusBadRequest
	}
	resp := gin.H{"ok": ok, "warn": warn, "message": message, "redirect": redirect}
	for k, v := range extra {
		resp[k] = v
	}
	c.JSON(status, resp)
}
