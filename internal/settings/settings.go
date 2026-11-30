// Package settings 管理「后台可编辑的运行时配置」。
//
// 设计要点：
//   - 所有业务字段集中在 Patch 中，保存后写入 settings 表（JSON），重启后自动恢复；
//   - 内存中以原子指针持有 *config.Config 快照：更新时先深拷贝、再改、再原子替换，
//     读者始终拿到一份自洽的快照，无需加锁也不会读到半更新状态；
//   - SQLite 是业务配置的唯一来源；config.yaml 只保存启动参数。
package settings

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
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
	"litepay/internal/store"
)

// Patch 配置补丁：字段为指针，nil 表示“不修改”。
type Patch struct {
	AdminPath         *string `json:"admin_path,omitempty"`
	StoreURL          *string `json:"store_url,omitempty"`
	VerifyAccounts    bool    `json:"-"`
	VerifyProvider    string  `json:"-"`
	AdminUsername     *string `json:"admin_username,omitempty"`
	AdminPasswordHash *string `json:"admin_password_hash,omitempty"`
	BEpusdtReselect   *bool   `json:"bepusdt_reselect,omitempty"`

	// 收款信息
	BinanceCurrencies  *[]string `json:"binance_currencies,omitempty"`
	OKXCurrencies      *[]string `json:"okx_currencies,omitempty"`
	BybitCurrencies    *[]string `json:"bybit_currencies,omitempty"`
	BitgetCurrencies   *[]string `json:"bitget_currencies,omitempty"`
	CheckoutCurrencies *[]string `json:"checkout_currencies,omitempty"`
	ProviderOrder      *[]string `json:"provider_order,omitempty"`
	CheckoutNote       *string   `json:"checkout_note,omitempty"`
	BinanceUID         *string   `json:"binance_uid,omitempty"`
	OKXUID             *string   `json:"okx_uid,omitempty"`
	BybitUID           *string   `json:"bybit_uid,omitempty"`
	BitgetUID          *string   `json:"bitget_uid,omitempty"`
	BinanceRegisterURL *string   `json:"binance_register_url,omitempty"`
	OKXRegisterURL     *string   `json:"okx_register_url,omitempty"`
	BybitRegisterURL   *string   `json:"bybit_register_url,omitempty"`
	BitgetRegisterURL  *string   `json:"bitget_register_url,omitempty"`

	// 订单
	OrderExpireMinutes   *int    `json:"order_expire_minutes,omitempty"`
	OrderAmountStep      *string `json:"order_amount_step,omitempty"`
	OrderMaxOffset       *int    `json:"order_max_offset,omitempty"`
	OrderMinAmount       *string `json:"order_min_amount,omitempty"`
	OrderSlotGrace       *int    `json:"order_slot_grace,omitempty"`
	OrderAmountPrecision *int    `json:"order_amount_precision,omitempty"`

	// 币安
	BinancePollInterval *int    `json:"binance_poll_interval,omitempty"`
	BinanceLookback     *int    `json:"binance_lookback,omitempty"`
	BinanceAPIKey       *string `json:"binance_api_key,omitempty"`
	BinanceAPISecret    *string `json:"binance_api_secret,omitempty"`

	// OKX
	OKXAPIKey       *string `json:"okx_api_key,omitempty"`
	OKXAPISecret    *string `json:"okx_api_secret,omitempty"`
	OKXPassphrase   *string `json:"okx_passphrase,omitempty"`
	OKXPollInterval *int    `json:"okx_poll_interval,omitempty"`
	OKXLookback     *int    `json:"okx_lookback,omitempty"`

	// Bybit
	BybitAPIKey       *string `json:"bybit_api_key,omitempty"`
	BybitAPISecret    *string `json:"bybit_api_secret,omitempty"`
	BybitPollInterval *int    `json:"bybit_poll_interval,omitempty"`
	BybitLookback     *int    `json:"bybit_lookback,omitempty"`

	// Bitget
	BitgetAPIKey       *string `json:"bitget_api_key,omitempty"`
	BitgetAPISecret    *string `json:"bitget_api_secret,omitempty"`
	BitgetPassphrase   *string `json:"bitget_passphrase,omitempty"`
	BitgetPollInterval *int    `json:"bitget_poll_interval,omitempty"`
	BitgetLookback     *int    `json:"bitget_lookback,omitempty"`

	// 回调
	NotifyRetryDelays *[]int `json:"notify_retry_delays,omitempty"`
	NotifyMaxAttempts *int   `json:"notify_max_attempts,omitempty"`
	NotifyTimeout     *int   `json:"notify_timeout,omitempty"`
}

// Apply 把补丁应用到配置副本。
func (p Patch) Apply(c *config.Config) {
	if p.AdminPath != nil {
		c.Admin.Path = strings.TrimSpace(*p.AdminPath)
	}
	if p.StoreURL != nil {
		c.Server.StoreURL = strings.TrimSpace(*p.StoreURL)
	}
	if p.AdminUsername != nil {
		c.Admin.Username = strings.TrimSpace(*p.AdminUsername)
	}
	// An empty startup password disables the admin routes even if a previous
	// installation persisted a password change in this database.
	if c.AdminEnabled() && p.AdminPasswordHash != nil && config.IsBcryptHash(*p.AdminPasswordHash) {
		c.Admin.Password = *p.AdminPasswordHash
	}
	if p.BEpusdtReselect != nil {
		c.BEpusdt.Reselect = *p.BEpusdtReselect
	}
	if p.CheckoutCurrencies != nil {
		c.Checkout.Currencies = config.NormalizeCurrencies(*p.CheckoutCurrencies)
		if p.BinanceCurrencies == nil {
			c.Checkout.BinanceCurrencies = nil
		}
		if p.OKXCurrencies == nil {
			c.Checkout.OKXCurrencies = nil
		}
		if p.BybitCurrencies == nil {
			c.Checkout.BybitCurrencies = nil
		}
		if p.BitgetCurrencies == nil {
			c.Checkout.BitgetCurrencies = nil
		}
	}
	if p.BinanceCurrencies != nil {
		c.Checkout.BinanceCurrencies = append([]string{}, (*p.BinanceCurrencies)...)
	}
	if p.OKXCurrencies != nil {
		c.Checkout.OKXCurrencies = append([]string{}, (*p.OKXCurrencies)...)
	}
	if p.BybitCurrencies != nil {
		c.Checkout.BybitCurrencies = append([]string{}, (*p.BybitCurrencies)...)
	}
	if p.BitgetCurrencies != nil {
		c.Checkout.BitgetCurrencies = append([]string{}, (*p.BitgetCurrencies)...)
	}
	if p.CheckoutNote != nil {
		c.Checkout.Note = strings.TrimSpace(*p.CheckoutNote)
	}
	if p.ProviderOrder != nil {
		c.Checkout.ProviderOrder = config.NormalizeProviderOrder(*p.ProviderOrder)
	}
	if p.BinanceUID != nil {
		c.Checkout.Binance.UID = strings.TrimSpace(*p.BinanceUID)
	}
	if p.OKXUID != nil {
		c.Checkout.OKX.UID = strings.TrimSpace(*p.OKXUID)
	}
	if p.BybitUID != nil {
		c.Checkout.Bybit.UID = strings.TrimSpace(*p.BybitUID)
	}
	if p.BitgetUID != nil {
		c.Checkout.Bitget.UID = strings.TrimSpace(*p.BitgetUID)
	}
	if p.BinanceRegisterURL != nil {
		c.Checkout.Binance.RegisterURL = strings.TrimSpace(*p.BinanceRegisterURL)
	}
	if p.OKXRegisterURL != nil {
		c.Checkout.OKX.RegisterURL = strings.TrimSpace(*p.OKXRegisterURL)
	}
	if p.BybitRegisterURL != nil {
		c.Checkout.Bybit.RegisterURL = strings.TrimSpace(*p.BybitRegisterURL)
	}
	if p.BitgetRegisterURL != nil {
		c.Checkout.Bitget.RegisterURL = strings.TrimSpace(*p.BitgetRegisterURL)
	}

	if p.OrderExpireMinutes != nil {
		c.Order.ExpireMinutes = *p.OrderExpireMinutes
	}
	if p.OrderAmountStep != nil {
		c.Order.AmountStep = strings.TrimSpace(*p.OrderAmountStep)
	}
	if p.OrderMaxOffset != nil {
		c.Order.MaxOffset = *p.OrderMaxOffset
	}
	if p.OrderMinAmount != nil {
		c.Order.MinAmount = strings.TrimSpace(*p.OrderMinAmount)
	}
	if p.OrderSlotGrace != nil {
		c.Order.SlotGraceSeconds = *p.OrderSlotGrace
	}
	if p.OrderAmountPrecision != nil {
		c.Order.AmountPrecision = *p.OrderAmountPrecision
	}

	if p.BinancePollInterval != nil {
		c.Binance.PollInterval = *p.BinancePollInterval
	}
	if p.BinanceLookback != nil {
		c.Binance.LookbackBuffer = *p.BinanceLookback
	}
	if p.BinanceAPIKey != nil {
		c.Binance.APIKey = strings.TrimSpace(*p.BinanceAPIKey)
	}
	if p.BinanceAPISecret != nil {
		c.Binance.APISecret = strings.TrimSpace(*p.BinanceAPISecret)
	}

	if p.OKXAPIKey != nil {
		c.OKX.APIKey = strings.TrimSpace(*p.OKXAPIKey)
	}
	if p.OKXAPISecret != nil {
		c.OKX.APISecret = strings.TrimSpace(*p.OKXAPISecret)
	}
	if p.OKXPassphrase != nil {
		c.OKX.Passphrase = strings.TrimSpace(*p.OKXPassphrase)
	}
	if p.OKXPollInterval != nil {
		c.OKX.PollInterval = *p.OKXPollInterval
	}
	if p.OKXLookback != nil {
		c.OKX.LookbackBuffer = *p.OKXLookback
	}
	if p.BybitAPIKey != nil {
		c.Bybit.APIKey = strings.TrimSpace(*p.BybitAPIKey)
	}
	if p.BybitAPISecret != nil {
		c.Bybit.APISecret = strings.TrimSpace(*p.BybitAPISecret)
	}
	if p.BybitPollInterval != nil {
		c.Bybit.PollInterval = *p.BybitPollInterval
	}
	if p.BybitLookback != nil {
		c.Bybit.LookbackBuffer = *p.BybitLookback
	}
	if p.BitgetAPIKey != nil {
		c.Bitget.APIKey = strings.TrimSpace(*p.BitgetAPIKey)
	}
	if p.BitgetAPISecret != nil {
		c.Bitget.APISecret = strings.TrimSpace(*p.BitgetAPISecret)
	}
	if p.BitgetPassphrase != nil {
		c.Bitget.Passphrase = strings.TrimSpace(*p.BitgetPassphrase)
	}
	if p.BitgetPollInterval != nil {
		c.Bitget.PollInterval = *p.BitgetPollInterval
	}
	if p.BitgetLookback != nil {
		c.Bitget.LookbackBuffer = *p.BitgetLookback
	}
	if p.NotifyRetryDelays != nil {
		c.Notify.RetryDelays = append([]int(nil), (*p.NotifyRetryDelays)...)
	}
	if p.NotifyMaxAttempts != nil {
		c.Notify.MaxAttempts = *p.NotifyMaxAttempts
	}
	if p.NotifyTimeout != nil {
		c.Notify.TimeoutSeconds = *p.NotifyTimeout
	}
}

// Snapshot 把当前配置的可变部分导出为补丁（用于持久化）。
func Snapshot(c *config.Config) Patch {
	s := func(v string) *string { return &v }
	i := func(v int) *int { return &v }
	b := func(v bool) *bool { return &v }
	ss := func(v []string) *[]string {
		if v == nil {
			return nil
		}
		cp := make([]string, len(v))
		copy(cp, v)
		return &cp
	}
	is := func(v []int) *[]int {
		if v == nil {
			return nil
		}
		cp := make([]int, len(v))
		copy(cp, v)
		return &cp
	}

	return Patch{
		AdminPath:          s(c.AdminPath()),
		StoreURL:           s(c.Server.StoreURL),
		AdminUsername:      s(c.Admin.Username),
		BEpusdtReselect:    b(c.BEpusdt.Reselect),
		CheckoutCurrencies: ss(c.Checkout.Currencies),
		ProviderOrder:      ss(c.Checkout.ProviderOrder),
		BinanceCurrencies:  ss(c.Checkout.BinanceCurrencies),
		OKXCurrencies:      ss(c.Checkout.OKXCurrencies),
		BybitCurrencies:    ss(c.Checkout.BybitCurrencies),
		BitgetCurrencies:   ss(c.Checkout.BitgetCurrencies),
		CheckoutNote:       s(c.Checkout.Note),
		BinanceUID:         s(c.Checkout.Binance.UID),
		OKXUID:             s(c.Checkout.OKX.UID),
		BybitUID:           s(c.Checkout.Bybit.UID),
		BitgetUID:          s(c.Checkout.Bitget.UID),
		BinanceRegisterURL: s(c.Checkout.Binance.RegisterURL),
		OKXRegisterURL:     s(c.Checkout.OKX.RegisterURL),
		BybitRegisterURL:   s(c.Checkout.Bybit.RegisterURL),
		BitgetRegisterURL:  s(c.Checkout.Bitget.RegisterURL),

		OrderExpireMinutes:   i(c.Order.ExpireMinutes),
		OrderAmountStep:      s(c.Order.AmountStep),
		OrderMaxOffset:       i(c.Order.MaxOffset),
		OrderMinAmount:       s(c.Order.MinAmount),
		OrderSlotGrace:       i(c.Order.SlotGraceSeconds),
		OrderAmountPrecision: i(c.Order.AmountPrecision),

		BinancePollInterval: i(c.Binance.PollInterval),
		BinanceLookback:     i(c.Binance.LookbackBuffer),
		BinanceAPIKey:       s(c.Binance.APIKey),
		BinanceAPISecret:    s(c.Binance.APISecret),

		OKXAPIKey:       s(c.OKX.APIKey),
		OKXAPISecret:    s(c.OKX.APISecret),
		OKXPassphrase:   s(c.OKX.Passphrase),
		OKXPollInterval: i(c.OKX.PollInterval),
		OKXLookback:     i(c.OKX.LookbackBuffer),

		BybitAPIKey:       s(c.Bybit.APIKey),
		BybitAPISecret:    s(c.Bybit.APISecret),
		BybitPollInterval: i(c.Bybit.PollInterval),
		BybitLookback:     i(c.Bybit.LookbackBuffer),

		BitgetAPIKey:       s(c.Bitget.APIKey),
		BitgetAPISecret:    s(c.Bitget.APISecret),
		BitgetPassphrase:   s(c.Bitget.Passphrase),
		BitgetPollInterval: i(c.Bitget.PollInterval),
		BitgetLookback:     i(c.Bitget.LookbackBuffer),

		NotifyRetryDelays: is(c.Notify.RetryDelays),
		NotifyMaxAttempts: i(c.Notify.MaxAttempts),
		NotifyTimeout:     i(c.Notify.TimeoutSeconds),
	}
}

// Manager 持有当前生效配置。
type Manager struct {
	cur                atomic.Pointer[config.Config]
	st                 *store.Store
	updateMu           sync.Mutex // Serializes configuration writers, including account verification.
	paymentMu          sync.Mutex // Serializes order admission and payment selection with publication.
	verifyAccount      func(context.Context, *config.Config, string) error
	savedAdminPassword string // A persisted dashboard override takes precedence over the startup password.
}

// New 创建配置管理器。
func New(cfg *config.Config, st *store.Store) *Manager {
	base := clone(cfg)
	normalize(base)
	m := &Manager{st: st, verifyAccount: verifyCollectionAccount}
	m.cur.Store(base)
	return m
}

// Get 返回当前配置快照（只读，调用方不得修改）。
func (m *Manager) Get() *config.Config { return m.cur.Load() }

// Load 启动时应用数据库中的覆盖项。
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
	} else {
		if err := m.st.MigrateCredentials(ctx); err != nil {
			return err
		}
	}
	payload, err := m.st.LoadSettingPayload(ctx)
	if err != nil {
		return err
	}
	next := clone(m.cur.Load())
	var savedAdminPassword string
	if strings.TrimSpace(payload) != "" {
		var p Patch
		if err := json.Unmarshal([]byte(payload), &p); err != nil {
			return fmt.Errorf("解析后台配置失败: %w", err)
		}
		p.Apply(next)
		if p.AdminPasswordHash != nil && config.IsBcryptHash(*p.AdminPasswordHash) {
			savedAdminPassword = *p.AdminPasswordHash
		}
		normalize(next)
	}
	next.BEpusdt.APIToken, err = m.loadAPIToken(ctx)
	if err != nil {
		return err
	}
	if err := Validate(next); err != nil {
		return fmt.Errorf("收款配置无效: %w", err)
	}
	if next.AdminEnabled() {
		next.Admin.SessionSigningKey, err = m.st.AdminSessionKey(ctx)
		if err != nil {
			return fmt.Errorf("读取后台会话签名密钥失败: %w", err)
		}
	}
	next.BEpusdt.TokenVersion, err = m.st.InstallSigningKey(ctx, next.BEpusdt.APIToken, "startup", false)
	if err != nil {
		return err
	}
	m.savedAdminPassword = savedAdminPassword
	m.cur.Store(next)
	return nil
}

// A new token stays private until the complete startup configuration passes validation.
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
		return "", fmt.Errorf("生产环境已禁用 Token 轮换。请验证商城能用原密钥处理历史订单回调，再启用轮换")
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
	next.BEpusdt.APIToken = token
	next.BEpusdt.TokenVersion = version
	m.cur.Store(next)
	return token, nil
}

func newAPIToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// Update 应用补丁：校验 → 持久化 → 原子替换。
func (m *Manager) Update(ctx context.Context, p Patch, operator string) error {
	return m.update(ctx, p, operator, nil)
}

// UpdateWithVerification returns only checks completed for the configuration that was saved.
func (m *Manager) UpdateWithVerification(ctx context.Context, p Patch, operator string) ([]AccountVerification, error) {
	var report []AccountVerification
	err := m.update(ctx, p, operator, &report)
	return report, err
}

func (m *Manager) update(ctx context.Context, p Patch, operator string, report *[]AccountVerification) error {
	m.updateMu.Lock()
	defer m.updateMu.Unlock()

	next := clone(m.cur.Load())
	p.Apply(next)
	normalize(next)
	if err := Validate(next); err != nil {
		return err
	}

	current := m.cur.Load()
	// 只有会改变到账归属或付款窗口的字段需要在待付款期间冻结。API 凭据不改变
	// 归属（换 Key 仍须通过 UID 核验），必须允许在扫描失败时随时修正。
	sensitive := current.Checkout.Binance.UID != next.Checkout.Binance.UID || current.Checkout.OKX.UID != next.Checkout.OKX.UID || current.Checkout.Bybit.UID != next.Checkout.Bybit.UID || current.Checkout.Bitget.UID != next.Checkout.Bitget.UID ||
		current.Order.SlotGraceSeconds != next.Order.SlotGraceSeconds || !reflect.DeepEqual(current.Checkout.Currencies, next.Checkout.Currencies) ||
		!reflect.DeepEqual(current.Checkout.BinanceCurrencies, next.Checkout.BinanceCurrencies) || !reflect.DeepEqual(current.Checkout.OKXCurrencies, next.Checkout.OKXCurrencies) || !reflect.DeepEqual(current.Checkout.BybitCurrencies, next.Checkout.BybitCurrencies) || !reflect.DeepEqual(current.Checkout.BitgetCurrencies, next.Checkout.BitgetCurrencies)
	if p.VerifyProvider != "" && p.VerifyProvider != config.ProviderBinance && p.VerifyProvider != config.ProviderOKX && p.VerifyProvider != config.ProviderBybit && p.VerifyProvider != config.ProviderBitget {
		return fmt.Errorf("无法识别待核验的平台。请在支付设置中重新选择")
	}
	if p.VerifyAccounts && p.VerifyProvider != "" && !next.ProviderEnabled(p.VerifyProvider) {
		for _, check := range verificationTargets(next) {
			if check.Provider == p.VerifyProvider {
				return fmt.Errorf("核验收款账户还缺少以下设置：%s", strings.Join(check.Missing, "、"))
			}
		}
	}
	if p.VerifyAccounts && !next.AnyProviderEnabled() {
		return fmt.Errorf("请先为一个平台填写收款 UID 和 API 凭据，并选择开放币种")
	}
	// Verify changed collection accounts before publishing or persisting credentials.
	changed := map[string]bool{
		config.ProviderBinance: !current.BinanceEnabled() || current.Binance.APIKey != next.Binance.APIKey || current.Binance.APISecret != next.Binance.APISecret || current.Checkout.Binance.UID != next.Checkout.Binance.UID,
		config.ProviderOKX:     !current.OKXEnabled() || current.OKX.APIKey != next.OKX.APIKey || current.OKX.APISecret != next.OKX.APISecret || current.OKX.Passphrase != next.OKX.Passphrase || current.Checkout.OKX.UID != next.Checkout.OKX.UID,
		config.ProviderBybit:   !current.BybitEnabled() || current.Bybit.APIKey != next.Bybit.APIKey || current.Bybit.APISecret != next.Bybit.APISecret || current.Checkout.Bybit.UID != next.Checkout.Bybit.UID,
		config.ProviderBitget:  !current.BitgetEnabled() || current.Bitget.APIKey != next.Bitget.APIKey || current.Bitget.APISecret != next.Bitget.APISecret || current.Bitget.Passphrase != next.Bitget.Passphrase || current.Checkout.Bitget.UID != next.Checkout.Bitget.UID,
	}
	checks := verificationTargets(next)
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
	// 持久化完整可变配置，保证重启后一致
	snap := Snapshot(next)
	savedAdminPassword := m.savedAdminPassword
	if next.AdminEnabled() && p.AdminPasswordHash != nil && config.IsBcryptHash(*p.AdminPasswordHash) {
		savedAdminPassword = *p.AdminPasswordHash
	}
	if savedAdminPassword != "" {
		snap.AdminPasswordHash = &savedAdminPassword
	}

	payload, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	// Orders can be created under the current configuration during verification.
	// Check for them while publishing, after the external requests have finished.
	m.paymentMu.Lock()
	defer m.paymentMu.Unlock()
	if sensitive {
		active, err := m.st.HasActivePayments(ctx)
		if err != nil {
			return err
		}
		if active {
			return fmt.Errorf("仍有订单待确认付款。请在处理完成后再更改收款 UID、开放币种或过期宽限期")
		}
	}
	if err := m.st.SaveSettingPayload(ctx, string(payload), operator); err != nil {
		return fmt.Errorf("未能保存设置：%w", err)
	}
	m.savedAdminPassword = savedAdminPassword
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

// normalize 统一收款币种与平台排序。
func normalize(c *config.Config) {
	c.NormalizePaymentCurrencies()
	c.Checkout.ProviderOrder = config.NormalizeProviderOrder(c.Checkout.ProviderOrder)
}

func validateRegisterURL(name, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if len(raw) > 512 {
		return fmt.Errorf("请缩短 %s 注册邀请链接，最长 512 字节", name)
	}
	if httpx.ParseWebURL(raw) == nil {
		return fmt.Errorf("请填写完整的 %s 注册邀请链接，地址须以 http:// 或 https:// 开头", name)
	}
	return nil
}

// Validate 校验配置合法性。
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
	for _, item := range []struct{ name, link string }{
		{"Binance", c.Checkout.Binance.RegisterURL},
		{"OKX", c.Checkout.OKX.RegisterURL},
		{"Bybit", c.Checkout.Bybit.RegisterURL},
		{"Bitget", c.Checkout.Bitget.RegisterURL},
	} {
		if err := validateRegisterURL(item.name, item.link); err != nil {
			return err
		}
	}
	for _, cur := range c.Checkout.Currencies {
		if !config.IsSupportedCurrency(cur) {
			return fmt.Errorf("无法启用 %s。请选择 USDT 或 USDC", cur)
		}
	}
	if c.Order.ExpireMinutes < 1 || c.Order.ExpireMinutes > 1440 {
		return fmt.Errorf("请将订单有效期设为 1 至 1440 分钟")
	}
	step, err := amount.Parse(c.Order.AmountStep)
	if err != nil || step <= 0 || step > amount.Scale {
		return fmt.Errorf("请填写大于 0 且不超过 1 的金额步长")
	}
	if c.Order.MaxOffset < 1 || c.Order.MaxOffset > 900 {
		return fmt.Errorf("最大尾差档位可填 1 至 900 的整数")
	}
	minUnits, err := amount.Parse(c.Order.MinAmount)
	if err != nil || minUnits <= 0 {
		return fmt.Errorf("请输入大于 0 的最低应付金额")
	}
	if c.Order.SlotGraceSeconds < 0 || c.Order.SlotGraceSeconds > 3600 {
		return fmt.Errorf("请将过期宽限期设为 0 至 3600 秒")
	}
	if c.Order.AmountPrecision < 2 || c.Order.AmountPrecision > 6 {
		return fmt.Errorf("应付金额可保留 2 至 6 位小数，请调整小数位数")
	}
	quantum := amount.Quantum(c.Order.AmountPrecision)
	if minUnits > amount.MaxMall-quantum {
		return fmt.Errorf("按当前小数位数，最低应付金额最高可设为 %s", amount.String(amount.MaxMall-quantum))
	}
	if step%quantum != 0 {
		return fmt.Errorf("金额步长精度过高。请减少步长的小数位数，或增加应付金额小数位")
	}
	if c.Binance.PollInterval < 2 || c.Binance.PollInterval > 60 {
		return fmt.Errorf("Binance 到账查询间隔可设为 2 至 60 秒")
	}
	if c.Binance.LookbackBuffer < 1 || c.Binance.LookbackBuffer > 60 {
		return fmt.Errorf("Binance 回看窗口可设为 1 至 60 分钟")
	}
	if c.OKX.PollInterval < 2 || c.OKX.PollInterval > 60 {
		return fmt.Errorf("OKX 到账查询间隔可设为 2 至 60 秒")
	}
	if c.OKX.LookbackBuffer < 1 || c.OKX.LookbackBuffer > 60 {
		return fmt.Errorf("OKX 回看窗口可设为 1 至 60 分钟")
	}
	if c.Bybit.PollInterval < 2 || c.Bybit.PollInterval > 60 {
		return fmt.Errorf("Bybit 到账查询间隔可设为 2 至 60 秒")
	}
	if c.Bybit.LookbackBuffer < 1 || c.Bybit.LookbackBuffer > 60 {
		return fmt.Errorf("Bybit 回看窗口可设为 1 至 60 分钟")
	}
	if c.Bitget.PollInterval < 2 || c.Bitget.PollInterval > 60 {
		return fmt.Errorf("Bitget 到账查询间隔可设为 2 至 60 秒")
	}
	if c.Bitget.LookbackBuffer < 1 || c.Bitget.LookbackBuffer > 60 {
		return fmt.Errorf("Bitget 回看窗口可设为 1 至 60 分钟")
	}
	if len(c.Notify.RetryDelays) == 0 {
		return fmt.Errorf("回调重试间隔不能为空。请至少填写一个秒数")
	}
	for _, d := range c.Notify.RetryDelays {
		if d < 0 || d > 3600 {
			return fmt.Errorf("每次回调重试间隔可设为 0 至 3600 秒")
		}
	}
	if c.Notify.MaxAttempts < 1 || c.Notify.MaxAttempts > 10 {
		return fmt.Errorf("最多发送次数可设为 1 至 10 次")
	}
	if c.Notify.TimeoutSeconds < 3 || c.Notify.TimeoutSeconds > 60 {
		return fmt.Errorf("每次回调超时可设为 3 至 60 秒")
	}
	return nil
}

func clone(c *config.Config) *config.Config {
	n := *c
	n.Server.NotifyHosts = append([]string(nil), c.Server.NotifyHosts...)
	n.Server.TrustedProxies = append([]string(nil), c.Server.TrustedProxies...)
	n.Checkout.Currencies = append([]string(nil), c.Checkout.Currencies...)
	n.Checkout.ProviderOrder = append([]string(nil), c.Checkout.ProviderOrder...)
	n.Checkout.BinanceCurrencies = slices.Clone(c.Checkout.BinanceCurrencies)
	n.Checkout.OKXCurrencies = slices.Clone(c.Checkout.OKXCurrencies)
	n.Checkout.BybitCurrencies = slices.Clone(c.Checkout.BybitCurrencies)
	n.Checkout.BitgetCurrencies = slices.Clone(c.Checkout.BitgetCurrencies)
	n.Notify.RetryDelays = append([]int(nil), c.Notify.RetryDelays...)
	return &n
}

// UpdatedAt 便于模板展示（读取 settings 表最近更新时间）。
func (m *Manager) UpdatedAt(ctx context.Context) time.Time {
	t, _ := m.st.SettingUpdatedAt(ctx)
	return t
}

// WithPaymentConfig prevents a checkout from locking credentials that are being replaced.
func (m *Manager) WithPaymentConfig(fn func()) {
	m.paymentMu.Lock()
	defer m.paymentMu.Unlock()
	fn()
}

// CreateOrder commits only while the configuration used for admission is still current.
func (m *Manager) CreateOrder(ctx context.Context, checked *config.Config, order model.Order, providerErr error) (*model.Order, error) {
	m.paymentMu.Lock()
	defer m.paymentMu.Unlock()
	if m.Get() != checked {
		return nil, fmt.Errorf("payment settings changed; retry order creation")
	}
	return m.st.CreateIfAvailable(ctx, order, providerErr, checked.Server.CancelSyncRequired)
}
