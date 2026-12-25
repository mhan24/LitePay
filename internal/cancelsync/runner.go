package cancelsync

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Runner struct {
	source  *Source
	state   *sql.DB
	gateway string
	client  *http.Client
	now     func() time.Time
}

func NewRunner(source *Source, state *sql.DB, gateway string, client *http.Client) *Runner {
	if client == nil {
		client = &http.Client{}
	}
	httpClient := *client
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Runner{source: source, state: state, gateway: gateway, client: &httpClient, now: time.Now}
}

func seconds(t time.Time) float64 { return float64(t.Unix()) + float64(t.Nanosecond())/1e9 }

type task struct {
	id                    int64
	trade, order, outcome string
	attempts, missing     int64
	updated, next         float64
	code, paid            string
}

const cancelDue = `SELECT payment_id,trade_id,order_id,attempts,missing_streak,outcome,updated_at,next_at,'','' FROM cancellations
	WHERE gateway=? AND outcome IN ('queued','retry','paid_conflict','source_review','missing_gateway')
	AND (carried_generation IS NULL AND outcome IN ('queued','retry') OR carried_generation='')
	AND next_at<=? ORDER BY next_at,updated_at,payment_id LIMIT 50`

// A legacy missing anomaly still represents a merchant receipt. Continue
// looking for funds on its normal backoff until it is reviewed or escalates.
const anomalyDue = `SELECT payment_id,trade_id,order_id,attempts,0,outcome,updated_at,next_at,exception_code,paid_at FROM payment_anomalies
	WHERE gateway=? AND outcome IN ('queued','retry','awaiting_funds','paid_conflict','missing_gateway')
	AND (outcome IN ('queued','retry','awaiting_funds') OR carried_generation=''
		OR (outcome='missing_gateway' AND carried_generation IS NOT NULL))
	AND next_at<=? ORDER BY next_at,updated_at,payment_id LIMIT 50`

// Only inherited holds are eligible for dispatch in these states.
func (t task) recheckingIdentity() bool {
	return t.outcome == "paid_conflict" || t.outcome == "source_review" || t.outcome == "missing_gateway"
}

func (r *Runner) due(ctx context.Context, query string, now float64) ([]task, error) {
	rows, err := r.state.QueryContext(ctx, query, r.gateway, now)
	return queryAll(rows, err, func(rs *sql.Rows, t *task) error {
		return rs.Scan(&t.id, &t.trade, &t.order, &t.attempts, &t.missing, &t.outcome, &t.updated, &t.next, &t.code, &t.paid)
	})
}

func (r *Runner) dispatch(ctx context.Context, t task, now float64, anomaly bool) (task, error) {
	token, found, err := r.source.Lookup(ctx, r.gateway, t.id, t.trade, t.order, anomaly)
	if err != nil {
		return t, err
	}
	if !found {
		if t.recheckingIdentity() {
			// Let discovery replace the identity. A changed source cannot
			// discharge a hold or establish a gateway receipt.
			t.next = now + 5
			t.outcome = "retry"
			return t, nil
		}
		t.outcome = "merchant_changed"
		if anomaly {
			t.outcome = "source_review"
		}
		return t, nil
	}

	t.attempts++
	t.next = now
	if anomaly {
		t.outcome, err = r.inspectAnomaly(ctx, t.trade, t.order, token)
	} else {
		t.outcome, err = r.cancel(ctx, t.trade, t.order, token)
	}
	if err != nil {
		if ctx.Err() != nil {
			return t, ctx.Err()
		}
		t.outcome = "retry"
		slog.Warn("网关请求等待重试", "payment_id", t.id, "error", err)
	}
	if t.outcome == "missing_gateway" {
		t.missing++
		if t.missing < 3 {
			t.outcome = "retry"
		}
	} else {
		t.missing = 0
	}
	if t.outcome == "retry" || t.outcome == "awaiting_funds" {
		limit := 300
		if t.outcome == "awaiting_funds" {
			// Keep reporting pending work on every heartbeat, but avoid
			// repeating both gateway requests every five seconds.
			limit = 60
		}
		t.next = seconds(r.now()) + float64(min(limit, 5<<uint(min(max(t.attempts-1, 0), 6)))) // #nosec G115 -- Shift count is clamped to 0..6.
	}
	return t, nil
}

func (r *Runner) recordResult(ctx context.Context, tx *sql.Tx, generation string, now float64, anomaly bool, before, after task) (bool, error) {
	var row sql.Result
	var err error
	outcome, checked := after.outcome, generation
	var carried *string
	if before.recheckingIdentity() {
		// Keep the prior hold until review. A real payment conflict takes
		// precedence over a missing order, never the other way around.
		if before.outcome == "source_review" || after.outcome != "paid_conflict" {
			outcome = before.outcome
		}
		if after.outcome == "retry" {
			checked = ""
		}
		carried = &checked
	}
	if anomaly {
		row, err = tx.ExecContext(ctx, `UPDATE payment_anomalies SET outcome=?,attempts=?,next_at=?,updated_at=?,checked_generation=?,carried_generation=?
			WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=? AND attempts=? AND outcome=? AND updated_at=? AND exception_code=? AND paid_at=?`,
			outcome, after.attempts, after.next, now, checked, carried, r.gateway, before.id, before.trade, before.order, before.attempts, before.outcome, before.updated, before.code, before.paid)
	} else {
		row, err = tx.ExecContext(ctx, `UPDATE cancellations SET outcome=?,attempts=?,next_at=?,updated_at=?,missing_streak=?,carried_generation=?
			WHERE gateway=? AND payment_id=? AND trade_id=? AND order_id=? AND attempts=? AND outcome=? AND updated_at=?`,
			outcome, after.attempts, after.next, now, after.missing, carried, r.gateway, before.id, before.trade, before.order, before.attempts, before.outcome, before.updated)
	}
	if err != nil {
		return false, err
	}
	changed, err := row.RowsAffected()
	if err != nil || changed == 0 {
		return false, err
	}
	if generation != "" && (after.outcome == "paid_conflict" || !anomaly && (after.outcome == "closed" || after.outcome == "missing_gateway")) {
		err = recordEpochReceipt(ctx, tx, r.gateway, before.id, before.trade, before.order, generation, after.outcome, now)
	}
	return true, err
}

func (r *Runner) send(ctx context.Context, generation string, now float64, anomaly bool) error {
	query := cancelDue
	if anomaly {
		query = anomalyDue
	}
	tasks, err := r.due(ctx, query, now)
	if err != nil || len(tasks) == 0 {
		return err
	}
	results := make([]task, 0, len(tasks))
	ids := make([]int64, 0, len(tasks))
	deadline := time.Now().Add(5 * time.Second)
	for _, t := range tasks {
		if time.Now().After(deadline) {
			break
		}
		if err := ensureGeneration(ctx, r.state, r.gateway, generation); err != nil {
			return err
		}
		result, err := r.dispatch(ctx, t, now, anomaly)
		if err != nil {
			return err
		}
		results = append(results, result)
		if !anomaly {
			ids = append(ids, t.id)
		}
	}
	// A merchant receipt can arrive while this or another cancellation is
	// on the wire. Recheck the batch after I/O, then commit those receipts
	// and the results together so a failed write leaves the work pending.
	payments, err := r.source.allPayments(ctx, r.gateway, ids)
	if err != nil {
		return err
	}
	var logged []task
	err = withGeneration(ctx, r.state, r.gateway, generation, func(tx *sql.Tx) error {
		for i, result := range results {
			changed, err := r.recordResult(ctx, tx, generation, now, anomaly, tasks[i], result)
			if err != nil {
				return err
			}
			if changed && result.attempts > tasks[i].attempts && result.outcome != "retry" && result.outcome != tasks[i].outcome &&
				(!tasks[i].recheckingIdentity() || result.outcome == "paid_conflict") {
				logged = append(logged, result)
			}
		}
		return enqueuePayments(ctx, tx, r.gateway, payments, now)
	})
	if err != nil {
		return err
	}
	for _, result := range logged {
		level := slog.LevelInfo
		if anomaly || result.outcome == "paid_conflict" || result.outcome == "missing_gateway" {
			level = slog.LevelWarn
		}
		slog.Log(ctx, level, "关单核对结果", "payment_id", result.id, "outcome", result.outcome)
	}
	return nil
}

func (r *Runner) checkGeneration(ctx context.Context) error {
	prev, err := journalGeneration(ctx, r.state, r.gateway)
	if err != nil {
		return err
	}
	token, err := r.source.GatewayToken(ctx, r.gateway)
	if err != nil {
		return err
	}
	gen, err := r.gatewayGeneration(ctx, token)
	if err != nil {
		return err
	}
	return withGeneration(ctx, r.state, r.gateway, prev, func(tx *sql.Tx) error {
		if gen == prev {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO gateway_epochs(gateway,generation) VALUES(?,?) ON CONFLICT(gateway) DO UPDATE SET generation=excluded.generation,audit_id=0,scanned=0`, r.gateway, gen); err != nil {
			return err
		}
		// A restored order may be closed even though this payment received
		// funds under its current or an earlier identity before the restore.
		if _, err := tx.ExecContext(ctx, `UPDATE cancellations AS c SET outcome='paid_conflict',carried_generation=''
			WHERE c.gateway=? AND c.outcome NOT IN ('source_review','merchant_changed')
			AND EXISTS(SELECT 1 FROM `+paymentHistorySQL+` h
				WHERE h.gateway=c.gateway AND h.payment_id=c.payment_id)`, r.gateway); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE cancellations SET attempts=0,missing_streak=0,next_at=0,
			outcome=CASE WHEN carried_generation IS NULL THEN 'queued' WHEN outcome='reviewed_conflict' THEN 'paid_conflict' ELSE outcome END,
			carried_generation=CASE WHEN carried_generation IS NOT NULL THEN '' END
			WHERE gateway=? AND (outcome='retry' OR carried_generation IS NOT NULL)`, r.gateway); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE payment_anomalies SET attempts=0,next_at=0,checked_generation='',
			outcome=CASE WHEN carried_generation IS NULL THEN 'queued' ELSE outcome END,
			carried_generation=CASE WHEN carried_generation IS NOT NULL THEN '' END
			WHERE gateway=? AND (outcome IN ('retry','missing_gateway') OR carried_generation IS NOT NULL)`, r.gateway)
		return err
	})
}

func (r *Runner) gatewayGeneration(ctx context.Context, token string) (string, error) {
	reply, err := r.post(ctx, "/api/v1/order/cancel-sync-generation", map[string]any{"timestamp": strconv.FormatInt(r.now().Unix(), 10)}, token, true)
	if err != nil {
		return "", err
	}
	gen := reply.Data.Generation
	if len(gen) != 32 || strings.ToLower(gen) != gen {
		return "", errors.New("invalid recovery generation")
	}
	if _, err := hex.DecodeString(gen); err != nil {
		return "", errors.New("invalid recovery generation")
	}
	return gen, nil
}

func (r *Runner) synchronize(ctx context.Context) (discovered bool, err error) {
	if err := r.checkGeneration(ctx); err != nil {
		return false, err
	}
	gen, err := journalGeneration(ctx, r.state, r.gateway)
	if err != nil {
		return false, err
	}
	now := seconds(r.now())
	if err = r.source.ReplayGeneration(ctx, r.state, r.gateway, now); err != nil {
		return false, err
	}
	if err = r.source.Discover(ctx, r.state, r.gateway, now); err != nil {
		return false, err
	}
	if err = r.send(ctx, gen, now, false); err != nil {
		return true, err
	}
	return true, r.send(ctx, gen, now, true)
}

func (r *Runner) report(ctx context.Context, s queueStatus, healthy bool) error {
	token, err := r.source.GatewayToken(ctx, r.gateway)
	if err != nil {
		return err
	}
	_, err = r.post(ctx, "/api/v1/order/cancel-sync-status", map[string]any{
		"timestamp": strconv.FormatInt(r.now().Unix(), 10), "source": r.source.Kind(), "generation": s.Generation,
		"healthy": strconv.FormatBool(healthy), "replay_complete": strconv.FormatBool(s.ReplayComplete),
		"pending": strconv.FormatInt(s.Pending, 10), "failures": strconv.FormatInt(s.Failures, 10),
		"conflicts": strconv.FormatInt(s.Conflicts, 10), "missing": strconv.FormatInt(s.Missing, 10),
		"discovery_pending": strconv.FormatInt(s.DiscoveryPending, 10), "discovery_lag_seconds": strconv.FormatInt(s.DiscoveryLag, 10),
	}, token, true)
	return err
}

// Cycle records last_success only after both queues and discovery have caught up.
// Even a failed reconciliation attempts to send its negative heartbeat.
func (r *Runner) Cycle(ctx context.Context, report bool) (bool, error) {
	discovered, syncErr := r.synchronize(ctx)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	now := seconds(r.now())
	s, statusErr := statusSnapshot(ctx, r.state, r.gateway, now)
	// A previous cycle's checkpoint cannot certify work skipped by this cycle.
	if syncErr != nil {
		s.ReplayComplete = false
		if !discovered && s.DiscoveryPending == 0 {
			s.DiscoveryPending = 1
		}
	}
	success := syncErr == nil && statusErr == nil && s.ReplayComplete
	var reportErr error
	if report && statusErr == nil {
		reportErr = r.report(ctx, s, success)
		success = success && reportErr == nil
	} else if !report && s.Generation == "" {
		success = syncErr == nil && statusErr == nil && s.Pending == 0 && s.Failures == 0 && s.Conflicts == 0 && s.DiscoveryPending == 0
	}
	lastSuccess := 0.0
	if success {
		lastSuccess = now
	}
	_, err := r.state.ExecContext(ctx, `INSERT INTO health(id,last_attempt,last_success) VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET last_attempt=excluded.last_attempt,
	last_success=CASE WHEN excluded.last_success>0 THEN excluded.last_success ELSE health.last_success END`, now, lastSuccess)
	if err != nil {
		return false, fmt.Errorf("record sync health: %w", err)
	}
	return success, errors.Join(syncErr, statusErr, reportErr)
}
