package settings

import (
	"context"
	"fmt"

	"litepay/internal/config"
	"litepay/internal/provider"
)

// AccountVerification records a completed check separately from configuration completeness.
type AccountVerification struct {
	Provider string
	Verified bool
	Missing  []string
}

func verificationTargets(c *config.Config) []AccountVerification {
	specs := provider.All()
	out := make([]AccountVerification, 0, len(specs))
	for _, spec := range specs {
		out = append(out, AccountVerification{
			Provider: spec.Key,
			Missing:  provider.MissingFields(c, spec.Key),
		})
	}
	return out
}

func verifyCollectionAccount(ctx context.Context, c *config.Config, key string) error {
	spec, ok := provider.Lookup(key)
	if !ok {
		return fmt.Errorf("无法核验该平台，请选择已支持的收款平台")
	}
	cli, err := provider.NewClient(c, spec.Key)
	if err != nil {
		return fmt.Errorf("无法核验该平台，请选择已支持的收款平台")
	}
	defer cli.CloseIdleConnections()
	uid, err := cli.AccountUID(ctx)
	if err != nil {
		return fmt.Errorf("%s 收款账户未通过核验：%w。请检查 API 凭据、查询权限、IP 白名单与网络连接", spec.Name, err)
	}
	if uid != c.ProviderUID(spec.Key) {
		return fmt.Errorf("%s API Key 对应的账户 UID 与填写的收款 UID 不一致，请使用同一账户的凭据", spec.Name)
	}
	return nil
}
