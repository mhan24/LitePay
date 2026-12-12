package provider

import (
	"testing"

	"litepay/internal/config"
)

func TestRegistryAndProjection(t *testing.T) {
	all := All()
	if len(all) != 4 {
		t.Fatalf("expected 4 providers, got %d", len(all))
	}
	for _, spec := range all {
		got, ok := Lookup(spec.Key)
		if !ok || got.Name != spec.Name {
			t.Fatalf("Lookup(%q) = (%+v, %v)", spec.Key, got, ok)
		}
		if !IsValid(spec.Key) {
			t.Fatalf("IsValid(%q) = false", spec.Key)
		}
	}
	if IsValid("unknown") {
		t.Fatal("IsValid(unknown) = true")
	}

	cfg := config.Default()
	cfg.Binance.APIKey = "bk"
	cfg.Binance.APISecret = "bs"
	cfg.Checkout.Binance.UID = "10001"
	cfg.NormalizePaymentCurrencies()

	rc, ok := ConfigOf(cfg, config.ProviderBinance)
	if !ok || !rc.Enabled || rc.UID != "10001" {
		t.Fatalf("unexpected binance projection: %+v (ok=%v)", rc, ok)
	}
	if missing := MissingFields(cfg, config.ProviderBinance); len(missing) != 0 {
		t.Fatalf("expected no missing fields for binance, got %v", missing)
	}
	if missing := MissingFields(cfg, config.ProviderOKX); len(missing) != 4 {
		t.Fatalf("expected 4 missing fields for okx (APIKey, APISecret, Passphrase, UID), got %v", missing)
	}

	other := *cfg
	if !SameClientConfig(config.ProviderBinance, *cfg, other) {
		t.Fatal("identical configs should compare equal")
	}
	other.Checkout.Binance.UID = "20002"
	if SameClientConfig(config.ProviderBinance, *cfg, other) {
		t.Fatal("changed UID should invalidate cached client config")
	}
}

func TestNewClientFactory(t *testing.T) {
	cfg := config.Default()
	for _, spec := range All() {
		cli, err := NewClient(cfg, spec.Key)
		if err != nil {
			t.Fatalf("NewClient(%q) error = %v", spec.Key, err)
		}
		if cli == nil {
			t.Fatalf("NewClient(%q) returned nil", spec.Key)
		}
		cli.CloseIdleConnections()
	}
	if _, err := NewClient(cfg, "invalid"); err == nil {
		t.Fatal("expected error for invalid provider")
	}
}

func BenchmarkSameClientConfig(b *testing.B) {
	cfg := config.Default()
	cfg.OKX.APIKey, cfg.OKX.APISecret, cfg.OKX.Passphrase = "key", "secret", "pass"
	cfg.Checkout.OKX.UID = "receiver"
	cfg.NormalizePaymentCurrencies()
	other := *cfg
	other.Binance.APIKey = "changed"
	b.ReportAllocs()
	for b.Loop() {
		if !SameClientConfig(config.ProviderOKX, *cfg, other) {
			b.Fatal("unexpected invalidation")
		}
	}
}

func TestVerifiedClientScope(t *testing.T) {
	cfg := config.Default()
	cfg.Binance.APIKey, cfg.Bybit.APIKey, cfg.OKX.APIKey, cfg.Bitget.APIKey = "binance", "bybit", "okx", "bitget"
	cfg.OKX.Passphrase, cfg.Bitget.Passphrase = "okx-pass", "bitget-pass"
	cfg.Binance.RecvWindow, cfg.Bybit.RecvWindow = 5010, 5020
	for _, tc := range []struct {
		key    string
		window int
		pass   string
		change func(*config.Config)
	}{
		{"binance", 5010, "", func(c *config.Config) { c.Binance.RecvWindow++ }},
		{"bybit", 5020, "", func(c *config.Config) { c.Bybit.RecvWindow++ }},
		{"okx", 0, "okx-pass", func(c *config.Config) { c.OKX.Passphrase = "rotated" }},
		{"bitget", 0, "bitget-pass", func(c *config.Config) { c.Bitget.Passphrase = "rotated" }},
	} {
		rc, ok := ConfigOf(cfg, " "+tc.key+" ")
		if !ok || rc.Key != tc.key || rc.APIKey != tc.key || rc.RecvWindow != tc.window || rc.Passphrase != tc.pass {
			t.Fatal("incorrect provider fields", tc.key)
		}
		changed := *cfg
		changed.Checkout.Currencies = []string{}
		if !SameClientConfig(tc.key, *cfg, changed) {
			t.Fatal("currency change invalidated account verification", tc.key)
		}
		tc.change(&changed)
		if SameClientConfig(tc.key, *cfg, changed) {
			t.Fatal("stale connection reused", tc.key)
		}
	}
}
