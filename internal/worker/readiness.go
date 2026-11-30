package worker

import (
	"context"
	"time"

	"litepay/internal/config"
)

const ScanFreshness = 2 * time.Minute
const ScanCoverageFreshness = 3 * time.Minute

// Settings snapshots are immutable. A reload only invalidates a provider's
// completed scan when that provider's configuration or receiver changed.
func (p *Poller) scopeScanned(cfg *config.Config, provider string) bool {
	p.mu.Lock()
	scanned := p.scannedScope[provider]
	p.mu.Unlock()
	if scanned == nil {
		return false
	}
	if scanned == cfg {
		return true
	}
	if scanned.ProviderUID(provider) != cfg.ProviderUID(provider) {
		return false
	}
	switch provider {
	case config.ProviderBinance:
		return scanned.Binance == cfg.Binance
	case config.ProviderOKX:
		return scanned.OKX == cfg.OKX
	case config.ProviderBybit:
		return scanned.Bybit == cfg.Bybit
	case config.ProviderBitget:
		return scanned.Bitget == cfg.Bitget
	}
	return false
}

func (p *Poller) recordScanScope(cfg *config.Config, provider string) {
	p.mu.Lock()
	p.scannedScope[provider] = cfg
	p.mu.Unlock()
}

// ProviderReady is an admission check only. It never stops scans or historical
// recovery, and a persisted cursor alone cannot bypass this process's first scan.
func (p *Poller) ProviderReady(ctx context.Context, cfg *config.Config, provider string) (bool, error) {
	if !cfg.ProviderEnabled(provider) || !p.scopeScanned(cfg, provider) {
		return false, nil
	}
	cursor, err := p.st.Cursor(ctx, provider)
	now := time.Now()
	successAge, coverageAge := now.Sub(cursor.LastSuccess), now.Sub(cursor.ScannedUntil)
	return err == nil && cursor.LastError == "" && successAge >= 0 && successAge <= ScanFreshness &&
		coverageAge >= 0 && coverageAge <= ScanCoverageFreshness, err
}

// UseTestSource substitutes a read-only exchange fixture for end-to-end tests.
// It does not skip AccountUID verification or the first successful scan.
func (p *Poller) UseTestSource(provider string, fixture source) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clients[provider] = &connection{config: *p.cfg.Get(), source: fixture}
	delete(p.scannedScope, provider)
}
