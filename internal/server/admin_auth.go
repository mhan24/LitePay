package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"litepay/internal/config"
	"litepay/internal/store"
)

const (
	adminCookieName           = "lp_admin"
	adminCookiePath           = "/"
	adminReauthFailureMessage = "当前密码未通过验证，请核对后重试；若连续失败次数已达上限，请重新登录"

	adminOrdersMaxPage      = 100000
	adminUserAttemptLimit   = 6
	adminIPAttemptLimit     = 30
	adminGlobalAttemptLimit = 300
	adminMaxAttemptKeys     = 10000
	adminBcryptMaxBytes     = 72
	adminAttemptWindow      = 10 * time.Minute
	// Failed logins for the configured admin username from any address slow
	// every further attempt for that username. This slows distributed guessing
	// without a hard lockout that an attacker could use against the real admin.
	adminTargetDelayStep    = 250 * time.Millisecond
	adminTargetDelayMax     = 5 * time.Second
	adminEpochRetryInterval = 5 * time.Second
)

var errAdminEpochUnavailable = errors.New("后台会话版本不可用")

type adminSession struct {
	ID    string `json:"sid"`
	Epoch uint64 `json:"ep"`
	User  string `json:"u"`
	Exp   int64  `json:"e"`
	CSRF  string `json:"c"`
}

type adminAuth struct {
	user, pass     string
	key            []byte
	ttl            time.Duration
	mu             sync.Mutex
	epoch          uint64
	epochVal       atomic.Uint64
	epochRetryAt   time.Time
	st             *store.Store
	reauth         *adminAuth
	hardLimits     bool
	attempts       map[string]*loginAttempt
	ipAttempts     map[string]*loginAttempt
	globalCount    int
	globalInflight int
	globalUntil    time.Time
	targetFails    int
	targetUntil    time.Time
	sessMu         sync.RWMutex
	sessCache      map[string]adminSession
}

type loginAttempt struct {
	count, inflight int
	until           time.Time
}

func (h *Handlers) currentAdmin() *adminAuth {
	h.adminMu.Lock()
	defer h.adminMu.Unlock()
	cfg := h.C()
	ttl := adminSessionTTL(cfg)
	if h.admin == nil {
		h.admin = newAdminAuth(cfg)
		if h.st != nil {
			_ = h.admin.loadEpoch(h.st)
		}
	} else if h.admin.user != cfg.Admin.Username || h.admin.pass != cfg.Admin.Password || h.admin.ttl != ttl {
		next := newAdminAuth(cfg)
		h.admin.mu.Lock()
		next.epoch, next.st, next.epochRetryAt = h.admin.epoch, h.admin.st, h.admin.epochRetryAt
		next.epochVal.Store(next.epoch)
		h.admin.mu.Unlock()
		h.admin = next
	}
	return h.admin
}

func adminSessionTTL(cfg *config.Config) time.Duration {
	hours := cfg.Admin.SessionHours
	if cfg.Server.Production && hours > 72 {
		hours = 72
	}
	if hours <= 0 {
		hours = 12
	}
	return time.Duration(hours) * time.Hour
}

func newAdminAuth(cfg *config.Config) *adminAuth {
	seed := cfg.Admin.SessionSigningKey
	if seed == "" {
		seed = rand.Text()
	}
	mac := hmac.New(sha256.New, []byte(seed))
	mac.Write([]byte(cfg.Admin.Username + "\x00" + cfg.Admin.Password))
	a := &adminAuth{
		user: cfg.Admin.Username, pass: cfg.Admin.Password, key: mac.Sum(nil),
		ttl: adminSessionTTL(cfg), epoch: 1,
		attempts: map[string]*loginAttempt{}, ipAttempts: map[string]*loginAttempt{},
		sessCache: map[string]adminSession{},
	}
	a.epochVal.Store(1)
	return a
}

func (a *adminAuth) currentEpoch() uint64 {
	if ep := a.epochVal.Load(); ep != 0 {
		return ep
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.epoch == 0 && a.st != nil {
		_ = a.loadEpochLocked(a.st, false)
	}
	return a.epoch
}

func (a *adminAuth) loadEpoch(st *store.Store) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.loadEpochLocked(st, false)
}

func (a *adminAuth) loadEpochLocked(st *store.Store, bump bool) error {
	a.st = st
	if a.epoch == 0 && time.Now().Before(a.epochRetryAt) {
		return errAdminEpochUnavailable
	}
	epoch, err := st.AdminSessionEpoch(context.Background(), bump || a.epoch == 0)
	if err != nil {
		a.epoch, a.epochRetryAt = 0, time.Now().Add(adminEpochRetryInterval)
		a.epochVal.Store(0)
		slog.Error("加载或推进后台会话版本失败，后台会话暂不可用", "err", err)
		return err
	}
	a.epoch, a.epochRetryAt = epoch, time.Time{}
	a.epochVal.Store(epoch)
	return nil
}

func (a *adminAuth) bumpEpoch() (uint64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st != nil {
		if err := a.loadEpochLocked(a.st, true); err != nil {
			return 0, err
		}
	} else {
		a.epoch++
		a.epochVal.Store(a.epoch)
	}
	return a.epoch, nil
}

func (h *Handlers) reauthenticate(c *gin.Context) bool {
	a := h.currentAdmin()
	limiter := a.reauthLimiter()
	var sid, user string
	if s := adminSessionCtx(c); s != nil {
		sid, user = s.ID, s.User
	}
	allowed := sid != "" && limiter.allow(sid, user)
	if allowed && a.checkCredentials(user, c.PostForm("current_password")) {
		limiter.succeeded(sid, user)
		return true
	}
	exhausted := !allowed
	if allowed {
		limiter.failed(sid, user)
		exhausted = limiter.isExhausted(sid, user)
	}
	if exhausted {
		_, err := a.bumpEpoch()
		h.logger().Warn("后台密码重新验证达到上限，已吊销会话", "operator", user, "session_id", sid, "ip", c.ClientIP(), "err", err)
	}
	return false
}

func (a *adminAuth) reauthLimiter() *adminAuth {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reauth == nil {
		a.reauth = &adminAuth{hardLimits: true, attempts: map[string]*loginAttempt{}, ipAttempts: map[string]*loginAttempt{}}
	}
	return a.reauth
}

func (a *adminAuth) isExhausted(ip, user string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	_, key := adminAttemptKeys(ip, user)
	at := a.attempts[key]
	return (at != nil && !now.After(at.until) && at.count >= adminUserAttemptLimit) ||
		(!now.After(a.globalUntil) && a.globalCount >= adminGlobalAttemptLimit)
}

func (a *adminAuth) issue() (token, csrf string, err error) {
	epoch := a.currentEpoch()
	if epoch == 0 {
		return "", "", errAdminEpochUnavailable
	}
	var rawRand [32]byte
	if _, err := rand.Read(rawRand[:]); err != nil {
		return "", "", fmt.Errorf("生成后台会话随机数失败: %w", err)
	}
	sid, csrf := hex.EncodeToString(rawRand[:16]), hex.EncodeToString(rawRand[16:])
	payload, err := json.Marshal(adminSession{ID: sid, Epoch: epoch, User: a.user, Exp: time.Now().Add(a.ttl).Unix(), CSRF: csrf})
	if err != nil {
		return "", "", fmt.Errorf("生成后台会话失败: %w", err)
	}
	raw := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte(raw))
	return raw + "." + hex.EncodeToString(mac.Sum(nil)), csrf, nil
}

func (a *adminAuth) parse(token string) (*adminSession, bool) {
	epoch := a.currentEpoch()
	if epoch == 0 {
		return nil, false
	}
	now := time.Now().Unix()
	a.sessMu.RLock()
	cached, ok := a.sessCache[token]
	a.sessMu.RUnlock()
	if ok {
		if cached.Epoch == epoch && now < cached.Exp {
			return &cached, true
		}
		a.sessMu.Lock()
		delete(a.sessCache, token)
		a.sessMu.Unlock()
		return nil, false
	}
	raw, sig, ok := strings.Cut(token, ".")
	if !ok || raw == "" || sig == "" {
		return nil, false
	}
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte(raw))
	if subtle.ConstantTimeCompare([]byte(sig), []byte(hex.EncodeToString(mac.Sum(nil)))) != 1 {
		return nil, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, false
	}
	var s adminSession
	if err := json.Unmarshal(payload, &s); err != nil {
		return nil, false
	}
	if s.Epoch == 0 || s.ID == "" || s.CSRF == "" || s.User != a.user || s.Epoch != epoch || now >= s.Exp {
		return nil, false
	}
	a.sessMu.Lock()
	if len(a.sessCache) >= 64 {
		clear(a.sessCache)
	}
	a.sessCache[token] = s
	a.sessMu.Unlock()
	return &s, true
}

func constantTimeEqualSHA256(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

func (a *adminAuth) checkCredentials(user, pass string) bool {
	uOK := constantTimeEqualSHA256(user, a.user)
	var pOK bool
	if config.IsBcryptHash(a.pass) {
		pOK = len(pass) <= adminBcryptMaxBytes && bcrypt.CompareHashAndPassword([]byte(a.pass), []byte(pass)) == nil
	} else {
		pOK = constantTimeEqualSHA256(pass, a.pass)
	}
	return a.user != "" && a.pass != "" && uOK && pOK
}

func adminAttemptKeys(ip, user string) (string, string) {
	ip, user = strings.TrimSpace(ip), strings.TrimSpace(user)
	if len(user) > 64 {
		sum := sha256.Sum256([]byte(user))
		user = hex.EncodeToString(sum[:8])
	}
	return ip, ip + "\x00" + user
}

func ensureAttemptCapacity(entries map[string]*loginAttempt, key, protectSuffix string, now time.Time, hard bool) bool {
	if len(entries) < adminMaxAttemptKeys {
		return true
	}
	if _, exists := entries[key]; exists {
		return true
	}
	return evictIdleAttempt(entries, protectSuffix, now, hard)
}

func (a *adminAuth) allow(ip, user string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	ipKey, userKey := adminAttemptKeys(ip, user)
	now := time.Now()
	if now.After(a.globalUntil) {
		expired := func(_ string, at *loginAttempt) bool { return at.inflight == 0 && now.After(at.until) }
		maps.DeleteFunc(a.attempts, expired)
		maps.DeleteFunc(a.ipAttempts, expired)
		a.globalCount, a.globalUntil = a.globalInflight, now.Add(adminAttemptWindow)
	}
	if a.hardLimits && a.globalCount >= adminGlobalAttemptLimit {
		return false
	}
	_, adminSuffix := adminAttemptKeys("", a.user)
	if !ensureAttemptCapacity(a.attempts, userKey, adminSuffix, now, a.hardLimits) ||
		!ensureAttemptCapacity(a.ipAttempts, ipKey, "", now, a.hardLimits) {
		return false
	}
	if (a.hardLimits && attemptOverLimit(a.ipAttempts[ipKey], adminIPAttemptLimit, now)) ||
		attemptOverLimit(a.attempts[userKey], adminUserAttemptLimit, now) {
		return false
	}
	recordAttempt(a.ipAttempts, ipKey, now)
	recordAttempt(a.attempts, userKey, now)
	a.globalCount++
	a.globalInflight++
	return true
}

func attemptOverLimit(at *loginAttempt, limit int, now time.Time) bool {
	if at == nil {
		return false
	}
	if now.After(at.until) {
		return at.inflight >= limit
	}
	return at.count >= limit
}

func recordAttempt(entries map[string]*loginAttempt, key string, now time.Time) {
	at, ok := entries[key]
	if !ok {
		entries[key] = &loginAttempt{count: 1, inflight: 1, until: now.Add(adminAttemptWindow)}
		return
	}
	if now.After(at.until) {
		at.count, at.until = at.inflight+1, now.Add(adminAttemptWindow)
	} else {
		at.count++
	}
	at.inflight++
}

func evictIdleAttempt(entries map[string]*loginAttempt, protectSuffix string, now time.Time, expiredOnly bool) bool {
	victim, victimPri, victimCount := "", 3, 0
	var victimUntil time.Time
	for key, attempt := range entries {
		if attempt.inflight > 0 {
			continue
		}
		if now.After(attempt.until) {
			delete(entries, key)
			return true
		}
		if expiredOnly {
			continue
		}
		unprotected := protectSuffix == "" || !strings.HasSuffix(key, protectSuffix)
		if attempt.count == 1 && unprotected {
			delete(entries, key)
			return true
		}
		pri := 2
		if attempt.count < adminUserAttemptLimit {
			pri = 0
		} else if unprotected {
			pri = 1
		}
		if victim == "" || pri < victimPri || (pri == victimPri && (attempt.count < victimCount || (attempt.count == victimCount && attempt.until.Before(victimUntil)))) {
			victim, victimPri, victimCount, victimUntil = key, pri, attempt.count, attempt.until
		}
	}
	if victim == "" {
		return false
	}
	delete(entries, victim)
	return true
}

func (a *adminAuth) releaseAttempt(ip, user string, success bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ipKey, userKey := adminAttemptKeys(ip, user)
	a.globalInflight = max(0, a.globalInflight-1)
	if success && a.globalCount > a.globalInflight {
		a.globalCount--
	}
	if ipAt, ok := a.ipAttempts[ipKey]; ok {
		ipAt.inflight = max(0, ipAt.inflight-1)
		if success {
			if ipAt.count > ipAt.inflight {
				ipAt.count--
			}
			if ipAt.count == 0 {
				delete(a.ipAttempts, ipKey)
			}
		}
	}
	if a.user != "" && constantTimeEqualSHA256(strings.TrimSpace(user), a.user) {
		now := time.Now()
		switch {
		case success:
			a.targetFails = 0
		case now.After(a.targetUntil):
			a.targetFails, a.targetUntil = 1, now.Add(adminAttemptWindow)
		default:
			a.targetFails++
		}
	}
	if at, ok := a.attempts[userKey]; ok {
		at.inflight = max(0, at.inflight-1)
		if success {
			at.count = at.inflight
			if at.count == 0 {
				delete(a.attempts, userKey)
			}
		}
	}
}

func (a *adminAuth) succeeded(ip, user string) { a.releaseAttempt(ip, user, true) }
func (a *adminAuth) failed(ip, user string)    { a.releaseAttempt(ip, user, false) }

// targetDelay is the wait before a password check for user. It grows with
// the failed logins for the admin username across all source addresses.
func (a *adminAuth) targetDelay(user string) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.user == "" || time.Now().After(a.targetUntil) || !constantTimeEqualSHA256(strings.TrimSpace(user), a.user) {
		return 0
	}
	excess := a.targetFails - adminUserAttemptLimit
	if excess <= 0 {
		return 0
	}
	return min(time.Duration(excess)*adminTargetDelayStep, adminTargetDelayMax)
}

func (a *adminAuth) loginDelay(ip string) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	excess := 0
	if !now.After(a.globalUntil) {
		excess = max(0, a.globalCount-adminGlobalAttemptLimit+1)
	}
	if at := a.ipAttempts[strings.TrimSpace(ip)]; at != nil && !now.After(at.until) {
		excess = max(excess, at.count-adminIPAttemptLimit+1)
	}
	return time.Duration(min(excess, 50)) * 10 * time.Millisecond
}

func (h *Handlers) validAdminSession(c *gin.Context) (*adminSession, bool) {
	cookie := cookieValue(c.GetHeader("Cookie"), adminCookieName)
	if cookie == "" {
		return nil, false
	}
	return h.currentAdmin().parse(cookie)
}

func adminSessionCtx(c *gin.Context) *adminSession {
	if v, ok := c.Get("admin_sess"); ok {
		if s, ok := v.(*adminSession); ok && s != nil {
			return s
		}
	}
	return nil
}

func adminUser(c *gin.Context) string {
	if s := adminSessionCtx(c); s != nil {
		return s.User
	}
	return ""
}

func (h *Handlers) hasValidAdminSession(c *gin.Context) bool {
	_, ok := h.validAdminSession(c)
	return ok
}

func parseAdminForm(c *gin.Context, abort bool) bool {
	if c.Request.Body == nil {
		return true
	}
	err := parseRequestForm(c, 1<<20)
	if err == nil {
		return true
	}
	if abort {
		c.Abort()
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		c.String(http.StatusRequestEntityTooLarge, "提交内容超过 1 MiB，请精简表单内容后重试")
	} else {
		c.String(http.StatusBadRequest, "无法读取表单，请刷新页面后重试")
	}
	return false
}

func (h *Handlers) setAdminCookie(c *gin.Context, val string, maxAge int, path string) {
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(adminCookieName, val, maxAge, path, "", isHTTPS(c, h.C()), true)
}

func (h *Handlers) AdminAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		hdr := c.Writer.Header()
		hdr["X-Frame-Options"] = hdrDeny
		hdr["Cache-Control"] = hdrNoStore
		sess, ok := h.validAdminSession(c)
		if !ok {
			h.redirectLogin(c)
			return
		}
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead && c.Request.Method != http.MethodOptions {
			if !parseAdminForm(c, true) {
				return
			}
			token := c.PostForm("csrf")
			if token == "" {
				token = c.GetHeader("X-CSRF-Token")
			}
			if subtle.ConstantTimeCompare([]byte(token), []byte(sess.CSRF)) != 1 {
				c.Abort()
				c.String(http.StatusForbidden, "会话校验失败（CSRF），请返回并刷新页面后重试")
				return
			}
		}
		c.Set("admin_sess", sess)
		c.Next()
	}
}

func (h *Handlers) redirectLogin(c *gin.Context) {
	loginURL := h.adminURL("/admin/login")
	// Login resumes a page via GET. Action endpoints cannot be revisited this way.
	if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead {
		loginURL += "?next=" + url.QueryEscape(c.Request.URL.RequestURI())
	}
	if wantsJSON(c) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"ok": false, "redirect": loginURL, "message": "登录会话已失效，请重新登录"})
		return
	}
	c.Redirect(http.StatusSeeOther, loginURL)
	c.Abort()
}

func (h *Handlers) AdminLoginPage(c *gin.Context) {
	if h.hasValidAdminSession(c) {
		c.Redirect(http.StatusSeeOther, h.adminURL("/admin"))
		return
	}
	next := c.Query("next")
	if !safeAdminNext(next, h.C().AdminPath()) {
		next = ""
	}
	c.Header("Cache-Control", "no-store")
	h.renderApp(c, http.StatusOK, "admin_login", "管理员登录 · LitePay", gin.H{
		"next": next, "error": c.Query("err"), "site_name": "LitePay 网关控制台",
	})
}

func (h *Handlers) AdminLoginSubmit(c *gin.Context) {
	if !parseAdminForm(c, false) {
		return
	}
	auth, ip := h.currentAdmin(), c.ClientIP()
	user, pass, next := strings.TrimSpace(c.PostForm("username")), c.PostForm("password"), c.PostForm("next")
	failLogin := func(msg, nextParam string) {
		target := h.adminURL("/admin/login?err=") + url.QueryEscape(msg)
		if nextParam != "" && safeAdminNext(nextParam, h.C().AdminPath()) {
			target += "&next=" + url.QueryEscape(nextParam)
		}
		h.respondAdminAction(c, false, false, msg, target, nil)
	}

	sess, hasSession := h.validAdminSession(c)
	limiter, k1, k2 := auth, ip, user
	if hasSession {
		limiter, k1, k2 = auth.reauthLimiter(), sess.ID, sess.User
	}
	if !limiter.allow(k1, k2) {
		if hasSession {
			_, err := auth.bumpEpoch()
			h.logger().Warn("后台会话登录验证达到上限，已吊销会话", "operator", sess.User, "session_id", sess.ID, "ip", ip, "err", err)
			failLogin("验证次数已达上限，请重新登录管理后台", "")
		} else {
			h.logger().Warn("后台登录触发频控限制", "username", boundedLogText(user, 64), "ip", ip)
			failLogin("登录尝试过于频繁，请等待 10 分钟后再试", "")
		}
		return
	}
	if !hasSession {
		waitForRequest(c, max(auth.loginDelay(ip), auth.targetDelay(user)))
	}
	if !auth.checkCredentials(user, pass) {
		limiter.failed(k1, k2)
		if hasSession && limiter.isExhausted(k1, k2) {
			_, err := auth.bumpEpoch()
			h.logger().Warn("后台会话登录验证达到上限，已吊销会话", "operator", sess.User, "session_id", sess.ID, "ip", ip, "err", err)
		}
		h.logger().Warn("后台登录失败", "username", boundedLogText(user, 64), "ip", ip, "has_session", hasSession)
		failLogin("用户名或密码错误，请核对后重试", next)
		return
	}
	limiter.succeeded(k1, k2)

	token, _, err := auth.issue()
	if err != nil {
		if !errors.Is(err, errAdminEpochUnavailable) {
			slog.Error("创建后台会话失败", "err", err)
		}
		failLogin("暂时无法建立登录会话，请稍后重试", "")
		return
	}
	legacyCookiePath := h.C().AdminPath()
	if legacyCookiePath != adminCookiePath {
		// Older releases scoped the same cookie to the configurable admin path.
		// Replace it before publishing the root-scoped session used by /readyz.
		h.setAdminCookie(c, "", -1, legacyCookiePath)
	}
	h.setAdminCookie(c, token, int(auth.ttl.Seconds()), adminCookiePath)
	h.logger().Info("管理员登录成功", "operator", user, "ip", ip)
	if !safeAdminNext(next, h.C().AdminPath()) {
		next = h.adminURL("/admin")
	}
	h.respondAdminAction(c, true, false, "登录成功", next, nil)
}

func (h *Handlers) logoutAdmin(c *gin.Context, cookiePath string) {
	if _, err := h.currentAdmin().bumpEpoch(); err != nil {
		c.String(http.StatusInternalServerError, "无法结束当前登录会话，请稍后重试")
		return
	}
	h.logger().Info("管理员退出登录", "operator", adminUser(c), "ip", c.ClientIP())
	if cookiePath == "" {
		cookiePath = h.C().AdminPath()
	}
	h.setAdminCookie(c, "", -1, adminCookiePath)
	if cookiePath != "" && cookiePath != adminCookiePath {
		h.setAdminCookie(c, "", -1, cookiePath)
	}
	h.respondAdminAction(c, true, false, "已退出登录", h.adminURL("/admin/login"), map[string]any{"relogin": true})
}

func (h *Handlers) AdminLogout(c *gin.Context) { h.logoutAdmin(c, h.C().AdminPath()) }

func trustedProxyPeer(remote string, proxies []string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, raw := range proxies {
		raw = strings.TrimSpace(raw)
		if peer := net.ParseIP(raw); peer != nil && peer.Equal(ip) {
			return true
		}
		if _, network, err := net.ParseCIDR(raw); err == nil && network.Contains(ip) {
			return true
		}
	}
	return false
}

func (h *Handlers) warnUntrustedProxy(c *gin.Context) {
	if (c.GetHeader("X-Forwarded-For") != "" || c.GetHeader("X-Real-IP") != "") && !trustedProxyPeer(c.Request.RemoteAddr, h.C().Server.TrustedProxies) {
		h.proxyWarnOnce.Do(func() {
			slog.Warn("检测到未受信任对端的转发头，已忽略；反向代理部署请配置 server.trusted_proxies，否则客户端共用 IP 登录延迟桶")
		})
	}
	c.Next()
}
