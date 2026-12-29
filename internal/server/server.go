// Package server provides HTTP routing, JSON APIs, and the embedded SPA shell.
package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"litepay/internal/httpx"
	"litepay/internal/notify"
	"litepay/internal/settings"
	"litepay/internal/store"
	"litepay/internal/worker"
)

//go:embed static/brand/*.svg
var staticFS embed.FS

//go:embed static/app/app.css
var appCSS []byte

//go:embed static/app/app.js
var appJS []byte

var (
	appCSSURL = assetURL("/assets/app/app-", appCSS, ".css")
	appJSURL  = assetURL("/assets/app/app-", appJS, ".js")
	appCSSGz  = mustGzip(appCSS)
	appJSGz   = mustGzip(appJS)
)

func assetURL(prefix string, data []byte, ext string) string {
	sum := sha256.Sum256(data)
	return prefix + hex.EncodeToString(sum[:10]) + ext
}

func mustGzip(data []byte) []byte {
	var buf bytes.Buffer
	w, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = w.Write(data)
	_ = w.Close()
	return buf.Bytes()
}

// Parse one Accept or Accept-Encoding item. An omitted weight defaults to 1.
func weightedPreference(item string) (string, float64) {
	if !strings.Contains(item, ";") {
		return strings.ToLower(strings.TrimSpace(item)), 1
	}
	name, params, err := mime.ParseMediaType(item)
	if err != nil {
		return "", 0
	}
	raw, ok := params["q"]
	if !ok {
		return name, 1
	}
	q, err := strconv.ParseFloat(raw, 64)
	if err != nil || !(q >= 0 && q <= 1) {
		return "", 0
	}
	return name, q
}

// Select between the two embedded representations. Explicit weights override
// the wildcard, and identity is an implicit fallback unless excluded (RFC 9110 §12.5.3).
func assetEncoding(values []string) string {
	gz, identity, wildcard := -1.0, -1.0, -1.0
	for _, value := range values {
		for entry := range strings.SplitSeq(value, ",") {
			name, q := weightedPreference(entry)
			switch name {
			case "gzip", "x-gzip":
				gz = max(gz, q)
			case "identity":
				identity = max(identity, q)
			case "*":
				wildcard = max(wildcard, q)
			}
		}
	}
	if gz < 0 {
		gz = wildcard
	}
	if gz > 0 && gz >= identity {
		return "gzip"
	}
	if identity == 0 || (identity < 0 && wildcard == 0) {
		return ""
	}
	return "identity"
}

func serveAsset(c *gin.Context, contentType string, raw, gz []byte) {
	c.Header("Vary", "Accept-Encoding")
	encoding := assetEncoding(c.Request.Header.Values("Accept-Encoding"))
	if encoding == "" {
		c.Status(http.StatusNotAcceptable)
		return
	}
	c.Header("Cache-Control", "public, max-age=31536000, immutable")
	if encoding == "gzip" {
		c.Header("Content-Encoding", "gzip")
		c.Data(http.StatusOK, contentType, gz)
		return
	}
	c.Data(http.StatusOK, contentType, raw)
}

var (
	hdrReferrer    = []string{"no-referrer"}[:1:1]
	hdrNosniff     = []string{"nosniff"}[:1:1]
	hdrDeny        = []string{"DENY"}[:1:1]
	hdrPermissions = []string{"camera=(), microphone=(), geolocation=(), payment=()"}[:1:1]
	hdrNoStore     = []string{"no-store"}[:1:1]
	hdrHSTS        = []string{"max-age=31536000; includeSubDomains"}[:1:1]
	hdrJSON        = []string{"application/json; charset=utf-8"}[:1:1]
	hdrHTML        = []string{"text/html; charset=utf-8"}[:1:1]
)

var ginModeOnce sync.Once

// New constructs the gin engine and registers all routes.
func New(mgr *settings.Manager, st *store.Store, poller *worker.Poller) (*gin.Engine, error) {
	if err := mgr.Get().ValidateWebRoutes(); err != nil {
		return nil, err
	}
	ginModeOnce.Do(func() {
		gin.SetMode(gin.ReleaseMode)
	})

	r := gin.New()
	r.RedirectTrailingSlash = false
	r.RedirectFixedPath = false
	if err := r.SetTrustedProxies(mgr.Get().Server.TrustedProxies); err != nil {
		return nil, err
	}
	r.Use(gin.CustomRecoveryWithWriter(nil, recoverRequest))
	r.Use(contentSecurityPolicy)
	r.Use(func(c *gin.Context) {
		hdr := c.Writer.Header()
		hdr["Referrer-Policy"] = hdrReferrer
		hdr["X-Content-Type-Options"] = hdrNosniff
		hdr["X-Frame-Options"] = hdrDeny
		hdr["Permissions-Policy"] = hdrPermissions
		hdr["Cache-Control"] = hdrNoStore
		if isHTTPS(c, mgr.Get()) {
			hdr["Strict-Transport-Security"] = hdrHSTS
		}
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
		}
		c.Next()
	})
	r.Use(requestLogger())

	r.GET(appCSSURL, func(c *gin.Context) { serveAsset(c, "text/css; charset=utf-8", appCSS, appCSSGz) })
	r.GET(appJSURL, func(c *gin.Context) { serveAsset(c, "application/javascript; charset=utf-8", appJS, appJSGz) })

	brandFS, err := fs.Sub(staticFS, "static/brand")
	if err != nil {
		return nil, err
	}
	r.GET("/assets/brand/:file", func(c *gin.Context) {
		name := c.Param("file")
		if strings.Contains(name, "..") || !strings.HasSuffix(name, ".svg") {
			c.Status(http.StatusNotFound)
			return
		}
		data, readErr := fs.ReadFile(brandFS, name)
		if readErr != nil {
			c.Status(http.StatusNotFound)
			return
		}
		c.Header("Cache-Control", "public, max-age=86400")
		c.Data(http.StatusOK, "image/svg+xml; charset=utf-8", data)
	})

	cfg := mgr.Get()
	h := &Handlers{
		cfg:            mgr,
		st:             st,
		log:            slog.Default(),
		poller:         poller,
		broker:         newOrderBroker(),
		tg:             notify.NewTelegram(),
		selectionLimit: newWindowLimiter(time.Minute),
		readLimit:      newWindowLimiter(time.Minute),
		replays:        newWindowLimiter(75 * time.Second),
	}
	if poller != nil {
		poller.SetOrderUpdateHook(h.broker.PublishAll)
	}
	if cfg.AdminEnabled() {
		h.admin = newAdminAuth(cfg)
		if err := h.admin.loadEpoch(st); err != nil {
			return nil, err
		}
	}

	r.Use(h.warnUntrustedProxy)

	// ---- BEpusdt API ----
	r.POST("/api/v1/order/create-order", h.BEpusdtCreateOrder)
	r.POST("/api/v1/order/cancel-transaction", h.BEpusdtCancelOrder)
	r.POST("/api/v1/order/cancel-sync-status", h.CancelSyncHeartbeat)
	r.POST("/api/v1/order/cancel-sync-generation", h.CancelSyncGeneration)
	r.POST("/api/v1/order/cancellation-review", h.CancellationReviewStatus)

	// ---- Buyer Cashier ----
	r.GET("/pay/:trade_no", h.LimitPublicRead, h.CashierPage)
	r.GET("/api/order/status", h.LimitPublicRead, h.OrderStatus)
	r.GET("/api/order/events", h.LimitPublicRead, h.OrderEvents)
	r.POST("/api/order/payment", h.LimitPaymentSelection, h.SelectPayment)

	// ---- Operations ----
	r.GET("/healthz", h.Health)
	r.GET("/readyz", h.Ready)
	r.GET("/readyz/providers/:provider", h.ProviderReady)
	r.GET("/metrics", h.Metrics)
	r.GET("/", h.Index)

	// ---- Admin Console ----
	if cfg.AdminEnabled() {
		adminRoot := r.Group("/:admin_entry", func(c *gin.Context) {
			if "/"+c.Param("admin_entry") != mgr.Get().AdminPath() {
				c.AbortWithStatus(http.StatusNotFound)
				return
			}
			c.Set("admin_route", true)
			c.Next()
		})
		adminRoot.GET("/login", h.AdminLoginPage)
		adminRoot.POST("/login", h.AdminLoginSubmit)
		adminRoot.POST("/logout", h.AdminAuth(), h.AdminLogout)

		adm := adminRoot.Group("", h.AdminAuth())
		adm.GET("", h.AdminDashboard)
		adm.GET("/", h.AdminDashboard)
		adm.GET("/operations", h.AdminOperations)
		adm.GET("/orders", h.AdminOrders)
		adm.GET("/orders/:trade_no", h.AdminOrderDetail)
		adm.POST("/orders/:trade_no/close", h.AdminCloseOrder)
		adm.POST("/orders/:trade_no/retry-notify", h.AdminRetryNotify)
		adm.POST("/orders/:trade_no/reconcile", h.AdminReconcilePayment)
		adm.POST("/orders/:trade_no/rescan", h.AdminHistoricalScan)
		adm.POST("/orders/:trade_no/refund-record", h.AdminRecordRefund)
		adm.POST("/orders/:trade_no/dispute-review", h.AdminReviewDispute)
		adm.GET("/integration", h.AdminIntegration)
		adm.POST("/integration", h.AdminIntegrationReveal)
		adm.POST("/integration/token", h.AdminIntegrationReveal)
		adm.POST("/integration/reveal", h.AdminIntegrationReveal)
		adm.GET("/audit", h.AdminAudit)
		adm.GET("/settings", h.AdminSettings)
		adm.POST("/settings", h.AdminSettingsSave)
		adm.POST("/settings/telegram/test", h.AdminTelegramTest)
		adm.POST("/settings/token", h.AdminRotateToken)
		adm.POST("/settings/account", h.AdminAccountSave)
		adm.POST("/settings/site", h.AdminSiteSave)
		slog.Info("后台管理已启用")
	} else {
		slog.Warn("config.yaml 未配置 admin.password，后台管理未启用")
	}

	return r, nil
}

var (
	extURLMu    sync.RWMutex
	extURLCache = make(map[string]string, 64)
)

func externalURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	extURLMu.RLock()
	if cached, ok := extURLCache[raw]; ok {
		extURLMu.RUnlock()
		return cached
	}
	extURLMu.RUnlock()
	res := ""
	if u := httpx.ParseWebURL(raw); u != nil {
		res = u.String()
	}
	extURLMu.Lock()
	if len(extURLCache) >= 2048 {
		clear(extURLCache)
	}
	extURLCache[raw] = res
	extURLMu.Unlock()
	return res
}

func tradeLogRef(tradeNo string) string {
	sum := sha256.Sum256([]byte(tradeNo))
	return hex.EncodeToString(sum[:8])
}

func recoverRequest(c *gin.Context, _ any) {
	var pcs [32]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var stack []string
	for {
		frame, more := frames.Next()
		stack = append(stack, frame.Function+":"+strconv.Itoa(frame.Line))
		if !more {
			break
		}
	}
	slog.Error("HTTP 请求处理异常", "path", redactedPath(c), "stack", stack)
	c.AbortWithStatus(http.StatusInternalServerError)
}

func requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		if !slog.Default().Enabled(ctx, slog.LevelInfo) {
			c.Next()
			return
		}
		start := time.Now()
		c.Next()
		if c.Request.URL.Path == "/healthz" {
			return
		}
		slog.LogAttrs(ctx, slog.LevelInfo, "HTTP",
			slog.String("method", c.Request.Method),
			slog.String("path", redactedPath(c)),
			slog.Int("status", c.Writer.Status()),
			slog.String("ip", c.ClientIP()),
			slog.Duration("cost", time.Since(start)),
		)
	}
}

func redactedPath(c *gin.Context) string {
	if c.GetBool("admin_route") {
		return "/[admin]"
	}
	if pattern := c.FullPath(); pattern != "" {
		return pattern
	}
	return "/[unmatched]"
}
