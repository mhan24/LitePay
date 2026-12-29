// Package config 负责加载网关启动配置。
package config

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
	"litepay/internal/httpx"
)

type Config struct {
	Server   ServerConfig   `yaml:"server"`
	Database DatabaseConfig `yaml:"database"`
	Admin    AdminConfig    `yaml:"admin"`
	LogLevel string         `yaml:"log_level"`

	// 以下字段仅属于 SQLite 运行时配置，不参与 YAML 解码。
	BEpusdt  BEpusdtConfig  `yaml:"-"`
	Binance  BinanceConfig  `yaml:"-"`
	OKX      OKXConfig      `yaml:"-"`
	Bybit    BybitConfig    `yaml:"-"`
	Bitget   BitgetConfig   `yaml:"-"`
	Checkout CheckoutConfig `yaml:"-"`
	Order    OrderConfig    `yaml:"-"`
	Notify   NotifyConfig   `yaml:"-"`
}

const (
	ProviderBinance = "binance"
	ProviderOKX     = "okx"
	ProviderBybit   = "bybit"
	ProviderBitget  = "bitget"
)

var DefaultProviderOrder = []string{ProviderBinance, ProviderOKX, ProviderBybit, ProviderBitget}

func NormalizeProviderOrder(in []string) []string {
	var seen [4]bool
	out := make([]string, 0, 4)
	for _, raw := range in {
		p := strings.ToLower(strings.TrimSpace(raw))
		if idx := slices.Index(DefaultProviderOrder, p); idx >= 0 && !seen[idx] {
			seen[idx] = true
			out = append(out, p)
		}
	}
	for i, p := range DefaultProviderOrder {
		if !seen[i] {
			out = append(out, p)
		}
	}
	return out
}

func canonicalCurrency(raw string) string {
	s := strings.TrimSpace(raw)
	switch {
	case strings.EqualFold(s, "USDT"):
		return "USDT"
	case strings.EqualFold(s, "USDC"):
		return "USDC"
	default:
		return ""
	}
}

func NormalizeCurrencies(in []string) []string {
	out := make([]string, 0, min(len(in), 2))
	for _, raw := range in {
		if cur := canonicalCurrency(raw); cur != "" && !slices.Contains(out, cur) {
			out = append(out, cur)
		}
	}
	return out
}

func IsSupportedCurrency(currency string) bool { return canonicalCurrency(currency) != "" }

type ServerConfig struct {
	CancelSyncRequired  bool     `yaml:"cancel_sync_required"`
	CallbackWorkers     int      `yaml:"callback_workers"`
	MerchantKeyVersions bool     `yaml:"merchant_key_versions"`
	Production          bool     `yaml:"production"`
	NotifyHosts         []string `yaml:"notify_hosts"`
	StoreURL            string   `yaml:"store_url"`
	TrustedProxies      []string `yaml:"trusted_proxies"`
	MasterKeyFile       string   `yaml:"master_key_file"`
	ReadinessToken      string   `yaml:"readiness_token"`
	ProbeToken          string   `yaml:"probe_token"`
	Addr                string   `yaml:"addr"`
	BaseURL             string   `yaml:"base_url"`
}

func (s ServerConfig) ProbeTokenValue() string {
	if v := strings.TrimSpace(s.ReadinessToken); v != "" {
		return v
	}
	return strings.TrimSpace(s.ProbeToken)
}

func (s ServerConfig) ValidateProbeToken() error {
	for _, t := range [][2]string{{"readiness_token", s.ReadinessToken}, {"probe_token", s.ProbeToken}} {
		if v := strings.TrimSpace(t[1]); v != "" && len(v) < 16 {
			return fmt.Errorf("server.%s 至少需要 16 字节随机令牌", t[0])
		}
	}
	return nil
}

type DatabaseConfig struct {
	Path string `yaml:"path"`
}

type BEpusdtConfig struct {
	TokenVersion uint   `yaml:"-"`
	APIToken     string `yaml:"api_token"`
	Reselect     bool   `yaml:"reselect"`
}

type BinanceConfig struct {
	APIKey         string `yaml:"api_key"`
	APISecret      string `yaml:"api_secret"`
	BaseURL        string `yaml:"base_url"`
	PollInterval   int    `yaml:"poll_interval"`
	RecvWindow     int    `yaml:"recv_window"`
	Limit          int    `yaml:"limit"`
	LookbackBuffer int    `yaml:"lookback_buffer_minutes"`
}

type OKXConfig struct {
	APIKey         string `yaml:"api_key"`
	APISecret      string `yaml:"api_secret"`
	Passphrase     string `yaml:"passphrase"`
	BaseURL        string `yaml:"base_url"`
	PollInterval   int    `yaml:"poll_interval"`
	Limit          int    `yaml:"limit"`
	LookbackBuffer int    `yaml:"lookback_buffer_minutes"`
}

type BybitConfig BinanceConfig
type BitgetConfig OKXConfig

type CheckoutConfig struct {
	BinanceCurrencies []string        `yaml:"-"`
	OKXCurrencies     []string        `yaml:"-"`
	BybitCurrencies   []string        `yaml:"-"`
	BitgetCurrencies  []string        `yaml:"-"`
	ProviderOrder     []string        `yaml:"-"`
	Currencies        []string        `yaml:"currencies"`
	Note              string          `yaml:"note"`
	Binance           ProviderDisplay `yaml:"binance"`
	OKX               ProviderDisplay `yaml:"okx"`
	Bybit             ProviderDisplay `yaml:"bybit"`
	Bitget            ProviderDisplay `yaml:"bitget"`
}

type ProviderDisplay struct {
	UID         string `yaml:"uid"`
	RegisterURL string `yaml:"register_url"`
}

type OrderConfig struct {
	ExpireMinutes    int    `yaml:"expire_minutes"`
	AmountStep       string `yaml:"amount_step"`
	MaxOffset        int    `yaml:"max_offset"`
	MinAmount        string `yaml:"min_amount"`
	SlotGraceSeconds int    `yaml:"slot_grace_seconds"`
	AmountPrecision  int    `yaml:"amount_precision"`
}

type NotifyConfig struct {
	RetryDelays      []int  `yaml:"retry_delays"`
	MaxAttempts      int    `yaml:"max_attempts"`
	TimeoutSeconds   int    `yaml:"timeout_seconds"`
	TelegramEnabled  bool   `yaml:"-"`
	TelegramBotToken string `yaml:"-"`
	TelegramChatID   string `yaml:"-"`
	TelegramAPIBase  string `yaml:"-"`
}

type AdminConfig struct {
	Path              string `yaml:"path"`
	Username          string `yaml:"username"`
	Password          string `yaml:"password"`
	SessionHours      int    `yaml:"session_hours"`
	SessionSigningKey string `yaml:"-" json:"-"`
}

func Default() *Config {
	return &Config{
		Server:   ServerConfig{Addr: "127.0.0.1:8080", Production: true},
		Database: DatabaseConfig{Path: "./data/litepay-dev.db"},
		BEpusdt:  BEpusdtConfig{Reselect: true},
		Binance:  BinanceConfig{BaseURL: "https://api.binance.com", PollInterval: 4, RecvWindow: 5000, Limit: 100, LookbackBuffer: 2},
		OKX:      OKXConfig{BaseURL: "https://openapi.okx.com", PollInterval: 4, Limit: 100, LookbackBuffer: 2},
		Bybit:    BybitConfig{BaseURL: "https://api.bybit.com", PollInterval: 4, RecvWindow: 5000, Limit: 50, LookbackBuffer: 2},
		Bitget:   BitgetConfig{BaseURL: "https://api.bitget.com", PollInterval: 4, Limit: 100, LookbackBuffer: 2},
		Checkout: CheckoutConfig{Currencies: []string{"USDT", "USDC"}},
		Order:    OrderConfig{ExpireMinutes: 10, AmountStep: "0.01", MaxOffset: 99, MinAmount: "0.01", SlotGraceSeconds: 120, AmountPrecision: 2},
		Notify:   NotifyConfig{RetryDelays: []int{5, 15, 30, 60, 180}, MaxAttempts: 5, TimeoutSeconds: 10, TelegramAPIBase: "https://api.telegram.org"},
		Admin:    AdminConfig{Username: "admin", SessionHours: 12},
		LogLevel: "info",
	}
}

func Load(path string) (*Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path) // #nosec G304 -- The local operator selects the startup configuration.
	if err != nil {
		return nil, fmt.Errorf("读取配置文件 %s 失败: %w", path, err)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(cfg); err != nil {
		detail := strings.TrimPrefix(err.Error(), "yaml: ")
		if typed, ok := err.(*yaml.TypeError); ok && len(typed.Errors) > 0 {
			detail = typed.Errors[0]
		}
		var line int
		if _, scanErr := fmt.Sscanf(detail, "line %d:", &line); scanErr == nil && line > 0 {
			return nil, fmt.Errorf("无法解析配置文件 %s 第 %d 行，请检查 YAML 语法与字段类型", path, line)
		}
		return nil, fmt.Errorf("无法解析配置文件 %s，请检查 YAML 语法与字段类型", path)
	}
	if err := decoder.Decode(&yaml.Node{}); err != io.EOF {
		return nil, fmt.Errorf("配置文件 %s 只允许包含一个 YAML 文档，请检查结尾内容", path)
	}
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) normalize() error {
	c.Admin.Path, c.Server.StoreURL = strings.TrimSpace(c.Admin.Path), strings.TrimSpace(c.Server.StoreURL)
	if c.Server.Addr = strings.TrimSpace(c.Server.Addr); c.Server.Addr == "" {
		c.Server.Addr = "127.0.0.1:8080"
	}
	if c.Server.BaseURL = strings.TrimRight(strings.TrimSpace(c.Server.BaseURL), "/"); c.Server.BaseURL == "" {
		c.Server.BaseURL = "http://127.0.0.1" + portSuffix(c.Server.Addr)
	}
	for i, host := range c.Server.NotifyHosts {
		host = httpx.CanonicalHostname(strings.TrimSpace(host))
		if host == "" || strings.ContainsAny(host, " \t\r\n/:@*?#\\[]") || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
			return fmt.Errorf("server.notify_hosts 只能填写精确主机名")
		}
		c.Server.NotifyHosts[i] = host
	}
	base, err := url.Parse(c.Server.BaseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || (base.Path != "" && base.Path != "/") {
		return fmt.Errorf("server.base_url 必须是无路径、查询参数和用户信息的 HTTP(S) 站点地址")
	}
	if _, valid := httpx.NonDefaultPort(base); !valid {
		return fmt.Errorf("server.base_url 端口超出有效范围")
	}
	c.Server.BaseURL = base.Scheme + "://" + base.Host
	if c.Server.Production && (base.Scheme != "https" || len(c.Server.NotifyHosts) == 0) {
		return fmt.Errorf("production 模式要求 HTTPS base_url 和非空 notify_hosts")
	}
	if err := c.ValidateWebRoutes(); err != nil {
		return err
	}
	c.Checkout.ProviderOrder = NormalizeProviderOrder(c.Checkout.ProviderOrder)
	c.Checkout.Binance.UID = strings.TrimSpace(c.Checkout.Binance.UID)
	c.Checkout.OKX.UID = strings.TrimSpace(c.Checkout.OKX.UID)
	c.Checkout.Bybit.UID = strings.TrimSpace(c.Checkout.Bybit.UID)
	c.Checkout.Bitget.UID = strings.TrimSpace(c.Checkout.Bitget.UID)
	if c.Admin.Username = strings.TrimSpace(c.Admin.Username); c.Admin.Username == "" {
		c.Admin.Username = "admin"
	}
	if c.Admin.SessionHours <= 0 {
		c.Admin.SessionHours = 12
	}
	if utf8.RuneCountInString(c.Admin.Username) > 64 {
		return fmt.Errorf("admin.username 不能超过 64 个字符")
	}
	if c.Server.Production && c.Admin.SessionHours > 72 {
		return fmt.Errorf("production 模式下 admin.session_hours 需在 1~72 小时之间")
	}
	if c.Admin.SessionHours > 720 {
		return fmt.Errorf("admin.session_hours 需在 1~720 小时之间")
	}
	if strings.TrimSpace(c.Admin.Password) == "" {
		c.Admin.Password = ""
	}
	if c.Admin.Password != "" && !IsBcryptHash(c.Admin.Password) {
		if strings.HasPrefix(c.Admin.Password, "$2") {
			return fmt.Errorf("admin.password bcrypt 哈希格式无效")
		}
		if c.Server.Production {
			return fmt.Errorf("production 模式要求 admin.password 必须为 bcrypt 哈希密码，禁止明文密码")
		}
		if utf8.RuneCountInString(c.Admin.Password) < 12 {
			return fmt.Errorf("admin.password 明文密码至少需要 12 个字符")
		}
	}
	c.Server.MasterKeyFile = strings.TrimSpace(c.Server.MasterKeyFile)
	c.Server.ReadinessToken = strings.TrimSpace(c.Server.ReadinessToken)
	c.Server.ProbeToken = strings.TrimSpace(c.Server.ProbeToken)
	if c.Server.Production && len(c.Server.TrustedProxies) == 0 {
		fmt.Fprintln(os.Stderr, "[WARN] production 模式下 server.trusted_proxies 为空，若部署在反向代理后客户端 IP 将共用代理地址")
	}
	if c.Admin.Password == "" {
		fmt.Fprintln(os.Stderr, "[WARN] 未在 config.yaml 配置 admin.password，后台管理已禁用")
	}
	return nil
}

var (
	bcryptHashPattern = regexp.MustCompile(`^\$2[aby]\$(?:0[4-9]|[12][0-9]|3[01])\$[./A-Za-z0-9]{53}$`)
	adminPathPattern  = regexp.MustCompile(`^/[A-Za-z0-9][A-Za-z0-9_-]{2,95}$`)
)

func IsBcryptHash(s string) bool { return bcryptHashPattern.MatchString(s) }

func (c *Config) AdminPath() string {
	if c.Admin.Path == "" {
		return "/admin"
	}
	return c.Admin.Path
}

func (c *Config) ValidateWebRoutes() error {
	if err := c.Server.ValidateProbeToken(); err != nil {
		return err
	}
	root := c.AdminPath()
	if !adminPathPattern.MatchString(root) {
		return fmt.Errorf("后台入口（admin.path）须以 / 开头，后接 3 至 96 个字符。首字符须为字母或数字，其余可用字母、数字、下划线或连字符")
	}
	switch strings.ToLower(root) {
	case "/pay", "/api", "/assets", "/healthz", "/readyz":
		return fmt.Errorf("后台入口（admin.path）与系统路径冲突，请更换路径")
	}
	if c.Server.StoreURL != "" {
		u, err := url.Parse(c.Server.StoreURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || strings.ContainsAny(c.Server.StoreURL, "\r\n") {
			return fmt.Errorf("商城跳转地址（server.store_url）须为不含用户名和密码的 HTTP 或 HTTPS 地址")
		}
		if _, valid := httpx.NonDefaultPort(u); !valid {
			return fmt.Errorf("商城跳转地址（server.store_url）的端口无效")
		}
		baseRaw := strings.TrimRight(strings.TrimSpace(c.Server.BaseURL), "/")
		if baseRaw == "" {
			baseRaw = "http://127.0.0.1" + portSuffix(c.Server.Addr)
		}
		if base, _ := url.Parse(baseRaw); base != nil && sameSiteHost(u, base) {
			return fmt.Errorf("商城跳转地址（server.store_url）指向网关，请填写商城站点的地址")
		}
	}
	return nil
}

func sameSiteHost(a, b *url.URL) bool {
	host := strings.TrimSuffix(httpx.CanonicalHostname(a.Hostname()), ".")
	if host == "" || host != strings.TrimSuffix(httpx.CanonicalHostname(b.Hostname()), ".") {
		return false
	}
	portA, validA := httpx.NonDefaultPort(a)
	portB, validB := httpx.NonDefaultPort(b)
	return validA && validB && portA == portB
}

// ClientConfig contains exactly the fields that invalidate a verified connection.
type ClientConfig struct {
	UID, APIKey, APISecret, Passphrase, BaseURL string
	RecvWindow, Limit                           int
}

// ScanConfig also includes the polling settings that require a fresh scan.
type ScanConfig struct {
	ClientConfig
	PollInterval, LookbackBuffer int
}

type ProviderSettings struct {
	ScanConfig
	Key, RegisterURL string
	currencies       []string
}

func (c *Config) ProviderSettings(key string) (ProviderSettings, bool) {
	m := ProviderSettings{Key: strings.ToLower(strings.TrimSpace(key))}
	switch m.Key {
	case ProviderBinance:
		p, display := c.Binance, c.Checkout.Binance
		m.ClientConfig = ClientConfig{display.UID, p.APIKey, p.APISecret, "", p.BaseURL, p.RecvWindow, p.Limit}
		m.PollInterval, m.LookbackBuffer, m.RegisterURL, m.currencies = p.PollInterval, p.LookbackBuffer, display.RegisterURL, c.Checkout.BinanceCurrencies
	case ProviderOKX:
		p, display := c.OKX, c.Checkout.OKX
		m.ClientConfig = ClientConfig{display.UID, p.APIKey, p.APISecret, p.Passphrase, p.BaseURL, 0, p.Limit}
		m.PollInterval, m.LookbackBuffer, m.RegisterURL, m.currencies = p.PollInterval, p.LookbackBuffer, display.RegisterURL, c.Checkout.OKXCurrencies
	case ProviderBybit:
		p, display := c.Bybit, c.Checkout.Bybit
		m.ClientConfig = ClientConfig{display.UID, p.APIKey, p.APISecret, "", p.BaseURL, p.RecvWindow, p.Limit}
		m.PollInterval, m.LookbackBuffer, m.RegisterURL, m.currencies = p.PollInterval, p.LookbackBuffer, display.RegisterURL, c.Checkout.BybitCurrencies
	case ProviderBitget:
		p, display := c.Bitget, c.Checkout.Bitget
		m.ClientConfig = ClientConfig{display.UID, p.APIKey, p.APISecret, p.Passphrase, p.BaseURL, 0, p.Limit}
		m.PollInterval, m.LookbackBuffer, m.RegisterURL, m.currencies = p.PollInterval, p.LookbackBuffer, display.RegisterURL, c.Checkout.BitgetCurrencies
	default:
		return ProviderSettings{}, false
	}
	if m.currencies == nil {
		m.currencies = c.Checkout.Currencies
	}
	return m, true
}

func (c *Config) BinanceEnabled() bool { return c.ProviderEnabled(ProviderBinance) }
func (c *Config) OKXEnabled() bool     { return c.ProviderEnabled(ProviderOKX) }
func (c *Config) BybitEnabled() bool   { return c.ProviderEnabled(ProviderBybit) }
func (c *Config) BitgetEnabled() bool  { return c.ProviderEnabled(ProviderBitget) }
func (c *Config) AnyProviderEnabled() bool {
	return slices.ContainsFunc(DefaultProviderOrder, c.ProviderEnabled)
}
func (c *Config) AdminEnabled() bool { return c.Admin.Password != "" }
func (c *Config) OrderedProviders() []string {
	if len(c.Checkout.ProviderOrder) == 4 {
		return c.Checkout.ProviderOrder
	}
	return NormalizeProviderOrder(c.Checkout.ProviderOrder)
}

func (c *Config) ProviderUID(provider string) string {
	m, _ := c.ProviderSettings(provider)
	return m.UID
}
func (c *Config) ProviderEnabled(provider string) bool {
	m, ok := c.ProviderSettings(provider)
	return ok && m.Enabled()
}

func (m ProviderSettings) Enabled() bool {
	if strings.TrimSpace(m.APIKey) == "" || strings.TrimSpace(m.APISecret) == "" || strings.TrimSpace(m.UID) == "" ||
		((m.Key == ProviderOKX || m.Key == ProviderBitget) && strings.TrimSpace(m.Passphrase) == "") {
		return false
	}
	return slices.ContainsFunc(m.currencies, IsSupportedCurrency)
}

func (c *Config) ProviderInterval(provider string) int {
	if m, ok := c.ProviderSettings(provider); ok {
		return m.PollInterval
	}
	return c.Binance.PollInterval
}

func (c *Config) ProviderLookback(provider string) int {
	if m, ok := c.ProviderSettings(provider); ok {
		return m.LookbackBuffer
	}
	return c.Binance.LookbackBuffer
}

func (c *Config) InitialScanLookback() time.Duration {
	return time.Duration(c.Order.ExpireMinutes+max(c.Binance.LookbackBuffer, c.OKX.LookbackBuffer, c.Bybit.LookbackBuffer, c.Bitget.LookbackBuffer))*time.Minute +
		time.Duration(c.Order.SlotGraceSeconds)*time.Second
}

func (c *Config) CurrencyEnabled(cur string) bool {
	cur = strings.ToUpper(strings.TrimSpace(cur))
	return slices.ContainsFunc(c.Checkout.Currencies, func(v string) bool { return strings.EqualFold(v, cur) })
}

func portSuffix(addr string) string {
	if _, port, err := net.SplitHostPort(strings.TrimSpace(addr)); err == nil && port != "" {
		return ":" + port
	}
	return ":8080"
}

func (c *Config) ProviderCurrencies(provider string) []string {
	m, ok := c.ProviderSettings(provider)
	if !ok {
		return nil
	}
	return m.Currencies()
}

func (m ProviderSettings) Currencies() []string { return NormalizeCurrencies(m.currencies) }

func (c *Config) ProviderCurrency(provider, currency string) bool {
	m, ok := c.ProviderSettings(provider)
	return ok && m.SupportsCurrency(currency)
}

func (m ProviderSettings) SupportsCurrency(currency string) bool {
	want := canonicalCurrency(currency)
	return want != "" && slices.ContainsFunc(m.currencies, func(raw string) bool {
		return canonicalCurrency(raw) == want
	})
}

func (c *Config) NormalizePaymentCurrencies() {
	c.Checkout.BinanceCurrencies = c.ProviderCurrencies(ProviderBinance)
	c.Checkout.OKXCurrencies = c.ProviderCurrencies(ProviderOKX)
	c.Checkout.BybitCurrencies = c.ProviderCurrencies(ProviderBybit)
	c.Checkout.BitgetCurrencies = c.ProviderCurrencies(ProviderBitget)
	combined := slices.Concat(c.Checkout.BinanceCurrencies, c.Checkout.OKXCurrencies, c.Checkout.BybitCurrencies, c.Checkout.BitgetCurrencies)
	c.Checkout.Currencies = NormalizeCurrencies(combined)
}

func (c *Config) ValidateNotifyURL(raw string) error {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return fmt.Errorf("notify_url 必须是有效的商户回调地址")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("notify_url 必须是有效的商户回调地址")
	}
	port, valid := httpx.NonDefaultPort(u)
	if !valid {
		return fmt.Errorf("notify_url 端口超出有效范围")
	}
	if c.Server.Production || strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.Server.BaseURL)), "https://") {
		if u.Scheme != "https" || port != "" {
			return fmt.Errorf("生产回调必须使用 HTTPS 标准端口")
		}
		target := httpx.CanonicalHostname(u.Hostname())
		if target != "" && slices.ContainsFunc(c.Server.NotifyHosts, func(h string) bool { return target == httpx.CanonicalHostname(h) }) {
			return nil
		}
		return fmt.Errorf("商户回调主机未列入 server.notify_hosts")
	}
	return nil
}
