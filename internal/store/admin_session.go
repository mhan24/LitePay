package store

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"litepay/internal/model"
)

// AdminSessionEpoch initializes or advances the durable revocation counter atomically.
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
		epoch, err = strconv.ParseUint(row.Value, 10, 64)
		if err != nil || epoch == 0 || epoch == ^uint64(0) {
			return fmt.Errorf("invalid admin session epoch: %q", row.Value)
		}
		if bump {
			epoch++
			return db.Model(&row).Update("value", strconv.FormatUint(epoch, 10)).Error
		}
		return nil
	})
	return epoch, err
}

// AdminSessionKey binds the independent signing secret to this database recovery generation.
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
