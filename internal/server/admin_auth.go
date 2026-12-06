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
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"litepay/internal/config"
	"litepay/internal/store"
)

const (
	adminCookieName           = "lp_admin"
	adminReauthFailureMessage = "当前密码未通过验证，请核对后重试；若连续失败次数已达上限，请重新登录"

	adminOrdersMaxPage      = 100000
	adminUserAttemptLimit   = 6
	adminIPAttemptLimit     = 30
	adminGlobalAttemptLimit = 300
	adminMaxAttemptKeys     = 10000
	adminBcryptMaxBytes     = 72
	adminAttemptWindow      = 10 * time.Minute
	adminEpochRetryInterval = 5 * time.Second
)

var errAdminEpochUnavailable = errors.New("后台会话版本不可用")

// adminSession holds the signed session payload (Base64(JSON) + "." + HMAC).
type adminSession struct {
	ID    string `json:"sid"`
	Epoch uint64 `json:"ep"`
	User  string `json:"u"`
	Exp   int64  `json:"e"`
	CSRF  string `json:"c"`
}

type adminAuth struct {
	user string
	pass string
	key  []byte
	ttl  time.Duration

	mu             sync.Mutex
	epoch          uint64
	epochRetryAt   time.Time
	st             *store.Store
	reauth         *adminAuth
	hardLimits     bool
	attempts       map[string]*loginAttempt
	ipAttempts     map[string]*loginAttempt
	globalCount    int
	globalInflight int
	globalUntil    time.Time
}

type loginAttempt struct {
	count    int // reserved attempts, including requests still in flight
	inflight int
	until    time.Time
}

func (h *Handlers) currentAdmin() *adminAuth {
	h.adminMu.Lock()
	defer h.adminMu.Unlock()
	cfg := h.C()
	if h.admin == nil {
		h.admin = newAdminAuth(cfg)
		if h.st != nil {
			if err := h.admin.loadEpoch(h.st); err != nil {
				return h.admin
			}
		}
	} else if h.admin.user != cfg.Admin.Username || h.admin.pass != cfg.Admin.Password || h.admin.ttl != adminSessionTTL(cfg) {
		next := newAdminAuth(cfg)
		h.admin.mu.Lock()
		next.epoch, next.st, next.epochRetryAt = h.admin.epoch, h.admin.st, h.admin.epochRetryAt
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
	ttl := time.Duration(hours) * time.Hour
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	return ttl
}

func newAdminAuth(cfg *config.Config) *adminAuth {
	seed := cfg.Admin.SessionSigningKey
	if seed == "" {
		// An isolated handler without loaded settings only issues instance-local cookies.
		seed = rand.Text()
	}
	mac := hmac.New(sha256.New, []byte(seed))
	mac.Write([]byte(cfg.Admin.Username + "\x00" + cfg.Admin.Password))
	return &adminAuth{
		user:       cfg.Admin.Username,
		pass:       cfg.Admin.Password,
		key:        mac.Sum(nil),
		ttl:        adminSessionTTL(cfg),
		epoch:      1,
		attempts:   make(map[string]*loginAttempt),
		ipAttempts: make(map[string]*loginAttempt),
	}
}

func (a *adminAuth) currentEpoch() uint64 {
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

// The caller holds mu. Recovery advances the durable epoch so a failed revocation
// cannot revive cookies signed before storage failed.
func (a *adminAuth) loadEpochLocked(st *store.Store, bump bool) error {
	a.st = st
	if a.epoch == 0 && time.Now().Before(a.epochRetryAt) {
		return errAdminEpochUnavailable
	}
	epoch, err := st.AdminSessionEpoch(context.Background(), bump || a.epoch == 0)
	if err != nil {
		a.epoch = 0
		a.epochRetryAt = time.Now().Add(adminEpochRetryInterval)
		slog.Error("加载或推进后台会话版本失败，后台会话暂不可用", "err", err)
		return err
	}
	a.epoch, a.epochRetryAt = epoch, time.Time{}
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
	}
	return a.epoch, nil
}

// reauthenticate reserves by session ID and username, with a separate global budget.
func (h *Handlers) reauthenticate(c *gin.Context) bool {
	a := h.currentAdmin()
	limiter := a.reauthLimiter()
	sid, user := c.GetString("admin_sid"), c.GetString("admin_user")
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
		a.reauth = &adminAuth{hardLimits: true, attempts: make(map[string]*loginAttempt), ipAttempts: make(map[string]*loginAttempt)}
	}
	return a.reauth
}

func (a *adminAuth) isExhausted(ip, user string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	_, key := adminAttemptKeys(ip, user)
	attempt := a.attempts[key]
	userExhausted := attempt != nil && !now.After(attempt.until) && attempt.count >= adminUserAttemptLimit
	globalExhausted := !now.After(a.globalUntil) && a.globalCount >= adminGlobalAttemptLimit
	return userExhausted || globalExhausted
}

func (a *adminAuth) issue() (token, csrf string, err error) {
	epoch := a.currentEpoch()
	if epoch == 0 {
		return "", "", errAdminEpochUnavailable
	}
	sidBuf := make([]byte, 16)
	if _, err := rand.Read(sidBuf); err != nil {
		return "", "", fmt.Errorf("生成后台会话 ID 失败: %w", err)
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("生成后台会话随机数失败: %w", err)
	}
	sid := hex.EncodeToString(sidBuf)
	csrf = hex.EncodeToString(buf)

	s := adminSession{
		ID:    sid,
		Epoch: epoch,
		User:  a.user,
		Exp:   time.Now().Add(a.ttl).Unix(),
		CSRF:  csrf,
	}
	payload, err := json.Marshal(s)
	if err != nil {
		return "", "", fmt.Errorf("生成后台会话失败: %w", err)
	}
	raw := base64.RawURLEncoding.EncodeToString(payload)

	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte(raw))
	return raw + "." + hex.EncodeToString(mac.Sum(nil)), csrf, nil
}

func (a *adminAuth) parse(token string) (*adminSession, bool) {
	raw, sig, ok := strings.Cut(token, ".")
	if !ok || raw == "" || sig == "" {
		return nil, false
	}
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte(raw))
	want := hex.EncodeToString(mac.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(sig), []byte(want)) != 1 {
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
	if s.Epoch == 0 || s.ID == "" || s.CSRF == "" || s.User != a.user || s.Epoch != a.currentEpoch() {
		return nil, false
	}
	if time.Now().Unix() >= s.Exp {
		return nil, false
	}
	return &s, true
}

func constantTimeEqualSHA256(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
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
	ip = strings.TrimSpace(ip)
	user = strings.TrimSpace(user)
	if len(user) > 64 {
		sum := sha256.Sum256([]byte(user))
		user = hex.EncodeToString(sum[:8])
	}
	return ip, ip + "\x00" + user
}

func (a *adminAuth) allow(ip, user string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	ipKey, userKey := adminAttemptKeys(ip, user)

	now := time.Now()
	if now.After(a.globalUntil) {
		expired := func(_ string, at *loginAttempt) bool {
			return at.inflight == 0 && now.After(at.until)
		}
		maps.DeleteFunc(a.attempts, expired)
		maps.DeleteFunc(a.ipAttempts, expired)
		a.globalCount = a.globalInflight
		a.globalUntil = now.Add(adminAttemptWindow)
	}
	if a.hardLimits && a.globalCount >= adminGlobalAttemptLimit {
		return false
	}
	if len(a.attempts) >= adminMaxAttemptKeys {
		if _, exists := a.attempts[userKey]; !exists {
			_, adminSuffix := adminAttemptKeys("", a.user)
			if !evictIdleAttempt(a.attempts, adminSuffix, now, a.hardLimits) {
				return false
			}
		}
	}
	if len(a.ipAttempts) >= adminMaxAttemptKeys {
		if _, exists := a.ipAttempts[ipKey]; !exists {
			if !evictIdleAttempt(a.ipAttempts, "", now, a.hardLimits) {
				return false
			}
		}
	}

	ipAt, ipOK := a.ipAttempts[ipKey]
	if a.hardLimits && ipOK {
		ipCount := ipAt.count
		if now.After(ipAt.until) {
			ipCount = ipAt.inflight
		}
		if ipCount >= adminIPAttemptLimit {
			return false
		}
	}
	uAt, uOK := a.attempts[userKey]
	if uOK {
		uCount := uAt.count
		if now.After(uAt.until) {
			uCount = uAt.inflight
		}
		if uCount >= adminUserAttemptLimit {
			return false
		}
	}

	if !ipOK {
		a.ipAttempts[ipKey] = &loginAttempt{count: 1, inflight: 1, until: now.Add(adminAttemptWindow)}
	} else if now.After(ipAt.until) {
		ipAt.count = ipAt.inflight + 1
		ipAt.inflight++
		ipAt.until = now.Add(adminAttemptWindow)
	} else {
		ipAt.count++
		ipAt.inflight++
	}
	if !uOK {
		a.attempts[userKey] = &loginAttempt{count: 1, inflight: 1, until: now.Add(adminAttemptWindow)}
	} else if now.After(uAt.until) {
		uAt.count = uAt.inflight + 1
		uAt.inflight++
		uAt.until = now.Add(adminAttemptWindow)
	} else {
		uAt.count++
		uAt.inflight++
	}
	a.globalCount++
	a.globalInflight++
	return true
}

func evictIdleAttempt(entries map[string]*loginAttempt, protectSuffix string, now time.Time, expiredOnly bool) bool {
	victim := ""
	victimPri := 3
	var victimCount int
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
		if attempt.count == 1 && (protectSuffix == "" || !strings.HasSuffix(key, protectSuffix)) {
			delete(entries, key)
			return true
		}
		pri := 2
		switch {
		case attempt.count < adminUserAttemptLimit:
			pri = 0
		case protectSuffix == "" || !strings.HasSuffix(key, protectSuffix):
			pri = 1
		}
		if victim == "" || pri < victimPri || (pri == victimPri && (attempt.count < victimCount || (attempt.count == victimCount && attempt.until.Before(victimUntil)))) {
			victim = key
			victimPri = pri
			victimCount = attempt.count
			victimUntil = attempt.until
		}
	}
	if victim == "" {
		return false
	}
	delete(entries, victim)
	return true
}

func (a *adminAuth) succeeded(ip, user string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ipKey, userKey := adminAttemptKeys(ip, user)

	if a.globalInflight > 0 {
		a.globalInflight--
	}
	if a.globalCount > a.globalInflight {
		a.globalCount--
	}
	if ipAt, ok := a.ipAttempts[ipKey]; ok {
		if ipAt.inflight > 0 {
			ipAt.inflight--
		}
		if ipAt.count > ipAt.inflight {
			ipAt.count--
		}
		if ipAt.count == 0 {
			delete(a.ipAttempts, ipKey)
		}
	}
	at, ok := a.attempts[userKey]
	if !ok {
		return
	}
	if at.inflight > 0 {
		at.inflight--
	}
	at.count = at.inflight
	if at.count == 0 {
		delete(a.attempts, userKey)
	}
}

func (a *adminAuth) failed(ip, user string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ipKey, userKey := adminAttemptKeys(ip, user)

	if a.globalInflight > 0 {
		a.globalInflight--
	}
	if ipAt, ok := a.ipAttempts[ipKey]; ok && ipAt.inflight > 0 {
		ipAt.inflight--
	}
	if at, ok := a.attempts[userKey]; ok && at.inflight > 0 {
		at.inflight--
	}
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
	cookie, err := c.Cookie(adminCookieName)
	if err != nil || cookie == "" {
		return nil, false
	}
	return h.currentAdmin().parse(cookie)
}

func (h *Handlers) hasValidAdminSession(c *gin.Context) bool {
	_, ok := h.validAdminSession(c)
	return ok
}

// AdminAuth enforces admin session cookies and CSRF tokens on state-changing requests.
func (h *Handlers) AdminAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Frame-Options", "DENY")
		c.Header("Cache-Control", "no-store")

		cookie, err := c.Cookie(adminCookieName)
		if err != nil {
			h.redirectLogin(c)
			return
		}
		sess, ok := h.currentAdmin().parse(cookie)
		if !ok {
			h.redirectLogin(c)
			return
		}

		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead && c.Request.Method != http.MethodOptions {
			if c.Request.Body != nil {
				if err := parseRequestForm(c, 1<<20); err != nil {
					var maxErr *http.MaxBytesError
					c.Abort()
					if errors.As(err, &maxErr) {
						c.String(http.StatusRequestEntityTooLarge, "提交内容超过 1 MiB，请精简表单内容后重试")
					} else {
						c.String(http.StatusBadRequest, "无法读取表单，请刷新页面后重试")
					}
					return
				}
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

		c.Set("admin_sid", sess.ID)
		c.Set("admin_user", sess.User)
		c.Set("admin_csrf", sess.CSRF)
		c.Next()
	}
}

func (h *Handlers) redirectLogin(c *gin.Context) {
	next := c.Request.URL.RequestURI()
	loginURL := h.adminURL("/admin/login?next=") + url.QueryEscape(next)
	if wantsJSON(c) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"ok": false, "redirect": loginURL, "message": "登录会话已失效，请重新登录"})
		return
	}
	c.Redirect(http.StatusSeeOther, loginURL)
	c.Abort()
}

// AdminLoginPage GET /admin/login
func (h *Handlers) AdminLoginPage(c *gin.Context) {
	if cookie, err := c.Cookie(adminCookieName); err == nil {
		if _, ok := h.currentAdmin().parse(cookie); ok {
			c.Redirect(http.StatusSeeOther, h.adminURL("/admin"))
			return
		}
	}
	next := c.Query("next")
	if !safeAdminNext(next, h.C().AdminPath()) {
		next = ""
	}
	c.Header("Cache-Control", "no-store")
	h.renderApp(c, http.StatusOK, "admin_login", "管理员登录 · LitePay", gin.H{
		"next":      next,
		"error":     c.Query("err"),
		"site_name": "LitePay 网关控制台",
	})
}

// AdminLoginSubmit POST /admin/login
func (h *Handlers) AdminLoginSubmit(c *gin.Context) {
	if c.Request.Body != nil {
		if err := parseRequestForm(c, 1<<20); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				c.String(http.StatusRequestEntityTooLarge, "提交内容超过 1 MiB，请精简表单内容后重试")
			} else {
				c.String(http.StatusBadRequest, "无法读取表单，请刷新页面后重试")
			}
			return
		}
	}
	auth := h.currentAdmin()
	ip := c.ClientIP()
	user := strings.TrimSpace(c.PostForm("username"))
	pass := c.PostForm("password")
	next := c.PostForm("next")

	sess, hasSession := h.validAdminSession(c)
	var reauthLimiter *adminAuth
	if hasSession {
		reauthLimiter = auth.reauthLimiter()
		if !reauthLimiter.allow(sess.ID, sess.User) {
			_, err := auth.bumpEpoch()
			h.logger().Warn("后台会话登录验证达到上限，已吊销会话", "operator", sess.User, "session_id", sess.ID, "ip", ip, "err", err)
			msg := "验证次数已达上限，请重新登录管理后台"
			h.respondAdminAction(c, false, false, msg, h.adminURL("/admin/login?err=")+url.QueryEscape(msg), nil)
			return
		}
	} else if !auth.allow(ip, user) {
		h.logger().Warn("后台登录触发频控限制", "username", boundedLogText(user, 64), "ip", ip)
		msg := "登录尝试过于频繁，请等待 10 分钟后再试"
		h.respondAdminAction(c, false, false, msg, h.adminURL("/admin/login?err=")+url.QueryEscape(msg), nil)
		return
	}

	if !hasSession {
		waitForRequest(c, auth.loginDelay(ip))
	}
	if !auth.checkCredentials(user, pass) {
		if hasSession {
			reauthLimiter.failed(sess.ID, sess.User)
			if reauthLimiter.isExhausted(sess.ID, sess.User) {
				_, err := auth.bumpEpoch()
				h.logger().Warn("后台会话登录验证达到上限，已吊销会话", "operator", sess.User, "session_id", sess.ID, "ip", ip, "err", err)
			}
		} else {
			auth.failed(ip, user)
		}
		h.logger().Warn("后台登录失败", "username", boundedLogText(user, 64), "ip", ip, "has_session", hasSession)
		msg := "用户名或密码错误，请核对后重试"
		errTarget := h.adminURL("/admin/login?err=") + url.QueryEscape(msg)
		if safeAdminNext(next, h.C().AdminPath()) {
			errTarget += "&next=" + url.QueryEscape(next)
		}
		h.respondAdminAction(c, false, false, msg, errTarget, nil)
		return
	}
	if hasSession {
		reauthLimiter.succeeded(sess.ID, sess.User)
	} else {
		auth.succeeded(ip, user)
	}

	token, _, err := auth.issue()
	if err != nil {
		if !errors.Is(err, errAdminEpochUnavailable) {
			slog.Error("创建后台会话失败", "err", err)
		}
		msg := "暂时无法建立登录会话，请稍后重试"
		h.respondAdminAction(c, false, false, msg, h.adminURL("/admin/login?err=")+url.QueryEscape(msg), nil)
		return
	}
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(adminCookieName, token, int(auth.ttl.Seconds()), h.C().AdminPath(), "", isHTTPS(c, h.C()), true)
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
	h.logger().Info("管理员退出登录", "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	if cookiePath == "" {
		cookiePath = h.C().AdminPath()
	}
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(adminCookieName, "", -1, cookiePath, "", isHTTPS(c, h.C()), true)
	h.respondAdminAction(c, true, false, "已退出登录", h.adminURL("/admin/login"), map[string]any{"relogin": true})
}

// AdminLogout POST /admin/logout
func (h *Handlers) AdminLogout(c *gin.Context) {
	h.logoutAdmin(c, h.C().AdminPath())
}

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
