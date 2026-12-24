// Package provider centralizes exchange platform metadata, config projection,
// and read-only API client construction so server, settings, and worker share
// a single source of truth.
package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"litepay/internal/binance"
	"litepay/internal/bitget"
	"litepay/internal/bybit"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/okx"
)

// Client is the unified read-only exchange client interface used by both
// account verification and the deposit poller.
type Client interface {
	AccountUID(ctx context.Context) (string, error)
	History(ctx context.Context, from, to time.Time) ([]model.Transaction, error)
	CloseIdleConnections()
}

// Spec describes static properties of a supported exchange payment channel.
type Spec struct {
	Key                 string
	Name                string
	DisplayName         string
	TransferLabel       string
	Logo                string
	RequiresPassphrase  bool
	Description         string
	RegisterPlaceholder string
}

// RuntimeConfig is a normalized projection of a single provider's configuration.
type RuntimeConfig struct {
	config.ScanConfig
	Key, RegisterURL string
	Currencies       []string
	Enabled          bool
}

var specs = []Spec{
	{config.ProviderBinance, "Binance", "币安 · Binance", "Binance 站内转账", "/assets/brand/binance.svg", false,
		"使用收款 UID 所属账户的只读 API 凭据；凭据字段留空则沿用原值。", "https://accounts.binance.com/register?ref=..."},
	{config.ProviderOKX, "OKX", "欧易 · OKX", "OKX 站内转账", "/assets/brand/okx.svg", true,
		"使用收款 UID 所属账户的只读 API 凭据；凭据字段留空则沿用原值。", "https://www.okx.com/join/..."},
	{config.ProviderBybit, "Bybit", "Bybit", "Bybit 站内转账", "/assets/brand/bybit.svg", false,
		"接收外部站内转账须使用主账号，填写其收款 UID 与只读 API 凭据；留空则沿用原值。", "https://www.bybit.com/invite?ref=..."},
	{config.ProviderBitget, "Bitget", "Bitget", "Bitget 站内转账", "/assets/brand/bitget.svg", true,
		"仅支持统一交易账户（UTA）主账号，请填写收款 UID 并启用 UTA 管理只读权限。凭据留空则沿用原值。", "https://www.bitget.com/referral/register?..."},
}

var byKey = func() map[string]Spec {
	m := make(map[string]Spec, len(specs))
	for _, s := range specs {
		m[s.Key] = s
	}
	return m
}()

func All() []Spec { return slices.Clone(specs) }
func ForEach(fn func(Spec)) {
	for _, s := range specs {
		fn(s)
	}
}
func Lookup(key string) (Spec, bool) {
	s, ok := byKey[strings.ToLower(strings.TrimSpace(key))]
	return s, ok
}
func IsValid(key string) bool { _, ok := Lookup(key); return ok }
func DisplayNames() map[string]string {
	out := make(map[string]string, len(specs))
	for _, s := range specs {
		out[s.Key] = s.DisplayName
	}
	return out
}

// ConfigOf projects the provider-specific fields out of config.Config into a
// uniform RuntimeConfig structure.
func ConfigOf(cfg *config.Config, key string) (RuntimeConfig, bool) {
	if cfg == nil {
		return RuntimeConfig{}, false
	}
	m, ok := cfg.ProviderSettings(key)
	if !ok {
		return RuntimeConfig{}, false
	}
	return RuntimeConfig{ScanConfig: m.ScanConfig, Key: m.Key, RegisterURL: m.RegisterURL, Currencies: m.Currencies(), Enabled: m.Enabled()}, true
}

// SameClientConfig reports whether two Config snapshots have identical client
// connection parameters for the specified provider.
func SameClientConfig(key string, a, b config.Config) bool {
	ca, okA := a.ProviderSettings(key)
	cb, okB := b.ProviderSettings(key)
	return okA && okB && ca.ClientConfig == cb.ClientConfig
}

// MissingFields lists required configuration items that are still blank for key.
func MissingFields(cfg *config.Config, key string) []string {
	spec, ok := Lookup(key)
	if !ok || cfg == nil {
		return nil
	}
	rc, _ := ConfigOf(cfg, key)
	var out []string
	for _, f := range []struct {
		cond  bool
		label string
	}{
		{strings.TrimSpace(rc.APIKey) == "", "API Key"},
		{strings.TrimSpace(rc.APISecret) == "", "API Secret"},
		{spec.RequiresPassphrase && strings.TrimSpace(rc.Passphrase) == "", "Passphrase"},
		{strings.TrimSpace(rc.UID) == "", "收款 UID"},
		{len(rc.Currencies) == 0, "开放币种"},
	} {
		if f.cond {
			out = append(out, f.label)
		}
	}
	return out
}

// NewClient constructs a read-only exchange API client from the given config snapshot.
func NewClient(cfg *config.Config, key string) (Client, error) {
	if cfg == nil {
		return nil, errors.New("付款平台不可用")
	}
	rc, ok := ConfigOf(cfg, key)
	if !ok {
		return nil, fmt.Errorf("不支持的收款平台: %s", key)
	}
	switch rc.Key {
	case config.ProviderBinance:
		return binance.New(rc.APIKey, rc.APISecret, rc.BaseURL, rc.RecvWindow, rc.Limit), nil
	case config.ProviderOKX:
		return okx.New(rc.APIKey, rc.APISecret, rc.Passphrase, rc.BaseURL, rc.Limit), nil
	case config.ProviderBybit:
		return bybit.New(rc.APIKey, rc.APISecret, rc.BaseURL, rc.RecvWindow, rc.Limit), nil
	case config.ProviderBitget:
		return bitget.New(rc.APIKey, rc.APISecret, rc.Passphrase, rc.BaseURL, rc.Limit), nil
	default:
		return nil, errors.New("付款平台不可用")
	}
}
