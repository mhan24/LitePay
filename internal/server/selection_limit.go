package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type selectionWindow struct {
	count int
	until time.Time
}

const maxWindowKeys = 20_000

type windowLimiter struct {
	mu          sync.Mutex
	period      time.Duration
	entries     map[string]selectionWindow
	expiryOrder []string
}

func newWindowLimiter(period time.Duration) *windowLimiter {
	return &windowLimiter{period: period, entries: make(map[string]selectionWindow)}
}

func retrySeconds(until, now time.Time) int {
	return max(1, int((until.Sub(now)+time.Second-1)/time.Second))
}

func (l *windowLimiter) allow(key string, limit int, now time.Time) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.expiryOrder) > 0 {
		oldest := l.expiryOrder[0]
		if now.Before(l.entries[oldest].until) {
			break
		}
		delete(l.entries, oldest)
		l.expiryOrder[0] = ""
		l.expiryOrder = l.expiryOrder[1:]
	}
	window, exists := l.entries[key]
	if window.count >= limit {
		return false, retrySeconds(window.until, now)
	}
	if !exists {
		if len(l.entries) >= maxWindowKeys {
			// Evict the oldest window rather than refusing every new key:
			// refusing would let a few clients with made-up keys lock all
			// other buyers out of the cashier.
			delete(l.entries, l.expiryOrder[0])
			l.expiryOrder[0] = ""
			l.expiryOrder = l.expiryOrder[1:]
		}
		window.until = now.Add(l.period)
		if n := len(l.expiryOrder); n > 0 {
			// Concurrent callers may capture the time before taking this lock.
			// Keep expiry ordered without shortening any request's window.
			last := l.entries[l.expiryOrder[n-1]].until
			if window.until.Before(last) {
				window.until = last
			}
		}
		l.expiryOrder = append(l.expiryOrder, key)
	}
	window.count++
	l.entries[key] = window
	return true, 0
}

func parseRequestForm(c *gin.Context, maxMemory int64) error {
	ct := strings.ToLower(strings.TrimSpace(c.GetHeader("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		return c.Request.ParseMultipartForm(maxMemory)
	}
	return c.Request.ParseForm()
}

const maxOrderIDBytes = 128

func (h *Handlers) abortInvalidPublicRead(c *gin.Context, status int, title, detail string) {
	// The cashier URL is a browser navigation, so its errors use the same SPA
	// fallback as CashierPage itself. API clients keep the compact JSON error.
	if c.FullPath() == "/pay/:trade_no" {
		if status == http.StatusTooManyRequests {
			h.renderRetryableError(c, status, title, detail)
		} else {
			h.renderError(c, status, title, detail)
		}
		c.Abort()
		return
	}
	c.AbortWithStatusJSON(status, gin.H{"code": 1, "msg": detail})
}

func (h *Handlers) LimitPublicRead(c *gin.Context) {
	no := c.Param("trade_no")
	if no == "" {
		// Read the value the same way as OrderStatus, so the limit and the
		// length check apply to the order number that the handler looks up.
		no = queryParam(c, "order_id")
	}
	if len(no) > maxOrderIDBytes {
		h.abortInvalidPublicRead(c, http.StatusBadRequest, "付款链接无效", "付款链接中的订单号无效，请从商城订单页重新打开收银台")
		return
	}
	if h.readLimit == nil {
		c.Next()
		return
	}
	ip, now := c.ClientIP(), time.Now()
	for _, rule := range []struct {
		key   string
		limit int
	}{{"read-ip:" + ip, 3000}, {"read-order:" + ip + ":" + no, 60}} {
		if ok, retry := h.readLimit.allow(rule.key, rule.limit, now); !ok {
			c.Header("Retry-After", strconv.Itoa(retry))
			h.abortInvalidPublicRead(c, http.StatusTooManyRequests, "查询过于频繁", "查询订单状态过于频繁，请稍后再试")
			return
		}
	}
	c.Next()
}

func (h *Handlers) LimitPaymentSelection(c *gin.Context) {
	reject := func(seconds int) {
		c.Header("Retry-After", strconv.Itoa(seconds))
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"code": 1, "msg": "选择付款方式过于频繁，请稍后再试"})
	}
	if h.selectionLimit != nil {
		if ok, retry := h.selectionLimit.allow("ip:"+c.ClientIP(), 120, time.Now()); !ok {
			reject(retry)
			return
		}
	}
	if c.Request.Body != nil {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	}
	if err := parseRequestForm(c, 64<<10); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"code": 1, "msg": "提交的付款信息过长，请刷新收银台后重新选择"})
			return
		}
		c.AbortWithStatusJSON(400, gin.H{"code": 1, "msg": "无法读取提交的付款方式，请刷新收银台后重新选择"})
		return
	}
	no := strings.TrimSpace(c.PostForm("trade_no"))
	if no == "" || len(no) > maxOrderIDBytes {
		c.AbortWithStatusJSON(400, gin.H{"code": 1, "msg": "付款链接中的订单号无效，请从商城订单页重新打开收银台"})
		return
	}
	if h.selectionLimit != nil {
		if ok, retry := h.selectionLimit.allow("order:"+no, 20, time.Now()); !ok {
			reject(retry)
			return
		}
	}
	c.Next()
}
