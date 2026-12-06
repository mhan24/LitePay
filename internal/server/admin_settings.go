package server

import (
	"fmt"
	"net/http"
	"net/url"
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

func providerSettingCards(cfg *config.Config) []ProviderSettingCard {
	actionNames := map[string]struct{ verify, save string }{
		config.ProviderBinance: {"核验币安并保存", "保存币安配置"},
		config.ProviderOKX:     {"核验欧易并保存", "保存欧易配置"},
		config.ProviderBybit:   {"核验 Bybit 并保存", "保存 Bybit 配置"},
		config.ProviderBitget:  {"核验 Bitget 并保存", "保存 Bitget 配置"},
	}
	specs := provider.All()
	cards := make([]ProviderSettingCard, 0, len(specs))
	for _, spec := range specs {
		rc, _ := provider.ConfigOf(cfg, spec.Key)
		labels := actionNames[spec.Key]
		currencies := rc.Currencies
		if currencies == nil {
			currencies = []string{}
		}
		cards = append(cards, ProviderSettingCard{
			Key:                 spec.Key,
			Name:                spec.Name,
			DisplayName:         spec.DisplayName,
			Logo:                spec.Logo,
			Description:         spec.Description,
			RegisterPlaceholder: spec.RegisterPlaceholder,
			RequiresPassphrase:  spec.RequiresPassphrase,
			Enabled:             rc.Enabled,
			UID:                 rc.UID,
			RegisterURL:         rc.RegisterURL,
			Currencies:          currencies,
			APIKeyMask:          maskSecret(rc.APIKey),
			HasSecret:           rc.APISecret != "",
			HasPassphrase:       rc.Passphrase != "",
			PollInterval:        rc.PollInterval,
			LookbackBuffer:      rc.LookbackBuffer,
			VerifyLabel:         labels.verify,
			SaveLabel:           labels.save,
		})
	}
	return cards
}

// AdminSettings GET /admin/settings
func (h *Handlers) AdminSettings(c *gin.Context) {
	cfg := h.C()
	updated := h.cfg.UpdatedAt(c.Request.Context())
	providerOrder := cfg.OrderedProviders()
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
		"provider_order":       providerOrder,
		"provider_names":       provider.DisplayNames(),
		"provider_logos":       providerLogos,
		"checkout_note":        cfg.Checkout.Note,
		"bepusdt_reselect":     cfg.BEpusdt.Reselect,
		"order": gin.H{
			"expire_minutes":     cfg.Order.ExpireMinutes,
			"amount_step":        cfg.Order.AmountStep,
			"max_offset":         cfg.Order.MaxOffset,
			"min_amount":         cfg.Order.MinAmount,
			"slot_grace_seconds": cfg.Order.SlotGraceSeconds,
			"amount_precision":   cfg.Order.AmountPrecision,
		},
		"notify": gin.H{
			"retry_delays":    joinInts(cfg.Notify.RetryDelays),
			"max_attempts":    cfg.Notify.MaxAttempts,
			"timeout_seconds": cfg.Notify.TimeoutSeconds,
		},
		"admin": gin.H{
			"username":  cfg.Admin.Username,
			"path":      cfg.AdminPath(),
			"store_url": cfg.Server.StoreURL,
		},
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
		msg := strings.Join(errs, "；")
		h.respondAdminAction(c, false, false, msg, destination+url.QueryEscape(msg)+"&t=err", nil)
		return
	}

	sensitive := p.BinanceAPIKey != nil || p.BinanceAPISecret != nil ||
		p.OKXAPIKey != nil || p.OKXAPISecret != nil || p.OKXPassphrase != nil ||
		p.BybitAPIKey != nil || p.BybitAPISecret != nil ||
		p.BitgetAPIKey != nil || p.BitgetAPISecret != nil || p.BitgetPassphrase != nil ||
		p.BinanceUID != nil || p.OKXUID != nil || p.BybitUID != nil || p.BitgetUID != nil

	operator := c.GetString("admin_user")
	checks, err := h.cfg.UpdateWithVerification(c.Request.Context(), p, operator)
	if err != nil {
		msg := err.Error()
		h.respondAdminAction(c, false, false, msg, destination+url.QueryEscape(msg)+"&t=err", nil)
		return
	}

	h.logger().Info("后台配置已更新", "operator", operator, "scope", scope, "sensitive", sensitive, "ip", c.ClientIP())
	if p.VerifyAccounts {
		message, partial := verificationMessage(checks)
		suffix := ""
		if partial {
			suffix = "&t=warn"
		}
		h.respondAdminAction(c, true, partial, message, destination+url.QueryEscape(message)+suffix, nil)
		return
	}
	msg := "已保存本组设置"
	h.respondAdminAction(c, true, false, msg, destination+url.QueryEscape(msg), nil)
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

// AdminAccountSave updates credentials after reauthentication.
func (h *Handlers) AdminAccountSave(c *gin.Context) {
	fail := func(msg string) {
		h.respondAdminAction(c, false, false, msg, h.adminURL("/admin/settings?view=account&msg=")+url.QueryEscape(msg)+"&t=err", nil)
	}
	if !h.reauthenticate(c) {
		fail(adminReauthFailureMessage)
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
			fail("新密码至少需要 12 个字符（不超过 72 字节），且不能全为空白字符")
			return
		}
		if pass != c.PostForm("confirm_password") {
			fail("两次输入的新密码不一致，请重新确认")
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
		if err != nil {
			fail("暂时无法保存新密码，请稍后再试")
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

// AdminSiteSave changes the public redirect and admin entry.
func (h *Handlers) AdminSiteSave(c *gin.Context) {
	fail := func(msg string) {
		h.respondAdminAction(c, false, false, msg, h.adminURL("/admin/settings?view=account&msg=")+url.QueryEscape(msg)+"&t=err", nil)
	}

	root := strings.TrimSpace(c.PostForm("admin_path"))
	storeURL := strings.TrimSpace(c.PostForm("store_url"))
	if root == "" {
		fail("后台入口不能为空，请输入以 / 开头的路径")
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

// AdminRotateToken POST /admin/settings/token
func (h *Handlers) AdminRotateToken(c *gin.Context) {
	operator := c.GetString("admin_user")
	_, err := h.cfg.RotateAPIToken(c.Request.Context(), operator)
	if err != nil {
		msg := err.Error()
		h.respondAdminAction(c, false, false, msg, h.adminURL("/admin/integration?msg=")+url.QueryEscape(msg)+"&t=err", nil)
		return
	}
	h.logger().Warn("BEpusdt API Token 已轮换", "operator", operator, "ip", c.ClientIP())
	msg := "已生成新 API Token。后续下单请求请改用新 Token 签名，并保留原密钥用于验证历史订单回调"
	h.respondAdminAction(c, true, false, msg, h.adminURL("/admin/integration?msg=")+url.QueryEscape(msg)+"&token_rotated=1", nil)
}

type providerPatchTargets struct {
	uid         **string
	registerURL **string
	apiKey      **string
	apiSecret   **string
	passphrase  **string
	currencies  **[]string
	poll        **int
	lookback    **int
	defaultPoll int
	defaultLook int
}

func providerTargetsFor(scope string, p *settings.Patch, defaults *config.Config) (providerPatchTargets, bool) {
	switch scope {
	case config.ProviderBinance:
		return providerPatchTargets{
			uid: &p.BinanceUID, registerURL: &p.BinanceRegisterURL,
			apiKey: &p.BinanceAPIKey, apiSecret: &p.BinanceAPISecret,
			currencies: &p.BinanceCurrencies, poll: &p.BinancePollInterval, lookback: &p.BinanceLookback,
			defaultPoll: defaults.Binance.PollInterval, defaultLook: defaults.Binance.LookbackBuffer,
		}, true
	case config.ProviderOKX:
		return providerPatchTargets{
			uid: &p.OKXUID, registerURL: &p.OKXRegisterURL,
			apiKey: &p.OKXAPIKey, apiSecret: &p.OKXAPISecret, passphrase: &p.OKXPassphrase,
			currencies: &p.OKXCurrencies, poll: &p.OKXPollInterval, lookback: &p.OKXLookback,
			defaultPoll: defaults.OKX.PollInterval, defaultLook: defaults.OKX.LookbackBuffer,
		}, true
	case config.ProviderBybit:
		return providerPatchTargets{
			uid: &p.BybitUID, registerURL: &p.BybitRegisterURL,
			apiKey: &p.BybitAPIKey, apiSecret: &p.BybitAPISecret,
			currencies: &p.BybitCurrencies, poll: &p.BybitPollInterval, lookback: &p.BybitLookback,
			defaultPoll: defaults.Bybit.PollInterval, defaultLook: defaults.Bybit.LookbackBuffer,
		}, true
	case config.ProviderBitget:
		return providerPatchTargets{
			uid: &p.BitgetUID, registerURL: &p.BitgetRegisterURL,
			apiKey: &p.BitgetAPIKey, apiSecret: &p.BitgetAPISecret, passphrase: &p.BitgetPassphrase,
			currencies: &p.BitgetCurrencies, poll: &p.BitgetPollInterval, lookback: &p.BitgetLookback,
			defaultPoll: defaults.Bitget.PollInterval, defaultLook: defaults.Bitget.LookbackBuffer,
		}, true
	default:
		return providerPatchTargets{}, false
	}
}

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
	defaults := config.Default()
	if targets, isProvider := providerTargetsFor(scope, &p, defaults); isProvider {
		if clear {
			empty := ""
			none := []string{}
			poll := targets.defaultPoll
			look := targets.defaultLook
			*targets.uid = &empty
			*targets.registerURL = &empty
			*targets.apiKey = &empty
			*targets.apiSecret = &empty
			if targets.passphrase != nil {
				*targets.passphrase = &empty
			}
			*targets.currencies = &none
			*targets.poll = &poll
			*targets.lookback = &look
		} else {
			*targets.uid = receiver(scope+"_uid", cfg.ProviderUID(scope))
			*targets.registerURL = text(scope+"_register_url", false)
			*targets.apiKey = text(scope+"_api_key", true)
			*targets.apiSecret = text(scope+"_api_secret", true)
			if targets.passphrase != nil {
				*targets.passphrase = text(scope+"_passphrase", true)
			}
			*targets.currencies = currencies(scope + "_currencies")
			*targets.poll = integer(scope+"_poll_interval", "到账查询间隔（秒）", 2, 60)
			*targets.lookback = integer(scope+"_lookback", "回看窗口（分钟）", 1, 60)
		}
		p.VerifyProvider = scope
		p.VerifyAccounts = !clear && c.PostForm("verify_accounts") == "on"
		return p, errs
	}

	switch scope {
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
					errs = append(errs, "每次回调重试间隔须为 0 至 3600 秒，多项间隔请用逗号或空格分隔")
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
				errs = append(errs, "每次回调重试间隔须为 0 至 3600 秒，多项间隔请用逗号或空格分隔")
			}
			p.NotifyRetryDelays = &delays
		}
		p.NotifyMaxAttempts = integer("notify_max_attempts", "最多发送次数", 1, 10)
		p.NotifyTimeout = integer("notify_timeout", "每次回调超时（秒）", 3, 60)
	default:
		errs = append(errs, "无法识别要保存的设置分组，请刷新支付设置页后重试")
	}
	return p, errs
}
