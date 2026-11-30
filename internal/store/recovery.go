package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"litepay/internal/model"
)

func initializeRecovery(db *gorm.DB) error {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return err
	}
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.GatewayRecovery{ID: 1, Generation: hex.EncodeToString(bytes[:]), Reason: "首次启用恢复核对", CreatedAt: time.Now()}).Error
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
	return paymentOperationsReady(s.db.WithContext(ctx))
}

func paymentOperationsReady(db *gorm.DB) (bool, error) {
	var state struct {
		Acknowledged                                            bool
		Generation                                              string
		HealthGeneration                                        string
		Healthy                                                 bool
		Pending, Failures, Missing, Conflicts, DiscoveryPending int64
		ReceivedAt, LastSuccessAt                               time.Time
	}
	r := db.Raw(`SELECT r.acknowledged,r.generation,h.generation health_generation,h.healthy,h.pending,h.failures,h.missing,h.conflicts,h.discovery_pending,h.received_at,h.last_success_at FROM gateway_recoveries r LEFT JOIN integration_healths h ON h.name='dujiao_cancel_sync' WHERE r.id=1`).Scan(&state)
	now := time.Now()
	receivedAge, successAge := now.Sub(state.ReceivedAt), now.Sub(state.LastSuccessAt)
	ready := r.RowsAffected == 1 && state.Acknowledged && state.Generation != "" && state.Generation == state.HealthGeneration &&
		state.Healthy && state.Pending == 0 && state.Failures == 0 && state.Missing == 0 && state.Conflicts == 0 && state.DiscoveryPending == 0 &&
		receivedAge >= 0 && receivedAge <= 45*time.Second && successAge >= 0 && successAge <= time.Minute
	return ready, r.Error
}

var ErrCancelSyncPaused = errors.New("商城取消同步异常或核对未完成，暂停接单")

// Read bridge health in the transaction that issues an order or payment instruction.
func checkPaymentAdmission(db *gorm.DB, requireSync bool) error {
	if !requireSync {
		return nil
	}
	ready, err := paymentOperationsReady(db)
	if err == nil && !ready {
		return ErrCancelSyncPaused
	}
	return err
}

func (s *Store) AcknowledgeRecovery(ctx context.Context, generation string, complete bool, h model.IntegrationHealth) error {
	if h.Name != "dujiao_cancel_sync" || h.Pending < 0 || h.Failures < 0 || h.Missing < 0 || h.Conflicts < 0 || h.ReportedAt < 0 || h.DiscoveryPending < 0 || h.DiscoveryPending > 1 || h.DiscoveryLagSeconds < 0 {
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

func (s *Store) BeginRecovery(ctx context.Context, reason string) error {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Model(&model.GatewayRecovery{}).Where("id=1").Updates(map[string]any{"generation": hex.EncodeToString(bytes[:]), "acknowledged": false, "reason": reason, "created_at": time.Now()}).Error
}
