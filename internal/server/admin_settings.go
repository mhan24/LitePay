package server

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"litepay/internal/amount"
	"litepay/internal/config"
	"litepay/internal/provider"
	"litepay/internal/settings"
)

// ProviderSettingCard carries all view data needed to render a single exchange
// configuration panel in the React SPA.
type ProviderSettingCard struct {
	Key                 string   `json:"key"`
	Name                string   `json:"name"`
	DisplayName         string   `json:"display_name"`
	Logo                string   `json:"logo"`
	Description         string   `json:"description"`
	RegisterPlaceholder string   `json:"register_placeholder"`
	RequiresPassphrase  bool     `json:"requires_passphrase"`
	Enabled             bool     `json:"enabled"`
	UID                 string   `json:"uid"`
	RegisterURL         string   `json:"register_url"`
	Currencies          []string `json:"currencies"`
	APIKeyMask          string   `json:"api_key_mask"`
	HasSecret           bool     `json:"has_secret"`
	HasPassphrase       bool     `json:"has_passphrase"`
	PollInterval        int      `json:"poll_interval"`
	LookbackBuffer      int      `json:"lookback_buffer"`
	VerifyLabel         string   `json:"verify_label"`
	SaveLabel           string   `json:"save_label"`
}

var providerActionNames = map[string][2]string{
	config.ProviderBinance: {"核验币安并保存", "保存币安配置"},
	config.ProviderOKX:     {"核验欧易并保存", "保存欧易配置"},
	config.ProviderBybit:   {"核验 Bybit 并保存", "保存 Bybit 配置"},
	config.ProviderBitget:  {"核验 Bitget 并保存", "保存 Bitget 配置"},
}

func providerSettingCards(cfg *config.Config) []ProviderSettingCard {
	return mapSlice(provider.All(), func(spec provider.Spec) ProviderSettingCard {
		rc, _ := provider.ConfigOf(cfg, spec.Key)
		labels := providerActionNames[spec.Key]
		currencies := rc.Currencies
		if currencies == nil {
			currencies = []string{}
		}
		return ProviderSettingCard{
			Key: spec.Key, Name: spec.Name, DisplayName: spec.DisplayName, Logo: spec.Logo,
			Description: spec.Description, RegisterPlaceholder: spec.RegisterPlaceholder,
			RequiresPassphrase: spec.RequiresPassphrase, Enabled: rc.Enabled, UID: rc.UID,
			RegisterURL: rc.RegisterURL, Currencies: currencies, APIKeyMask: maskSecret(rc.APIKey),
			HasSecret: rc.APISecret != "", HasPassphrase: rc.Passphrase != "",
			PollInterval: rc.PollInterval, LookbackBuffer: rc.LookbackBuffer,
			VerifyLabel: labels[0], SaveLabel: labels[1],
		}
	})
}

func (h *Handlers) AdminSettings(c *gin.Context) {
	cfg := h.C()
	updated := h.cfg.UpdatedAt(c.Request.Context())
	providerLogos := make(map[string]string, 4)
	for _, spec := range provider.All() {
		providerLogos[spec.Key] = spec.Logo
	}
	h.renderApp(c, http.StatusOK, "admin_settings", "支付配置 · LitePay", gin.H{
		"base":                 h.adminBase(c, "settings", "支付配置"),
		"has_saved":            !updated.IsZero(),
		"updated_at":           updated.Format("2006-01-02 15:04:05"),
		"pending_notify_count": h.pendingNotifyCount(c),
		"can_rotate_token":     !cfg.Server.Production || cfg.Server.MerchantKeyVersions,
		"known_currencies":     []string{"USDT", "USDC"},
		"provider_cards":       providerSettingCards(cfg),
		"delays_joined":        joinInts(cfg.Notify.RetryDelays),
		"bepusdt_key_mask":     maskSecret(cfg.BEpusdt.APIToken),
		"collection_on":        cfg.AnyProviderEnabled(),
		"provider_order":       cfg.OrderedProviders(),
		"provider_names":       provider.DisplayNames(),
		"provider_logos":       providerLogos,
		"checkout_note":        cfg.Checkout.Note,
		"bepusdt_reselect":     cfg.BEpusdt.Reselect,
		"order": gin.H{
			"expire_minutes": cfg.Order.ExpireMinutes, "amount_step": cfg.Order.AmountStep,
			"max_offset": cfg.Order.MaxOffset, "min_amount": cfg.Order.MinAmount,
			"slot_grace_seconds": cfg.Order.SlotGraceSeconds, "amount_precision": cfg.Order.AmountPrecision,
		},
		"notify": gin.H{
			"retry_delays": joinInts(cfg.Notify.RetryDelays), "max_attempts": cfg.Notify.MaxAttempts,
			"timeout_seconds": cfg.Notify.TimeoutSeconds,
			"telegram_enabled": cfg.Notify.TelegramEnabled,
			"telegram_bot_token_mask": maskSecret(cfg.Notify.TelegramBotToken),
			"telegram_has_token": cfg.Notify.TelegramBotToken != "",
			"telegram_chat_id": cfg.Notify.TelegramChatID,
			"telegram_api_base": cfg.Notify.TelegramAPIBase,
		},
		"admin": gin.H{"username": cfg.Admin.Username, "path": cfg.AdminPath(), "store_url": cfg.Server.StoreURL},
	})
}

func (h *Handlers) settingsRedirectURL(view, msg, suffix string) string {
	prefix := "/admin/settings?msg="
	if view != "" {
		prefix = "/admin/settings?view=" + view + "&msg="
	}
	return h.adminURL(prefix) + url.QueryEscape(msg) + suffix
}

func (h *Handlers) failSettingsView(c *gin.Context, view, msg string) {
	h.respondAdminAction(c, false, false, msg, h.settingsRedirectURL(view, msg, "&t=err"), nil)
}

var validSettingsScopes = []string{"binance", "okx", "bybit", "bitget", "checkout", "orders", "merchant"}

func (h *Handlers) AdminSettingsSave(c *gin.Context) {
	p, errs := parseSettingsForm(c, h.C())
	scope := c.PostForm("settings_scope")
	view := ""
	if slices.Contains(validSettingsScopes, scope) {
		view = scope
	}
	if len(errs) > 0 {
		h.failSettingsView(c, view, strings.Join(errs, "；"))
		return
	}
	sensitive := slices.ContainsFunc([]*string{
		p.BinanceAPIKey, p.BinanceAPISecret, p.OKXAPIKey, p.OKXAPISecret, p.OKXPassphrase,
		p.BybitAPIKey, p.BybitAPISecret, p.BitgetAPIKey, p.BitgetAPISecret, p.BitgetPassphrase,
		p.BinanceUID, p.OKXUID, p.BybitUID, p.BitgetUID, p.TelegramBotToken,
	}, func(v *string) bool { return v != nil })
	// Payee UIDs and exchange credentials decide where buyers pay, so a
	// session alone is not enough to change them.
	if sensitive && !h.reauthenticate(c) {
		h.failSettingsView(c, view, adminReauthFailureMessage)
		return
	}

	operator := adminUser(c)
	checks, err := h.cfg.UpdateWithVerification(c.Request.Context(), p, operator)
	if err != nil {
		h.failSettingsView(c, view, err.Error())
		return
	}
	h.logger().Info("后台配置已更新", "operator", operator, "scope", scope, "sensitive", sensitive, "ip", c.ClientIP())
	msg, warn, suffix := "已保存本组设置", false, ""
	if p.VerifyAccounts {
		msg, warn = verificationMessage(checks)
		if warn {
			suffix = "&t=warn"
		}
	}
	h.respondAdminAction(c, true, warn, msg, h.settingsRedirectURL(view, msg, suffix), nil)
}

func (h *Handlers) AdminTelegramTest(c *gin.Context) {
	cfg := h.C()
	token := strings.TrimSpace(c.PostForm("telegram_bot_token"))
	if token == "" {
		token = cfg.Notify.TelegramBotToken
	}
	chatID := strings.TrimSpace(c.PostForm("telegram_chat_id"))
	if chatID == "" {
		chatID = cfg.Notify.TelegramChatID
	}
	apiBase := strings.TrimSpace(c.PostForm("telegram_api_base"))
	if apiBase == "" {
		apiBase = cfg.Notify.TelegramAPIBase
	}
	if err := h.tg.Send(c.Request.Context(), apiBase, token, chatID, "LitePay 测试通知：Telegram 告警通道连接正常。"); err != nil {
		h.failSettingsView(c, "merchant", "Telegram 测试发送失败："+err.Error())
		return
	}
	h.respondAdminAction(c, true, false, "Telegram 测试告警已发送", h.settingsRedirectURL("merchant", "Telegram 测试告警已发送", ""), nil)
}

func verificationMessage(checks []settings.AccountVerification) (string, bool) {
	parts := []string{"收款配置已保存"}
	partial := false
	for _, check := range checks {
		name := check.Provider
		if spec, ok := provider.Lookup(check.Provider); ok {
			name = spec.Name
		}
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

func (h *Handlers) AdminAccountSave(c *gin.Context) {
	if !h.reauthenticate(c) {
		h.failSettingsView(c, "account", adminReauthFailureMessage)
		return
	}
	user := strings.TrimSpace(c.PostForm("admin_username"))
	pass := c.PostForm("new_password")
	if user == "" || utf8.RuneCountInString(user) > 64 {
		h.failSettingsView(c, "account", "请输入用户名，最多 64 个字符")
		return
	}
	p := settings.Patch{AdminUsername: &user}
	if pass != "" {
		if strings.TrimSpace(pass) == "" || utf8.RuneCountInString(pass) < 12 || len(pass) > adminBcryptMaxBytes {
			h.failSettingsView(c, "account", "新密码至少需要 12 个字符（不超过 72 字节），且不能全为空白字符")
			return
		}
		if pass != c.PostForm("confirm_password") {
			h.failSettingsView(c, "account", "两次输入的新密码不一致，请重新确认")
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
		if err != nil {
			h.failSettingsView(c, "account", "暂时无法保存新密码，请稍后再试")
			return
		}
		value := string(hash)
		p.AdminPasswordHash = &value
	}
	operator := adminUser(c)
	if err := h.cfg.Update(c.Request.Context(), p, operator); err != nil {
		h.failSettingsView(c, "account", err.Error())
		return
	}
	h.logger().Warn("管理员账号或密码已更新", "operator", operator, "new_username", user, "password_changed", pass != "", "ip", c.ClientIP())
	h.logoutAdmin(c, "")
}

func (h *Handlers) AdminSiteSave(c *gin.Context) {
	if !h.reauthenticate(c) {
		h.failSettingsView(c, "account", adminReauthFailureMessage)
		return
	}
	root, storeURL := strings.TrimSpace(c.PostForm("admin_path")), strings.TrimSpace(c.PostForm("store_url"))
	if root == "" {
		h.failSettingsView(c, "account", "后台入口不能为空，请输入以 / 开头的路径")
		return
	}
	oldRoot, operator := h.C().AdminPath(), adminUser(c)
	if err := h.cfg.Update(c.Request.Context(), settings.Patch{AdminPath: &root, StoreURL: &storeURL}, operator); err != nil {
		h.failSettingsView(c, "account", err.Error())
		return
	}
	h.logger().Warn("后台访问入口或跳转地址已更新", "operator", operator, "admin_path_changed", oldRoot != root, "ip", c.ClientIP())
	h.logoutAdmin(c, oldRoot)
}

func (h *Handlers) renderIntegration(c *gin.Context, reveal bool) {
	cfg := h.C()
	token := ""
	if reveal {
		token = cfg.BEpusdt.APIToken
		h.logger().Warn("管理员查看完整 BEpusdt API Token", "operator", adminUser(c), "ip", c.ClientIP())
	}
	h.renderApp(c, http.StatusOK, "admin_integration", "商城接入 · LitePay", gin.H{
		"base": h.adminBase(c, "integration", "商城接入"), "base_url": cfg.Server.BaseURL,
		"token_mask": maskSecret(cfg.BEpusdt.APIToken), "token": token,
		"pending_notify_count": h.pendingNotifyCount(c), "can_rotate_token": !cfg.Server.Production || cfg.Server.MerchantKeyVersions,
	})
}

func (h *Handlers) AdminIntegration(c *gin.Context) { h.renderIntegration(c, false) }
func (h *Handlers) AdminIntegrationReveal(c *gin.Context) {
	// The merchant token outlives the session, so showing it needs the password.
	if !h.reauthenticate(c) {
		h.respondAdminAction(c, false, false, adminReauthFailureMessage, h.adminURL("/admin/integration?msg=")+url.QueryEscape(adminReauthFailureMessage)+"&t=err", nil)
		return
	}
	h.renderIntegration(c, true)
}

func (h *Handlers) AdminRotateToken(c *gin.Context) {
	operator := adminUser(c)
	if _, err := h.cfg.RotateAPIToken(c.Request.Context(), operator); err != nil {
		msg := err.Error()
		h.respondAdminAction(c, false, false, msg, h.adminURL("/admin/integration?msg=")+url.QueryEscape(msg)+"&t=err", nil)
		return
	}
	h.logger().Warn("BEpusdt API Token 已轮换", "operator", operator, "ip", c.ClientIP())
	msg := "已生成新 API Token。后续下单请求请改用新 Token 签名，并保留原密钥用于验证历史订单回调"
	h.respondAdminAction(c, true, false, msg, h.adminURL("/admin/integration?msg=")+url.QueryEscape(msg)+"&token_rotated=1", nil)
}

type providerPatchTargets struct {
	uid, registerURL, apiKey, apiSecret, passphrase **string
	currencies                                      **[]string
	poll, lookback                                  **int
	defaultPoll, defaultLook                        int
}

func providerTargetsFor(scope string, p *settings.Patch, d *config.Config) (providerPatchTargets, bool) {
	switch scope {
	case config.ProviderBinance:
		return providerPatchTargets{&p.BinanceUID, &p.BinanceRegisterURL, &p.BinanceAPIKey, &p.BinanceAPISecret, nil, &p.BinanceCurrencies, &p.BinancePollInterval, &p.BinanceLookback, d.Binance.PollInterval, d.Binance.LookbackBuffer}, true
	case config.ProviderOKX:
		return providerPatchTargets{&p.OKXUID, &p.OKXRegisterURL, &p.OKXAPIKey, &p.OKXAPISecret, &p.OKXPassphrase, &p.OKXCurrencies, &p.OKXPollInterval, &p.OKXLookback, d.OKX.PollInterval, d.OKX.LookbackBuffer}, true
	case config.ProviderBybit:
		return providerPatchTargets{&p.BybitUID, &p.BybitRegisterURL, &p.BybitAPIKey, &p.BybitAPISecret, nil, &p.BybitCurrencies, &p.BybitPollInterval, &p.BybitLookback, d.Bybit.PollInterval, d.Bybit.LookbackBuffer}, true
	case config.ProviderBitget:
		return providerPatchTargets{&p.BitgetUID, &p.BitgetRegisterURL, &p.BitgetAPIKey, &p.BitgetAPISecret, &p.BitgetPassphrase, &p.BitgetCurrencies, &p.BitgetPollInterval, &p.BitgetLookback, d.Bitget.PollInterval, d.Bitget.LookbackBuffer}, true
	default:
		return providerPatchTargets{}, false
	}
}

func parseSettingsForm(c *gin.Context, cfg *config.Config) (settings.Patch, []string) {
	scope := c.PostForm("settings_scope")
	var p settings.Patch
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
	integer := func(key, label string, low, high int) *int {
		raw, exists := c.GetPostForm(key)
		if !exists {
			return nil
		}
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n < low || n > high {
			errs = append(errs, fmt.Sprintf("请为「%s」填写 %d 至 %d 的整数", label, low, high))
			return nil
		}
		return &n
	}
	money := func(key, label string) *string {
		raw, exists := c.GetPostForm(key)
		if !exists {
			return nil
		}
		raw = strings.TrimSpace(raw)
		if _, err := amount.Parse(raw); err != nil {
			errs = append(errs, label+"填写有误："+err.Error())
			return nil
		}
		return &raw
	}

	clear := c.PostForm("clear_section") == "on"
	if t, ok := providerTargetsFor(scope, &p, config.Default()); ok {
		if clear {
			empty, none, poll, look := "", []string{}, t.defaultPoll, t.defaultLook
			*t.uid, *t.registerURL, *t.apiKey, *t.apiSecret = &empty, &empty, &empty, &empty
			if t.passphrase != nil {
				*t.passphrase = &empty
			}
			*t.currencies, *t.poll, *t.lookback = &none, &poll, &look
		} else {
			if v := text(scope+"_uid", false); v != nil && *v != cfg.ProviderUID(scope) {
				*t.uid = v
			}
			*t.registerURL = text(scope+"_register_url", false)
			*t.apiKey, *t.apiSecret = text(scope+"_api_key", true), text(scope+"_api_secret", true)
			if t.passphrase != nil {
				*t.passphrase = text(scope+"_passphrase", true)
			}
			if _, present := c.GetPostForm(scope + "_currencies_present"); present {
				cur := c.PostFormArray(scope + "_currencies")
				if cur == nil {
					cur = []string{}
				}
				*t.currencies = &cur
			} else if _, present := c.GetPostForm(scope + "_currencies"); present {
				cur := c.PostFormArray(scope + "_currencies")
				*t.currencies = &cur
			}
			*t.poll = integer(scope+"_poll_interval", "到账查询间隔（秒）", 2, 60)
			*t.lookback = integer(scope+"_lookback", "回看窗口（分钟）", 1, 60)
		}
		p.VerifyProvider = scope
		p.VerifyAccounts = !clear && c.PostForm("verify_accounts") == "on"
		return p, errs
	}

	switch scope {
	case "checkout":
		p.CheckoutNote = text("checkout_note", false)
		if raw := strings.TrimSpace(c.PostForm("provider_order")); raw != "" {
			normalized := config.NormalizeProviderOrder(strings.Split(raw, ","))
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
		if raw, exists := c.GetPostForm("notify_retry_delays"); exists {
			delays, errMsg := parseRetryDelays(strings.TrimSpace(raw))
			if errMsg != "" {
				errs = append(errs, errMsg)
			}
			p.NotifyRetryDelays = &delays
		}
		p.NotifyMaxAttempts = integer("notify_max_attempts", "最多发送次数", 1, 10)
		p.NotifyTimeout = integer("notify_timeout", "每次回调超时（秒）", 3, 60)
		if _, exists := c.GetPostForm("telegram_present"); exists {
			tgOn := c.PostForm("telegram_enabled") == "on"
			p.TelegramEnabled = &tgOn
		}
		p.TelegramBotToken = text("telegram_bot_token", true)
		p.TelegramChatID = text("telegram_chat_id", false)
		p.TelegramAPIBase = text("telegram_api_base", false)
	default:
		errs = append(errs, "无法识别要保存的设置分组，请刷新支付设置页后重试")
	}
	return p, errs
}

func parseRetryDelays(raw string) ([]int, string) {
	var delays []int
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '，' || r == ' ' }) {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || n > 3600 {
			return delays, "每次回调重试间隔须为 0 至 3600 秒，多项间隔请用逗号或空格分隔"
		}
		delays = append(delays, n)
		if len(delays) > 20 {
			return delays, "回调重试间隔最多可填 20 项"
		}
	}
	if len(delays) == 0 {
		return delays, "每次回调重试间隔须为 0 至 3600 秒，多项间隔请用逗号或空格分隔"
	}
	return delays, ""
}
