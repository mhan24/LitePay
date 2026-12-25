package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/store"
)

func TestMasterKeyEncryptDecryptRoundTripAndWrongKeyFails(t *testing.T) {
	keyA, err := store.ParseMasterKey("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	keyB, err := store.ParseMasterKey("fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210")
	if err != nil {
		t.Fatal(err)
	}

	cipherText, err := store.EncryptSecret(keyA, "super-secret-exchange-token", "test-token")
	if err != nil {
		t.Fatal(err)
	}
	if !store.IsEncryptedSecret(cipherText) || strings.Contains(cipherText, "super-secret-exchange-token") {
		t.Fatalf("expected encrypted secret without plaintext, got: %s", cipherText)
	}
	plainText, err := store.DecryptSecret(keyA, cipherText, "test-token")
	if err != nil || plainText != "super-secret-exchange-token" {
		t.Fatalf("roundtrip failed: plain=%q err=%v", plainText, err)
	}
	if _, err := store.DecryptSecret(keyB, cipherText, "test-token"); err == nil {
		t.Fatal("expected decryption with wrong master key to fail")
	}
}

func TestMasterKeyStartupPolicyAndIdempotentMigration(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 1. Production without master key refuses to start.
	t.Setenv("LITEPAY_MASTER_KEY", "")
	t.Setenv("LITEPAY_MASTER_KEY_FILE", "")
	prodCfg := config.Default()
	prodCfg.Server.Production = true
	prodMgr := New(prodCfg, st)
	if err := prodMgr.Load(ctx); err == nil || !strings.Contains(err.Error(), "主密钥") {
		t.Fatalf("expected production without master key to fail, got: %v", err)
	}

	// 2. Development mode without master key logs a warning and starts cleanly; writes legacy plaintext.
	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	devCfg := config.Default()
	devCfg.Server.Production = false
	devMgr := New(devCfg, st)
	devMgr.verifyAccount = func(context.Context, *config.Config, string) error { return nil }
	if err := devMgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logBuf.String(), "未配置主密钥") {
		t.Fatalf("expected warning in dev mode without master key, got: %s", logBuf.String())
	}

	bKey := "plain-binance-key"
	bSecret := "plain-binance-secret"
	bUID := "123456"
	okxKey := "plain-okx-key"
	okxSecret := "plain-okx-secret"
	okxPass := "plain-okx-pass"
	okxUID := "654321"
	bybitKey := "plain-bybit-key"
	bybitSecret := "plain-bybit-secret"
	if err := devMgr.Update(ctx, Patch{
		BinanceAPIKey:    &bKey,
		BinanceAPISecret: &bSecret,
		BinanceUID:       &bUID,
		OKXAPIKey:        &okxKey,
		OKXAPISecret:     &okxSecret,
		OKXPassphrase:    &okxPass,
		OKXUID:           &okxUID,
		BybitAPIKey:      &bybitKey,
		BybitAPISecret:   &bybitSecret,
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	origToken := devMgr.Get().BEpusdt.APIToken

	// Confirm legacy DB currently has plaintext before migration.
	var rawSetting model.Setting
	if err := st.DB().First(&rawSetting, "id = 1").Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rawSetting.Payload, "plain-binance-secret") {
		t.Fatalf("expected legacy plaintext in DB before migration, got: %s", rawSetting.Payload)
	}

	// 3. Configure master key via LITEPAY_MASTER_KEY_FILE and run Load (triggers one-time migration).
	keyFile := filepath.Join(t.TempDir(), "master.key")
	const hexKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(keyFile, []byte(hexKey+"\n"), 0400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LITEPAY_MASTER_KEY_FILE", keyFile)

	migratedMgr := New(prodCfg, st)
	if err := migratedMgr.Load(ctx); err != nil {
		t.Fatalf("expected Load with master key file to succeed and migrate, got: %v", err)
	}

	// Verify DB rows are now encrypted at rest and marker is written.
	if err := st.DB().First(&rawSetting, "id = 1").Error; err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{bKey, bSecret, okxKey, okxSecret, okxPass, bybitKey, bybitSecret} {
		if strings.Contains(rawSetting.Payload, secret) {
			t.Fatalf("plaintext secret %q still present in settings table after migration", secret)
		}
	}
	var rawCred model.Credential
	if err := st.DB().First(&rawCred, "name = ?", "bepusdt_api_token").Error; err != nil {
		t.Fatal(err)
	}
	if !store.IsEncryptedSecret(rawCred.Value) || strings.Contains(rawCred.Value, origToken) {
		t.Fatalf("expected bepusdt_api_token encrypted at rest, got: %s", rawCred.Value)
	}
	var marker model.Credential
	if err := st.DB().First(&marker, "name = ?", store.CredentialMigrationMarker).Error; err != nil || marker.Value != "1" {
		t.Fatalf("expected migration marker = 1, got: %+v err=%v", marker, err)
	}
	var rawSignKey model.SigningKey
	if err := st.DB().First(&rawSignKey).Error; err != nil {
		t.Fatal(err)
	}
	if !store.IsEncryptedSecret(rawSignKey.Token) {
		t.Fatalf("expected signing_keys.token encrypted at rest, got: %s", rawSignKey.Token)
	}

	// Verify in-memory decrypted snapshot matches original plaintext credentials.
	got := migratedMgr.Get()
	if got.Binance.APIKey != bKey || got.Binance.APISecret != bSecret ||
		got.OKX.APIKey != okxKey || got.OKX.APISecret != okxSecret || got.OKX.Passphrase != okxPass ||
		got.Bybit.APIKey != bybitKey || got.Bybit.APISecret != bybitSecret || got.BEpusdt.APIToken != origToken {
		t.Fatalf("decrypted config mismatch: %+v", got)
	}

	// 4. Idempotency: running MigrateCredentials / Load again keeps ciphertext intact and succeeds.
	beforePayload := rawSetting.Payload
	beforeCred := rawCred.Value
	if err := st.MigrateCredentials(ctx); err != nil {
		t.Fatalf("second MigrateCredentials failed: %v", err)
	}
	st.DB().First(&rawSetting, "id = 1")
	st.DB().First(&rawCred, "name = ?", "bepusdt_api_token")
	if rawSetting.Payload != beforePayload || rawCred.Value != beforeCred {
		t.Fatal("idempotent migration re-encrypted already migrated ciphertexts")
	}

	// 5. Wrong master key fails to load migrated database.
	wrongKey, _ := store.ParseMasterKey("fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210")
	if err := st.SetMasterKey(wrongKey); err != nil {
		t.Fatal(err)
	}
	wrongMgr := New(prodCfg, st)
	if err := wrongMgr.Load(ctx); err == nil {
		t.Fatal("expected Load with wrong master key to fail")
	}
}

func TestCreateOrderUsesTheValidatedConfiguration(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Production = false
	m := verificationManager(t, cfg)
	checked := m.Get()
	order := model.Order{TradeNo: "rotate", OutTradeNo: "rotate", OriginUnits: 10000, ExpiresAt: time.Now().Add(time.Hour), SigningKeyID: checked.BEpusdt.TokenVersion, NotifyURL: "https://shop.example/notify"}
	if _, err := m.RotateAPIToken(t.Context(), "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateOrder(t.Context(), checked, order, nil); err == nil {
		t.Fatal("order committed with superseded configuration")
	}
	current := m.Get()
	order.SigningKeyID = current.BEpusdt.TokenVersion
	got, err := m.CreateOrder(t.Context(), current, order, nil)
	if err != nil || got.SigningKeyID != current.BEpusdt.TokenVersion {
		t.Fatal(got, err)
	}
}

func TestRestartHonorsDisabledAdminWithSavedPassword(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "initial-test-password"
	m := verificationManager(t, cfg)
	hash, err := bcrypt.GenerateFromPassword([]byte("updated-test-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	saved := string(hash)
	if err := m.Update(t.Context(), Patch{AdminPasswordHash: &saved}, "operator"); err != nil {
		t.Fatal(err)
	}
	note := "updated checkout note"
	if err := m.Update(t.Context(), Patch{CheckoutNote: &note}, "operator"); err != nil {
		t.Fatal(err)
	}

	disabled := *cfg
	disabled.Admin.Password = ""
	restarted := New(&disabled, m.st)
	if err := restarted.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if restarted.Get().AdminEnabled() {
		t.Fatal("stored password re-enabled admin after startup password was cleared")
	}

	enabled := New(cfg, m.st)
	if err := enabled.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if enabled.Get().Admin.Password != saved {
		t.Fatal("enabled admin did not retain the password set in the dashboard")
	}
}

func TestCheckoutSettingsDoNotOverrideStartupAdminPassword(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Production = false
	hash, err := bcrypt.GenerateFromPassword([]byte("startup-password-one"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Admin.Password = string(hash)
	m := verificationManager(t, cfg)
	note := "changed checkout note"
	if err := m.Update(t.Context(), Patch{CheckoutNote: &note}, "operator"); err != nil {
		t.Fatal(err)
	}
	next := *cfg
	hash, err = bcrypt.GenerateFromPassword([]byte("startup-password-two"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	next.Admin.Password = string(hash)
	next.Admin.Username = "new-config-admin"
	restarted := New(&next, m.st)
	if err := restarted.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := restarted.Get(); got.Admin.Password != next.Admin.Password || got.Admin.Username != next.Admin.Username || got.Checkout.Note != note {
		t.Fatal("checkout settings overrode the new startup account")
	}
}

func TestSiteSettingsOverrideOnlyExplicitFieldsOnRestart(t *testing.T) {
	for _, tc := range []struct {
		name, wantPath, wantURL string
		site                    Patch
	}{
		{"checkout only", "/new-panel", "https://new-shop.example", Patch{}},
		{"path only", "/custom-panel", "https://new-shop.example", Patch{AdminPath: ptr("/custom-panel")}},
		{"url only", "/new-panel", "https://custom-shop.example", Patch{StoreURL: ptr("https://custom-shop.example")}},
		{"saved and cleared", "/custom-panel", "", Patch{AdminPath: ptr("/custom-panel"), StoreURL: ptr("")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Server.Production = false
			cfg.Admin.Password = "initial-test-password"
			cfg.Admin.Path, cfg.Server.StoreURL = "/old-panel", "https://old-shop.example"
			m := verificationManager(t, cfg)
			if tc.site.AdminPath != nil || tc.site.StoreURL != nil {
				if err := m.Update(t.Context(), tc.site, "operator"); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Update(t.Context(), Patch{CheckoutNote: ptr("checkout only")}, "operator"); err != nil {
				t.Fatal(err)
			}
			next := *cfg
			next.Admin.Path, next.Server.StoreURL = "/new-panel", "https://new-shop.example"
			// The old store URL is now the gateway itself and must not come
			// back from an unrelated checkout save.
			next.Server.BaseURL = cfg.Server.StoreURL
			for range 2 {
				restarted := New(&next, m.st)
				if err := restarted.Load(t.Context()); err != nil {
					t.Fatal(err)
				}
				got := restarted.Get()
				if got.AdminPath() != tc.wantPath || got.Server.StoreURL != tc.wantURL || got.Checkout.Note != "checkout only" {
					t.Fatalf("after restart path=%q store=%q note=%q", got.AdminPath(), got.Server.StoreURL, got.Checkout.Note)
				}
				if err := restarted.Update(t.Context(), Patch{CheckoutNote: ptr("checkout only")}, "operator"); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestStartupPasswordRotationResetsUsernameOnlyChange(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "initial-test-password"
	m := verificationManager(t, cfg)
	if err := m.Update(t.Context(), Patch{AdminUsername: ptr("dashboard-operator")}, "operator"); err != nil {
		t.Fatal(err)
	}
	same := New(cfg, m.st)
	if err := same.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := same.Get(); got.Admin.Username != "dashboard-operator" || got.Admin.Password != cfg.Admin.Password {
		t.Fatal("lost username on normal restart")
	}
	if err := same.Update(t.Context(), Patch{CheckoutNote: ptr("retain me")}, "operator"); err != nil {
		t.Fatal(err)
	}
	rotated := *cfg
	rotated.Admin.Username, rotated.Admin.Password = "config-operator", "rotated-test-password"
	restored := New(&rotated, m.st)
	if err := restored.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := restored.Get(); got.Admin.Username != rotated.Admin.Username || got.Admin.Password != rotated.Admin.Password || got.Checkout.Note != "retain me" {
		t.Fatal("file password change did not restore the configured account independently of checkout settings")
	}
}

func TestOrderCanOpenWhileCheckingAccountAndPreventsAccountChange(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Binance.APIKey = "test-key"
	cfg.Binance.APISecret = "test-secret"
	cfg.Checkout.Binance.UID = "original"
	m := verificationManager(t, cfg)
	before := m.Get()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	release := make(chan struct{})
	m.verifyAccount = func(ctx context.Context, _ *config.Config, _ string) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	updated := make(chan error, 1)
	go func() {
		uid := "replacement"
		updated <- m.Update(ctx, Patch{BinanceUID: &uid}, "operator")
	}()
	select {
	case <-started:
	case err := <-updated:
		t.Fatalf("update returned before verification: %v", err)
	}
	order := model.Order{TradeNo: "during-check", OutTradeNo: "during-check", OriginUnits: 10000, ExpiresAt: time.Now().Add(time.Hour), NotifyURL: "https://shop.example/notify"}
	_, createErr := m.CreateOrder(ctx, before, order, nil)
	close(release)
	updateErr := <-updated
	if createErr != nil {
		t.Fatalf("could not admit order during verification: %v", createErr)
	}
	if updateErr == nil || !strings.Contains(updateErr.Error(), "待确认付款") || m.Get() != before {
		t.Fatalf("account change should have been rejected after order admission: %v", updateErr)
	}
}

func TestChangedStartupPasswordReplacesDashboardPassword(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "initial-test-password"
	m := verificationManager(t, cfg)
	hash, err := bcrypt.GenerateFromPassword([]byte("dashboard-test-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	saved, user := string(hash), "dashboard-admin"
	if err := m.Update(t.Context(), Patch{AdminPasswordHash: &saved, AdminUsername: &user}, "operator"); err != nil {
		t.Fatal(err)
	}

	rotated := *cfg
	rotated.Admin.Password = "rotated-test-password"
	restarted := New(&rotated, m.st)
	if err := restarted.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := restarted.Get(); got.Admin.Password != rotated.Admin.Password || got.Admin.Username != cfg.Admin.Username {
		t.Fatal("dashboard credentials survived a changed config.yaml admin.password")
	}

	// The discarded password must not return when the old config value comes back.
	reverted := New(cfg, m.st)
	if err := reverted.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if reverted.Get().Admin.Password != cfg.Admin.Password {
		t.Fatal("discarded dashboard password came back")
	}
}

func TestLegacyDashboardPasswordIsBoundToStartupPassword(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "initial-test-password"
	m := verificationManager(t, cfg)
	hash, err := bcrypt.GenerateFromPassword([]byte("dashboard-test-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(Patch{AdminPasswordHash: ptr(string(hash))})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.st.SaveSettingPayload(t.Context(), string(raw), "legacy"); err != nil {
		t.Fatal(err)
	}

	same := New(cfg, m.st)
	if err := same.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if same.Get().Admin.Password != string(hash) {
		t.Fatal("legacy dashboard password lost with an unchanged config.yaml")
	}
	rotated := *cfg
	rotated.Admin.Password = "rotated-test-password"
	restarted := New(&rotated, m.st)
	if err := restarted.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if restarted.Get().Admin.Password != rotated.Admin.Password {
		t.Fatal("legacy dashboard password survived a changed config.yaml admin.password")
	}
}

func TestLegacyDashboardPasswordBindingDoesNotPinConfigDefaults(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "initial-test-password"
	cfg.Order.AmountStep = "0.02"
	cfg.Checkout.Note = "file note one"
	m := verificationManager(t, cfg)
	hash, err := bcrypt.GenerateFromPassword([]byte("dashboard-test-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(Patch{AdminPasswordHash: ptr(string(hash))})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.st.SaveSettingPayload(t.Context(), string(raw), "legacy"); err != nil {
		t.Fatal(err)
	}

	migrated := New(cfg, m.st)
	if err := migrated.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	payload, err := m.st.LoadSettingPayload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &stored); err != nil {
		t.Fatal(err)
	}
	if _, ok := stored["order_amount_step"]; ok {
		t.Fatalf("legacy account binding pinned the configured amount step: %s", payload)
	}
	if _, ok := stored["checkout_note"]; ok {
		t.Fatalf("legacy account binding pinned the configured checkout note: %s", payload)
	}
	if _, ok := stored["admin_password_source"]; !ok {
		t.Fatalf("legacy account binding did not persist the password fingerprint: %s", payload)
	}

	nextCfg := *cfg
	nextCfg.Order.AmountStep = "0.03"
	nextCfg.Checkout.Note = "file note two"
	restarted := New(&nextCfg, m.st)
	if err := restarted.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := restarted.Get(); got.Order.AmountStep != "0.03" || got.Checkout.Note != "file note two" {
		t.Fatalf("startup account migration overrode later config.yaml values: step=%q note=%q", got.Order.AmountStep, got.Checkout.Note)
	}
}

func TestStartupPasswordRotationDoesNotPinConfigDefaults(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "initial-test-password"
	cfg.Order.AmountStep = "0.02"
	cfg.Checkout.Note = "file note one"
	m := verificationManager(t, cfg)
	hash, err := bcrypt.GenerateFromPassword([]byte("dashboard-test-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	source, err := adminPasswordSource(cfg.Admin.Password)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(Patch{
		AdminPasswordHash:   ptr(string(hash)),
		AdminPasswordSource: ptr(source),
		CheckoutNote:        ptr("dashboard note"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.st.SaveSettingPayload(t.Context(), string(raw), "dashboard"); err != nil {
		t.Fatal(err)
	}

	rotatedCfg := *cfg
	rotatedCfg.Admin.Password = "rotated-test-password"
	rotatedCfg.Order.AmountStep = "0.03"
	rotatedCfg.Checkout.Note = "file note two"
	rotated := New(&rotatedCfg, m.st)
	if err := rotated.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	payload, err := m.st.LoadSettingPayload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &stored); err != nil {
		t.Fatal(err)
	}
	if _, ok := stored["order_amount_step"]; ok {
		t.Fatalf("startup password rotation pinned the configured amount step: %s", payload)
	}
	for _, field := range []string{"admin_username", "admin_password_hash", "admin_password_source"} {
		if _, ok := stored[field]; ok {
			t.Fatalf("startup password rotation retained %s: %s", field, payload)
		}
	}
	if _, ok := stored["checkout_note"]; !ok {
		t.Fatalf("startup password rotation discarded an explicit checkout override: %s", payload)
	}

	nextCfg := rotatedCfg
	nextCfg.Order.AmountStep = "0.04"
	nextCfg.Checkout.Note = "file note three"
	restarted := New(&nextCfg, m.st)
	if err := restarted.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := restarted.Get(); got.Order.AmountStep != "0.04" || got.Checkout.Note != "dashboard note" {
		t.Fatalf("startup password rotation overrode later config.yaml values: step=%q note=%q", got.Order.AmountStep, got.Checkout.Note)
	}
}
