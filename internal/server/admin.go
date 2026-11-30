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
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"litepay/internal/amount"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/store"
)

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

// -----------------------------------------------------------------------------
// 会话与鉴权
// -----------------------------------------------------------------------------

const adminCookieName = "lp_admin"
const adminPasswordCheckMessage = "当前密码未通过验证。请核对密码。若验证次数已达上限，请重新登录"

var errAdminEpochUnavailable = errors.New("后台会话版本不可用")

const (
	adminOrdersMaxPage      = 100000
	adminUserAttemptLimit   = 6
	adminIPAttemptLimit     = 30
	adminGlobalAttemptLimit = 300
	adminMaxAttemptKeys     = 10000
	adminBcryptMaxBytes     = 72
	adminAttemptWindow      = 10 * time.Minute
	adminEpochRetryInterval = 5 * time.Second
)

// adminSession 会话载荷（Base64(JSON) + "." + HMAC 签名）。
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
		_ = a.loadEpochLocked(a.st, false) // Failure stays closed; the helper limits retries and logs.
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

// issue 生成新会话 token 与 CSRF token。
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

// parse 校验并解析会话。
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

// checkCredentials verifies the configured password using its stored format.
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

// allow reserves attempts atomically; login IP/global budgets delay, while reauthentication uses hard limits.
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
		// A single completed attempt on another identity is already a lowest-priority victim.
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

// succeeded 清除已成功登录 (IP, 用户名) 的失败计数，同时保留其他并发请求的预留。
// failed 保留本次失败尝试，直到 10 分钟窗口结束。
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
	// A successful login clears earlier failures for this (IP, user), while
	// requests still in flight remain counted.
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

// AdminAuth 后台鉴权中间件。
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

		// CSRF：所有写操作必须携带会话内的 token
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead && c.Request.Method != http.MethodOptions {
			if c.Request.Body != nil {
				if err := parseRequestForm(c, 1<<20); err != nil {
					var maxErr *http.MaxBytesError
					c.Abort()
					if errors.As(err, &maxErr) {
						c.String(http.StatusRequestEntityTooLarge, "提交内容超过 1 MiB。请减少表单内容后重新提交")
					} else {
						c.String(http.StatusBadRequest, "无法读取表单。请刷新页面后重新提交")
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
				c.String(http.StatusForbidden, "会话校验失败（CSRF）。请返回表单，刷新后重新提交")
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
	c.Redirect(http.StatusSeeOther, h.adminURL("/admin/login?next=")+url.QueryEscape(next))
	c.Abort()
}

// -----------------------------------------------------------------------------
// 页面数据结构
// -----------------------------------------------------------------------------

// AdminBase 所有后台页面共用的头部数据。
type AdminBase struct {
	Active       string
	User         string
	CSRF         string
	Flash        string
	FlashOK      bool
	FlashWarn    bool
	ProxyWarning bool
	Title        string
}

func (h *Handlers) adminBase(c *gin.Context, active, title string) AdminBase {
	flash := c.Query("msg")
	cfg := h.C()
	return AdminBase{
		Active:       active,
		Title:        title,
		User:         c.GetString("admin_user"),
		CSRF:         c.GetString("admin_csrf"),
		Flash:        flash,
		FlashOK:      c.Query("t") != "err",
		FlashWarn:    c.Query("t") == "warn",
		ProxyWarning: cfg.Server.Production && len(cfg.Server.TrustedProxies) == 0,
	}
}

// -----------------------------------------------------------------------------
// 登录 / 退出
// -----------------------------------------------------------------------------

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
	renderHTML(c, http.StatusOK, "admin_login.html", gin.H{
		"Next":     next,
		"Error":    c.Query("err"),
		"SiteName": "LitePay 管理后台",
	})
}

// AdminLoginSubmit POST /admin/login
func (h *Handlers) AdminLoginSubmit(c *gin.Context) {
	if c.Request.Body != nil {
		if err := parseRequestForm(c, 1<<20); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				c.String(http.StatusRequestEntityTooLarge, "提交内容超过 1 MiB。请减少表单内容后重新提交")
			} else {
				c.String(http.StatusBadRequest, "无法读取表单。请刷新页面后重新提交")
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
			c.Redirect(http.StatusSeeOther, h.adminURL("/admin/login?err=")+url.QueryEscape("验证次数已达上限。请重新登录管理后台"))
			return
		}
	} else if !auth.allow(ip, user) {
		h.logger().Warn("后台登录触发频控限制", "username", boundedLogText(user, 64), "ip", ip)
		c.Redirect(http.StatusSeeOther, h.adminURL("/admin/login?err=")+url.QueryEscape("登录尝试过于频繁。请等待 10 分钟再登录"))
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
			// Attempts are reserved atomically in allow, including concurrent requests.
			auth.failed(ip, user)
		}
		h.logger().Warn("后台登录失败", "username", boundedLogText(user, 64), "ip", ip, "has_session", hasSession)
		errTarget := h.adminURL("/admin/login?err=") + url.QueryEscape("用户名或密码有误。请核对后重新登录")
		if safeAdminNext(next, h.C().AdminPath()) {
			errTarget += "&next=" + url.QueryEscape(next)
		}
		c.Redirect(http.StatusSeeOther, errTarget)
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
		c.Redirect(http.StatusSeeOther, h.adminURL("/admin/login?err=")+url.QueryEscape("暂时无法建立登录会话。请稍后再登录"))
		return
	}
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(adminCookieName, token, int(auth.ttl.Seconds()), h.C().AdminPath(), "", isHTTPS(c, h.C()), true)
	h.logger().Info("管理员登录成功", "operator", user, "ip", ip)

	if !safeAdminNext(next, h.C().AdminPath()) {
		next = h.adminURL("/admin")
	}
	c.Redirect(http.StatusSeeOther, next)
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
	c.Redirect(http.StatusSeeOther, h.adminURL("/admin/login"))
}

// AdminLogout POST /admin/logout
func (h *Handlers) AdminLogout(c *gin.Context) {
	h.logoutAdmin(c, h.C().AdminPath())
}

// -----------------------------------------------------------------------------
// 概览
// -----------------------------------------------------------------------------

// AdminSettings GET /admin/settings
func (h *Handlers) AdminSettings(c *gin.Context) {
	cfg := h.C()
	updated := h.cfg.UpdatedAt(c.Request.Context())
	providerOrder := cfg.OrderedProviders()

	renderHTML(c, http.StatusOK, "admin_settings.html", gin.H{
		"Base":               h.adminBase(c, "settings", "设置"),
		"HasSaved":           !updated.IsZero(),
		"UpdatedAt":          updated.Format("2006-01-02 15:04:05"),
		"Cfg":                cfg,
		"PendingNotifyCount": h.pendingNotifyCount(c),
		"CanRotateToken":     !cfg.Server.Production || cfg.Server.MerchantKeyVersions,
		"KnownCurrencies":    []string{"USDT", "USDC"},
		"BinanceCurrencies":  cfg.ProviderCurrencies(config.ProviderBinance),
		"OKXCurrencies":      cfg.ProviderCurrencies(config.ProviderOKX),
		"BybitCurrencies":    cfg.ProviderCurrencies(config.ProviderBybit),
		"BitgetCurrencies":   cfg.ProviderCurrencies(config.ProviderBitget),
		"DelaysJoined":       joinInts(cfg.Notify.RetryDelays),
		"BEpusdtKeyMask":     maskSecret(cfg.BEpusdt.APIToken),
		"BinanceKey":         maskSecret(cfg.Binance.APIKey),
		"BinanceOn":          cfg.BinanceEnabled(),
		"OKXOn":              cfg.OKXEnabled(),
		"BybitOn":            cfg.BybitEnabled(),
		"BitgetOn":           cfg.BitgetEnabled(),
		"CollectionOn":       cfg.AnyProviderEnabled(),
		"ProviderOrder":      providerOrder,
		"ProviderOrderCSV":   strings.Join(providerOrder, ","),
		"ProviderNames":      map[string]string{config.ProviderBinance: "币安 · Binance", config.ProviderOKX: "欧易 · OKX", config.ProviderBybit: "Bybit", config.ProviderBitget: "Bitget"},
		"OKXKey":             maskSecret(cfg.OKX.APIKey),
		"BybitKey":           maskSecret(cfg.Bybit.APIKey),
		"BitgetKey":          maskSecret(cfg.Bitget.APIKey),
	})
}

// AdminSettingsSave POST /admin/settings
func (h *Handlers) AdminSettingsSave(c *gin.Context) {
	p, errs := parseSettingsForm(c, h.C())
	destination := h.adminURL("/admin/settings?msg=")
	scope := c.PostForm("settings_scope")
	for _, valid := range []string{"binance", "okx", "bybit", "bitget", "checkout", "orders", "merchant"} {
		if scope == valid {
			destination = h.adminURL("/admin/settings?view=" + scope + "&msg=")
			break
		}
	}
	if len(errs) > 0 {
		c.Redirect(http.StatusSeeOther, destination+url.QueryEscape(strings.Join(errs, "；"))+"&t=err")
		return
	}

	// Deployment controls (notify_hosts, base_url, production) are startup-only;
	// parseSettingsForm never exposes them as editable settings.
	sensitive := p.BinanceAPIKey != nil || p.BinanceAPISecret != nil || p.OKXAPIKey != nil || p.OKXAPISecret != nil || p.OKXPassphrase != nil || p.BybitAPIKey != nil || p.BybitAPISecret != nil || p.BitgetAPIKey != nil || p.BitgetAPISecret != nil || p.BitgetPassphrase != nil ||
		p.BinanceUID != nil || p.OKXUID != nil || p.BybitUID != nil || p.BitgetUID != nil
	if sensitive && !h.reauthenticate(c) {
		c.Redirect(http.StatusSeeOther, destination+url.QueryEscape(adminPasswordCheckMessage)+"&t=err")
		return
	}

	operator := c.GetString("admin_user")
	checks, err := h.cfg.UpdateWithVerification(c.Request.Context(), p, operator)
	if err != nil {
		c.Redirect(http.StatusSeeOther, destination+url.QueryEscape(err.Error())+"&t=err")
		return
	}

	h.logger().Info("后台配置已更新", "operator", operator, "scope", scope, "sensitive", sensitive, "ip", c.ClientIP())
	if p.VerifyAccounts {
		message, partial := verificationMessage(checks)
		suffix := ""
		if partial {
			suffix = "&t=warn"
		}
		c.Redirect(http.StatusSeeOther, destination+url.QueryEscape(message)+suffix)
		return
	}
	c.Redirect(http.StatusSeeOther, destination+url.QueryEscape("已保存本组设置"))
}

func verificationMessage(checks []settings.AccountVerification) (string, bool) {
	names := map[string]string{config.ProviderBinance: "Binance", config.ProviderOKX: "OKX", config.ProviderBybit: "Bybit", config.ProviderBitget: "Bitget"}
	parts := []string{"收款配置已保存"}
	partial := false
	for _, check := range checks {
		name := names[check.Provider]
		if check.Verified {
			parts = append(parts, name+" 收款账户已核验")
			continue
		}
		partial = true
		detail := " 收款账户未核验"
		if len(check.Missing) > 0 {
			detail += "，缺少：" + strings.Join(check.Missing, "、")
		}
		parts = append(parts, name+detail)
	}
	return strings.Join(parts, "。"), partial
}

// AdminAccountSave updates credentials after reauthentication.
func (h *Handlers) AdminAccountSave(c *gin.Context) {
	fail := func(msg string) {
		c.Redirect(http.StatusSeeOther, h.adminURL("/admin/settings?view=account&msg=")+url.QueryEscape(msg)+"&t=err")
	}
	if !h.reauthenticate(c) {
		fail(adminPasswordCheckMessage)
		return
	}

	user := strings.TrimSpace(c.PostForm("admin_username"))
	pass := c.PostForm("new_password")
	if user == "" || utf8.RuneCountInString(user) > 64 {
		fail("请输入用户名，最多 64 个字符")
		return
	}
	p := settings.Patch{AdminUsername: &user}
	if pass != "" {
		if strings.TrimSpace(pass) == "" || utf8.RuneCountInString(pass) < 12 || len(pass) > adminBcryptMaxBytes {
			fail("请输入至少 12 个字符的新密码，总长不超过 72 字节，且至少含一个非空白字符")
			return
		}
		if pass != c.PostForm("confirm_password") {
			fail("两次填写的新密码不同。请重新填写并确认")
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
		if err != nil {
			fail("暂时无法保存新密码。请稍后再试")
			return
		}
		value := string(hash)
		p.AdminPasswordHash = &value
	}
	operator := c.GetString("admin_user")
	if err := h.cfg.Update(c.Request.Context(), p, operator); err != nil {
		fail(err.Error())
		return
	}
	h.logger().Warn("管理员账号或密码已更新", "operator", operator, "new_username", user, "password_changed", pass != "", "ip", c.ClientIP())
	h.logoutAdmin(c, "")
}

// AdminSiteSave changes the public redirect and admin entry after reauthentication.
func (h *Handlers) AdminSiteSave(c *gin.Context) {
	fail := func(msg string) {
		c.Redirect(http.StatusSeeOther, h.adminURL("/admin/settings?view=account&msg=")+url.QueryEscape(msg)+"&t=err")
	}
	if !h.reauthenticate(c) {
		fail(adminPasswordCheckMessage)
		return
	}

	root := strings.TrimSpace(c.PostForm("admin_path"))
	storeURL := strings.TrimSpace(c.PostForm("store_url"))
	if root == "" {
		fail("后台入口不能为空。请输入以 / 开头的路径")
		return
	}
	oldRoot := h.C().AdminPath()
	operator := c.GetString("admin_user")
	if err := h.cfg.Update(c.Request.Context(), settings.Patch{AdminPath: &root, StoreURL: &storeURL}, operator); err != nil {
		fail(err.Error())
		return
	}
	h.logger().Warn("后台访问入口或跳转地址已更新", "operator", operator, "admin_path_changed", oldRoot != root, "ip", c.ClientIP())
	h.logoutAdmin(c, oldRoot)
}

// AdminRotateToken POST /admin/settings/token —— 服务端生成新 Token，
// 跳转后的接入页展示脱敏值，查看完整值仍需重新验证。
func (h *Handlers) AdminRotateToken(c *gin.Context) {
	if !h.reauthenticate(c) {
		c.String(http.StatusForbidden, adminPasswordCheckMessage)
		return
	}

	operator := c.GetString("admin_user")
	_, err := h.cfg.RotateAPIToken(c.Request.Context(), operator)
	if err != nil {
		c.Redirect(http.StatusSeeOther,
			h.adminURL("/admin/integration?msg=")+url.QueryEscape(err.Error())+"&t=err")
		return
	}
	h.logger().Warn("BEpusdt API Token 已轮换", "operator", operator, "ip", c.ClientIP())
	c.Redirect(http.StatusSeeOther,
		h.adminURL("/admin/integration?msg=")+url.QueryEscape("已生成新 API Token。请用新 Token 签名后续下单请求，并保留原密钥验证历史订单回调")+
			"&token_rotated=1")
}

// parseSettingsForm 解析设置表单，返回补丁与校验错误。
func parseSettingsForm(c *gin.Context, cfg *config.Config) (settings.Patch, []string) {
	scope := c.PostForm("settings_scope")
	p := settings.Patch{}
	var errs []string
	text := func(key string, secret bool) *string {
		raw, exists := c.GetPostForm(key)
		if !exists {
			return nil
		}
		raw = strings.TrimSpace(raw)
		if secret && raw == "" {
			return nil
		}
		return &raw
	}
	// An unchanged receiver echoed by a form must not undo another administrator's concurrent change.
	receiver := func(key, current string) *string {
		value := text(key, false)
		if value != nil && *value == current {
			return nil
		}
		return value
	}
	integer := func(key, label string, low, high int) *int {
		raw := strings.TrimSpace(c.PostForm(key))
		if raw == "" {
			return nil
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < low || n > high {
			errs = append(errs, fmt.Sprintf("请为「%s」填写 %d 至 %d 的整数", label, low, high))
			return nil
		}
		return &n
	}
	money := func(key, label string) *string {
		raw := strings.TrimSpace(c.PostForm(key))
		if raw == "" {
			return nil
		}
		if _, err := amount.Parse(raw); err != nil {
			errs = append(errs, label+"填写有误："+err.Error())
			return nil
		}
		return &raw
	}
	currencies := func(key string) *[]string {
		v := c.PostFormArray(key)
		if v == nil {
			v = []string{}
		}
		return &v
	}
	clear := c.PostForm("clear_section") == "on"
	empty := ""
	none := []string{}
	defaults := config.Default()
	switch scope {
	case config.ProviderBinance:
		p.BinanceUID = receiver("binance_uid", cfg.Checkout.Binance.UID)
		p.BinanceRegisterURL = text("binance_register_url", false)
		p.BinanceAPIKey = text("binance_api_key", true)
		p.BinanceAPISecret = text("binance_api_secret", true)
		p.BinanceCurrencies = currencies("binance_currencies")
		p.BinancePollInterval = integer("binance_poll_interval", "到账查询间隔（秒）", 2, 60)
		p.BinanceLookback = integer("binance_lookback", "回看窗口（分钟）", 1, 60)
		if clear {
			p.BinanceUID = &empty
			p.BinanceRegisterURL = &empty
			p.BinanceAPIKey = &empty
			p.BinanceAPISecret = &empty
			p.BinanceCurrencies = &none
			p.BinancePollInterval = &defaults.Binance.PollInterval
			p.BinanceLookback = &defaults.Binance.LookbackBuffer
			errs = nil
		}
	case config.ProviderOKX:
		p.OKXUID = receiver("okx_uid", cfg.Checkout.OKX.UID)
		p.OKXRegisterURL = text("okx_register_url", false)
		p.OKXAPIKey = text("okx_api_key", true)
		p.OKXAPISecret = text("okx_api_secret", true)
		p.OKXPassphrase = text("okx_passphrase", true)
		p.OKXCurrencies = currencies("okx_currencies")
		p.OKXPollInterval = integer("okx_poll_interval", "到账查询间隔（秒）", 2, 60)
		p.OKXLookback = integer("okx_lookback", "回看窗口（分钟）", 1, 60)
		if clear {
			p.OKXUID = &empty
			p.OKXRegisterURL = &empty
			p.OKXAPIKey = &empty
			p.OKXAPISecret = &empty
			p.OKXPassphrase = &empty
			p.OKXCurrencies = &none
			p.OKXPollInterval = &defaults.OKX.PollInterval
			p.OKXLookback = &defaults.OKX.LookbackBuffer
			errs = nil
		}
	case config.ProviderBybit:
		p.BybitUID = receiver("bybit_uid", cfg.Checkout.Bybit.UID)
		p.BybitRegisterURL = text("bybit_register_url", false)
		p.BybitAPIKey = text("bybit_api_key", true)
		p.BybitAPISecret = text("bybit_api_secret", true)
		p.BybitCurrencies = currencies("bybit_currencies")
		p.BybitPollInterval = integer("bybit_poll_interval", "到账查询间隔（秒）", 2, 60)
		p.BybitLookback = integer("bybit_lookback", "回看窗口（分钟）", 1, 60)
		if clear {
			p.BybitUID = &empty
			p.BybitRegisterURL = &empty
			p.BybitAPIKey = &empty
			p.BybitAPISecret = &empty
			p.BybitCurrencies = &none
			p.BybitPollInterval = &defaults.Bybit.PollInterval
			p.BybitLookback = &defaults.Bybit.LookbackBuffer
			errs = nil
		}
	case config.ProviderBitget:
		p.BitgetUID = receiver("bitget_uid", cfg.Checkout.Bitget.UID)
		p.BitgetRegisterURL = text("bitget_register_url", false)
		p.BitgetAPIKey = text("bitget_api_key", true)
		p.BitgetAPISecret = text("bitget_api_secret", true)
		p.BitgetPassphrase = text("bitget_passphrase", true)
		p.BitgetCurrencies = currencies("bitget_currencies")
		p.BitgetPollInterval = integer("bitget_poll_interval", "到账查询间隔（秒）", 2, 60)
		p.BitgetLookback = integer("bitget_lookback", "回看窗口（分钟）", 1, 60)
		if clear {
			p.BitgetUID = &empty
			p.BitgetRegisterURL = &empty
			p.BitgetAPIKey = &empty
			p.BitgetAPISecret = &empty
			p.BitgetPassphrase = &empty
			p.BitgetCurrencies = &none
			p.BitgetPollInterval = &defaults.Bitget.PollInterval
			p.BitgetLookback = &defaults.Bitget.LookbackBuffer
			errs = nil
		}
	case "checkout":
		p.CheckoutNote = text("checkout_note", false)
		rawOrder := strings.TrimSpace(c.PostForm("provider_order"))
		if rawOrder != "" {
			parts := strings.Split(rawOrder, ",")
			normalized := config.NormalizeProviderOrder(parts)
			p.ProviderOrder = &normalized
		}
	case "orders":
		p.OrderExpireMinutes = integer("order_expire_minutes", "订单有效期（分钟）", 1, 1440)
		p.OrderAmountStep = money("order_amount_step", "金额步长")
		p.OrderMaxOffset = integer("order_max_offset", "最大尾差档位", 1, 900)
		p.OrderMinAmount = money("order_min_amount", "最低应付金额")
		p.OrderSlotGrace = integer("order_slot_grace", "过期宽限期（秒）", 0, 3600)
		p.OrderAmountPrecision = integer("order_amount_precision", "应付金额小数位", 2, 6)
	case "merchant":
		value := c.PostForm("bepusdt_reselect") == "on"
		p.BEpusdtReselect = &value
		raw := strings.TrimSpace(c.PostForm("notify_retry_delays"))
		if raw != "" {
			var delays []int
			invalid := false
			for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '，' || r == ' ' }) {
				n, err := strconv.Atoi(part)
				if err != nil || n < 0 || n > 3600 {
					errs = append(errs, "每次回调重试间隔应为 0 至 3600 秒。各次间隔用逗号或空格分隔")
					invalid = true
					break
				}
				delays = append(delays, n)
				if len(delays) > 20 {
					errs = append(errs, "回调重试间隔最多可填 20 项")
					invalid = true
					break
				}
			}
			if !invalid && len(delays) == 0 {
				errs = append(errs, "每次回调重试间隔应为 0 至 3600 秒。各次间隔用逗号或空格分隔")
			}
			p.NotifyRetryDelays = &delays
		}
		p.NotifyMaxAttempts = integer("notify_max_attempts", "最多发送次数", 1, 10)
		p.NotifyTimeout = integer("notify_timeout", "每次回调超时（秒）", 3, 60)
	default:
		errs = append(errs, "无法识别要保存的设置。请刷新支付设置页后再提交")
	}
	if scope == config.ProviderBinance || scope == config.ProviderOKX || scope == config.ProviderBybit || scope == config.ProviderBitget {
		p.VerifyProvider = scope
		p.VerifyAccounts = !clear && c.PostForm("verify_accounts") == "on"
	}
	return p, errs
}

func joinInts(v []int) string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

// -----------------------------------------------------------------------------
// 工具
// -----------------------------------------------------------------------------

func isHTTPS(c *gin.Context, cfg *config.Config) bool {
	if cfg != nil && strings.HasPrefix(strings.ToLower(cfg.Server.BaseURL), "https://") {
		return true
	}
	return c != nil && c.Request != nil && c.Request.TLS != nil
}

func boundedLogText(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "...(truncated)"
}

func (h *Handlers) renderAdminError(c *gin.Context, err error) {
	status := http.StatusInternalServerError
	message := "请刷新后重试。若仍无法读取，请查看网关日志中的错误记录。"
	if errors.Is(err, gorm.ErrRecordNotFound) {
		status = http.StatusNotFound
		message = "缺少关联记录。请查看网关日志，核对订单与原始流水。"
	} else if isInternalDBError(err) {
		status = http.StatusServiceUnavailable
	}
	h.logger().Error("后台数据读取失败", "route", c.FullPath(), "err", err)
	renderHTML(c, status, "admin_error.html", gin.H{
		"Base":  h.adminBase(c, "orders", "后台数据读取失败"),
		"Error": message,
	})
}

// Only translate codes when rendering the admin interface. Unknown codes and
// messages from older databases remain available to the operator verbatim.
var adminRecordLabels = map[string]string{
	"binance":                      "Binance",
	"okx":                          "OKX",
	"bybit":                        "Bybit",
	"bitget":                       "Bitget",
	"ton":                          "TON",
	"confirmed":                    "到账已确认",
	"ambiguous":                    "流水归属或明细不明确",
	"rejected":                     "流水不符合核销条件",
	"manual_review":                "待人工复核",
	"resolved":                     "已处理",
	"completed":                    "已完成",
	"blocked":                      "已暂停",
	"superseded":                   "已改由其他任务复核",
	"in_flight":                    "发送中",
	"queued":                       "待发送",
	"merchant_review":              "待核对商城订单",
	"exhausted":                    "已达重试上限",
	"invalid_amount":               "流水金额无效",
	"multiple_assets":              "同一流水含多种资产",
	"conflicting_currency":         "流水总额与明细的币种不同",
	"conflicting_amount":           "流水总额与明细金额不符",
	"not_incoming_payment":         "不属于可核销的收款流水",
	"not_internal_deposit":         "不属于站内转账入账",
	"internal_transfer_unverified": "站内转账身份待核实",
	"deposit_failed":               "入账失败",
	"deposit_not_completed":        "尚未完成入账",
	"compliance_pending":           "待平台核查合规信息",
	"duplicate_reference":          "多笔流水的查询参考号相同",
	"conflicting_evidence":         "同一流水的到账记录不一致",
	"invalid_payment":              "不符合核销条件",
	"additional_payment":           "额外到账",
	"order_closed":                 "订单已关闭",
	"multiple_orders":              "同一流水符合多笔订单",
	"no_match":                     "未匹配到付款指令",
	"unverified_attempt":           "付款指令依据不足，需核对原始流水",
	"late_payment_review_required": "已过结算期，需人工核对到账",
	"confirmation_review_required": "需人工复核到账记录",
	"other_order":                  "流水匹配到其他订单",
	"callback_request_failed":      "回调请求失败，请检查回调地址和商城服务",
	"callback_policy_rejected":     "回调地址未通过校验，请核对地址及允许的域名",
	"merchant_not_acknowledged":    "未收到有效确认，请核对商城返回的 HTTP 状态码和正文",
}

func adminRecordLabel(code string) string {
	if label, ok := adminRecordLabels[code]; ok {
		return label
	}
	return code
}

func maskSecret(s string) string {
	if s == "" {
		return "（未配置）"
	}
	if len(s) <= 8 {
		return "********"
	}
	return s[:4] + "********" + s[len(s)-4:]
}

// adminURL maps internal destinations onto the configured mount point.
func (h *Handlers) adminURL(route string) string {
	return h.C().AdminPath() + strings.TrimPrefix(route, "/admin")
}

func safeAdminNext(raw, root string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.IsAbs() || u.Host != "" || u.Opaque != "" || strings.ContainsAny(raw, "\\\r\n") || strings.ContainsAny(u.Path, "\\\r\n") || path.Clean(u.Path) != u.Path {
		return false
	}
	return u.Path == root || strings.HasPrefix(u.Path, root+"/")
}

func (h *Handlers) AdminDashboard(c *gin.Context) {
	queues, err := h.st.QueueStats(c.Request.Context())
	if err != nil {
		h.renderAdminError(c, err)
		return
	}
	cancelHealth, cancelErr := h.st.IntegrationHealth(c.Request.Context())
	if cancelErr != nil && !errors.Is(cancelErr, gorm.ErrRecordNotFound) {
		h.renderAdminError(c, cancelErr)
		return
	}
	cancelWarning := cancelHealth.Conflicts > 0 || cancelHealth.DiscoveryPending > 0 || h.C().Server.CancelSyncRequired && (cancelErr != nil || h.paymentOperationsBlocked(c))

	var exhausted, review int64
	var orders []model.Order
	var evidence []model.Transaction
	var cursors []model.ScanCursor
	var callbacks []callbackView
	var ton []model.TONScanCheckpoint
	var reviews []model.ConfirmationTask
	db := h.st.DB().WithContext(c.Request.Context())
	for _, query := range []error{db.Model(&model.Callback{}).Where("delivered_at IS NULL AND state = ?", "exhausted").Count(&exhausted).Error, db.Model(&model.ConfirmationTask{}).Where("state = ?", "manual_review").Count(&review).Error} {
		if query != nil {
			h.renderAdminError(c, query)
			return
		}
	}
	for _, err := range []error{db.Order("id DESC").Limit(8).Find(&orders).Error, db.Where("order_id IS NULL").Order("updated_at DESC").Limit(20).Find(&evidence).Error, db.Find(&cursors).Error, db.Table("callbacks c").Select("c.state,c.attempts,c.last_error,c.next_at,o.trade_no,o.out_trade_no").Joins("JOIN orders o ON o.id=c.order_id").Where("c.delivered_at IS NULL AND c.state <> ?", "canceled_refunded").Order("c.next_at").Limit(20).Scan(&callbacks).Error, db.Where("active = ?", true).Find(&ton).Error, db.Where("state = ?", "manual_review").Order("deadline").Limit(20).Find(&reviews).Error} {
		if err != nil {
			h.renderAdminError(c, err)
			return
		}
	}
	cancellationQueue, err := h.st.CancellationReviewQueue(c.Request.Context())
	if err != nil {
		h.renderAdminError(c, err)
		return
	}
	var binanceUsage any
	if h.poller != nil {
		binanceUsage = h.poller.BinanceUsage()
	}
	renderHTML(c, 200, "admin_dashboard.html", gin.H{"CancellationReviewQueue": cancellationQueue, "Base": h.adminBase(c, "dashboard", "收款概览"), "Orders": orders, "Evidence": evidence, "Scans": cursors, "Callbacks": callbacks, "ExhaustedCallbacks": exhausted, "Queues": queues, "CancelHealth": cancelHealth, "CancelWarning": cancelWarning, "CancelRequired": h.C().Server.CancelSyncRequired, "ProviderHealths": h.providerHealths(c), "BinanceUsage": binanceUsage, "MerchantReviewCallbacks": queues.CallbackReview, "ReviewConfirmations": review, "TONCheckpoints": ton, "ConfirmationReviews": reviews})
}
func (h *Handlers) AdminOrders(c *gin.Context) {
	page, _ := strconv.Atoi(c.Query("page"))
	if page < 1 {
		page = 1
	}
	if page > adminOrdersMaxPage {
		page = adminOrdersMaxPage
	}
	var orders []model.Order
	db := h.st.DB().WithContext(c.Request.Context()).Order("id DESC")
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		db = db.Where("trade_no = ? OR out_trade_no = ?", q, q)
	}
	const pageSize = 50
	if err := db.Offset((page - 1) * pageSize).Limit(pageSize + 1).Find(&orders).Error; err != nil {
		h.renderAdminError(c, err)
		return
	}
	next := 0
	if len(orders) > pageSize {
		orders = orders[:pageSize]
		if page < adminOrdersMaxPage {
			next = page + 1
		}
	}
	renderHTML(c, 200, "admin_orders.html", gin.H{"Base": h.adminBase(c, "orders", "订单列表"), "Orders": orders, "Page": page, "Prev": page - 1, "Next": next, "Query": c.Query("q")})
}

// logger returns the configured logger or slog.Default when unset (e.g., direct handler tests).
func (h *Handlers) logger() *slog.Logger {
	if h.log != nil {
		return h.log
	}
	return slog.Default()
}

func (h *Handlers) adminOrderActionError(c *gin.Context, err error) string {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "订单或关联记录缺失。请刷新订单详情并核对原始记录。"
	}
	if isInternalDBError(err) {
		h.logger().Error("后台订单操作失败", "route", c.FullPath(), "err", err)
		return "订单数据更新失败。再次提交前，请刷新订单详情并核对当前状态。"
	}
	return err.Error()
}

func (h *Handlers) AdminCloseOrder(c *gin.Context) {
	no := c.Param("trade_no")
	target := h.adminURL("/admin/orders/") + url.PathEscape(no) + "?msg="
	if err := h.st.Cancel(c.Request.Context(), no); err != nil {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape(h.adminOrderActionError(c, err))+"&t=err")
		return
	}
	h.logger().Info("管理员关闭订单", "trade_ref", tradeLogRef(no), "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	c.Redirect(http.StatusSeeOther, target+url.QueryEscape("订单已关闭，后续到账不会自动核销"))
}

func (h *Handlers) AdminOrderDetail(c *gin.Context) {
	o, err := h.st.GetByTradeNo(c.Request.Context(), c.Param("trade_no"))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		renderHTML(c, http.StatusNotFound, "admin_error.html", gin.H{
			"Base":  h.adminBase(c, "orders", "未找到订单"),
			"Error": "请用完整的商户订单号或网关订单号重新查找。",
		})
		return
	}
	if err != nil {
		h.renderAdminError(c, err)
		return
	}
	db := h.st.DB().WithContext(c.Request.Context())
	var tx []model.Transaction
	var logs []model.NotifyLog
	var tasks []callbackView
	var recoveries []model.CallbackRecovery
	var checks []model.ConfirmationTask
	var attempts []model.PaymentAttempt
	var paymentRecoveries []model.PaymentRecovery
	var history []model.HistoricalScan
	var reviewAudits []model.CancellationReviewAudit
	reviews, reviewErr := h.st.CancellationReviewDetails(c.Request.Context(), o.ID)
	for _, err := range []error{reviewErr, db.Where("review_id IN (SELECT id FROM cancellation_reviews WHERE order_id=?)", o.ID).Order("id").Find(&reviewAudits).Error, db.Where("order_id = ? OR attempt_id IN (SELECT id FROM payment_attempts WHERE order_id=?)", o.ID, o.ID).Find(&tx).Error, db.Where("order_id = ?", o.ID).Order("id DESC").Find(&logs).Error, db.Model(&model.Callback{}).Select("state,attempts,last_error,delivered_at").Where("order_id = ?", o.ID).Find(&tasks).Error, db.Where("order_id = ?", o.ID).Order("id DESC").Find(&recoveries).Error, db.Where("order_id = ?", o.ID).Find(&checks).Error, db.Where("order_id = ?", o.ID).Order("id").Find(&attempts).Error, db.Where("order_id = ?", o.ID).Order("id DESC").Find(&paymentRecoveries).Error, db.Where("order_id = ?", o.ID).Order("id DESC").Find(&history).Error} {
		if err != nil {
			h.renderAdminError(c, err)
			return
		}
	}
	summary, summaryErr := h.st.CancellationReviewSummary(c.Request.Context(), o.ID)
	if summaryErr != nil {
		h.renderAdminError(c, summaryErr)
		return
	}
	renderHTML(c, 200, "admin_order.html", gin.H{"RefundReviewGenerationCurrent": summary.Current(), "UncoveredCancellationReceipts": summary.Uncovered, "CancellationReviews": reviews, "CancellationReviewAudits": reviewAudits, "Base": h.adminBase(c, "orders", "订单详情"), "Order": o, "Transactions": tx, "Callbacks": tasks, "Logs": logs, "Recoveries": recoveries, "Confirmations": checks, "PaymentAttempts": attempts, "PaymentRecoveries": paymentRecoveries, "HistoricalScans": history})
}
func (h *Handlers) AdminIntegration(c *gin.Context) {
	renderHTML(c, 200, "admin_integration.html", gin.H{
		"Base":               h.adminBase(c, "integration", "商城接入"),
		"BaseURL":            h.C().Server.BaseURL,
		"TokenMask":          maskSecret(h.C().BEpusdt.APIToken),
		"Token":              "",
		"PendingNotifyCount": h.pendingNotifyCount(c),
		"CanRotateToken":     !h.C().Server.Production || h.C().Server.MerchantKeyVersions,
	})
}

func (h *Handlers) AdminIntegrationReveal(c *gin.Context) {
	if !h.reauthenticate(c) {
		c.String(http.StatusForbidden, adminPasswordCheckMessage)
		return
	}

	operator := c.GetString("admin_user")
	h.logger().Warn("管理员查看完整 BEpusdt API Token", "operator", operator, "ip", c.ClientIP())
	renderHTML(c, 200, "admin_integration.html", gin.H{
		"Base":               h.adminBase(c, "integration", "商城接入"),
		"BaseURL":            h.C().Server.BaseURL,
		"TokenMask":          maskSecret(h.C().BEpusdt.APIToken),
		"Token":              h.C().BEpusdt.APIToken,
		"PendingNotifyCount": h.pendingNotifyCount(c),
		"CanRotateToken":     !h.C().Server.Production || h.C().Server.MerchantKeyVersions,
	})
}

func (h *Handlers) AdminRetryNotify(c *gin.Context) {
	no := c.Param("trade_no")
	target := h.adminURL("/admin/orders/") + url.PathEscape(no) + "?msg="
	if err := h.st.RetryCallback(c.Request.Context(), no, c.GetString("admin_user"), c.PostForm("reason"), h.C().Notify.MaxAttempts); err != nil {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape(h.adminOrderActionError(c, err))+"&t=err")
		return
	}
	h.logger().Warn("管理员重新通知商城", "trade_ref", tradeLogRef(no), "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	c.Redirect(http.StatusSeeOther, target+url.QueryEscape("已安排重发商户通知，商户订单号与原通知相同"))
}

func (h *Handlers) pendingNotifyCount(c *gin.Context) int64 {
	var n int64
	if err := h.st.DB().WithContext(c.Request.Context()).Model(&model.Callback{}).Where("delivered_at IS NULL AND state <> ?", "canceled_refunded").Count(&n).Error; err != nil {
		h.logger().Warn("查询待确认通知数量失败", "err", err)
		return -1
	}
	return n
}

func (h *Handlers) AdminReconcilePayment(c *gin.Context) {
	if !h.reauthenticate(c) {
		c.String(http.StatusForbidden, adminPasswordCheckMessage)
		return
	}

	no := c.Param("trade_no")
	target := h.adminURL("/admin/orders/") + url.PathEscape(no) + "?msg="
	provider := strings.ToLower(strings.TrimSpace(c.PostForm("provider")))
	eventID := strings.TrimSpace(c.PostForm("event_id"))
	if provider == "" || eventID == "" {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape("请选择到账流水所属的收款平台，并填写资金事件编号")+"&t=err")
		return
	}
	err := h.st.ReconcilePayment(c.Request.Context(), no, provider, eventID, c.GetString("admin_user"), c.PostForm("reason"))
	if err != nil {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape(h.adminOrderActionError(c, err))+"&t=err")
		return
	}
	h.logger().Warn("管理员按已验证到账证据补单", "trade_ref", tradeLogRef(no), "provider", provider, "event_id", eventID, "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	c.Redirect(http.StatusSeeOther, target+url.QueryEscape("补单已核销，商户通知待发送"))
}

func (h *Handlers) AdminHistoricalScan(c *gin.Context) {
	no := c.Param("trade_no")
	target := h.adminURL("/admin/orders/") + url.PathEscape(no) + "?msg="
	if err := h.st.RequestHistoricalScan(c.Request.Context(), no, c.GetString("admin_user"), c.PostForm("reason")); err != nil {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape(h.adminOrderActionError(c, err))+"&t=err")
		return
	}
	h.logger().Info("管理员提交历史到账补扫", "trade_ref", tradeLogRef(no), "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	c.Redirect(http.StatusSeeOther, target+url.QueryEscape("已提交补查申请。请在补查完成后核对到账流水。已取消订单的流水仅供核对退款"))
}

func (h *Handlers) AdminRecordRefund(c *gin.Context) {
	if !h.reauthenticate(c) {
		c.String(http.StatusForbidden, adminPasswordCheckMessage)
		return
	}

	no := c.Param("trade_no")
	target := h.adminURL("/admin/orders/") + url.PathEscape(no) + "?msg="
	provider := strings.ToLower(strings.TrimSpace(c.PostForm("provider")))
	eventID := strings.TrimSpace(c.PostForm("event_id"))
	if provider == "" || eventID == "" {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape("退款记录缺少收款平台或资金事件编号。请刷新订单详情后重试")+"&t=err")
		return
	}
	err := h.st.RecordCancellationRefund(c.Request.Context(), no, provider, eventID, c.GetString("admin_user"), c.PostForm("reference"), c.PostForm("reason"))
	if err != nil {
		c.Redirect(http.StatusSeeOther, target+url.QueryEscape(h.adminOrderActionError(c, err))+"&t=err")
		return
	}
	h.logger().Warn("管理员登记取消到账的外部退款凭证", "trade_ref", tradeLogRef(no), "provider", provider, "event_id", eventID, "operator", c.GetString("admin_user"), "ip", c.ClientIP())
	c.Redirect(http.StatusSeeOther, target+url.QueryEscape("退款凭证已登记。请向原付款账户核实退款是否到账"))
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
