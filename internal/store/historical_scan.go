package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"litepay/internal/model"
)

func (s *Store) RequestHistoricalScan(ctx context.Context, no, operator, reason string) error {
	operator = strings.TrimSpace(operator)
	reason = strings.TrimSpace(reason)
	if operator == "" || reason == "" || utf8.RuneCountInString(reason) > 300 {
		return errors.New("请填写核对原因（1~300 字）")
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var o model.Order
		if err := db.Where("trade_no = ?", no).First(&o).Error; err != nil {
			return err
		}
		var attempts []model.PaymentAttempt
		if err := db.Where("order_id = ?", o.ID).Find(&attempts).Error; err != nil {
			return err
		}
		if len(attempts) == 0 {
			return errors.New("没有可补扫的付款尝试")
		}
		now := time.Now()
		for _, a := range attempts {
			var n int64
			if err := db.Model(&model.HistoricalScan{}).Where("automatic = ? AND attempt_id = ? AND state = ?", false, a.ID, "pending").Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				continue
			}
			end := a.ExpiresAt
			if end.After(now) {
				end = now
			}
			if end.Before(a.SelectedAt) {
				end = a.SelectedAt
			}
			if err := db.Create(&model.HistoricalScan{Priority: 1, OrderID: o.ID, AttemptID: a.ID, Provider: a.Provider, Receiver: a.Receiver, From: a.SelectedAt, To: end, Cursor: a.SelectedAt, State: "pending", Operator: operator, Reason: reason}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// Julian days narrow the exact sort to the first millisecond and legacy Go
// timestamps that SQLite cannot parse. Compare those candidates at full precision.
const historicalDispatchDay = "coalesce(julianday(updated_at),-1)"
const nextHistoricalID = `WITH pending AS NOT MATERIALIZED (
 SELECT id,priority,updated_at FROM historical_scans WHERE provider=? AND state='pending'
), chosen AS (
 SELECT coalesce((SELECT priority FROM pending WHERE priority=? LIMIT 1),(SELECT max(priority) FROM pending)) AS priority
), jobs AS NOT MATERIALIZED (
 SELECT id,updated_at,` + historicalDispatchDay + ` AS day FROM pending WHERE priority=(SELECT priority FROM chosen)
)
SELECT id FROM jobs WHERE day<=coalesce((SELECT min(day) FROM jobs WHERE day>=0),-1)
 ORDER BY litepay_instant(updated_at),id LIMIT 1`

func (s *Store) NextHistoricalScan(ctx context.Context, provider string) (model.HistoricalScan, error) {
	var q model.HistoricalScan
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		cursor := model.ScanCursor{Provider: provider}
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&cursor).Error; err != nil {
			return err
		}
		if err := db.First(&cursor, "provider=?", provider).Error; err != nil {
			return err
		}
		// Slots bound waiting by dispatches, including failed or paginated work.
		// The schedule survives restarts and is independent for each provider.
		schedule := [8]int{2, 2, 2, 1, 2, 2, 2, 0}
		if cursor.HistoricalTurn < 0 || cursor.HistoricalTurn >= len(schedule) {
			return errors.New("历史补扫调度游标超出范围")
		}
		preferred := schedule[cursor.HistoricalTurn]
		if err := db.Where("id=("+nextHistoricalID+")", provider, preferred).Take(&q).Error; err != nil {
			return err
		}
		return db.Model(&model.ScanCursor{}).Where("provider=?", provider).Update("historical_turn", (cursor.HistoricalTurn+1)%len(schedule)).Error
	})
	return q, err
}
func (s *Store) HistoricalScanFailure(ctx context.Context, q model.HistoricalScan, blocked bool) error {
	if q.ID == 0 {
		return errors.New("历史补扫任务无效")
	}
	state := "pending"
	message := "历史查询未完成，将继续重试"
	if blocked {
		state = "blocked"
		message = "历史收款账户与当前配置不一致，需人工核对账户配置后重新申请"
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
func (s *Store) SaveHistoricalScan(ctx context.Context, before, after model.HistoricalScan, rows []model.Transaction) error {
	before.Cursor = normalizeTime(before.Cursor)
	before.From = normalizeTime(before.From)
	before.To = normalizeTime(before.To)
	after.Cursor = normalizeTime(after.Cursor)
	after.ChunkTo = normalizeTime(after.ChunkTo)
	after.OldestAt = normalizeTime(after.OldestAt)
	after.CoverageAfter = normalizeTime(after.CoverageAfter)
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var current model.HistoricalScan
		if err := db.First(&current, before.ID).Error; err != nil {
			return err
		}
		if current.State != "pending" || !current.Cursor.Equal(before.Cursor) || current.LT != before.LT || current.Hash != before.Hash || current.Pages != before.Pages {
			return errors.New("历史补扫检查点已变化")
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
		bounded := &Store{db: db}
		for _, row := range rows {
			row.OccurredAt = normalizeTime(row.OccurredAt)
			if row.Provider != current.Provider || row.Receiver != current.Receiver || row.OccurredAt.Before(current.From) || row.OccurredAt.After(current.To) {
				return errors.New("历史证据不在申请范围")
			}
			if _, err := bounded.Process(ctx, row, ""); err != nil {
				return err
			}
		}
		if current.Automatic && after.Cursor.After(current.Cursor) {
			proof := model.HistoryCoverage{Provider: current.Provider, Receiver: current.Receiver, From: current.Cursor, To: after.Cursor, ObservedAt: current.CreatedAt, ScanID: current.ID}
			if err := db.Create(&proof).Error; err != nil {
				return err
			}
		}
		after.From = current.From
		after.To = current.To
		after.OrderID = current.OrderID
		after.AttemptID = current.AttemptID
		after.RequiredAfter = current.RequiredAfter
		after.CreatedAt = current.CreatedAt
		after.Operator = current.Operator
		after.Reason = current.Reason
		after.LastError = ""
		return db.Save(&after).Error
	})
}

// Cohorts share one coverage result for instructions selected in the same hour.
// Final passes outrank routine rechecks; empty gaps between cohorts are never queried.
const SettlementRefresh = 15 * time.Minute

// Start with READY orders and look up their instructions even before SQLite has statistics.
const settlementAttemptJoin = "CROSS JOIN payment_attempts a INDEXED BY idx_payment_attempts_order_id ON a.order_id=o.id"

func (s *Store) EarliestReadySelection(ctx context.Context, provider string) (time.Time, error) {
	var instant string
	err := s.db.WithContext(ctx).Raw(`SELECT litepay_instant(a.selected_at) AS instant
 FROM orders o `+settlementAttemptJoin+`
 WHERE o.status=? AND a.provider=? ORDER BY instant,a.id LIMIT 1`, model.Ready, provider).Row().Scan(&instant)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339Nano, instant)
}

func (s *Store) QueueSettlementScan(ctx context.Context, provider, receiver string, lookback time.Duration) error {
	if provider == "" || receiver == "" {
		return nil
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		now := time.Now()
		for _, priority := range []int{2, 0} {
			var active int64
			if err := db.Model(&model.HistoricalScan{}).Where("automatic=1 AND provider=? AND receiver=? AND state='pending' AND priority=?", provider, receiver, priority).Count(&active).Error; err != nil {
				return err
			}
			if active > 0 {
				continue
			}
			base := func() *gorm.DB {
				// Completed orders can vastly outnumber live checkouts. Start from
				// the READY index and look up its few instructions by order ID.
				q := db.Table("orders o").Select("a.*").Joins(settlementAttemptJoin).
					Where("o.status=? AND a.provider=? AND a.receiver=? AND litepay_instant(a.selected_at)<litepay_instant(?)", model.Ready, provider, receiver, now.Add(-lookback))
				if priority == 2 {
					return q.Where("litepay_instant(a.settle_until)<=litepay_instant(?)", now)
				}
				return q.Where("litepay_instant(a.settle_until)>litepay_instant(?)", now)
			}
			freshAfter := now.Add(-SettlementRefresh)
			q := base()
			if priority == 0 {
				// The live window keeps growing between passes. Revisit its tail on the refresh cadence.
				q = q.Where(`NOT EXISTS(`+completedHistoryProofSQL+`
 AND coalesce(julianday(h."to"),1e9)>=coalesce(MIN(julianday(a.expires_at),MAX(julianday(a.selected_at),julianday(?))),-1)
 AND litepay_instant(h."to")>=MIN(litepay_instant(a.expires_at),MAX(litepay_instant(a.selected_at),litepay_instant(?)))
 AND `+proofObservationSQL+`>=litepay_instant(?))`, freshAfter, freshAfter, freshAfter)
			} else {
				q = q.Where("NOT " + finalSettlementProofSQL)
			}
			var first model.PaymentAttempt
			if err := q.Order("litepay_instant(a.settle_until),litepay_instant(a.selected_at),a.id").First(&first).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				return err
			}
			from := first.SelectedAt.Truncate(time.Hour)
			cohort := func() *gorm.DB {
				return base().Where("litepay_instant(a.selected_at)>=litepay_instant(?) AND litepay_instant(a.selected_at)<litepay_instant(?)", from, from.Add(time.Hour))
			}
			var last model.PaymentAttempt
			if err := cohort().Order("litepay_instant(a.expires_at) DESC").First(&last).Error; err != nil {
				return err
			}
			bound := freshAfter
			if priority == 2 {
				var deadline model.PaymentAttempt
				if err := cohort().Order("litepay_instant(a.settle_until) DESC").First(&deadline).Error; err != nil {
					return err
				}
				bound = deadline.SettleUntil
			}
			end := last.ExpiresAt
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
		return s.HistoricalScanFailure(ctx, job, false)
	}
	return updateHistoricalCheckpoint(s.db.WithContext(ctx), job, map[string]any{"chunk_millis": span / 2, "chunk_to": time.Time{}, "last_error": "历史窗口数据密集，已缩小时间片继续复核", "updated_at": time.Now()})
}
