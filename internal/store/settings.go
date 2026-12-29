package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"litepay/internal/model"
)

const (
	encryptedPrefix           = "enc:v2:"
	legacyEncryptedPrefix     = "enc:v1:"
	credentialV2Marker        = "credentials_encrypted_v2"
	CredentialMigrationMarker = "credentials_encrypted_v1"
)

var sensitiveSettingKeys = []string{
	"binance_api_key", "binance_api_secret", "okx_api_key", "okx_api_secret", "okx_passphrase",
	"bybit_api_key", "bybit_api_secret", "bitget_api_key", "bitget_api_secret", "bitget_passphrase", "ton_api_key",
	"telegram_bot_token",
}

// IsEncryptedSecret 判断字段值是否为 AES-256-GCM 密文格式。
func IsEncryptedSecret(v string) bool {
	return strings.HasPrefix(v, encryptedPrefix) || strings.HasPrefix(v, legacyEncryptedPrefix)
}

// ParseMasterKey 解析 32 字节主密钥（仅支持 64 位 hex 或 Base64 编码）。
func ParseMasterKey(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("主密钥不能为空")
	}
	if len(trimmed) == 64 {
		if decoded, err := hex.DecodeString(trimmed); err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if decoded, err := enc.DecodeString(trimmed); err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	return nil, errors.New("主密钥格式无效，需为 32 字节随机密钥的 64 位 hex 或 Base64 编码")
}

// LoadMasterKeyFromFile 从只读文件加载主密钥。
func LoadMasterKeyFromFile(path string, production bool) ([]byte, error) {
	f, err := os.OpenFile(strings.TrimSpace(path), os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 G703 -- The operator selects the key path. Check the opened file before reading.
	if err != nil {
		return nil, fmt.Errorf("读取主密钥文件失败: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("主密钥路径必须指向普通文件")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		if production {
			return nil, fmt.Errorf("主密钥文件 %s 权限过宽，请设置为 0400 或 0600", path)
		}
		slog.Warn("主密钥文件权限过宽，请设置为 0400 或 0600", "path", path)
	}
	const maxKeyFileBytes = 4096
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxKeyFileBytes {
		return nil, errors.New("主密钥文件超过 4096 字节")
	}
	return ParseMasterKey(string(data))
}

// ResolveMasterKey resolves a key file or an encoded environment value.
func ResolveMasterKey(configFile string, production bool) ([]byte, error) {
	if p := strings.TrimSpace(configFile); p != "" {
		return LoadMasterKeyFromFile(p, production)
	}
	if p := strings.TrimSpace(os.Getenv("LITEPAY_MASTER_KEY_FILE")); p != "" {
		return LoadMasterKeyFromFile(p, production)
	}
	if raw := strings.TrimSpace(os.Getenv("LITEPAY_MASTER_KEY")); raw != "" {
		return ParseMasterKey(raw)
	}
	return nil, nil
}

func newSecretGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// EncryptSecret 使用 AES-256-GCM 加密敏感字符串。
func EncryptSecret(key []byte, plaintext, field string) (string, error) {
	if len(key) != 32 {
		return "", errors.New("AES-256-GCM 主密钥必须为 32 字节")
	}
	gcm, err := newSecretGCM(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), []byte(field))
	return encryptedPrefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

// DecryptSecret 解密 AES-256-GCM 密文。
func DecryptSecret(key []byte, value, field string) (string, error) {
	if !IsEncryptedSecret(value) {
		return "", errors.New("密文格式无效")
	}
	if len(key) != 32 {
		return "", errors.New("未配置有效主密钥，无法解密敏感凭据")
	}
	prefix, aad := encryptedPrefix, []byte(field)
	if strings.HasPrefix(value, legacyEncryptedPrefix) {
		prefix, aad = legacyEncryptedPrefix, nil
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, prefix))
	if err != nil {
		return "", fmt.Errorf("解析密文失败: %w", err)
	}
	gcm, err := newSecretGCM(key)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("密文长度不足")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], aad)
	if err != nil {
		return "", fmt.Errorf("解密敏感凭据失败（主密钥不匹配或数据损坏）: %w", err)
	}
	return string(plain), nil
}

// SetMasterKey 设置用于凭据加解密的 32 字节主密钥。
func (s *Store) SetMasterKey(key []byte) error {
	if len(key) == 0 {
		s.keyMu.Lock()
		s.masterKey = nil
		s.keyMu.Unlock()
		return nil
	}
	if len(key) != 32 {
		return errors.New("主密钥长度必须为 32 字节")
	}
	copied := append([]byte(nil), key...)
	s.keyMu.Lock()
	s.masterKey = copied
	s.keyMu.Unlock()
	return nil
}

func (s *Store) masterKeyCopy() []byte {
	s.keyMu.RLock()
	defer s.keyMu.RUnlock()
	if len(s.masterKey) != 32 {
		return nil
	}
	return append([]byte(nil), s.masterKey...)
}

// HasMasterKey 返回是否已配置有效主密钥。
func (s *Store) HasMasterKey() bool {
	s.keyMu.RLock()
	defer s.keyMu.RUnlock()
	return len(s.masterKey) == 32
}

// Keep field order and duplicate keys intact. The settings decoder matches names
// case-insensitively and uses the last occurrence of a field.
func transformSettingSecrets(payload string, transform func(value, field string) (string, error)) (string, bool, error) {
	switch strings.TrimSpace(payload) {
	case "", "null":
		return payload, false, nil
	}
	dec := json.NewDecoder(strings.NewReader(payload))
	tok, err := dec.Token()
	if err != nil {
		return "", false, err
	}
	if tok != json.Delim('{') {
		return "", false, errors.New("设置数据必须是 JSON 对象")
	}
	var out strings.Builder
	var last int64
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return "", false, err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return "", false, err
		}
		if raw[0] != '"' {
			continue
		}
		i := slices.IndexFunc(sensitiveSettingKeys, func(field string) bool {
			return strings.EqualFold(field, name.(string))
		})
		if i < 0 {
			continue
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", false, err
		}
		if value == "" {
			continue
		}
		replacement, err := transform(value, sensitiveSettingKeys[i])
		if err != nil {
			return "", false, err
		}
		if replacement != value {
			encoded, err := json.Marshal(replacement)
			if err != nil {
				return "", false, err
			}
			end := dec.InputOffset()
			out.WriteString(payload[last : end-int64(len(raw))])
			out.Write(encoded)
			last = end
		}
	}
	if _, err := dec.Token(); err != nil {
		return "", false, err
	}
	if strings.TrimSpace(payload[dec.InputOffset():]) != "" {
		return "", false, errors.New("设置数据包含多余内容")
	}
	if last == 0 {
		return payload, false, nil
	}
	out.WriteString(payload[last:])
	return out.String(), true, nil
}

func decryptSettingPayload(key []byte, payload string) (string, error) {
	result, _, err := transformSettingSecrets(payload, func(value, field string) (string, error) {
		if IsEncryptedSecret(value) {
			return DecryptSecret(key, value, field)
		}
		return value, nil
	})
	return result, err
}

// upgradeSecret validates v2 values and upgrades legacy/plaintext values with field-bound AAD.
func upgradeSecret(oldKey, newKey []byte, value, field string, rotate bool) (string, error) {
	if value == "" {
		return value, nil
	}
	plain := value
	if IsEncryptedSecret(value) {
		var err error
		plain, err = DecryptSecret(oldKey, value, field)
		if err != nil {
			return "", err
		}
		if !rotate && strings.HasPrefix(value, encryptedPrefix) {
			return value, nil
		}
	}
	return EncryptSecret(newKey, plain, field)
}

func plainCredential(name string) bool {
	return name == CredentialMigrationMarker || name == credentialV2Marker || name == "admin_session_epoch"
}

func rewriteSecrets(db *gorm.DB, oldKey, newKey []byte, rotate bool) (bool, error) {
	changed := false
	var setting model.Setting
	err := db.Where("id = 1").First(&setting).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return false, err
	}
	if err == nil && strings.TrimSpace(setting.Payload) != "" {
		encrypted, updated, err := transformSettingSecrets(setting.Payload, func(value, field string) (string, error) {
			return upgradeSecret(oldKey, newKey, value, field, rotate)
		})
		if err != nil {
			return false, err
		}
		if updated {
			if err := db.Model(&setting).Update("payload", encrypted).Error; err != nil {
				return false, err
			}
			changed = true
		}
	}
	var credentials []model.Credential
	if err := db.Find(&credentials).Error; err != nil {
		return false, err
	}
	for _, row := range credentials {
		if plainCredential(row.Name) {
			continue
		}
		encrypted, err := upgradeSecret(oldKey, newKey, row.Value, row.Name, rotate)
		if err != nil {
			return false, err
		}
		if encrypted != row.Value {
			if err := db.Model(&row).Update("value", encrypted).Error; err != nil {
				return false, err
			}
			changed = true
		}
	}
	var keys []model.SigningKey
	if err := db.Find(&keys).Error; err != nil {
		return false, err
	}
	for _, row := range keys {
		encrypted, err := upgradeSecret(oldKey, newKey, row.Token, "signing_keys.token", rotate)
		if err != nil {
			return false, err
		}
		if encrypted != row.Token {
			if err := db.Model(&row).Update("token", encrypted).Error; err != nil {
				return false, err
			}
			changed = true
		}
	}
	return changed, nil
}

// scrubCredentials must run outside a transaction. Checkpoint again after VACUUM,
// which itself writes pages to WAL. A busy checkpoint must not mark cleanup complete.
func (s *Store) scrubCredentials(ctx context.Context) error {
	restoreReaders := s.drainReadPool()
	defer restoreReaders()
	checkpoint := func() error {
		var result struct {
			Busy         int
			Log          int
			Checkpointed int
		}
		if err := s.db.WithContext(ctx).Raw("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&result).Error; err != nil {
			return err
		}
		if result.Busy != 0 {
			return errors.New("凭据清理被数据库读者阻塞，请停止备份后重试")
		}
		return nil
	}
	if err := checkpoint(); err != nil {
		return err
	}
	if err := s.db.WithContext(ctx).Exec("VACUUM").Error; err != nil {
		return err
	}
	if err := checkpoint(); err != nil {
		return err
	}
	for _, m := range []string{CredentialMigrationMarker, credentialV2Marker} {
		if err := s.SaveCredential(ctx, model.Credential{Name: m, Value: "1", UpdatedBy: "migration"}); err != nil {
			return err
		}
	}
	slog.Warn("凭据加密迁移与数据库清理完成；请轮换交易所 API Key，并清理旧备份")
	return nil
}

func (s *Store) rewriteSecretsTx(ctx context.Context, oldKey, newKey []byte, rotate bool) (bool, error) {
	if err := s.db.WithContext(ctx).Exec("PRAGMA secure_delete=ON").Error; err != nil {
		return false, err
	}
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if rotate {
			// Older gateways may predate signing_keys. Prepare only the
			// credential tables, in the same transaction as their contents.
			if err := db.AutoMigrate(&model.Setting{}, &model.Credential{}, &model.SigningKey{}); err != nil {
				return err
			}
		}
		var err error
		if changed, err = rewriteSecrets(db, oldKey, newKey, rotate); err != nil {
			return err
		}
		if rotate || changed {
			return db.Where("name = ?", credentialV2Marker).Delete(&model.Credential{}).Error
		}
		return nil
	})
	return changed, err
}

func (s *Store) MigrateCredentials(ctx context.Context) error {
	masterKey := s.masterKeyCopy()
	if len(masterKey) != 32 {
		return errors.New("未配置主密钥，无法迁移加密凭据")
	}
	var cleaned int64
	if err := s.db.WithContext(ctx).Model(&model.Credential{}).Where("name = ? AND value = ?", credentialV2Marker, "1").Count(&cleaned).Error; err != nil {
		return err
	}
	changed, err := s.rewriteSecretsTx(ctx, masterKey, masterKey, false)
	if err != nil {
		return err
	}
	if changed || cleaned == 0 {
		return s.scrubCredentials(ctx)
	}
	return nil
}

func validateRotationKeys(oldKey, newKey []byte) error {
	if len(oldKey) != 32 || len(newKey) != 32 {
		return errors.New("轮换需要有效的 32 字节新旧主密钥")
	}
	if hmac.Equal(oldKey, newKey) {
		return errors.New("新旧主密钥不能相同")
	}
	return nil
}

// ErrRotationCleanupPending means the key change committed. Only cleanup
// remains, and the next normal startup with the new key retries it.
var ErrRotationCleanupPending = errors.New("密钥轮换已提交，请使用新密钥重启以重试数据库清理")

// RotateDatabaseMasterKey rotates an existing database without running gateway startup.
func RotateDatabaseMasterKey(ctx context.Context, path string, oldKey, newKey []byte) error {
	if err := validateRotationKeys(oldKey, newKey); err != nil {
		return err
	}
	st, err := openStore(path, openForRotation)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.rotateMasterKey(ctx, oldKey, newKey)
}

// RotateMasterKey is an offline operation: all settings, credentials and historical
// signing keys commit together; a failed decryption leaves every row unchanged.
func (s *Store) RotateMasterKey(ctx context.Context, oldKey, newKey []byte) error {
	if err := validateRotationKeys(oldKey, newKey); err != nil {
		return err
	}
	return s.rotateMasterKey(ctx, oldKey, newKey)
}

func (s *Store) rotateMasterKey(ctx context.Context, oldKey, newKey []byte) error {
	if _, err := s.rewriteSecretsTx(ctx, oldKey, newKey, true); err != nil {
		return err
	}
	if err := s.SetMasterKey(newKey); err != nil {
		return err
	}
	if err := s.scrubCredentials(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrRotationCleanupPending, err)
	}
	return nil
}

func (s *Store) loadSettingRow(ctx context.Context) (model.Setting, bool, error) {
	var row model.Setting
	err := s.db.WithContext(ctx).Where("id = 1").First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return row, false, nil
	}
	return row, err == nil, err
}

// LoadSettingPayload 读取后台配置覆盖项（不存在时返回空串）。
func (s *Store) LoadSettingPayload(ctx context.Context) (string, error) {
	row, ok, err := s.loadSettingRow(ctx)
	if err != nil || !ok {
		return "", err
	}
	return decryptSettingPayload(s.masterKeyCopy(), row.Payload)
}

// SaveSettingPayload 保存后台配置覆盖项。
func (s *Store) SaveSettingPayload(ctx context.Context, payload, operator string) error {
	stored := payload
	if key := s.masterKeyCopy(); len(key) == 32 {
		var err error
		if stored, _, err = transformSettingSecrets(payload, func(v, f string) (string, error) { return EncryptSecret(key, v, f) }); err != nil {
			return err
		}
	}
	row := model.Setting{ID: 1, Payload: stored, UpdatedBy: operator, UpdatedAt: time.Now()}
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"payload", "updated_by", "updated_at"}),
	}).Create(&row).Error
}

// SettingUpdatedAt 返回后台配置最近保存时间。
func (s *Store) SettingUpdatedAt(ctx context.Context) (time.Time, error) {
	row, ok, err := s.loadSettingRow(ctx)
	if err != nil || !ok {
		return time.Time{}, err
	}
	return row.UpdatedAt, nil
}

// LoadCredential 读取系统生成的凭据。
func (s *Store) LoadCredential(ctx context.Context, name string) (*model.Credential, error) {
	var row model.Credential
	err := s.db.WithContext(ctx).Where("name = ?", name).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if IsEncryptedSecret(row.Value) {
		plain, err := DecryptSecret(s.masterKeyCopy(), row.Value, row.Name)
		if err != nil {
			return nil, err
		}
		row.Value = plain
	}
	return &row, nil
}

// SaveCredential 保存或轮换系统凭据。
func (s *Store) SaveCredential(ctx context.Context, row model.Credential) error {
	if strings.TrimSpace(row.Name) == "" {
		return errors.New("凭据名称不能为空")
	}
	if key := s.masterKeyCopy(); len(key) == 32 && !plainCredential(row.Name) && row.Value != "" {
		enc, err := EncryptSecret(key, row.Value, row.Name)
		if err != nil {
			return err
		}
		row.Value = enc
	}
	row.UpdatedAt = time.Now()
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_by", "updated_at"}),
	}).Create(&row).Error
}

func (s *Store) AdminSessionEpoch(ctx context.Context, bump bool) (uint64, error) {
	var epoch uint64
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		row := model.Credential{Name: "admin_session_epoch", Value: "1"}
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
			return err
		}
		if err := db.Where("name = ?", row.Name).First(&row).Error; err != nil {
			return err
		}
		var err error
		if epoch, err = strconv.ParseUint(row.Value, 10, 64); err != nil || epoch == 0 || epoch == ^uint64(0) {
			return errors.New("invalid admin session epoch")
		}
		if bump {
			epoch++
			return db.Model(&row).Update("value", strconv.FormatUint(epoch, 10)).Error
		}
		return nil
	})
	return epoch, err
}

func (s *Store) AdminSessionKey(ctx context.Context) (string, error) {
	const name = "admin_session_secret"
	var signingKey string
	masterKey := s.masterKeyCopy()
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		tx := &Store{db: db, masterKey: masterKey}
		row, err := tx.LoadCredential(ctx, name)
		if err != nil {
			return err
		}
		if row == nil {
			var secret [32]byte
			if _, err := rand.Read(secret[:]); err != nil {
				return err
			}
			row = &model.Credential{Name: name, Value: hex.EncodeToString(secret[:]), UpdatedBy: "startup"}
			if err := tx.SaveCredential(ctx, *row); err != nil {
				return err
			}
		}
		secret, err := hex.DecodeString(row.Value)
		if err != nil || len(secret) != 32 {
			return errors.New("后台会话签名密钥无效")
		}
		recovery, err := tx.Recovery(ctx)
		if err != nil {
			return err
		}
		if recovery.Generation == "" {
			return errors.New("网关恢复代际为空")
		}
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(recovery.Generation))
		signingKey = hex.EncodeToString(mac.Sum(nil))
		return nil
	})
	return signingKey, err
}

func ensureSigningKey(db *gorm.DB, masterKey []byte, plainToken string) (model.SigningKey, error) {
	var rows []model.SigningKey
	if err := db.Order("id").Find(&rows).Error; err != nil {
		return model.SigningKey{}, err
	}
	for _, row := range rows {
		candidate := row.Token
		if IsEncryptedSecret(candidate) {
			var err error
			if candidate, err = DecryptSecret(masterKey, candidate, "signing_keys.token"); err != nil {
				return model.SigningKey{}, err
			}
		}
		if hmac.Equal([]byte(candidate), []byte(plainToken)) {
			return row, nil
		}
	}
	key := model.SigningKey{Token: plainToken}
	if len(masterKey) == 32 {
		encrypted, err := EncryptSecret(masterKey, plainToken, "signing_keys.token")
		if err != nil {
			return model.SigningKey{}, err
		}
		key.Token = encrypted
	}
	return key, db.Create(&key).Error
}

func (s *Store) InstallSigningKey(ctx context.Context, token, operator string, rotate bool) (uint, error) {
	operator = strings.TrimSpace(operator)
	if strings.TrimSpace(token) == "" || operator == "" {
		return 0, errors.New("签名 Token 和操作人不能为空")
	}
	masterKey := s.masterKeyCopy()
	var key model.SigningKey
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		txStore := &Store{db: db, masterKey: masterKey}
		current, err := txStore.LoadCredential(ctx, "bepusdt_api_token")
		if err != nil {
			return err
		}
		currentValue := ""
		if current != nil {
			currentValue = current.Value
		}
		var legacyKeyID uint
		if currentValue != "" && currentValue != token {
			old, err := ensureSigningKey(db, masterKey, currentValue)
			if err != nil {
				return err
			}
			legacyKeyID = old.ID
		}
		if key, err = ensureSigningKey(db, masterKey, token); err != nil {
			return err
		}
		if legacyKeyID == 0 {
			legacyKeyID = key.ID
		}
		if key.RetiredAt != nil {
			if err := db.Model(&key).Update("retired_at", nil).Error; err != nil {
				return err
			}
		}
		if err := db.Model(&model.SigningKey{}).Where("id <> ? AND retired_at IS NULL", key.ID).Update("retired_at", time.Now()).Error; err != nil {
			return err
		}
		if err := db.Model(&model.Order{}).Where("signing_key_id = 0").Update("signing_key_id", legacyKeyID).Error; err != nil {
			return err
		}
		orderKey := db.Model(&model.Order{}).Select("signing_key_id").Where("id = callbacks.order_id")
		if err := db.Model(&model.Callback{}).Where("signing_key_id <> (?)", orderKey).Update("signing_key_id", orderKey).Error; err != nil {
			return err
		}
		if !rotate && currentValue == token {
			return nil
		}
		return txStore.SaveCredential(ctx, model.Credential{Name: "bepusdt_api_token", Value: token, UpdatedBy: operator})
	})
	return key.ID, err
}

func (s *Store) CallbackKey(ctx context.Context, task model.Callback) (string, error) {
	if task.SigningKeyID == 0 {
		return "", errors.New("回调缺少签名密钥版本")
	}
	var key model.SigningKey
	if err := s.db.WithContext(ctx).First(&key, task.SigningKeyID).Error; err != nil {
		return "", err
	}
	return s.signingToken(key.Token)
}

func (s *Store) signingToken(token string) (string, error) {
	if IsEncryptedSecret(token) {
		return DecryptSecret(s.masterKeyCopy(), token, "signing_keys.token")
	}
	return token, nil
}

// CallbackSigningData reads the confirmed receipt and the leased key version in one snapshot.
func (s *Store) CallbackSigningData(ctx context.Context, task model.Callback) (eventID, token string, err error) {
	if !s.useFastRead() || task.SigningKeyID == 0 {
		var tx model.Transaction
		if err := s.db.WithContext(ctx).Select("event_id").Take(&tx, "order_id = ? AND state = ?", task.OrderID, model.Confirmed).Error; err != nil {
			return "", "", err
		}
		key, err := s.CallbackKey(ctx, task)
		return tx.EventID, key, err
	}
	const query = `SELECT t.event_id,k.token FROM transactions t JOIN signing_keys k ON k.id=?
		WHERE t.order_id=? AND t.state='confirmed'`
	if err := s.roDB.QueryRowContext(ctx, query, task.SigningKeyID, task.OrderID).Scan(&eventID, &token); err != nil {
		return "", "", mapNoRows(err)
	}
	token, err = s.signingToken(token)
	return eventID, token, err
}
