package settings

import (
	"context"
	"fmt"
	"strings"

	"litepay/internal/binance"
	"litepay/internal/bitget"
	"litepay/internal/bybit"
	"litepay/internal/config"
	"litepay/internal/okx"
)

// AccountVerification records a completed check separately from configuration completeness.
type AccountVerification struct {
	Provider string
	Verified bool
	Missing  []string
}

func verificationTargets(c *config.Config) []AccountVerification {
	missing := func(fields ...string) []string {
		var out []string
		for i := 0; i < len(fields); i += 2 {
			if strings.TrimSpace(fields[i+1]) == "" { // #nosec G602 -- Every call below supplies literal label/value pairs; this local helper has no external callers.
				out = append(out, fields[i])
			}
		}
		return out
	}
	out := []AccountVerification{
		{Provider: config.ProviderBinance, Missing: missing("API Key", c.Binance.APIKey, "API Secret", c.Binance.APISecret, "收款 UID", c.Checkout.Binance.UID)},
		{Provider: config.ProviderOKX, Missing: missing("API Key", c.OKX.APIKey, "API Secret", c.OKX.APISecret, "Passphrase", c.OKX.Passphrase, "收款 UID", c.Checkout.OKX.UID)},
		{Provider: config.ProviderBybit, Missing: missing("API Key", c.Bybit.APIKey, "API Secret", c.Bybit.APISecret, "收款 UID", c.Checkout.Bybit.UID)},
		{Provider: config.ProviderBitget, Missing: missing("API Key", c.Bitget.APIKey, "API Secret", c.Bitget.APISecret, "Passphrase", c.Bitget.Passphrase, "收款 UID", c.Checkout.Bitget.UID)},
	}
	for i := range out {
		if len(c.ProviderCurrencies(out[i].Provider)) == 0 {
			out[i].Missing = append(out[i].Missing, "开放币种")
		}
	}
	return out
}

func verifyCollectionAccount(ctx context.Context, c *config.Config, provider string) error {
	var cli interface {
		AccountUID(context.Context) (string, error)
		CloseIdleConnections()
	}
	var name string
	switch provider {
	case config.ProviderBinance:
		name = "Binance"
		cli = binance.New(c.Binance.APIKey, c.Binance.APISecret, c.Binance.BaseURL, c.Binance.RecvWindow, c.Binance.Limit)
	case config.ProviderOKX:
		name = "OKX"
		cli = okx.New(c.OKX.APIKey, c.OKX.APISecret, c.OKX.Passphrase, c.OKX.BaseURL, c.OKX.Limit)
	case config.ProviderBybit:
		name = "Bybit"
		cli = bybit.New(c.Bybit.APIKey, c.Bybit.APISecret, c.Bybit.BaseURL, c.Bybit.RecvWindow, c.Bybit.Limit)
	case config.ProviderBitget:
		name = "Bitget"
		cli = bitget.New(c.Bitget.APIKey, c.Bitget.APISecret, c.Bitget.Passphrase, c.Bitget.BaseURL, c.Bitget.Limit)
	default:
		return fmt.Errorf("无法核验该平台。请选择已支持的收款平台")
	}
	defer cli.CloseIdleConnections()
	uid, err := cli.AccountUID(ctx)
	if err != nil {
		return fmt.Errorf("%s 收款账户未通过核验：%w。请核对 API 凭据、查询权限和 IP 白名单，并检查网络连接", name, err)
	}
	if uid != c.ProviderUID(provider) {
		return fmt.Errorf("%s API Key 对应的 UID 与填写的收款 UID 不同，请使用同一账户的凭据", name)
	}
	return nil
}
