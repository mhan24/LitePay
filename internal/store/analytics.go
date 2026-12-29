package store

import (
	"context"
	"maps"
	"slices"
	"time"

	"litepay/internal/amount"
	"litepay/internal/model"
	"litepay/internal/sqlitetime"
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
}

// DailyPaidStats returns the last N UTC calendar days of settled order totals,
// aggregated in SQLite on the concurrent read pool and cached per writeGen.
func (s *Store) DailyPaidStats(ctx context.Context, days int) ([]DailyStat, error) {
	if days <= 0 {
		days = 14
	}
	now := time.Now().UTC()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(days - 1))
	startKey := start.Format("2006-01-02T15:04:05.000000000Z")
	cacheKey := dailyStatsKey{startDay: start.Format(time.DateOnly), days: days}

	out, err := cachedLookup(ctx, s, s.cache.dailyStats, cacheKey, 8, func() ([]DailyStat, error) {
		rows, err := s.queryRows(ctx, `
			SELECT substr(litepay_instant(paid_at), 1, 10) AS day, COUNT(*), COALESCE(SUM(pay_units), 0)
			FROM orders
			WHERE status = ? AND paid_at IS NOT NULL AND litepay_instant(paid_at) >= ?
			GROUP BY day`, model.Paid, startKey)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		type agg struct {
			count int
			units int64
		}
		byDay := make(map[string]agg, days)
		for rows.Next() {
			var day string
			var count int
			var units int64
			if err := rows.Scan(&day, &count, &units); err != nil {
				return nil, err
			}
			byDay[day] = agg{count: count, units: units}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}

		stats := make([]DailyStat, days)
		for i := range days {
			d := start.AddDate(0, 0, i).Format(time.DateOnly)
			a := byDay[d]
			stats[i] = DailyStat{Date: d, Count: a.count, Amount: amount.String(a.units)}
		}
		return stats, nil
	})
	if err != nil {
		return nil, err
	}
	return slices.Clone(out), nil
}

// OrderStatusCounts returns counts per order status on the read pool, cached per writeGen.
func (s *Store) OrderStatusCounts(ctx context.Context) (map[string]int, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cached, gen := cachedSnapshot(s, &s.cache.statusCounts)
	if cached != nil {
		return maps.Clone(cached), nil
	}
	rows, err := s.queryRows(ctx, `SELECT status, COUNT(*) FROM orders GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int, 5)
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, err
		}
		out[status] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.withCacheWrite(gen, func() { s.cache.statusCounts = out })
	return maps.Clone(out), nil
}

const globalAuditSQL = `
SELECT action, trade_no, actor, extra, reason, created_at FROM (
	SELECT 'retry_notify' AS action, COALESCE(o.trade_no, '') AS trade_no, cr.operator AS actor, '' AS extra, cr.reason AS reason, cr.created_at AS created_at, litepay_instant(cr.created_at) AS sort_key
	FROM callback_recoveries cr LEFT JOIN orders o ON o.id = cr.order_id
	UNION ALL
	SELECT 'reconcile_payment', COALESCE(o.trade_no, ''), pr.operator, pr.provider || ':' || pr.event_id, pr.reason, pr.created_at, litepay_instant(pr.created_at)
	FROM payment_recoveries pr LEFT JOIN orders o ON o.id = pr.order_id
	UNION ALL
	SELECT 'historical_scan', COALESCE(o.trade_no, ''), CASE WHEN hs.automatic THEN 'system' ELSE hs.operator END, hs.provider || ' (' || hs.state || ')', hs.reason, hs.created_at, litepay_instant(hs.created_at)
	FROM historical_scans hs LEFT JOIN orders o ON o.id = hs.order_id
	UNION ALL
	SELECT 'refund_record', COALESCE(o.trade_no, ''), cra.operator, COALESCE(crv.provider, '') || ':' || COALESCE(crv.event_id, '') || ' [' || cra.refund_reference || ']', cra.reason, cra.created_at, litepay_instant(cra.created_at)
	FROM cancellation_review_audits cra LEFT JOIN cancellation_reviews crv ON crv.id = cra.review_id LEFT JOIN orders o ON o.id = crv.order_id
	UNION ALL
	SELECT 'dispute_review', COALESCE(o.trade_no, ''), cda.operator, cda.provider || ':' || cda.event_id || ' (' || cda.outcome || ')', cda.reason, cda.created_at, litepay_instant(cda.created_at)
	FROM cancellation_dispute_audits cda LEFT JOIN orders o ON o.id = cda.order_id
) ORDER BY sort_key DESC LIMIT ?`

// GlobalAuditLog aggregates operational audit events in a single read-pool query.
func (s *Store) GlobalAuditLog(ctx context.Context, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 300 {
		limit = 200
	}
	rows, err := s.queryRows(ctx, globalAuditSQL, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	entries := make([]AuditEntry, 0, min(limit, 64))
	for rows.Next() {
		var action, tradeNo, actor, extra, reason string
		var createdAt sqlitetime.Time
		if err := rows.Scan(&action, &tradeNo, &actor, &extra, &reason, &createdAt); err != nil {
			return nil, err
		}
		detail := extra
		if reason != "" {
			if detail != "" {
				detail += " · " + reason
			} else {
				detail = reason
			}
		}
		entries = append(entries, AuditEntry{
			Time:    createdAt.Format("2006-01-02 15:04:05"),
			Action:  action,
			TradeNo: tradeNo,
			Actor:   actor,
			Detail:  detail,
		})
	}
	return entries, rows.Err()
}
