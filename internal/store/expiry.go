package store

import (
	"context"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
)

const ExpiryBatchSize = 100
const ExpiryRecheckInterval = 30 * time.Second

// SQLite's built-in date functions preserve ordinary tools' access to indexes.
// A legacy timestamp that SQLite cannot parse sorts first for an exact check.
const (
	expiryKey       = "coalesce(julianday(expires_at),-1)"
	readyCheckKey   = "coalesce(julianday(next_expiry_check_at),-1)"
	confirmationKey = "coalesce(julianday(deadline),-1)"
	coverageKey     = "coalesce(julianday(observed_at),-1)"
)

func initializeExpiryAndSelection(db *gorm.DB) error {
	if err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_pending_expiry_day ON orders(status,` + expiryKey + `) WHERE status='PENDING';
CREATE INDEX IF NOT EXISTS idx_ready_check_day ON orders(status,` + readyCheckKey + `) WHERE status='READY';
CREATE INDEX IF NOT EXISTS idx_confirmation_deadline_day ON confirmation_tasks(state,` + confirmationKey + `) WHERE state='pending';
DROP INDEX IF EXISTS idx_confirmation_pending_instant;
CREATE INDEX IF NOT EXISTS idx_confirmation_pending_time ON confirmation_tasks(provider,occurred_at) WHERE state='pending';
DROP INDEX IF EXISTS idx_hist_dispatch_day;
CREATE INDEX IF NOT EXISTS idx_hist_dispatch_stamp ON historical_scans(provider,priority,` + historicalDispatchDay + `,updated_at) WHERE state='pending';
CREATE INDEX IF NOT EXISTS idx_hist_manual_attempt ON historical_scans(attempt_id) WHERE automatic=0 AND state='pending';
CREATE INDEX IF NOT EXISTS idx_detached_slot_day ON slots(order_id,` + expiryKey + `) WHERE order_id IS NULL;
CREATE INDEX IF NOT EXISTS idx_coverage_observed_day ON history_coverages(` + coverageKey + `);` + historicalCoverageIndexesSQL).Error; err != nil {
		return err
	}
	if err := db.Exec(`UPDATE orders SET next_expiry_check_at=(SELECT settle_until FROM payment_attempts a WHERE a.order_id=orders.id ORDER BY litepay_instant(settle_until) DESC LIMIT 1)
 WHERE status='READY' AND (next_expiry_check_at IS NULL OR next_expiry_check_at < '0002-01-01') AND EXISTS(SELECT 1 FROM payment_attempts a WHERE a.order_id=orders.id)`).Error; err != nil {
		return err
	}
	return db.Exec(`UPDATE orders SET selection_changes=(SELECT COUNT(*) FROM payment_attempts a WHERE a.order_id=orders.id), last_selection_at=(SELECT created_at FROM payment_attempts a WHERE a.order_id=orders.id ORDER BY litepay_instant(created_at) DESC LIMIT 1)
 WHERE selection_changes=0 AND EXISTS(SELECT 1 FROM payment_attempts a WHERE a.order_id=orders.id)`).Error
}

// Probe only the five indexed ranges before taking the writer. Legacy dates
// and millisecond ties still go through the exact checks in the transaction.
const expiryDueSQL = `SELECT EXISTS(
	SELECT 1 FROM orders INDEXED BY idx_pending_expiry_day WHERE status='PENDING' AND ` + expiryKey + `<=julianday(?)
	UNION ALL SELECT 1 FROM orders INDEXED BY idx_ready_check_day WHERE status='READY' AND ` + readyCheckKey + `<=julianday(?)
	UNION ALL SELECT 1 FROM confirmation_tasks INDEXED BY idx_confirmation_deadline_day WHERE state='pending' AND ` + confirmationKey + `<=julianday(?)
	UNION ALL SELECT 1 FROM history_coverages INDEXED BY idx_coverage_observed_day WHERE ` + coverageKey + `<=julianday(?)
	UNION ALL SELECT 1 FROM slots INDEXED BY idx_detached_slot_day WHERE order_id IS NULL AND ` + expiryKey + `<=julianday(?))`

// Expire only visits due orders in bounded batches. All attempt/cursor/finality predicates
// are evaluated in SQL; future orders require no per-order reads and blocked ones back off.
func (s *Store) Expire(ctx context.Context, grace int) error {
	now := time.Now()
	pendingCutoff := now.Add(-time.Duration(max(grace, 0)) * time.Second)
	coverageCutoff := now.Add(-96 * time.Hour)
	var due bool
	if err := s.queryRow(ctx, expiryDueSQL, pendingCutoff, now, now, coverageCutoff, now).Scan(&due); err != nil || !due {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		// Stale planner statistics can otherwise prefer a status-only seek and
		// sort the entire queue after a restore.
		duePending := db.Table("orders INDEXED BY idx_pending_expiry_day").Select("id").Where("status = 'PENDING' AND "+expiryKey+"<=julianday(?) AND litepay_instant(expires_at)<litepay_instant(?)", pendingCutoff, pendingCutoff).Order(expiryKey + ",id").Limit(ExpiryBatchSize)
		if err := db.Model(&model.Order{}).Where("id IN (?)", duePending).Update("status", model.Expired).Error; err != nil {
			return err
		}
		if err := db.Exec(`UPDATE confirmation_tasks SET state='manual_review',updated_at=? WHERE rowid IN
   (SELECT rowid FROM confirmation_tasks INDEXED BY idx_confirmation_deadline_day WHERE state='pending' AND `+confirmationKey+`<=julianday(?) AND litepay_instant(deadline)<=litepay_instant(?) ORDER BY `+confirmationKey+`,rowid LIMIT 500)`, now, now, now).Error; err != nil {
			return err
		}
		var ids []uint
		if err := db.Table("orders INDEXED BY idx_ready_check_day").Where("status = 'READY' AND "+readyCheckKey+"<=julianday(?) AND litepay_instant(next_expiry_check_at)<=litepay_instant(?)", now, now).Order(readyCheckKey+",id").Limit(ExpiryBatchSize).Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) > 0 {
			eligible := `EXISTS(SELECT 1 FROM payment_attempts a WHERE a.order_id=orders.id)
    AND NOT EXISTS(SELECT 1 FROM payment_attempts a WHERE a.order_id=orders.id AND (
     litepay_instant(a.settle_until)>litepay_instant(?) OR NOT EXISTS(SELECT 1 FROM scan_cursors c WHERE c.provider=a.provider AND litepay_instant(c.scanned_until)>=litepay_instant(a.settle_until))
     OR NOT ` + finalSettlementProofSQL + `))
    AND NOT EXISTS(SELECT 1 FROM confirmation_tasks q WHERE q.order_id=orders.id AND q.state='pending' AND litepay_instant(q.deadline)>litepay_instant(?))`
			if err := db.Model(&model.Order{}).Where("id IN ? AND status = ?", ids, model.Ready).Where(eligible, now, now).Update("status", model.Expired).Error; err != nil {
				return err
			}
			closed := db.Model(&model.Order{}).Select("id").Where("id IN ? AND status = ?", ids, model.Expired)
			if err := db.Model(&model.Slot{}).Where("order_id IN (?)", closed).Update("order_id", nil).Error; err != nil {
				return err
			}
			if err := db.Model(&model.Order{}).Where("id IN ? AND status = ?", ids, model.Ready).Update("next_expiry_check_at", now.Add(ExpiryRecheckInterval)).Error; err != nil {
				return err
			}
		}
		if err := db.Exec(`DELETE FROM history_coverages WHERE id IN(SELECT id FROM history_coverages INDEXED BY idx_coverage_observed_day WHERE `+coverageKey+`<=julianday(?) AND litepay_instant(observed_at)<litepay_instant(?) ORDER BY `+coverageKey+`,id LIMIT 1000)`, coverageCutoff, coverageCutoff).Error; err != nil {
			return err
		}
		return db.Exec(`DELETE FROM slots WHERE rowid IN(SELECT rowid FROM slots INDEXED BY idx_detached_slot_day WHERE order_id IS NULL AND `+expiryKey+`<=julianday(?) AND litepay_instant(expires_at)<litepay_instant(?) ORDER BY `+expiryKey+`,rowid LIMIT 1000)`, now, now).Error
	})
}
