package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"litepay/internal/config"
	"litepay/internal/settings"
)

func TestSelectionEndpointRateLimitAndBoundedMemory(t *testing.T) {
	h := &Handlers{selectionLimit: newWindowLimiter(time.Minute)}
	r := gin.New()
	r.POST("/api/order/payment", h.LimitPaymentSelection, func(c *gin.Context) { c.JSON(200, gin.H{"code": 0}) })
	accepted := 0
	for range 1000 {
		req := httptest.NewRequest("POST", "/api/order/payment", strings.NewReader(url.Values{"trade_no": {"one-order"}, "provider": {"binance"}, "currency": {"USDT"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == 200 {
			accepted++
		} else if w.Code != 429 || w.Header().Get("Retry-After") == "" {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if accepted != 20 {
		t.Fatal("per-order endpoint limit missing", accepted)
	}
	now := time.Now()
	l := newWindowLimiter(time.Minute)
	for i := range maxWindowKeys {
		at := now
		if i > 0 {
			at = now.Add(time.Second)
		}
		if ok, _ := l.allow(string(rune(i)), 1, at); !ok {
			t.Fatal(i)
		}
	}
	if ok, _ := l.allow("overflow", 1, now.Add(time.Second)); !ok || len(l.entries) != maxWindowKeys {
		t.Fatal("full limiter refused a new client or grew without bound")
	}
	if _, kept := l.entries[string(rune(0))]; kept {
		t.Fatal("full limiter did not evict its oldest window")
	}
	if ok, retry := l.allow(string(rune(2)), 1, now.Add(30*time.Second)); ok || retry != 31 {
		t.Fatal("live entry lost its window", retry)
	}
	if ok, _ := l.allow("after-expiry", 1, now.Add(2*time.Minute)); !ok || len(l.entries) != 1 {
		t.Fatal("expired entries not reclaimed")
	}
}

func TestSignedRequestReplayWindow(t *testing.T) {
	h := &Handlers{replays: newWindowLimiter(75 * time.Second)}
	now := time.Now()
	body := map[string]interface{}{"signature": "first"}
	if !h.acceptSignedRequest("status", body, now) || !h.acceptSignedRequest("generation", body, now.Add(-time.Second)) {
		t.Fatal("different endpoints should have independent windows")
	}
	if h.acceptSignedRequest("generation", body, now.Add(74*time.Second)) {
		t.Fatal("out-of-order arrival shortened the replay window")
	}
	if !h.acceptSignedRequest("status", body, now.Add(75*time.Second)) {
		t.Fatal("signature should be reusable after the replay window expires")
	}
}

func TestSelectionLimiterNormalizesTradeNoWhitespaceAndNilGuards(t *testing.T) {
	h := &Handlers{selectionLimit: newWindowLimiter(time.Minute)}
	r := gin.New()
	r.POST("/api/order/payment", h.LimitPaymentSelection, func(c *gin.Context) { c.JSON(200, gin.H{"code": 0}) })

	variants := []string{"ws-order", " ws-order", "ws-order ", " ws-order ", "\tws-order\n"}
	accepted := 0
	for i := range 30 {
		no := variants[i%len(variants)]
		req := httptest.NewRequest(http.MethodPost, "/api/order/payment", strings.NewReader(url.Values{"trade_no": {no}, "provider": {"binance"}, "currency": {"USDT"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "198.51.100." + string(rune('1'+i%9)) + ":1234"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == http.StatusOK {
			accepted++
		} else if w.Code != http.StatusTooManyRequests {
			t.Fatalf("unexpected status %d: %s", w.Code, w.Body.String())
		}
	}
	if accepted != 20 {
		t.Fatalf("whitespace variants bypassed per-order rate limit: accepted=%d", accepted)
	}

	// Nil limiters and nil request body must not panic.
	nilH := &Handlers{}
	rNil := gin.New()
	rNil.GET("/api/order/status", nilH.LimitPublicRead, func(c *gin.Context) { c.JSON(200, gin.H{"code": 0}) })
	rNil.POST("/api/order/payment", nilH.LimitPaymentSelection, func(c *gin.Context) { c.JSON(200, gin.H{"code": 0}) })

	w := httptest.NewRecorder()
	rNil.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/order/status?order_id=abc", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with nil readLimit, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/order/payment", nil)
	req.Body = nil
	rNil.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 with nil selectionLimit and nil body, got %d", w.Code)
	}
}

func TestPublicReadLimitUsesTheOrderIDThatTheHandlerReads(t *testing.T) {
	h := &Handlers{readLimit: newWindowLimiter(time.Minute)}
	r := gin.New()
	r.GET("/api/order/status", h.LimitPublicRead, func(c *gin.Context) { c.String(200, queryParam(c, "order_id")) })
	limited := 0
	for i := range 100 {
		req := httptest.NewRequest("GET", "/api/order/status?order%5Fid=junk"+strconv.Itoa(i)+"&order_id=REAL", nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == 429 {
			limited++
		}
	}
	if limited != 40 {
		t.Fatal("per-order limit keyed on a different order_id than the handler reads", limited)
	}
}

func TestPublicReadRejectionsUseCashierFallbackForHTMLNavigation(t *testing.T) {
	h := &Handlers{cfg: settings.New(config.Default(), nil), readLimit: newWindowLimiter(time.Minute)}
	r := gin.New()
	r.GET("/pay/:trade_no", h.LimitPublicRead, func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/api/order/status", h.LimitPublicRead, func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"code": 0}) })

	request := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	long := strings.Repeat("x", maxOrderIDBytes+1)
	w := request("/pay/" + long)
	if w.Code != http.StatusBadRequest || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("invalid cashier link did not render the HTML fallback: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	env, detail := decodeBootstrapData[struct {
		Title     string `json:"title"`
		Detail    string `json:"detail"`
		Retryable bool   `json:"retryable"`
	}](t, w.Body.String())
	if env.Page != "buyer_error" || detail.Title == "" || detail.Retryable || !strings.Contains(detail.Detail, "订单号无效") {
		t.Fatalf("unexpected cashier error bootstrap: %+v %+v", env, detail)
	}

	for i := 0; i < 60; i++ {
		if w = request("/pay/rate-limited"); w.Code != http.StatusOK {
			t.Fatalf("request %d rejected before the limit: %d %s", i, w.Code, w.Body.String())
		}
	}
	w = request("/pay/rate-limited")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("limited cashier navigation did not render HTML: %d %q %s", w.Code, w.Header().Get("Retry-After"), w.Header().Get("Content-Type"))
	}
	env, detail = decodeBootstrapData[struct {
		Title     string `json:"title"`
		Detail    string `json:"detail"`
		Retryable bool   `json:"retryable"`
	}](t, w.Body.String())
	if env.Page != "buyer_error" || !detail.Retryable || !strings.Contains(detail.Detail, "过于频繁") {
		t.Fatalf("unexpected limited cashier bootstrap: %+v %+v", env, detail)
	}

	api := request("/api/order/status?order_id=" + long)
	if api.Code != http.StatusBadRequest || !strings.HasPrefix(api.Header().Get("Content-Type"), "application/json") ||
		!strings.Contains(api.Body.String(), `"code":1`) {
		t.Fatalf("API rejection changed response format: %d %q %s", api.Code, api.Header().Get("Content-Type"), api.Body.String())
	}
}
