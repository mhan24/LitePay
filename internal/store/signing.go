package store

import (
	"context"
	"crypto/hmac"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
)

func ensureSigningKey(db *gorm.DB, masterKey []byte, plainToken string) (model.SigningKey, error) {
	var rows []model.SigningKey
	if err := db.Order("id").Find(&rows).Error; err != nil {
		return model.SigningKey{}, err
	}
	for _, row := range rows {
		candidate := row.Token
		if IsEncryptedSecret(candidate) {
			var err error
			candidate, err = DecryptSecret(masterKey, candidate, "signing_keys.token")
			if err != nil {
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
	err := db.Create(&key).Error
	return key, err
}

// InstallSigningKey pins existing rows once; future callbacks never read a mutable global key.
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
		key, err = ensureSigningKey(db, masterKey, token)
		if err != nil {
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
		// A callback always inherits the order's key, including orders pinned before a rotation.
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
	if IsEncryptedSecret(key.Token) {
		return DecryptSecret(s.masterKeyCopy(), key.Token, "signing_keys.token")
	}
	return key.Token, nil
}
