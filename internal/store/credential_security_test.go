package store

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"litepay/internal/model"
)

func TestOpenRejectsHardLinkedSQLiteFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "live.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		file := path + suffix
		if suffix != "" {
			if err := os.WriteFile(file, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		alias := filepath.Join(dir, "copy.db"+suffix)
		if err := os.Link(file, alias); err != nil {
			t.Fatal(err)
		}
		opened, err := OpenExisting(path)
		if err == nil {
			opened.Close()
			t.Fatalf("accepted hard-linked %s", filepath.Base(file))
		}
		if !strings.Contains(err.Error(), "硬链接") {
			t.Fatalf("unexpected error for %s: %v", filepath.Base(file), err)
		}
		if err := os.Remove(alias); err != nil {
			t.Fatal(err)
		}
		if suffix != "" {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		}
	}
	st, err = OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMasterKeyFileRejectsTruncatedInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	encoded := strings.Repeat("ab", 32)
	padded := encoded + strings.Repeat(" ", 4096-len(encoded))
	for _, tc := range []struct {
		data string
		ok   bool
	}{{padded, true}, {padded + " ", false}, {padded + " damaged", false}} {
		if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadMasterKeyFromFile(path, true)
		if (err == nil) != tc.ok {
			t.Fatalf("key file size %d: %v", len(tc.data), err)
		}
	}
}

func TestMasterKeyFileRejectsPipeWithoutWaitingForInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	// Keep the FIFO empty and open, so a blocking ReadAll would wait indefinitely.
	peer, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	done := make(chan error, 1)
	go func() {
		_, err := LoadMasterKeyFromFile(path, true)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted a FIFO as a master key file")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("startup blocked on the key FIFO")
	}
}

func TestMasterKeyEncodingAndFilePermissions(t *testing.T) {
	key := bytes.Repeat([]byte{0x8e}, 32)
	for _, raw := range []string{strings.Repeat("ab", 32), base64.StdEncoding.EncodeToString(key), base64.RawURLEncoding.EncodeToString(key)} {
		if _, err := ParseMasterKey(raw); err != nil {
			t.Fatal(err)
		}
	}
	for _, raw := range []string{strings.Repeat("a", 32), "", "password", strings.Repeat("x", 64)} {
		if _, err := ParseMasterKey(raw); err == nil {
			t.Fatal("accepted invalid key encoding")
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	file := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(file, []byte(strings.Repeat("ab", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0644, 0640, 0604, 0610} {
		if err := os.Chmod(file, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadMasterKeyFromFile(file, true); err == nil {
			t.Fatalf("production accepted mode %o", mode)
		}
		if _, err := LoadMasterKeyFromFile(file, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []os.FileMode{0400, 0600} {
		if err := os.Chmod(file, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadMasterKeyFromFile(file, true); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCredentialV2AADAndLegacyUpgrade(t *testing.T) {
	key := bytes.Repeat([]byte{0x83}, 32)
	encrypted, err := EncryptSecret(key, "secret", "binance_api_key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptSecret(key, encrypted, "binance_api_secret"); err == nil {
		t.Fatal("wrong AAD accepted")
	}
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	legacy := legacyEncryptedPrefix + base64.RawStdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte("legacy-secret"), nil))
	if plain, err := DecryptSecret(key, legacy, "binance_api_key"); err != nil || plain != "legacy-secret" {
		t.Fatal(plain, err)
	}
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.DB().Create(&model.Setting{ID: 1, Payload: `{"binance_api_key":"` + legacy + `"}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&model.Credential{Name: "bepusdt_api_token", Value: legacy}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&model.SigningKey{Token: legacy}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.SetMasterKey(key); err != nil {
		t.Fatal(err)
	}
	if err := st.MigrateCredentials(context.Background()); err != nil {
		t.Fatal(err)
	}
	var setting model.Setting
	if err := st.DB().First(&setting).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(setting.Payload, legacyEncryptedPrefix) || !strings.Contains(setting.Payload, encryptedPrefix) {
		t.Fatal(setting.Payload)
	}
	var credential model.Credential
	st.DB().First(&credential, "name = ?", "bepusdt_api_token")
	if plain, err := DecryptSecret(key, credential.Value, "bepusdt_api_token"); err != nil || plain != "legacy-secret" {
		t.Fatal(plain, err)
	}
	var signing model.SigningKey
	st.DB().First(&signing)
	if plain, err := DecryptSecret(key, signing.Token, "signing_keys.token"); err != nil || plain != "legacy-secret" {
		t.Fatal(plain, err)
	}
}

func TestCredentialMigrationScrubsDiskAndRotationIsAtomic(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "secrets.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	keyA, keyB := bytes.Repeat([]byte{0x31}, 32), bytes.Repeat([]byte{0x42}, 32)
	secret, token := "old-plaintext-exchange-secret-unique", "old-plaintext-signing-token-unique"
	// encoding/json applies case variants in input order when loading settings.
	const earlier = "earlier-plaintext-exchange-secret"
	payload := `{"binance_api_secret":"` + earlier + `", "BINANCE_API_SECRET":"` + secret + `"}`
	if err := st.SaveSettingPayload(ctx, payload, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InstallSigningKey(ctx, token, "test", false); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(before, []byte(secret)) {
		t.Fatal("fixture has no on-disk plaintext", err)
	}
	if err := st.SetMasterKey(keyA); err != nil {
		t.Fatal(err)
	}
	if err := st.MigrateCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{path, path + "-wal"} {
		data, err := os.ReadFile(file)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		for _, value := range []string{secret, earlier, token} {
			if bytes.Contains(data, []byte(value)) {
				t.Fatalf("plaintext remains in %s", file)
			}
		}
	}
	var secure int
	if err := st.DB().Raw("PRAGMA secure_delete").Scan(&secure).Error; err != nil || secure != 1 {
		t.Fatal(secure, err)
	}
	var original model.Setting
	if err := st.DB().First(&original).Error; err != nil {
		t.Fatal(err)
	}
	// Settings are rewritten first; a bad signing key must roll them back too.
	var signing model.SigningKey
	st.DB().First(&signing)
	validToken := signing.Token
	if err := st.DB().Model(&signing).Update("token", "enc:v2:broken").Error; err != nil {
		t.Fatal(err)
	}
	if err := st.RotateMasterKey(ctx, keyA, keyB); err == nil {
		t.Fatal("rotation accepted corrupt signing key")
	}
	var unchanged model.Setting
	st.DB().First(&unchanged)
	if unchanged.Payload != original.Payload {
		t.Fatal("partial rotation committed")
	}
	if err := st.DB().Model(&signing).Update("token", validToken).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.RotateMasterKey(ctx, keyA, keyB); err != nil {
		t.Fatal(err)
	}
	recovered, err := st.LoadSettingPayload(ctx)
	if err != nil || recovered != payload {
		t.Fatal(recovered, err)
	}
	cred, err := st.LoadCredential(ctx, "bepusdt_api_token")
	if err != nil || cred.Value != token {
		t.Fatal(cred, err)
	}
	st.DB().First(&signing)
	if _, err := DecryptSecret(keyA, signing.Token, "signing_keys.token"); err == nil {
		t.Fatal("old key still decrypts signing key")
	}
	if plain, err := st.CallbackKey(ctx, model.Callback{SigningKeyID: signing.ID}); err != nil || plain != token {
		t.Fatal(plain, err)
	}
	st.DB().First(&unchanged)
	if _, err := decryptSettingPayload(keyA, unchanged.Payload); err == nil {
		t.Fatal("old key still decrypts settings")
	}
	if err := st.MigrateCredentials(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestBackupBeforeMasterKeyRotationRequiresItsOriginalKey(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	live, err := Open(filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	oldKey, newKey := bytes.Repeat([]byte{0x31}, 32), bytes.Repeat([]byte{0x52}, 32)
	if err := live.SetMasterKey(oldKey); err != nil {
		t.Fatal(err)
	}
	const secret = "backup-original-exchange-secret"
	const token = "backup-original-signing-token"
	if err := live.SaveSettingPayload(ctx, `{"binance_api_secret":"`+secret+`"}`, "test"); err != nil {
		t.Fatal(err)
	}
	version, err := live.InstallSigningKey(ctx, token, "test", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := live.MigrateCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	// SQLite creates a consistent snapshot; the external master key is not part of it.
	backupPath := filepath.Join(dir, "before-rotation.db")
	if err := live.DB().Exec("VACUUM INTO ?", backupPath).Error; err != nil {
		t.Fatal(err)
	}
	if err := live.RotateMasterKey(ctx, oldKey, newKey); err != nil {
		t.Fatal(err)
	}
	if payload, err := live.LoadSettingPayload(ctx); err != nil || !strings.Contains(payload, secret) {
		t.Fatal("rotated live database cannot decrypt", err)
	}
	backup, err := Open(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	if err := backup.SetMasterKey(newKey); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.LoadSettingPayload(ctx); err == nil {
		t.Fatal("new key unexpectedly decrypts old backup")
	}
	if _, err := backup.CallbackKey(ctx, model.Callback{SigningKeyID: version}); err == nil {
		t.Fatal("new key unexpectedly decrypts backup signing keys")
	}
	if err := backup.SetMasterKey(oldKey); err != nil {
		t.Fatal(err)
	}
	if payload, err := backup.LoadSettingPayload(ctx); err != nil || !strings.Contains(payload, secret) {
		t.Fatal("backup did not recover with original key", err)
	}
	if got, err := backup.CallbackKey(ctx, model.Callback{SigningKeyID: version}); err != nil || got != token {
		t.Fatal("backup callback key did not recover", err)
	}
}

func TestLegacyCallbackInheritsOrderKeyAfterRotation(t *testing.T) {
	ctx := t.Context()
	st := testStore(t)
	original, err := st.InstallSigningKey(ctx, "first-token", "operator", false)
	if err != nil {
		t.Fatal(err)
	}
	order := readyOrder(t, st, "legacy-unpinned-callback")
	if _, err := st.Process(ctx, evidence(order, "paid-event"), ""); err != nil {
		t.Fatal(err)
	}
	current, err := st.InstallSigningKey(ctx, "second-token", "operator", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, stale := range []uint{0, current} {
		if err := st.DB().Model(&model.Callback{}).Where("order_id = ?", order.ID).Update("signing_key_id", stale).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := st.InstallSigningKey(ctx, "second-token", "startup", false); err != nil {
			t.Fatal(err)
		}
		var task model.Callback
		if err := st.DB().First(&task, "order_id = ?", order.ID).Error; err != nil {
			t.Fatal(err)
		}
		if task.SigningKeyID != original {
			t.Fatalf("recovered callback key = %d, want order key %d", task.SigningKeyID, original)
		}
	}
}

func TestInvalidAdminEpochKeepsCredentialValuePrivate(t *testing.T) {
	st := testStore(t)
	const marker = "private-credential-in-wrong-row"
	if err := st.DB().Create(&model.Credential{Name: "admin_session_epoch", Value: marker}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdminSessionEpoch(t.Context(), false); err == nil || strings.Contains(err.Error(), marker) {
		t.Fatal("invalid epoch must fail without revealing the stored value")
	}
}

func TestRotationReportsCommittedChangesAndResumesCleanup(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "busy.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	oldKey, newKey := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	if err := st.SetMasterKey(oldKey); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettingPayload(ctx, `{"binance_api_secret":"test-setting"}`, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.MigrateCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	// Hold a WAL snapshot outside the gateway read pool until after commit.
	read, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	tx, err := read.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM settings").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err := st.DB().Exec("PRAGMA busy_timeout=10").Error; err != nil {
		t.Fatal(err)
	}
	err = st.RotateMasterKey(ctx, oldKey, newKey)
	if !errors.Is(err, ErrRotationCleanupPending) || !strings.Contains(err.Error(), "已提交") {
		t.Fatalf("expected warning after commit, got %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if payload, err := st.LoadSettingPayload(ctx); err != nil || !strings.Contains(payload, "test-setting") {
		t.Fatal("committed rotation did not use the new key", err)
	}
	check := func(want int64) {
		t.Helper()
		var cleaned int64
		if err := st.DB().Model(&model.Credential{}).Where("name = ? AND value = ?", credentialV2Marker, "1").Count(&cleaned).Error; err != nil || cleaned != want {
			t.Fatal(cleaned, err)
		}
	}
	check(0)
	if err := st.MigrateCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	check(1)
}
