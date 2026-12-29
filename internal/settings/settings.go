// Package settings 管理「后台可编辑的运行时配置」。
package settings

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"litepay/internal/amount"
	"litepay/internal/config"
	"litepay/internal/httpx"
	"litepay/internal/model"
	"litepay/internal/provider"
	"litepay/internal/store"

	"golang.org/x/crypto/bcrypt"
)

type Patch struct {
	AdminPath         *string `json:"admin_path,omitempty"`
	StoreURL          *string `json:"store_url,omitempty"`
	VerifyAccounts    bool    `json:"-"`
	VerifyProvider    string  `json:"-"`
	AdminUsername     *string `json:"admin_username,omitempty"`
	AdminPasswordHash *string `json:"admin_password_hash,omitempty"`
	// AdminPasswordSource is a bcrypt fingerprint of the config.yaml
	// admin.password in force when either account override was saved.
	AdminPasswordSource  *string   `json:"admin_password_source,omitempty"`
	BEpusdtReselect      *bool     `json:"bepusdt_reselect,omitempty"`
	BinanceCurrencies    *[]string `json:"binance_currencies,omitempty"`
	OKXCurrencies        *[]string `json:"okx_currencies,omitempty"`
	BybitCurrencies      *[]string `json:"bybit_currencies,omitempty"`
	BitgetCurrencies     *[]string `json:"bitget_currencies,omitempty"`
	CheckoutCurrencies   *[]string `json:"checkout_currencies,omitempty"`
	ProviderOrder        *[]string `json:"provider_order,omitempty"`
	CheckoutNote         *string   `json:"checkout_note,omitempty"`
	BinanceUID           *string   `json:"binance_uid,omitempty"`
	OKXUID               *string   `json:"okx_uid,omitempty"`
	BybitUID             *string   `json:"bybit_uid,omitempty"`
	BitgetUID            *string   `json:"bitget_uid,omitempty"`
	BinanceRegisterURL   *string   `json:"binance_register_url,omitempty"`
	OKXRegisterURL       *string   `json:"okx_register_url,omitempty"`
	BybitRegisterURL     *string   `json:"bybit_register_url,omitempty"`
	BitgetRegisterURL    *string   `json:"bitget_register_url,omitempty"`
	OrderExpireMinutes   *int      `json:"order_expire_minutes,omitempty"`
	OrderAmountStep      *string   `json:"order_amount_step,omitempty"`
	OrderMaxOffset       *int      `json:"order_max_offset,omitempty"`
	OrderMinAmount       *string   `json:"order_min_amount,omitempty"`
	OrderSlotGrace       *int      `json:"order_slot_grace,omitempty"`
	OrderAmountPrecision *int      `json:"order_amount_precision,omitempty"`
	BinancePollInterval  *int      `json:"binance_poll_interval,omitempty"`
	BinanceLookback      *int      `json:"binance_lookback,omitempty"`
	BinanceAPIKey        *string   `json:"binance_api_key,omitempty"`
	BinanceAPISecret     *string   `json:"binance_api_secret,omitempty"`
	OKXAPIKey            *string   `json:"okx_api_key,omitempty"`
	OKXAPISecret         *string   `json:"okx_api_secret,omitempty"`
	OKXPassphrase        *string   `json:"okx_passphrase,omitempty"`
	OKXPollInterval      *int      `json:"okx_poll_interval,omitempty"`
	OKXLookback          *int      `json:"okx_lookback,omitempty"`
	BybitAPIKey          *string   `json:"bybit_api_key,omitempty"`
	BybitAPISecret       *string   `json:"bybit_api_secret,omitempty"`
	BybitPollInterval    *int      `json:"bybit_poll_interval,omitempty"`
	BybitLookback        *int      `json:"bybit_lookback,omitempty"`
	BitgetAPIKey         *string   `json:"bitget_api_key,omitempty"`
	BitgetAPISecret      *string   `json:"bitget_api_secret,omitempty"`
	BitgetPassphrase     *string   `json:"bitget_passphrase,omitempty"`
	BitgetPollInterval   *int      `json:"bitget_poll_interval,omitempty"`
	BitgetLookback       *int      `json:"bitget_lookback,omitempty"`
	NotifyRetryDelays    *[]int    `json:"notify_retry_delays,omitempty"`
	NotifyMaxAttempts    *int      `json:"notify_max_attempts,omitempty"`
	NotifyTimeout        *int      `json:"notify_timeout,omitempty"`
	TelegramEnabled      *bool     `json:"telegram_enabled,omitempty"`
	TelegramBotToken     *string   `json:"telegram_bot_token,omitempty"`
	TelegramChatID       *string   `json:"telegram_chat_id,omitempty"`
	TelegramAPIBase      *string   `json:"telegram_api_base,omitempty"`
}

func applyTrim(dst, src *string) {
	if src != nil {
		*dst = strings.TrimSpace(*src)
	}
}
func applyVal[T any](dst, src *T) {
	if src != nil {
		*dst = *src
	}
}
func applySlice[T any](dst, src *[]T) {
	if src != nil {
		*dst = slices.Clone(*src)
	}
}
func ptr[T any](v T) *T { return &v }
func slicePtr[T any](v []T) *[]T {
	if v == nil {
		return nil
	}
	cp := slices.Clone(v)
	return &cp
}

func (p Patch) Apply(c *config.Config) {
	if c.AdminEnabled() && p.AdminPasswordHash != nil && config.IsBcryptHash(*p.AdminPasswordHash) {
		c.Admin.Password = *p.AdminPasswordHash
	}
	applyVal(&c.BEpusdt.Reselect, p.BEpusdtReselect)
	applyVal(&c.Notify.TelegramEnabled, p.TelegramEnabled)
	provCurrencies := [][2]*[]string{
		{&c.Checkout.BinanceCurrencies, p.BinanceCurrencies}, {&c.Checkout.OKXCurrencies, p.OKXCurrencies},
		{&c.Checkout.BybitCurrencies, p.BybitCurrencies}, {&c.Checkout.BitgetCurrencies, p.BitgetCurrencies},
	}
	if p.CheckoutCurrencies != nil {
		c.Checkout.Currencies = config.NormalizeCurrencies(*p.CheckoutCurrencies)
		for _, pair := range provCurrencies {
			if pair[1] == nil {
				*pair[0] = nil
			}
		}
	}
	for _, sl := range provCurrencies {
		applySlice(sl[0], sl[1])
	}
	if p.ProviderOrder != nil {
		c.Checkout.ProviderOrder = config.NormalizeProviderOrder(*p.ProviderOrder)
	}
	for _, s := range [][2]*string{
		{&c.Admin.Path, p.AdminPath}, {&c.Server.StoreURL, p.StoreURL}, {&c.Admin.Username, p.AdminUsername}, {&c.Checkout.Note, p.CheckoutNote},
		{&c.Checkout.Binance.UID, p.BinanceUID}, {&c.Checkout.OKX.UID, p.OKXUID}, {&c.Checkout.Bybit.UID, p.BybitUID}, {&c.Checkout.Bitget.UID, p.BitgetUID},
		{&c.Checkout.Binance.RegisterURL, p.BinanceRegisterURL}, {&c.Checkout.OKX.RegisterURL, p.OKXRegisterURL}, {&c.Checkout.Bybit.RegisterURL, p.BybitRegisterURL}, {&c.Checkout.Bitget.RegisterURL, p.BitgetRegisterURL},
		{&c.Order.AmountStep, p.OrderAmountStep}, {&c.Order.MinAmount, p.OrderMinAmount},
		{&c.Binance.APIKey, p.BinanceAPIKey}, {&c.Binance.APISecret, p.BinanceAPISecret},
		{&c.OKX.APIKey, p.OKXAPIKey}, {&c.OKX.APISecret, p.OKXAPISecret}, {&c.OKX.Passphrase, p.OKXPassphrase},
		{&c.Bybit.APIKey, p.BybitAPIKey}, {&c.Bybit.APISecret, p.BybitAPISecret},
		{&c.Bitget.APIKey, p.BitgetAPIKey}, {&c.Bitget.APISecret, p.BitgetAPISecret}, {&c.Bitget.Passphrase, p.BitgetPassphrase},
		{&c.Notify.TelegramBotToken, p.TelegramBotToken}, {&c.Notify.TelegramChatID, p.TelegramChatID}, {&c.Notify.TelegramAPIBase, p.TelegramAPIBase},
	} {
		applyTrim(s[0], s[1])
	}
	for _, n := range [][2]*int{
		{&c.Order.ExpireMinutes, p.OrderExpireMinutes}, {&c.Order.MaxOffset, p.OrderMaxOffset}, {&c.Order.SlotGraceSeconds, p.OrderSlotGrace}, {&c.Order.AmountPrecision, p.OrderAmountPrecision},
		{&c.Binance.PollInterval, p.BinancePollInterval}, {&c.Binance.LookbackBuffer, p.BinanceLookback},
		{&c.OKX.PollInterval, p.OKXPollInterval}, {&c.OKX.LookbackBuffer, p.OKXLookback},
		{&c.Bybit.PollInterval, p.BybitPollInterval}, {&c.Bybit.LookbackBuffer, p.BybitLookback},
		{&c.Bitget.PollInterval, p.BitgetPollInterval}, {&c.Bitget.LookbackBuffer, p.BitgetLookback},
		{&c.Notify.MaxAttempts, p.NotifyMaxAttempts}, {&c.Notify.TimeoutSeconds, p.NotifyTimeout},
	} {
		applyVal(n[0], n[1])
	}
	applySlice(&c.Notify.RetryDelays, p.NotifyRetryDelays)
}

func Snapshot(c *config.Config) Patch {
	return Patch{
		AdminPath: ptr(c.AdminPath()), StoreURL: ptr(c.Server.StoreURL), AdminUsername: ptr(c.Admin.Username), BEpusdtReselect: ptr(c.BEpusdt.Reselect),
		CheckoutCurrencies: slicePtr(c.Checkout.Currencies), ProviderOrder: slicePtr(c.Checkout.ProviderOrder), CheckoutNote: ptr(c.Checkout.Note),
		BinanceCurrencies: slicePtr(c.Checkout.BinanceCurrencies), OKXCurrencies: slicePtr(c.Checkout.OKXCurrencies), BybitCurrencies: slicePtr(c.Checkout.BybitCurrencies), BitgetCurrencies: slicePtr(c.Checkout.BitgetCurrencies),
		BinanceUID: ptr(c.Checkout.Binance.UID), OKXUID: ptr(c.Checkout.OKX.UID), BybitUID: ptr(c.Checkout.Bybit.UID), BitgetUID: ptr(c.Checkout.Bitget.UID),
		BinanceRegisterURL: ptr(c.Checkout.Binance.RegisterURL), OKXRegisterURL: ptr(c.Checkout.OKX.RegisterURL), BybitRegisterURL: ptr(c.Checkout.Bybit.RegisterURL), BitgetRegisterURL: ptr(c.Checkout.Bitget.RegisterURL),
		OrderExpireMinutes: ptr(c.Order.ExpireMinutes), OrderAmountStep: ptr(c.Order.AmountStep), OrderMaxOffset: ptr(c.Order.MaxOffset), OrderMinAmount: ptr(c.Order.MinAmount), OrderSlotGrace: ptr(c.Order.SlotGraceSeconds), OrderAmountPrecision: ptr(c.Order.AmountPrecision),
		BinancePollInterval: ptr(c.Binance.PollInterval), BinanceLookback: ptr(c.Binance.LookbackBuffer), BinanceAPIKey: ptr(c.Binance.APIKey), BinanceAPISecret: ptr(c.Binance.APISecret),
		OKXAPIKey: ptr(c.OKX.APIKey), OKXAPISecret: ptr(c.OKX.APISecret), OKXPassphrase: ptr(c.OKX.Passphrase), OKXPollInterval: ptr(c.OKX.PollInterval), OKXLookback: ptr(c.OKX.LookbackBuffer),
		BybitAPIKey: ptr(c.Bybit.APIKey), BybitAPISecret: ptr(c.Bybit.APISecret), BybitPollInterval: ptr(c.Bybit.PollInterval), BybitLookback: ptr(c.Bybit.LookbackBuffer),
		BitgetAPIKey: ptr(c.Bitget.APIKey), BitgetAPISecret: ptr(c.Bitget.APISecret), BitgetPassphrase: ptr(c.Bitget.Passphrase), BitgetPollInterval: ptr(c.Bitget.PollInterval), BitgetLookback: ptr(c.Bitget.LookbackBuffer),
		NotifyRetryDelays: slicePtr(c.Notify.RetryDelays), NotifyMaxAttempts: ptr(c.Notify.MaxAttempts), NotifyTimeout: ptr(c.Notify.TimeoutSeconds),
		TelegramEnabled: ptr(c.Notify.TelegramEnabled), TelegramBotToken: ptr(c.Notify.TelegramBotToken), TelegramChatID: ptr(c.Notify.TelegramChatID), TelegramAPIBase: ptr(c.Notify.TelegramAPIBase),
	}
}

// Saving unrelated checkout settings must not pin account or site defaults
// from config.yaml. An explicitly cleared store URL is still an override.
type adminOverrides struct {
	username, passwordHash, source string
	pathSet, storeURLSet           bool
}

func (a adminOverrides) snapshot(c *config.Config) Patch {
	snap := Snapshot(c)
	if !a.pathSet {
		snap.AdminPath = nil
	}
	if !a.storeURLSet {
		snap.StoreURL = nil
	}
	snap.AdminUsername = nil
	if a.username != "" {
		snap.AdminUsername = &a.username
	}
	if a.passwordHash != "" {
		snap.AdminPasswordHash = &a.passwordHash
	}
	if a.source != "" {
		snap.AdminPasswordSource = &a.source
	}
	return snap
}

type Manager struct {
	cur           atomic.Pointer[config.Config]
	st            *store.Store
	updateMu      sync.Mutex
	paymentMu     sync.RWMutex
	verifyAccount func(context.Context, *config.Config, string) error
	savedAdmin    adminOverrides
	// startupAdminPassword is admin.password from config.yaml, before any
	// password saved in the dashboard replaces it.
	startupAdminPassword string
}

func New(cfg *config.Config, st *store.Store) *Manager {
	base := clone(cfg)
	normalize(base)
	m := &Manager{st: st, verifyAccount: verifyCollectionAccount, startupAdminPassword: base.Admin.Password}
	m.cur.Store(base)
	return m
}

func (m *Manager) Get() *config.Config { return m.cur.Load() }

func (m *Manager) Load(ctx context.Context) error {
	if m == nil || m.st == nil {
		return nil
	}
	m.updateMu.Lock()
	defer m.updateMu.Unlock()
	m.paymentMu.Lock()
	defer m.paymentMu.Unlock()
	if !m.st.HasMasterKey() {
		key, err := store.ResolveMasterKey(m.Get().Server.MasterKeyFile, m.Get().Server.Production)
		if err != nil {
			return err
		}
		if len(key) > 0 {
			if err := m.st.SetMasterKey(key); err != nil {
				return err
			}
		}
	}
	if !m.st.HasMasterKey() {
		if m.Get().Server.Production {
			return fmt.Errorf("production 模式必须配置主密钥（LITEPAY_MASTER_KEY_FILE 或 LITEPAY_MASTER_KEY）")
		}
		slog.Warn("未配置主密钥，SQLite 敏感凭据将以明文存储；生产环境请配置 LITEPAY_MASTER_KEY_FILE")
	} else if err := m.st.MigrateCredentials(ctx); err != nil {
		return err
	}
	payload, err := m.st.LoadSettingPayload(ctx)
	if err != nil {
		return err
	}
	next := clone(m.cur.Load())
	var saved adminOverrides
	var p Patch
	persist := false
	if strings.TrimSpace(payload) != "" {
		if err := json.Unmarshal([]byte(payload), &p); err != nil {
			return fmt.Errorf("解析后台配置失败: %w", err)
		}
		if p.AdminUsername != nil {
			saved.username = *p.AdminUsername
		}
		if p.AdminPasswordHash != nil && config.IsBcryptHash(*p.AdminPasswordHash) {
			saved.passwordHash = *p.AdminPasswordHash
		}
		if p.AdminPasswordSource != nil {
			saved.source = *p.AdminPasswordSource
		}
		if (saved.username != "" || saved.passwordHash != "") && m.startupAdminPassword != "" {
			switch {
			case p.AdminPasswordSource == nil:
				// Saved before fingerprints existed: bind it to the current
				// config value, so that a later change of config.yaml wins.
				if saved.source, err = adminPasswordSource(m.startupAdminPassword); err != nil {
					return err
				}
				p.AdminPasswordSource = &saved.source
				persist = true
			case !adminPasswordSourceMatches(saved.source, m.startupAdminPassword):
				// The operator changed admin.password in config.yaml. That is the
				// documented way to rotate a leaked password, so it replaces the
				// password and username saved in the dashboard.
				slog.Warn("config.yaml 中的 admin.password 已更改，已丢弃后台保存的管理员账号与密码")
				p.AdminPasswordHash, p.AdminPasswordSource, p.AdminUsername = nil, nil, nil
				saved = adminOverrides{}
				persist = true
			}
		}
		// Retain explicit site settings independently of account resets.
		// Older payloads have no provenance, so preserve their stored values.
		saved.pathSet, saved.storeURLSet = p.AdminPath != nil, p.StoreURL != nil
		p.Apply(next)
		normalize(next)
	}
	if next.BEpusdt.APIToken, err = m.loadAPIToken(ctx); err != nil {
		return err
	}
	if err := Validate(next); err != nil {
		return fmt.Errorf("收款配置无效: %w", err)
	}
	if err := m.st.PinLegacyQuoteRules(ctx, quoteRules(next.Order)); err != nil {
		return fmt.Errorf("保留存量订单金额规则失败: %w", err)
	}
	if next.AdminEnabled() {
		if next.Admin.SessionSigningKey, err = m.st.AdminSessionKey(ctx); err != nil {
			return fmt.Errorf("读取后台会话签名密钥失败: %w", err)
		}
	}
	if next.BEpusdt.TokenVersion, err = m.st.InstallSigningKey(ctx, next.BEpusdt.APIToken, "startup", false); err != nil {
		return err
	}
	if persist {
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		if err := m.st.SaveSettingPayload(ctx, string(raw), "startup"); err != nil {
			return fmt.Errorf("保存后台配置失败: %w", err)
		}
	}
	m.savedAdmin = saved
	m.cur.Store(next)
	return nil
}

// adminPasswordSource fingerprints the config.yaml admin password. The value
// is pre-hashed because bcrypt reads at most 72 bytes.
func adminPasswordSource(password string) (string, error) {
	sum := sha256.Sum256([]byte(password))
	hash, err := bcrypt.GenerateFromPassword([]byte(hex.EncodeToString(sum[:])), bcrypt.DefaultCost)
	return string(hash), err
}

func adminPasswordSourceMatches(source, password string) bool {
	sum := sha256.Sum256([]byte(password))
	return bcrypt.CompareHashAndPassword([]byte(source), []byte(hex.EncodeToString(sum[:]))) == nil
}

func (m *Manager) loadAPIToken(ctx context.Context) (string, error) {
	stored, err := m.st.LoadCredential(ctx, "bepusdt_api_token")
	if err != nil {
		return "", err
	}
	if stored != nil && strings.TrimSpace(stored.Value) != "" {
		return stored.Value, nil
	}
	return newAPIToken()
}

func (m *Manager) RotateAPIToken(ctx context.Context, operator string) (string, error) {
	if m.Get().Server.Production && !m.Get().Server.MerchantKeyVersions {
		return "", fmt.Errorf("生产环境已禁用 Token 轮换，请确认商城支持使用原密钥验签历史订单回调后再启用")
	}
	token, err := newAPIToken()
	if err != nil {
		return "", err
	}
	m.updateMu.Lock()
	defer m.updateMu.Unlock()
	m.paymentMu.Lock()
	defer m.paymentMu.Unlock()
	version, err := m.st.InstallSigningKey(ctx, token, operator, true)
	if err != nil {
		return "", err
	}
	next := clone(m.cur.Load())
	next.BEpusdt.APIToken, next.BEpusdt.TokenVersion = token, version
	m.cur.Store(next)
	return token, nil
}

func newAPIToken() (string, error) {
	var buf [24]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func (m *Manager) Update(ctx context.Context, p Patch, operator string) error {
	return m.update(ctx, p, operator, nil)
}

func (m *Manager) UpdateWithVerification(ctx context.Context, p Patch, operator string) ([]AccountVerification, error) {
	var report []AccountVerification
	err := m.update(ctx, p, operator, &report)
	return report, err
}

func (m *Manager) update(ctx context.Context, p Patch, operator string, report *[]AccountVerification) error {
	m.updateMu.Lock()
	defer m.updateMu.Unlock()

	current := m.cur.Load()
	next := clone(current)
	p.Apply(next)
	normalize(next)
	if err := Validate(next); err != nil {
		return err
	}

	sensitive := current.Order.SlotGraceSeconds != next.Order.SlotGraceSeconds || !slices.Equal(current.Checkout.Currencies, next.Checkout.Currencies)
	changed := make(map[string]bool, 4)
	for _, spec := range provider.All() {
		oldRC, _ := provider.ConfigOf(current, spec.Key)
		newRC, _ := provider.ConfigOf(next, spec.Key)
		if oldRC.UID != newRC.UID || !slices.Equal(oldRC.Currencies, newRC.Currencies) {
			sensitive = true
		}
		changed[spec.Key] = !oldRC.Enabled || oldRC.APIKey != newRC.APIKey || oldRC.APISecret != newRC.APISecret || oldRC.Passphrase != newRC.Passphrase || oldRC.UID != newRC.UID
	}
	if p.VerifyProvider != "" && !provider.IsValid(p.VerifyProvider) {
		return fmt.Errorf("无法识别待核验的收款平台，请在支付设置中重新选择")
	}
	checks := verificationTargets(next)
	if p.VerifyAccounts && p.VerifyProvider != "" && !next.ProviderEnabled(p.VerifyProvider) {
		for _, check := range checks {
			if check.Provider == p.VerifyProvider {
				return fmt.Errorf("核验收款账户还缺少以下设置：%s", strings.Join(check.Missing, "、"))
			}
		}
	}
	if p.VerifyAccounts && !next.AnyProviderEnabled() {
		return fmt.Errorf("请至少为一个收款平台填写收款 UID 和 API 凭据，并选择开放币种")
	}
	for i := range checks {
		check := &checks[i]
		if !next.ProviderEnabled(check.Provider) || (!(p.VerifyAccounts && (p.VerifyProvider == "" || p.VerifyProvider == check.Provider)) && !changed[check.Provider]) {
			continue
		}
		if err := m.verifyAccount(ctx, next, check.Provider); err != nil {
			return err
		}
		check.Verified = true
	}

	saved := m.savedAdmin
	saved.pathSet = saved.pathSet || p.AdminPath != nil
	saved.storeURLSet = saved.storeURLSet || p.StoreURL != nil
	if next.AdminEnabled() {
		if p.AdminUsername != nil {
			saved.username = next.Admin.Username
		}
		if p.AdminPasswordHash != nil && config.IsBcryptHash(*p.AdminPasswordHash) {
			saved.passwordHash = *p.AdminPasswordHash
		}
		if (saved.username != "" || saved.passwordHash != "") && saved.source == "" {
			source, err := adminPasswordSource(m.startupAdminPassword)
			if err != nil {
				return err
			}
			saved.source = source
		}
	}
	payload, err := json.Marshal(saved.snapshot(next))
	if err != nil {
		return err
	}

	m.paymentMu.Lock()
	defer m.paymentMu.Unlock()
	if sensitive {
		if active, err := m.st.HasActivePayments(ctx); err != nil {
			return err
		} else if active {
			return fmt.Errorf("仍有订单待确认付款，请处理完成后再更改收款 UID、开放币种或过期宽限期")
		}
	}
	if err := m.st.SaveSettingPayload(ctx, string(payload), operator); err != nil {
		return fmt.Errorf("未能保存设置：%w", err)
	}
	m.savedAdmin = saved
	m.cur.Store(next)
	if report != nil {
		*report = checks
		if p.VerifyProvider != "" {
			for _, check := range checks {
				if check.Provider == p.VerifyProvider {
					*report = []AccountVerification{check}
					break
				}
			}
		}
	}
	return nil
}

func normalize(c *config.Config) {
	c.NormalizePaymentCurrencies()
	c.Checkout.ProviderOrder = config.NormalizeProviderOrder(c.Checkout.ProviderOrder)
}

func Validate(c *config.Config) error {
	if err := c.ValidateWebRoutes(); err != nil {
		return err
	}
	if strings.TrimSpace(c.Admin.Username) == "" || utf8.RuneCountInString(c.Admin.Username) > 64 {
		return fmt.Errorf("请填写管理员用户名，最多 64 个字符")
	}
	if len(strings.TrimSpace(c.BEpusdt.APIToken)) < 16 {
		return fmt.Errorf("BEpusdt API Token 至少需要 16 字节，建议使用 32 位随机字符串")
	}
	for _, spec := range provider.All() {
		rc, _ := provider.ConfigOf(c, spec.Key)
		if raw := strings.TrimSpace(rc.RegisterURL); raw != "" {
			if len(raw) > 512 {
				return fmt.Errorf("请缩短 %s 注册邀请链接，最长 512 字节", spec.Name)
			}
			if httpx.ParseWebURL(raw) == nil {
				return fmt.Errorf("请填写完整的 %s 注册邀请链接，地址须以 http:// 或 https:// 开头", spec.Name)
			}
		}
		if rc.PollInterval < 2 || rc.PollInterval > 60 {
			return fmt.Errorf("%s 到账查询间隔须为 2 至 60 秒", spec.Name)
		}
		if rc.LookbackBuffer < 1 || rc.LookbackBuffer > 60 {
			return fmt.Errorf("%s 回看窗口须为 1 至 60 分钟", spec.Name)
		}
	}
	for _, cur := range c.Checkout.Currencies {
		if !config.IsSupportedCurrency(cur) {
			return fmt.Errorf("暂不支持 %s，请选择 USDT 或 USDC", cur)
		}
	}
	step, err := amount.Parse(c.Order.AmountStep)
	if err != nil || step <= 0 || step > amount.Scale {
		return fmt.Errorf("金额步长须大于 0 且不超过 1")
	}
	minUnits, err := amount.Parse(c.Order.MinAmount)
	if err != nil || minUnits <= 0 {
		return fmt.Errorf("最低应付金额须大于 0")
	}
	for _, check := range []struct {
		bad bool
		msg string
	}{
		{c.Order.ExpireMinutes < 1 || c.Order.ExpireMinutes > 1440, "订单有效期须为 1 至 1440 分钟"},
		{c.Order.MaxOffset < 1 || c.Order.MaxOffset > 900, "最大尾差档位须为 1 至 900 的整数"},
		{c.Order.SlotGraceSeconds < 0 || c.Order.SlotGraceSeconds > 3600, "过期宽限期须为 0 至 3600 秒"},
		{c.Order.AmountPrecision < 2 || c.Order.AmountPrecision > 6, "应付金额小数位须为 2 至 6 位"},
		{len(c.Notify.RetryDelays) == 0, "回调重试间隔不能为空，请至少填写一项秒数"},
		{c.Notify.MaxAttempts < 1 || c.Notify.MaxAttempts > 10, "最多发送次数须为 1 至 10 次"},
		{c.Notify.TimeoutSeconds < 3 || c.Notify.TimeoutSeconds > 60, "每次回调超时须为 3 至 60 秒"},
	} {
		if check.bad {
			return fmt.Errorf("%s", check.msg)
		}
	}
	quantum := amount.Quantum(c.Order.AmountPrecision)
	if minUnits > amount.MaxMall-quantum {
		return fmt.Errorf("按当前小数位数，最低应付金额最高可设为 %s", amount.String(amount.MaxMall-quantum))
	}
	if step%quantum != 0 {
		return fmt.Errorf("金额步长精度过高，请减少步长小数位数，或调高应付金额小数位")
	}
	for _, d := range c.Notify.RetryDelays {
		if d < 0 || d > 3600 {
			return fmt.Errorf("每次回调重试间隔须为 0 至 3600 秒")
		}
	}
	if strings.TrimSpace(c.Notify.TelegramAPIBase) == "" {
		c.Notify.TelegramAPIBase = "https://api.telegram.org"
	}
	if c.Notify.TelegramEnabled {
		if strings.TrimSpace(c.Notify.TelegramBotToken) == "" || strings.TrimSpace(c.Notify.TelegramChatID) == "" {
			return fmt.Errorf("开启 Telegram 告警时，须填写 Bot Token 和 Chat ID")
		}
	}
	if raw := strings.TrimSpace(c.Notify.TelegramAPIBase); raw != "" && httpx.ParseWebURL(raw) == nil {
		return fmt.Errorf("Telegram API 地址须以 http:// 或 https:// 开头")
	}
	return nil
}

func clone(c *config.Config) *config.Config {
	n := *c
	n.Server.NotifyHosts, n.Server.TrustedProxies = slices.Clone(c.Server.NotifyHosts), slices.Clone(c.Server.TrustedProxies)
	n.Checkout.Currencies, n.Checkout.ProviderOrder = slices.Clone(c.Checkout.Currencies), slices.Clone(c.Checkout.ProviderOrder)
	n.Checkout.BinanceCurrencies, n.Checkout.OKXCurrencies = slices.Clone(c.Checkout.BinanceCurrencies), slices.Clone(c.Checkout.OKXCurrencies)
	n.Checkout.BybitCurrencies, n.Checkout.BitgetCurrencies = slices.Clone(c.Checkout.BybitCurrencies), slices.Clone(c.Checkout.BitgetCurrencies)
	n.Notify.RetryDelays = slices.Clone(c.Notify.RetryDelays)
	return &n
}

func (m *Manager) UpdatedAt(ctx context.Context) time.Time {
	t, _ := m.st.SettingUpdatedAt(ctx)
	return t
}
func (m *Manager) WithPaymentConfig(fn func()) {
	m.paymentMu.RLock()
	defer m.paymentMu.RUnlock()
	fn()
}

// Both callers hold paymentMu and use the validated, effective configuration.
func quoteRules(order config.OrderConfig) model.QuoteRules {
	step, _ := amount.Parse(order.AmountStep)
	minimum, _ := amount.Parse(order.MinAmount)
	return model.QuoteRules{Precision: order.AmountPrecision, Step: step, Minimum: minimum, MaxOffset: order.MaxOffset}
}

func (m *Manager) CreateOrder(ctx context.Context, checked *config.Config, order model.Order, providerErr error) (*model.Order, error) {
	m.paymentMu.RLock()
	defer m.paymentMu.RUnlock()
	if m.Get() != checked {
		return nil, fmt.Errorf("payment settings changed; retry order creation")
	}
	order.QuoteRules = quoteRules(checked.Order)
	return m.st.CreateOrderIfAvailable(ctx, order, providerErr, checked.Server.CancelSyncRequired, checked.ValidateNotifyURL)
}
