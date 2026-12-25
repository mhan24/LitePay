package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"litepay/internal/model"
	"litepay/internal/sqlitetime"
)

func newRecoveryGeneration() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func initializeRecovery(db *gorm.DB) error {
	gen, err := newRecoveryGeneration()
	if err != nil {
		return err
	}
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.GatewayRecovery{ID: 1, Generation: gen, Reason: "首次启用恢复核对", CreatedAt: time.Now()}).Error
}
func (s *Store) Recovery(ctx context.Context) (model.GatewayRecovery, error) {
	var r model.GatewayRecovery
	err := s.db.WithContext(ctx).First(&r, 1).Error
	return r, err
}
func (s *Store) RecoveryReady(ctx context.Context) (bool, error) {
	r, err := s.Recovery(ctx)
	return r.Acknowledged, err
}

// PaymentOperationsReady gates new payment instructions and merchant delivery. Evidence
// collection uses RecoveryReady instead: losing a live bridge must not hide real deposits.
func (s *Store) PaymentOperationsReady(ctx context.Context) (bool, error) {
	return paymentOperationsReadyPool(ctx, s.db.Statement.ConnPool, time.Now())
}

func paymentOperationsReadyPool(ctx context.Context, pool gorm.ConnPool, now time.Time) (bool, error) {
	var receivedAt, lastSuccessAt sqlitetime.NullTime
	// Test counters in SQLite. Scanning NULL into an integer would turn unknown work into zero.
	err := pool.QueryRowContext(ctx, `SELECT h.received_at,h.last_success_at FROM gateway_recoveries r
		JOIN integration_healths h ON h.name='dujiao_cancel_sync' AND h.generation=r.generation
		WHERE r.id=1 AND r.acknowledged=1 AND r.generation<>'' AND h.healthy=1
		AND h.pending=0 AND h.failures=0 AND h.missing=0 AND h.conflicts=0 AND h.discovery_pending=0 LIMIT 1`).Scan(&receivedAt, &lastSuccessAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	receivedAge, successAge := now.Sub(receivedAt.Time), now.Sub(lastSuccessAt.Time)
	return receivedAge >= 0 && receivedAge <= 45*time.Second && successAge >= 0 && successAge <= time.Minute, nil
}

var ErrCancelSyncPaused = errors.New("商城取消同步异常或核对未完成，暂停接单")

// Read bridge health in the transaction that issues an order or payment instruction.
func checkPaymentAdmission(db *gorm.DB, requireSync bool) error {
	if !requireSync {
		return nil
	}
	ready, err := paymentOperationsReadyPool(txCtx(db), db.Statement.ConnPool, time.Now())
	if err == nil && !ready {
		return ErrCancelSyncPaused
	}
	return err
}

func (s *Store) AcknowledgeRecovery(ctx context.Context, generation string, complete bool, h model.IntegrationHealth) error {
	if h.Name != "dujiao_cancel_sync" || h.Pending < 0 || h.Failures < 0 || h.Missing < 0 || h.Conflicts < 0 || h.ReportedAt < 0 || h.DiscoveryPending < 0 || h.DiscoveryPending > 1 || h.DiscoveryLagSeconds < 0 {
		return gorm.ErrInvalidData
	}
	if generation == "" && h.Generation == "" && !h.Healthy {
		return s.recordNegativeRecovery(ctx, h)
	}
	if generation == "" || h.Generation != generation {
		return gorm.ErrInvalidData
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var r model.GatewayRecovery
		if err := db.First(&r, 1).Error; err != nil {
			return err
		}
		if generation != r.Generation || h.Generation != generation {
			return gorm.ErrInvalidData
		}
		var old model.IntegrationHealth
		err := db.First(&old, "name=?", h.Name).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		h.Healthy = h.Healthy && complete && h.Failures == 0 && h.Pending == 0 && h.Missing == 0 && h.Conflicts == 0 && h.DiscoveryPending == 0
		if err == nil && h.Generation == old.Generation {
			// Within one second, retain a failure over success and a higher paid-conflict count over either.
			worsened := (old.Healthy && !h.Healthy) || h.Conflicts > old.Conflicts
			if h.ReportedAt < old.ReportedAt || (h.ReportedAt == old.ReportedAt && !worsened) {
				return nil
			}
		}
		h.ReceivedAt = time.Now()
		h.LastSuccessAt = old.LastSuccessAt
		if h.Healthy {
			h.LastSuccessAt = time.Unix(min(h.ReportedAt, h.ReceivedAt.Unix()), 0)
		}
		if err := db.Save(&h).Error; err != nil {
			return err
		}
		if h.Healthy && !r.Acknowledged {
			return db.Model(&r).Update("acknowledged", true).Error
		}
		return nil
	})
}

func (s *Store) recordNegativeRecovery(ctx context.Context, h model.IntegrationHealth) error {
	if h.Name != "dujiao_cancel_sync" {
		return gorm.ErrInvalidData
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var r model.GatewayRecovery
		if err := db.First(&r, 1).Error; err != nil {
			return err
		}
		var old model.IntegrationHealth
		err := db.First(&old, "name=?", h.Name).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil {
			worsened := (old.Healthy && !h.Healthy) || h.Conflicts > old.Conflicts
			if h.ReportedAt < old.ReportedAt || (h.ReportedAt == old.ReportedAt && !worsened) {
				return nil
			}
		}
		if h.Source == "" {
			h.Source = old.Source
		}
		h.Generation = r.Generation
		h.Healthy = false
		h.ReceivedAt = time.Now()
		h.LastSuccessAt = old.LastSuccessAt
		if err := db.Save(&h).Error; err != nil {
			return err
		}
		// Unknown local state must revoke a prior acknowledgement immediately.
		return db.Model(&r).Update("acknowledged", false).Error
	})
}

func (s *Store) BeginRecovery(ctx context.Context, reason string) error {
	gen, err := newRecoveryGeneration()
	if err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		result := db.Model(&model.GatewayRecovery{}).Where("id=1").Updates(map[string]any{
			"generation": gen, "acknowledged": false, "reason": reason, "created_at": time.Now(),
		})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errors.New("缺少网关恢复记录，无法更新恢复代际")
		}
		if err := reopenDisputedConfirmations(db, time.Now()); err != nil {
			return err
		}
		return reopenStaleRefundCallbacks(db)
	})
}

// Offline restores preserve the business rows. On first open, apply the same
// notification hold as a live generation change without touching delivered orders.
func reopenStaleRefundCallbacks(db *gorm.DB) error {
	if err := holdExpiredCallbacks(db, time.Now()).Error; err != nil {
		return err
	}
	return db.Model(&model.Callback{}).Where(`state='canceled_refunded' AND delivered_at IS NULL AND (EXISTS (
		SELECT 1 FROM cancellation_reviews r JOIN gateway_recoveries g ON g.id=1
		WHERE r.order_id=callbacks.order_id AND r.review_generation IS NOT g.generation
	) OR EXISTS (SELECT 1 FROM orders o CROSS JOIN gateway_recoveries g
		WHERE o.id=callbacks.order_id AND g.id=1 AND (`+uncoveredCountSQL+`)>0))`).Update("state", "merchant_review").Error
}
