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
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	sqlite "github.com/glebarez/go-sqlite"
	"gorm.io/gorm"

	"litepay/internal/config"
	"litepay/internal/settings"
	"litepay/internal/store"
	"litepay/internal/worker"
)

// Handlers holds all runtime dependencies for HTTP routes.
type Handlers struct {
	readLimit      *windowLimiter
	selectionLimit *windowLimiter
	replays        *windowLimiter
	cfg            *settings.Manager
	st             *store.Store
	log            *slog.Logger
	proxyWarnOnce  sync.Once
	adminMu        sync.Mutex
	admin          *adminAuth
	poller         *worker.Poller
	viewMu         sync.RWMutex
	viewGen        uint64
	ordersJSON     map[store.OrderFilter]cachedOrdersJSON
	dashJSON       *cachedDashJSON
}

type cachedOrdersJSON struct {
	raw     json.RawMessage
	hasNext bool
}

type cachedScanFmt struct {
	lastSuccess, scannedUntil, lastError, pendingError string
}

type cachedDashJSON struct {
	orders, evidence, callbacks, ton, confirm, cancelQ json.RawMessage
	scans                                              map[string]cachedScanFmt
	cancelLastSuccess                                  string
}

func (h *Handlers) resetViewCacheLocked(gen uint64) {
	h.viewGen = gen
	h.ordersJSON = make(map[store.OrderFilter]cachedOrdersJSON, 16)
	h.dashJSON = nil
}

// C returns the current live configuration snapshot.
func (h *Handlers) C() *config.Config { return h.cfg.Get() }

func (h *Handlers) logger() *slog.Logger {
	if h.log != nil {
		return h.log
	}
	return slog.Default()
}

func (h *Handlers) renderError(c *gin.Context, status int, title, detail string) {
	h.renderApp(c, status, "buyer_error", title+" · LitePay", gin.H{
		"title":        title,
		"detail":       detail,
		"can_reselect": false,
	})
}

func (h *Handlers) Health(c *gin.Context) {
	if err := h.st.Ping(c.Request.Context()); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"ok": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// Ready uses the same provider admission policy as new payment instructions.
// Detailed providers, degraded flag and failure reasons are restricted to authenticated
// administrators or callers presenting the read-only readiness probe token.
func (h *Handlers) Ready(c *gin.Context) {
	ctx := c.Request.Context()
	cfg := h.C()
	detailed := h.canReadReadinessDetails(c)
	respondUnready := func(reason string, providers []providerHealth) {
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
		respondUnready("数据库暂不可用", nil)
		return
	}
	if cfg.Server.CancelSyncRequired {
		if h.paymentOperationsBlocked(c) {
			respondUnready("商城取消同步异常或心跳过期", nil)
			return
		}
	} else if health, err := h.st.IntegrationHealth(ctx); err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			respondUnready("取消同步健康状态暂不可用", nil)
			return
		}
	} else if health.Conflicts > 0 {
		respondUnready("商城取消同步存在未解决的已支付冲突", nil)
		return
	}

	states := h.providerHealths(c)
	available, failed := 0, 0
	for _, state := range states {
		if state.Ready {
			available++
		} else if state.Configured {
			failed++
		}
	}
	if available == 0 {
		respondUnready("无可用收款平台", states)
		return
	}
	if !detailed {
		c.JSON(http.StatusOK, gin.H{"ready": true})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "ready": true, "degraded": failed > 0, "providers": states})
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
