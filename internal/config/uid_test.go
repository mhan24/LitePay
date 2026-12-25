package config

import "testing"

func TestNormalizeTrimsCheckoutReceiverUIDs(t *testing.T) {
	cfg := Default()
	cfg.Server.Production = false
	cfg.Checkout.Binance.UID = "  binance  "
	cfg.Checkout.OKX.UID = "\tokx\n"
	cfg.Checkout.Bybit.UID = " bybit "
	cfg.Checkout.Bitget.UID = "  bitget  "
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	if cfg.ProviderUID(ProviderBinance) != "binance" ||
		cfg.ProviderUID(ProviderOKX) != "okx" ||
		cfg.ProviderUID(ProviderBybit) != "bybit" ||
		cfg.ProviderUID(ProviderBitget) != "bitget" {
		t.Fatalf("receiver UIDs were not trimmed: %+v", cfg.Checkout)
	}
}
