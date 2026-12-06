// Package provider centralizes exchange platform metadata, config projection,
// and read-only API client construction so server, settings, and worker share
// a single source of truth.
package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"litepay/internal/binance"
	"litepay/internal/bitget"
	"litepay/internal/bybit"
	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/okx"
	"time"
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
	Key            string
	UID            string
	RegisterURL    string
	Currencies     []string
	APIKey         string
	APISecret      string
	Passphrase     string
	BaseURL        string
	PollInterval   int
	LookbackBuffer int
	RecvWindow     int
	Limit          int
	Enabled        bool
}

var specs = []Spec{
	{
		Key:                 config.ProviderBinance,
		Name:                "Binance",
		DisplayName:         "币安 · Binance",
		TransferLabel:       "Binance 站内转账",
		Logo:                "/assets/brand/binance.svg",
		RequiresPassphrase:  false,
		Description:         "使用收款 UID 所属账户的只读 API 凭据；凭据字段留空则沿用原值。",
		RegisterPlaceholder: "https://accounts.binance.com/register?ref=...",
	},
	{
		Key:                 config.ProviderOKX,
		Name:                "OKX",
		DisplayName:         "欧易 · OKX",
		TransferLabel:       "OKX 站内转账",
		Logo:                "/assets/brand/okx.svg",
		RequiresPassphrase:  true,
		Description:         "使用收款 UID 所属账户的只读 API 凭据；凭据字段留空则沿用原值。",
		RegisterPlaceholder: "https://www.okx.com/join/...",
	},
	{
		Key:                 config.ProviderBybit,
		Name:                "Bybit",
		DisplayName:         "Bybit",
		TransferLabel:       "Bybit 站内转账",
		Logo:                "/assets/brand/bybit.svg",
		RequiresPassphrase:  false,
		Description:         "接收外部站内转账须使用主账号，填写其收款 UID 与只读 API 凭据；留空则沿用原值。",
		RegisterPlaceholder: "https://www.bybit.com/invite?ref=...",
	},
	{
		Key:                 config.ProviderBitget,
		Name:                "Bitget",
		DisplayName:         "Bitget",
		TransferLabel:       "Bitget 站内转账",
		Logo:                "/assets/brand/bitget.svg",
		RequiresPassphrase:  true,
		Description:         "接收外部站内转账须使用主账号，填写其收款 UID 与只读 API 凭据；留空则沿用原值。",
		RegisterPlaceholder: "https://www.bitget.com/referral/register?...",
	},
}

var byKey = func() map[string]Spec {
	m := make(map[string]Spec, len(specs))
	for _, s := range specs {
		m[s.Key] = s
	}
	return m
}()

// All returns all supported providers in default order.
func All() []Spec {
	out := make([]Spec, len(specs))
	copy(out, specs)
	return out
}

// Lookup finds a provider specification by key (case-insensitive).
func Lookup(key string) (Spec, bool) {
	s, ok := byKey[strings.ToLower(strings.TrimSpace(key))]
	return s, ok
}

// IsValid reports whether key names a supported exchange provider.
func IsValid(key string) bool {
	_, ok := Lookup(key)
	return ok
}

// DisplayNames returns a map of provider key to localized display name.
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
	key = strings.ToLower(strings.TrimSpace(key))
	switch key {
	case config.ProviderBinance:
		return RuntimeConfig{
			Key:            key,
			UID:            cfg.Checkout.Binance.UID,
			RegisterURL:    cfg.Checkout.Binance.RegisterURL,
			Currencies:     cfg.ProviderCurrencies(key),
			APIKey:         cfg.Binance.APIKey,
			APISecret:      cfg.Binance.APISecret,
			BaseURL:        cfg.Binance.BaseURL,
			PollInterval:   cfg.Binance.PollInterval,
			LookbackBuffer: cfg.Binance.LookbackBuffer,
			RecvWindow:     cfg.Binance.RecvWindow,
			Limit:          cfg.Binance.Limit,
			Enabled:        cfg.BinanceEnabled(),
		}, true
	case config.ProviderOKX:
		return RuntimeConfig{
			Key:            key,
			UID:            cfg.Checkout.OKX.UID,
			RegisterURL:    cfg.Checkout.OKX.RegisterURL,
			Currencies:     cfg.ProviderCurrencies(key),
			APIKey:         cfg.OKX.APIKey,
			APISecret:      cfg.OKX.APISecret,
			Passphrase:     cfg.OKX.Passphrase,
			BaseURL:        cfg.OKX.BaseURL,
			PollInterval:   cfg.OKX.PollInterval,
			LookbackBuffer: cfg.OKX.LookbackBuffer,
			Limit:          cfg.OKX.Limit,
			Enabled:        cfg.OKXEnabled(),
		}, true
	case config.ProviderBybit:
		return RuntimeConfig{
			Key:            key,
			UID:            cfg.Checkout.Bybit.UID,
			RegisterURL:    cfg.Checkout.Bybit.RegisterURL,
			Currencies:     cfg.ProviderCurrencies(key),
			APIKey:         cfg.Bybit.APIKey,
			APISecret:      cfg.Bybit.APISecret,
			BaseURL:        cfg.Bybit.BaseURL,
			PollInterval:   cfg.Bybit.PollInterval,
			LookbackBuffer: cfg.Bybit.LookbackBuffer,
			RecvWindow:     cfg.Bybit.RecvWindow,
			Limit:          cfg.Bybit.Limit,
			Enabled:        cfg.BybitEnabled(),
		}, true
	case config.ProviderBitget:
		return RuntimeConfig{
			Key:            key,
			UID:            cfg.Checkout.Bitget.UID,
			RegisterURL:    cfg.Checkout.Bitget.RegisterURL,
			Currencies:     cfg.ProviderCurrencies(key),
			APIKey:         cfg.Bitget.APIKey,
			APISecret:      cfg.Bitget.APISecret,
			Passphrase:     cfg.Bitget.Passphrase,
			BaseURL:        cfg.Bitget.BaseURL,
			PollInterval:   cfg.Bitget.PollInterval,
			LookbackBuffer: cfg.Bitget.LookbackBuffer,
			Limit:          cfg.Bitget.Limit,
			Enabled:        cfg.BitgetEnabled(),
		}, true
	default:
		return RuntimeConfig{}, false
	}
}

// SameClientConfig reports whether two Config snapshots have identical client
// connection parameters for the specified provider.
func SameClientConfig(key string, a, b config.Config) bool {
	ca, okA := ConfigOf(&a, key)
	cb, okB := ConfigOf(&b, key)
	if !okA || !okB {
		return false
	}
	return ca.APIKey == cb.APIKey &&
		ca.APISecret == cb.APISecret &&
		ca.Passphrase == cb.Passphrase &&
		ca.BaseURL == cb.BaseURL &&
		ca.RecvWindow == cb.RecvWindow &&
		ca.Limit == cb.Limit &&
		ca.UID == cb.UID
}

// MissingFields lists required configuration items that are still blank for key.
func MissingFields(cfg *config.Config, key string) []string {
	spec, ok := Lookup(key)
	if !ok || cfg == nil {
		return nil
	}
	rc, _ := ConfigOf(cfg, key)
	var out []string
	if strings.TrimSpace(rc.APIKey) == "" {
		out = append(out, "API Key")
	}
	if strings.TrimSpace(rc.APISecret) == "" {
		out = append(out, "API Secret")
	}
	if spec.RequiresPassphrase && strings.TrimSpace(rc.Passphrase) == "" {
		out = append(out, "Passphrase")
	}
	if strings.TrimSpace(rc.UID) == "" {
		out = append(out, "收款 UID")
	}
	if len(rc.Currencies) == 0 {
		out = append(out, "开放币种")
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
