package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"gorm.io/gorm"
	"litepay/internal/model"
	"litepay/internal/sqlitetime"
)

func (s *Store) RequestHistoricalScan(ctx context.Context, no, operator, reason string) error {
	var err error
	if operator, reason, err = validateAuditText(operator, reason, 300, "请填写补扫原因（1 至 300 字）"); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var orderID uint
		var hasAttempts bool
		tx := db.Statement.ConnPool
		if err := tx.QueryRowContext(ctx, `SELECT id, EXISTS(SELECT 1 FROM payment_attempts WHERE order_id=o.id)
			FROM orders o WHERE trade_no=?`, no).Scan(&orderID, &hasAttempts); err != nil {
			return mapNoRows(err)
		}
		if !hasAttempts {
			return errors.New("这笔订单没有付款方式记录，无法补扫流水")
		}
		now := time.Now()
		_, err := tx.ExecContext(ctx, `INSERT INTO historical_scans
			(priority,automatic,order_id,attempt_id,provider,receiver,"from","to",cursor,state,operator,reason,created_at,updated_at)
			SELECT 1,0,order_id,id,provider,receiver,selected_at,
			    MAX(litepay_instant(selected_at),MIN(litepay_instant(expires_at),litepay_instant(?))),
			    selected_at,'pending',?,?,?,?
			FROM payment_attempts a WHERE order_id=? AND NOT EXISTS(
				SELECT 1 FROM historical_scans h WHERE h.attempt_id=a.id AND h.automatic=0 AND h.state='pending')`,
			now, operator, reason, now, now, orderID)
		return err
	})
}

// Identical timestamps are already in ID order. Only a mixed millisecond
// or a legacy stamp needs an exact sort, including the first ordinary bucket.
const historicalDispatchDay = "coalesce(julianday(updated_at),-1)"
const historicalRetryBackoff = time.Minute
const (
	historicalFloorRetry   = "历史窗口已缩小到 1 毫秒，将再复核一次"
	historicalFloorBackoff = "历史窗口已缩小到 1 毫秒，仍连续返回不完整分页，网关将退避重试"
)

const nextHistoricalID = `WITH jobs AS NOT MATERIALIZED (
 SELECT id,updated_at,` + historicalDispatchDay + ` AS day FROM historical_scans INDEXED BY idx_hist_dispatch_stamp
 WHERE provider=? AND priority=? AND state='pending'
 AND (coalesce(last_error,'')<>'` + historicalFloorBackoff + `' OR litepay_instant(updated_at)<=litepay_instant(?))
), head AS (
 SELECT * FROM jobs ORDER BY day,updated_at,id LIMIT 1
)
SELECT CASE WHEN day>=0 AND NOT EXISTS(SELECT 1 FROM jobs j WHERE j.day=head.day AND j.updated_at>head.updated_at)
 THEN id ELSE (SELECT id FROM jobs WHERE day<=coalesce((SELECT min(day) FROM jobs WHERE day>=0),-1)
 ORDER BY litepay_instant(updated_at),id LIMIT 1) END FROM head`

func (s *Store) NextHistoricalScan(ctx context.Context, provider string) (model.HistoricalScan, error) {
	var q model.HistoricalScan
	readyBefore := time.Now().Add(-historicalRetryBackoff)
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		// The eight dispatch slots survive restarts independently for each provider.
		// If the preferred queue is empty, serve the highest available priority.
		const dispatch = `WITH slot AS (SELECT coalesce((SELECT historical_turn FROM scan_cursors WHERE provider=?1),0) AS turn),
			pending AS NOT MATERIALIZED (SELECT priority FROM historical_scans INDEXED BY idx_hist_dispatch_stamp
				WHERE provider=?1 AND state='pending'
				AND (coalesce(last_error,'')<>'` + historicalFloorBackoff + `' OR litepay_instant(updated_at)<=litepay_instant(?2)))
			SELECT turn,coalesce((SELECT priority FROM pending WHERE priority=CASE turn WHEN 3 THEN 1 WHEN 7 THEN 0 ELSE 2 END LIMIT 1),
				(SELECT max(priority) FROM pending)) FROM slot`
		pool := db.Statement.ConnPool
		var turn int
		var priority sql.NullInt64
		if err := pool.QueryRowContext(ctx, dispatch, provider, readyBefore).Scan(&turn, &priority); err != nil {
			return err
		}
		if turn < 0 || turn >= 8 {
			return errors.New("历史补扫调度游标超出范围")
		}
		if !priority.Valid {
			return gorm.ErrRecordNotFound
		}
		if err := db.Where("id=("+nextHistoricalID+")", provider, priority.Int64, readyBefore).Take(&q).Error; err != nil {
			return err
		}
		_, err := pool.ExecContext(ctx, `INSERT INTO scan_cursors(provider,historical_turn) VALUES(?,?)
			ON CONFLICT(provider) DO UPDATE SET historical_turn=excluded.historical_turn`, provider, (turn+1)%8)
		return err
	})
	return q, err
}

// During restore the merchant can be waiting for evidence of a payment on a
// canceled order. Only explicit requests for such orders may bypass the hold.
func (s *Store) NextCancellationScan(ctx context.Context, provider string) (model.HistoricalScan, error) {
	var job model.HistoricalScan
	readyBefore := time.Now().Add(-historicalRetryBackoff)
	err := s.db.WithContext(ctx).Where(`provider=? AND state='pending' AND automatic=0
		AND (coalesce(last_error,'')<>? OR litepay_instant(updated_at)<=litepay_instant(?))
		AND EXISTS (SELECT 1 FROM orders o WHERE o.id=historical_scans.order_id AND o.status='CANCELED')`,
		provider, historicalFloorBackoff, readyBefore).
		Order("litepay_instant(updated_at),id").Take(&job).Error
	return job, err
}

func (s *Store) HistoricalScanFailure(ctx context.Context, q model.HistoricalScan, blocked bool) error {
	if q.ID == 0 {
		return errors.New("历史补扫任务无效")
	}
	state := "pending"
	message := "历史流水尚未查完，网关会继续重试"
	if blocked {
		state = "blocked"
		message = "这笔订单的收款账户与当前配置不同。请核对账户后重新申请补扫"
	}
	return updateHistoricalCheckpoint(s.db.WithContext(ctx), q, map[string]any{"state": state, "last_error": message, "updated_at": time.Now()})
}

func updateHistoricalCheckpoint(db *gorm.DB, current model.HistoricalScan, values map[string]any) error {
	result := db.Model(&model.HistoricalScan{}).Where(`id=? AND state='pending' AND litepay_instant(cursor)=litepay_instant(?)
 AND coalesce(lt,'')=? AND coalesce(hash,'')=? AND coalesce(pages,0)=?`, current.ID, current.Cursor, current.LT, current.Hash, current.Pages).Updates(values)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("历史补扫检查点已变化")
	}
	return nil
}

func historicalCheckpoint(db *gorm.DB, before model.HistoricalScan) (model.HistoricalScan, error) {
	var current model.HistoricalScan
	err := db.First(&current, before.ID).Error
	if err == nil && (current.State != "pending" || !current.Cursor.Equal(before.Cursor) ||
		current.LT != before.LT || current.Hash != before.Hash || current.Pages != before.Pages) {
		err = errors.New("历史补扫检查点已变化")
	}
	return current, err
}

func (s *Store) SaveHistoricalScan(ctx context.Context, before, after model.HistoricalScan, rows []model.Transaction) error {
	return s.saveHistoricalScan(ctx, before, after, rows, false)
}

func (s *Store) SaveCancellationScan(ctx context.Context, before, after model.HistoricalScan, rows []model.Transaction) error {
	return s.saveHistoricalScan(ctx, before, after, rows, true)
}

var errOutsideCancellationScan = errors.New("流水不属于指定的取消订单")

// Match the same supported candidates as matchAttemptAt. Keep genuine shared
// disputes and unsupported receipts for manual review, but never fall back to
// another order via an old task, attempt, or duplicate transfer reference.
func checkCancellationScanScope(db *gorm.DB, t model.Transaction, orderID uint) error {
	const query = `WITH candidates AS (
		SELECT a.order_id,` + supportedAttemptSQL + ` AS supported FROM transactions t
		JOIN payment_attempts a ON ` + receiptMatchSQL + ` WHERE t.provider=?1 AND t.event_id=?2
	), eligible AS (
		SELECT order_id FROM candidates WHERE supported OR
			(?4 AND NOT EXISTS(SELECT 1 FROM candidates WHERE supported))
	)
	SELECT EXISTS(SELECT 1 FROM eligible WHERE order_id=?3)
	AND NOT EXISTS(SELECT 1 FROM confirmation_tasks WHERE provider=?1 AND event_id=?2
		AND order_id IS NOT NULL AND order_id NOT IN (SELECT order_id FROM eligible))
	AND NOT EXISTS(SELECT 1 FROM transactions t JOIN payment_attempts a ON a.id=t.attempt_id
		WHERE t.provider=?1 AND t.event_id=?2 AND a.order_id NOT IN (SELECT order_id FROM eligible))`
	var allowed bool
	if err := db.Statement.ConnPool.QueryRowContext(txCtx(db), query, t.Provider, t.EventID, orderID, t.Reason != "duplicate_reference").Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return errOutsideCancellationScan
	}
	return nil
}

func (s *Store) saveHistoricalScan(ctx context.Context, before, after model.HistoricalScan, rows []model.Transaction, canceledOnly bool) error {
	after.Cursor = normalizeTime(after.Cursor)
	after.ChunkTo = normalizeTime(after.ChunkTo)
	after.OldestAt = normalizeTime(after.OldestAt)
	after.CoverageAfter = normalizeTime(after.CoverageAfter)
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if !canceledOnly {
			if err := checkScanGeneration(ctx, db.Statement.ConnPool); err != nil {
				return err
			}
		}
		current, err := historicalCheckpoint(db, before)
		if err != nil {
			return err
		}
		if after.ID != current.ID || after.Provider != current.Provider || after.Receiver != current.Receiver || after.Automatic != current.Automatic ||
			!after.From.Equal(current.From) || !after.To.Equal(current.To) ||
			after.Cursor.Before(current.Cursor) || after.Cursor.After(current.To) ||
			(after.State != "pending" && after.State != "completed") ||
			(after.State == "completed" && after.Cursor.Before(current.To)) {
			return errors.New("历史补扫结果超出任务边界")
		}
		if current.Automatic && !current.RequiredAfter.IsZero() && (after.CoverageAfter.Before(current.RequiredAfter) || after.CoverageAfter.After(current.CreatedAt)) {
			return errors.New("历史补扫覆盖时间戳无效")
		}
		for _, row := range rows {
			if row.Provider != current.Provider || row.Receiver != current.Receiver || !row.Overlaps(current.From, current.To) {
				return errors.New("历史证据不在申请范围")
			}
		}
		bounded := &Store{db: db}
		if canceledOnly {
			// A history page covers the whole account. Recheck the canceled
			// instruction in this transaction before letting any row reach Process.
			if current.Automatic {
				return errors.New("恢复期间仅允许人工补查已取消订单")
			}
			var a model.PaymentAttempt
			if err := db.Where(`id=? AND order_id=? AND provider=? AND receiver=?
				AND EXISTS (SELECT 1 FROM orders WHERE id=? AND status='CANCELED')`,
				current.AttemptID, current.OrderID, current.Provider, current.Receiver, current.OrderID).Take(&a).Error; err != nil {
				return err
			}
			for _, row := range rows {
				if row.Currency == a.Currency && row.Units == a.Units && row.Overlaps(a.SelectedAt, a.ExpiresAt) {
					// Each nested transaction rolls back its own out-of-scope
					// observation. Other rows and the page checkpoint stay atomic.
					if _, _, err := bounded.process(ctx, row, "", a.OrderID); err != nil && !errors.Is(err, errOutsideCancellationScan) {
						return err
					}
				}
			}
		} else if _, err := bounded.processScan(ctx, rows); err != nil {
			return err
		}
		if current.Automatic && after.Cursor.After(current.Cursor) {
			proof := model.HistoryCoverage{Provider: current.Provider, Receiver: current.Receiver, From: current.Cursor, To: after.Cursor, ObservedAt: current.CreatedAt, ScanID: current.ID}
			if err := db.Create(&proof).Error; err != nil {
				return err
			}
		}
		after.LastError = ""
		return db.Model(&current).Select("Cursor", "ChunkTo", "ChunkMillis", "LT", "Hash", "OldestAt",
			"Pages", "State", "CoverageAfter", "LastError", "UpdatedAt").Updates(&after).Error
	})
}

// Cohorts share one coverage result for instructions selected in the same hour.
// Final passes outrank routine rechecks; empty gaps between cohorts are never queried.
const SettlementRefresh = 15 * time.Minute

// Start with READY orders and look up their instructions even before SQLite has statistics.
const settlementAttemptJoin = "CROSS JOIN payment_attempts a INDEXED BY idx_payment_attempts_order_id ON a.order_id=o.id"

// The independent index probe skips the READY join for unused platforms.
// Match attempts, since a previous selection can still settle after a switch.
const readyProviderSQL = ` FROM (SELECT provider FROM payment_attempts WHERE provider=? LIMIT 1) p
	CROSS JOIN orders o ` + settlementAttemptJoin + ` WHERE o.status='READY' AND a.provider=p.provider`

func (s *Store) EarliestReadySelection(ctx context.Context, provider string) (time.Time, error) {
	var oldest sqlitetime.Time
	err := s.queryRow(ctx, `SELECT litepay_instant(a.selected_at)`+readyProviderSQL+
		` ORDER BY 1,a.id LIMIT 1`, provider).Scan(&oldest)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return oldest.Time, err
}

func (s *Store) QueueSettlementScan(ctx context.Context, provider, receiver string, lookback time.Duration) error {
	if provider == "" || receiver == "" {
		return nil
	}
	// The idle poller runs even with no payable orders. Avoid a writer and
	// keep the current dashboard snapshot when no instruction can be queued.
	var ready bool
	if err := s.queryRow(ctx, `SELECT EXISTS(SELECT 1 FROM orders WHERE status='READY')
		AND EXISTS(SELECT 1 FROM payment_attempts WHERE provider=? AND receiver=?)`, provider, receiver).Scan(&ready); err != nil || !ready {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		now := time.Now()
		// Keep one healthy pass per priority so overlapping windows share
		// coverage. A retry must not block the entire account.
		var active [3]bool
		if err := db.Statement.ConnPool.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE priority=0)>0,count(*) FILTER (WHERE priority=2)>0
			FROM historical_scans WHERE automatic=1 AND provider=? AND receiver=? AND state='pending'
			AND coalesce(last_error,'')=''`, provider, receiver).Scan(&active[0], &active[2]); err != nil {
			return err
		}
		for _, priority := range []int{2, 0} {
			if active[priority] {
				continue
			}
			base := db.Table("orders o").Joins(settlementAttemptJoin).
				Where("o.status=? AND a.provider=? AND a.receiver=?", model.Ready, provider, receiver).
				Where("(litepay_instant(a.settle_until)<=litepay_instant(?))=?", now, priority == 2)
			if priority == 0 {
				base = base.Where("litepay_instant(a.selected_at)<litepay_instant(?)", now.Add(-lookback))
			} else {
				// A live scan cannot substitute for the final settlement proof.
				// Exclude proven attempts from both selection and range bounds.
				base = base.Where("NOT " + finalSettlementProofSQL)
			}
			freshAfter := now.Add(-SettlementRefresh)
			// UTC hour matches SelectedAt.Truncate(time.Hour) for legacy offsets
			// too. Exclude every pending hour, including a stalled checkpoint.
			q := base.Session(&gorm.Session{}).Select("a.*").Where(`substr(litepay_instant(a.selected_at),1,13) NOT IN (
				SELECT coalesce(substr(litepay_instant(h."from"),1,13),'') FROM historical_scans h
				WHERE h.automatic=1 AND h.provider=? AND h.receiver=? AND h.priority=? AND h.state='pending')`,
				provider, receiver, priority)
			if priority == 0 {
				// The live window keeps growing between passes. Revisit its tail on the refresh cadence.
				q = q.Where(`NOT EXISTS(`+completedHistoryProofSQL+`
 AND coalesce(julianday(h."to"),1e9)>=coalesce(MIN(julianday(a.expires_at),MAX(julianday(a.selected_at),julianday(?))),-1)
 AND litepay_instant(h."to")>=MIN(litepay_instant(a.expires_at),MAX(litepay_instant(a.selected_at),litepay_instant(?)))
 AND `+proofObservationSQL+`>=litepay_instant(?))`, freshAfter, freshAfter, freshAfter)
			}
			var first model.PaymentAttempt
			if err := q.Order("litepay_instant(a.settle_until),litepay_instant(a.selected_at),a.id").First(&first).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				return err
			}
			from := first.SelectedAt.Truncate(time.Hour)
			// The longest window and the latest evidence deadline may belong to different orders.
			var earliest, expiry, deadline sqlitetime.Time
			if err := base.Select("min(litepay_instant(a.selected_at)),max(litepay_instant(a.expires_at)),max(litepay_instant(a.settle_until))").
				Where("litepay_instant(a.selected_at)>=litepay_instant(?) AND litepay_instant(a.selected_at)<litepay_instant(?)", from, from.Add(time.Hour)).
				Row().Scan(&earliest, &expiry, &deadline); err != nil {
				return err
			}
			bound := freshAfter
			if priority == 2 {
				bound = deadline.Time
				// Keep the first shared pass aligned to the hour. A later
				// settlement deadline requires a fresh observation, but only
				// from the first instruction still missing that proof.
				var repeated bool
				if err := db.Statement.ConnPool.QueryRowContext(ctx, `SELECT EXISTS(
					SELECT 1 FROM historical_scans WHERE provider=? AND receiver=? AND automatic=1 AND priority=2 AND state='completed'
					AND coalesce(julianday("to"),1e9)>=julianday(?)
					AND litepay_instant("from")>=litepay_instant(?) AND litepay_instant("from")<litepay_instant(?))`,
					provider, receiver, from, from, from.Add(time.Hour)).Scan(&repeated); err != nil {
					return err
				}
				if repeated {
					from = earliest.Time
				}
			}
			end := expiry.Time
			if end.After(now) {
				end = now
			}
			if end.Before(from) {
				end = from
			}
			if err := db.Create(&model.HistoricalScan{Automatic: true, CoverageAfter: now, RequiredAfter: bound, CreatedAt: now, Priority: priority, OrderID: first.OrderID, AttemptID: first.ID, Provider: provider, Receiver: receiver, From: from, To: end, Cursor: from, State: "pending", Operator: "system", Reason: "付款窗口分组复核"}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// A saturated request gets a smaller durable chunk, without advancing its coverage.
func (s *Store) ShrinkHistoricalChunk(ctx context.Context, job model.HistoricalScan, end time.Time) error {
	if job.ID == 0 {
		return errors.New("历史补扫任务无效")
	}
	job.Cursor = normalizeTime(job.Cursor)
	end = normalizeTime(end)
	span := end.UnixMilli() - job.Cursor.UnixMilli()
	if span <= 1 {
		message := historicalFloorRetry
		if job.LastError == historicalFloorRetry || job.LastError == historicalFloorBackoff {
			message = historicalFloorBackoff
		}
		return updateHistoricalCheckpoint(s.db.WithContext(ctx), job, map[string]any{
			"state": "pending", "chunk_millis": 1,
			"last_error": message,
			"updated_at": time.Now(),
		})
	}
	return updateHistoricalCheckpoint(s.db.WithContext(ctx), job, map[string]any{"chunk_millis": span / 2, "chunk_to": time.Time{}, "last_error": "历史窗口数据密集，已缩小时间片继续复核", "updated_at": time.Now()})
}
