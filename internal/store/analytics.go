package store

import (
	"context"
	"sort"
	"time"

	"litepay/internal/amount"
	"litepay/internal/model"
)

type DailyStat struct {
	Date   string `json:"date"`
	Count  int    `json:"count"`
	Amount string `json:"amount"`
}

type AuditEntry struct {
	Time    string `json:"time"`
	Action  string `json:"action"`
	TradeNo string `json:"trade_no"`
	Actor   string `json:"actor"`
	Detail  string `json:"detail"`
	sortAt  time.Time
}

// DailyPaidStats returns the last N calendar days of settled order totals.
func (s *Store) DailyPaidStats(ctx context.Context, days int) ([]DailyStat, error) {
	if days <= 0 {
		days = 14
	}
	now := time.Now().UTC()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(days - 1))

	type row struct {
		PaidAt   *time.Time `gorm:"serializer:payment_time"`
		PayUnits int64
	}
	var paid []row
	if err := s.db.WithContext(ctx).Table("orders").
		Select("paid_at, pay_units").
		Where("status=? AND paid_at>=?", model.Paid, start).
		Find(&paid).Error; err != nil {
		return nil, err
	}

	buckets := make([]struct {
		date  string
		count int
		units int64
	}, days)
	index := make(map[string]int, days)
	for i := range days {
		d := start.AddDate(0, 0, i).Format(time.DateOnly)
		buckets[i].date = d
		index[d] = i
	}
	for _, r := range paid {
		if r.PaidAt == nil {
			continue
		}
		d := r.PaidAt.UTC().Format(time.DateOnly)
		if idx, ok := index[d]; ok {
			buckets[idx].count++
			buckets[idx].units += r.PayUnits
		}
	}
	out := make([]DailyStat, days)
	for i, b := range buckets {
		out[i] = DailyStat{Date: b.date, Count: b.count, Amount: amount.String(b.units)}
	}
	return out, nil
}

// OrderStatusCounts returns counts per order status for metrics exposition.
func (s *Store) OrderStatusCounts(ctx context.Context) (map[string]int, error) {
	type row struct {
		Status string
		Count  int
	}
	var rows []row
	if err := s.db.WithContext(ctx).Table("orders").
		Select("status, COUNT(*) AS count").
		Group("status").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]int, len(rows))
	for _, r := range rows {
		out[r.Status] = r.Count
	}
	return out, nil
}

// GlobalAuditLog aggregates operational audit events across recovery, rescan,
// callback replay, refund registration, and dispute review tables.
func (s *Store) GlobalAuditLog(ctx context.Context, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 300 {
		limit = 200
	}
	db := s.db.WithContext(ctx)
	var entries []AuditEntry

	type orderJoin struct {
		TradeNo   string
		Operator  string
		Reason    string
		Extra     string
		CreatedAt time.Time `gorm:"serializer:payment_time"`
	}

	// 1. Callback recoveries
	var cbRec []orderJoin
	if err := db.Table("callback_recoveries cr").
		Joins("LEFT JOIN orders o ON o.id=cr.order_id").
		Select("COALESCE(o.trade_no,'') AS trade_no, cr.operator, cr.reason, '' AS extra, cr.created_at").
		Order("cr.created_at DESC").Limit(limit).Find(&cbRec).Error; err == nil {
		for _, r := range cbRec {
			entries = append(entries, AuditEntry{
				Time: r.CreatedAt.Format("2006-01-02 15:04:05"), Action: "retry_notify",
				TradeNo: r.TradeNo, Actor: r.Operator, Detail: r.Reason, sortAt: r.CreatedAt,
			})
		}
	}

	// 2. Payment recoveries (manual reconcile)
	var payRec []orderJoin
	if err := db.Table("payment_recoveries pr").
		Joins("LEFT JOIN orders o ON o.id=pr.order_id").
		Select("COALESCE(o.trade_no,'') AS trade_no, pr.operator, pr.reason, pr.provider || ':' || pr.event_id AS extra, pr.created_at").
		Order("pr.created_at DESC").Limit(limit).Find(&payRec).Error; err == nil {
		for _, r := range payRec {
			detail := r.Extra
			if r.Reason != "" {
				detail += " · " + r.Reason
			}
			entries = append(entries, AuditEntry{
				Time: r.CreatedAt.Format("2006-01-02 15:04:05"), Action: "reconcile_payment",
				TradeNo: r.TradeNo, Actor: r.Operator, Detail: detail, sortAt: r.CreatedAt,
			})
		}
	}

	// 3. Historical scans
	var scans []orderJoin
	if err := db.Table("historical_scans hs").
		Joins("LEFT JOIN orders o ON o.id=hs.order_id").
		Select("COALESCE(o.trade_no,'') AS trade_no, CASE WHEN hs.automatic THEN 'system' ELSE hs.operator END AS operator, hs.reason, hs.provider || ' (' || hs.state || ')' AS extra, hs.created_at").
		Order("hs.created_at DESC").Limit(limit).Find(&scans).Error; err == nil {
		for _, r := range scans {
			detail := r.Extra
			if r.Reason != "" {
				detail += " · " + r.Reason
			}
			entries = append(entries, AuditEntry{
				Time: r.CreatedAt.Format("2006-01-02 15:04:05"), Action: "historical_scan",
				TradeNo: r.TradeNo, Actor: r.Operator, Detail: detail, sortAt: r.CreatedAt,
			})
		}
	}

	// 4. Cancellation refund audits
	var refAudits []orderJoin
	if err := db.Table("cancellation_review_audits cra").
		Joins("LEFT JOIN orders o ON o.id=cra.order_id").
		Select("COALESCE(o.trade_no,'') AS trade_no, cra.operator, cra.reason, cra.provider || ':' || cra.event_id || ' [' || cra.refund_reference || ']' AS extra, cra.created_at").
		Order("cra.created_at DESC").Limit(limit).Find(&refAudits).Error; err == nil {
		for _, r := range refAudits {
			detail := r.Extra
			if r.Reason != "" {
				detail += " · " + r.Reason
			}
			entries = append(entries, AuditEntry{
				Time: r.CreatedAt.Format("2006-01-02 15:04:05"), Action: "refund_record",
				TradeNo: r.TradeNo, Actor: r.Operator, Detail: detail, sortAt: r.CreatedAt,
			})
		}
	}

	// 5. Dispute review audits
	var dispAudits []orderJoin
	if err := db.Table("cancellation_dispute_audits cda").
		Joins("LEFT JOIN orders o ON o.id=cda.order_id").
		Select("COALESCE(o.trade_no,'') AS trade_no, cda.operator, cda.reason, cda.provider || ':' || cda.event_id || ' (' || cda.outcome || ')' AS extra, cda.created_at").
		Order("cda.created_at DESC").Limit(limit).Find(&dispAudits).Error; err == nil {
		for _, r := range dispAudits {
			detail := r.Extra
			if r.Reason != "" {
				detail += " · " + r.Reason
			}
			entries = append(entries, AuditEntry{
				Time: r.CreatedAt.Format("2006-01-02 15:04:05"), Action: "dispute_review",
				TradeNo: r.TradeNo, Actor: r.Operator, Detail: detail, sortAt: r.CreatedAt,
			})
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].sortAt.After(entries[j].sortAt)
	})
	if len(entries) > limit {
		entries = entries[:limit]
	}
	return entries, nil
}
