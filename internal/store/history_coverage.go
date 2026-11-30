package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
)

// The built-in date indexes prune whole ranges; the final comparison retains
// nanoseconds and also handles old Go timestamps that julianday cannot parse.
const historicalCoverageIndexesSQL = `CREATE INDEX IF NOT EXISTS idx_history_coverage_end ON history_coverages(provider,receiver,coalesce(julianday("to"),1e9),coalesce(julianday("from"),-1));
CREATE INDEX IF NOT EXISTS idx_completed_scan_end ON historical_scans(provider,receiver,coalesce(julianday("to"),1e9),coalesce(julianday("from"),-1)) WHERE automatic=1 AND state='completed'`

// The job's original instruction identifies the account whose history was scanned.
const historicalAccountProofSQL = `EXISTS(SELECT 1 FROM payment_attempts anchor WHERE anchor.id=h.attempt_id
 AND anchor.order_id=h.order_id AND anchor.provider=h.provider AND anchor.receiver=h.receiver)`

const coverageAccountProofSQL = `EXISTS(SELECT 1 FROM historical_scans h WHERE h.id=history_coverages.scan_id AND h.automatic=1
 AND h.provider=history_coverages.provider AND h.receiver=history_coverages.receiver AND ` + historicalAccountProofSQL + `)`

const completedHistoryProofSQL = `SELECT 1 FROM historical_scans h WHERE h.automatic=1 AND h.state='completed' AND ` + historicalAccountProofSQL + `
 AND h.provider=a.provider AND h.receiver=a.receiver
 AND coalesce(julianday(h."from"),-1)<=coalesce(julianday(a.selected_at),1e9)
 AND litepay_instant(h."from")<=litepay_instant(a.selected_at)`

const proofObservationSQL = `litepay_instant(CASE WHEN h.coverage_after>'0002-01-01' THEN h.coverage_after ELSE h.created_at END)`

const finalSettlementProofSQL = `EXISTS(` + completedHistoryProofSQL + `
 AND coalesce(julianday(h."to"),1e9)>=coalesce(julianday(a.expires_at),-1)
 AND litepay_instant(h."to")>=litepay_instant(a.expires_at)
 AND ` + proofObservationSQL + `>=litepay_instant(a.settle_until))`

func requiredObservation(job model.HistoricalScan) time.Time {
	if !job.RequiredAfter.IsZero() {
		return job.RequiredAfter
	}
	if !job.CoverageAfter.IsZero() {
		return job.CoverageAfter
	}
	return job.CreatedAt
}

// Skip only verified ranges observed after this job's required settlement/freshness bound.
// The proof keeps its original timestamp; a reused range never becomes newer evidence.
func (s *Store) ReuseHistoricalCoverage(ctx context.Context, job model.HistoricalScan) (model.HistoricalScan, error) {
	if !job.Automatic || job.LT != "" {
		return job, nil
	}
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var current model.HistoricalScan
		if err := db.First(&current, job.ID).Error; err != nil {
			return err
		}
		if !current.Automatic || current.Provider != job.Provider || current.Receiver != job.Receiver || current.State != "pending" ||
			!current.Cursor.Equal(job.Cursor) || current.LT != job.LT || current.Hash != job.Hash || current.Pages != job.Pages {
			return errors.New("历史补扫检查点已变化")
		}
		job = current
		original := job.Cursor
		originalState := job.State
		required := requiredObservation(job)
		if job.CoverageAfter.IsZero() && !job.CreatedAt.IsZero() {
			job.CoverageAfter = job.CreatedAt
		}
		for range 128 {
			var proof model.HistoryCoverage
			err := db.Where(`provider=? AND receiver=? AND coalesce(julianday("to"),1e9)>=julianday(?)
 AND coalesce(julianday("from"),-1)<=julianday(?) AND litepay_instant("from")<=litepay_instant(?)
 AND litepay_instant("to")>litepay_instant(?) AND litepay_instant(observed_at)>=litepay_instant(?) AND `+coverageAccountProofSQL,
				job.Provider, job.Receiver, job.Cursor, job.Cursor, job.Cursor, job.Cursor, required).
				Order(`litepay_instant("to") DESC`).First(&proof).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				break
			}
			if err != nil {
				return err
			}
			if job.CoverageAfter.IsZero() || proof.ObservedAt.Before(job.CoverageAfter) {
				job.CoverageAfter = proof.ObservedAt
			}
			job.Cursor = proof.To
			if job.Cursor.After(job.To) {
				job.Cursor = job.To
			}
			if !job.Cursor.Before(job.To) {
				job.State = "completed"
				break
			}
		}
		if !original.Equal(job.Cursor) || job.State != originalState {
			job.ChunkTo = time.Time{}
			return updateHistoricalCheckpoint(db, current, map[string]any{"coverage_after": job.CoverageAfter, "cursor": job.Cursor, "chunk_to": job.ChunkTo, "state": job.State, "updated_at": time.Now()})
		}
		return nil
	})
	return job, err
}

func (s *Store) UncoveredChunkEnd(ctx context.Context, job model.HistoricalScan, end time.Time) (time.Time, error) {
	if !job.Automatic || job.LT != "" {
		return end, nil
	}
	var proof model.HistoryCoverage
	// Preserve the (provider, receiver, from) index. Every valid numeric offset
	// falls inside this wider calendar range, including old Go timestamp strings.
	lo := job.Cursor.UTC().Add(-24 * time.Hour).Format(time.DateOnly)
	hi := end.UTC().Add(48 * time.Hour).Format(time.DateOnly)
	err := s.db.WithContext(ctx).Where(`provider=? AND receiver=? AND "from">=? AND "from"<?
 AND litepay_instant("from")>litepay_instant(?) AND litepay_instant("from")<litepay_instant(?)
 AND litepay_instant("to")>litepay_instant("from") AND litepay_instant(observed_at)>=litepay_instant(?) AND `+coverageAccountProofSQL,
		job.Provider, job.Receiver, lo, hi, job.Cursor, end, requiredObservation(job)).Order(`litepay_instant("from")`).First(&proof).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return end, nil
	}
	if err != nil {
		return end, err
	}
	return proof.From, nil
}
