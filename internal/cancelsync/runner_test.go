package cancelsync

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"litepay/internal/sign"
)

type bridgeTransport func(*http.Request) (*http.Response, error)

func (fn bridgeTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

type fakeGateway struct {
	now          int64
	gen          string
	cancelResult string
	reviewStatus string
	refunded     bool
	cancelCalls  int
	reports      []map[string]any
	nonces       map[string]bool
	onCall       func(path string, body map[string]any)
}

func newBridge(t *testing.T, f *commerceFixture) (*Runner, *fakeGateway) {
	t.Helper()
	g := &fakeGateway{now: 10, gen: strings.Repeat("a", 32), cancelResult: "closed", reviewStatus: "none", nonces: make(map[string]bool)}
	client := &http.Client{Transport: bridgeTransport(func(req *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		req.Body.Close()
		if req.Method != "POST" || req.URL.Host != "pay.example.com" || !sign.BEpusdtVerifyGeneric(body, "private") {
			t.Fatal("invalid signed request")
		}
		path := strings.TrimPrefix(req.URL.Path, "/api/v1/order/")
		if path != "cancel-transaction" {
			nonce, _ := body["nonce"].(string)
			if nonce == "" || g.nonces[nonce] {
				t.Fatal("missing or reused nonce")
			}
			g.nonces[nonce] = true
		} else if _, ok := body["nonce"]; ok || len(body) != 3 {
			t.Fatal("invalid legacy cancellation shape")
		}
		if g.onCall != nil {
			g.onCall(path, body)
		}
		result := map[string]any{"status_code": 200}
		switch path {
		case "cancel-transaction":
			g.cancelCalls++
			switch g.cancelResult {
			case "closed":
				result["data"] = map[string]any{"order_id": body["order_id"], "trade_id": body["trade_id"]}
			case "missing_gateway":
				result["status_code"] = 400
				result["message"] = "record not found"
			case "paid_conflict":
				result["status_code"] = 400
				result["message"] = "已支付订单不能关闭"
			case "error":
				return nil, errors.New("test transport failure")
			}
		case "cancel-sync-generation":
			result["data"] = map[string]any{"generation": g.gen}
		case "cancel-sync-status":
			g.reports = append(g.reports, body)
		case "cancellation-review":
			result["data"] = map[string]any{"generation": g.gen, "refund_recorded": g.refunded, "cancellation_review_status": g.reviewStatus, "trade_id": body["trade_id"], "order_id": body["order_id"]}
		default:
			t.Fatal(path)
		}
		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw))), Header: make(http.Header)}, nil
	})}
	r := NewRunner(f.source, f.state, fixtureGateway, client)
	r.now = func() time.Time { return time.Unix(g.now, 0) }
	return r, g
}
func expectCycle(t *testing.T, r *Runner, report, healthy bool) {
	t.Helper()
	ok, err := r.Cycle(t.Context(), report)
	if err != nil || ok != healthy {
		t.Fatalf("cycle: healthy=%v err=%v; want %v", ok, err, healthy)
	}
}

func TestSignedCycleRetryRestartAndReceipts(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult = "error"
	expectCycle(t, r, true, false)
	if len(g.reports) != 1 || g.reports[0]["failures"] != "1" || g.reports[0]["healthy"] != "false" || g.reports[0]["source"] != "sqlite" {
		t.Fatalf("health %+v", g.reports)
	}
	if stateScalar[int](t, f.state, "SELECT attempts FROM cancellations") != 1 || stateScalar[float64](t, f.state, "SELECT next_at FROM cancellations") != 15 {
		t.Fatal("retry schedule")
	}
	g.now = 14
	expectCycle(t, r, true, false)
	if g.cancelCalls != 1 {
		t.Fatal("retried before deadline")
	}
	if err := f.state.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := OpenJournal(t.Context(), f.statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r.state = db
	g.now = 15
	g.cancelResult = "closed"
	expectCycle(t, r, true, true)
	if stateScalar[int](t, db, "SELECT count(*) FROM epoch_receipts WHERE outcome='closed'") != 1 || stateScalar[float64](t, db, "SELECT last_success FROM health") != 15 {
		t.Fatal("missing durable receipt or last_success")
	}
	g.now = 30
	expectCycle(t, r, true, true)
	if g.cancelCalls != 2 {
		t.Fatal("resent an acknowledged payment")
	}
	g.gen = strings.Repeat("b", 32)
	g.now = 60
	expectCycle(t, r, true, true)
	if g.cancelCalls != 3 || stateScalar[int](t, db, "SELECT count(*) FROM epoch_receipts") != 2 {
		t.Fatal("new gateway generation did not replay")
	}
}

func TestDispatchRechecksLaterMerchantPayments(t *testing.T) {
	f := newCommerceFixture(t)
	for i := 1; i <= 4; i++ {
		f.add(t, i)
	}
	sourceExec(t, f.merchant, "UPDATE payments SET status='success',paid_at='2026-01-01',exception_code='closed_order_payment_succeeded',updated_at='2026-01-02' WHERE id IN (3,4)")
	r, g := newBridge(t, f)
	g.onCall = func(path string, body map[string]any) {
		if path == "cancel-transaction" && (body["trade_id"] == "trade1" || body["trade_id"] == "trade3") {
			sourceExec(t, f.merchant, "UPDATE orders SET status='completed' WHERE id IN (2,4)")
		}
	}
	expectCycle(t, r, true, false)
	if g.cancelCalls != 2 || stateScalar[string](t, f.state, "SELECT outcome FROM cancellations WHERE payment_id=2") != "merchant_changed" ||
		stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies WHERE payment_id=4") != "source_review" {
		t.Fatal("stale identity dispatched or prior evidence lost")
	}
	if g.reports[0]["conflicts"] != "1" || g.reports[0]["pending"] != "1" {
		t.Fatal(g.reports)
	}
	g.onCall = nil
	// A gateway refund alone cannot replace a missing merchant receipt.
	g.reviewStatus, g.refunded = "refund_recorded", true
	if err := r.ReviewConflict(t.Context(), "trade4", "receipt unavailable"); err == nil ||
		stateScalar[int](t, f.state, "SELECT count(*) FROM conflict_reviews") != 0 {
		t.Fatal("cleared source review without matching merchant evidence")
	}
	g.reviewStatus, g.refunded = "none", false
	sourceExec(t, f.merchant, "UPDATE orders SET status='canceled' WHERE id=4")
	sourceExec(t, f.merchant, "UPDATE payments SET updated_at='2026-01-03' WHERE id=4")
	g.now = 100
	expectCycle(t, r, true, false)
	if stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies WHERE payment_id=4") != "awaiting_funds" {
		t.Fatal("restored source evidence did not requeue")
	}
	g.reviewStatus, g.refunded = "refund_recorded", true
	if err := r.ReviewConflict(t.Context(), "trade4", "matched restored merchant receipt with refund"); err != nil {
		t.Fatal(err)
	}
	if stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies WHERE payment_id=4") != "reviewed_conflict" {
		t.Fatal("restored source conflict did not close after review")
	}
}

func TestDispatchCannotAcknowledgeRecoveryOverNewMerchantReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, trigger string
		id            int
	}{
		{"during cancellation", "trade1", 1},
		{"waiting for dispatch", "trade1", 2},
		{"during a later cancellation", "trade2", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			f.add(t, 2)
			r, g := newBridge(t, f)
			// Both discovery cursors have passed the payment. Its receipt
			// arrives while one of the cancellation requests is on the wire.
			g.onCall = func(path string, body map[string]any) {
				if path == "cancel-transaction" && body["trade_id"] == tc.trigger {
					g.onCall = nil
					sourceExec(t, f.merchant, "UPDATE payments SET status='success',paid_at='2026-01-02',exception_code='closed_order_payment_succeeded',updated_at='2026-01-02' WHERE id=?", tc.id)
				}
			}
			expectCycle(t, r, true, false)
			if g.reports[0]["healthy"] != "false" || g.reports[0]["replay_complete"] != "false" || g.reports[0]["pending"] != "1" {
				t.Fatalf("premature recovery report: %+v", g.reports)
			}
			if got := stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies"); got != "awaiting_funds" {
				t.Fatalf("new receipt outcome = %q", got)
			}
			g.now += 10
			g.reviewStatus, g.refunded = "refund_recorded", true
			expectCycle(t, r, true, false)
			trade := stateScalar[string](t, f.state, "SELECT trade_id FROM payment_anomalies")
			if err := r.ReviewConflict(t.Context(), trade, "checked late receipt"); err != nil {
				t.Fatal(err)
			}
			g.now += 10
			expectCycle(t, r, true, true)
		})
	}
}

func TestClosedPaymentUpdatedInPlaceBlocksNextHeartbeat(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	sourceExec(t, f.merchant, "UPDATE payments SET updated_at='2026-11-17T15:17:17Z'")
	r, g := newBridge(t, f)
	expectCycle(t, r, true, true)
	if g.cancelCalls != 1 || stateScalar[string](t, f.state, "SELECT outcome FROM cancellations") != "closed" {
		t.Fatal("original cancellation was not completed")
	}
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at=updated_at,
		exception_code='closed_order_payment_succeeded'`)
	g.now++
	expectCycle(t, r, true, false)
	if g.reports[1]["pending"] != "1" || stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "awaiting_funds" {
		t.Fatal("unchanged timestamp concealed a late payment", g.reports)
	}
}

func TestDispatchKeepsCancellationPendingIfLateReceiptCannotBeSaved(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	sourceExec(t, f.merchant, "UPDATE payments SET updated_at='2026-01-02'")
	r, g := newBridge(t, f)
	sourceExec(t, f.state, "CREATE TRIGGER fail_receipt BEFORE INSERT ON payment_anomalies BEGIN SELECT RAISE(ABORT, 'cannot save receipt'); END")
	g.onCall = func(path string, _ map[string]any) {
		if path == "cancel-transaction" {
			g.onCall = nil
			// A second update in the same timestamp bucket is behind the cursor.
			sourceExec(t, f.merchant, "UPDATE payments SET status='success',paid_at='2026-01-02',exception_code='closed_order_payment_succeeded'")
		}
	}
	if ok, err := r.Cycle(t.Context(), true); ok || err == nil || !strings.Contains(err.Error(), "cannot save receipt") {
		t.Fatalf("receipt write failure: healthy=%v err=%v", ok, err)
	}
	if stateScalar[int](t, f.state, "SELECT count(*) FROM cancellations WHERE outcome='queued'") != 1 ||
		stateScalar[int](t, f.state, "SELECT count(*) FROM epoch_receipts") != 0 {
		t.Error("cancellation committed without recording the late receipt")
	}
	sourceExec(t, f.state, "DROP TRIGGER fail_receipt")
	g.now++
	expectCycle(t, r, true, false)
	if g.reports[1]["pending"] != "1" || stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "awaiting_funds" {
		t.Fatal("lost late receipt before the next background audit")
	}
}

func TestDispatchRequeuesReplacementMerchantIdentity(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.onCall = func(path string, _ map[string]any) {
		if path == "cancel-transaction" {
			g.onCall = nil
			sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='replacement'")
		}
	}
	expectCycle(t, r, true, false)
	if stateScalar[int](t, f.state, "SELECT count(*) FROM cancellations WHERE trade_id='replacement' AND outcome='queued'") != 1 ||
		stateScalar[int](t, f.state, "SELECT count(*) FROM cancellations WHERE trade_id='trade1'") != 0 {
		t.Fatal("new cancellation identity was skipped")
	}
	g.now++
	expectCycle(t, r, true, true)
	if g.cancelCalls != 2 {
		t.Fatalf("cancel calls = %d", g.cancelCalls)
	}
	if stateScalar[int](t, f.state, "SELECT count(*) FROM cancellations WHERE trade_id='replacement' AND outcome='closed'") != 1 {
		t.Fatal("did not close the current identity")
	}
}

func TestMerchantIdentityRewriteCarriesEveryUnresolvedQueueState(t *testing.T) {
	for _, tc := range []struct {
		name, table, outcome, want string
		anomaly                    bool
	}{
		{"paid conflict cancellation", "cancellations", "paid_conflict", "paid_conflict", false},
		{"missing gateway cancellation", "cancellations", "missing_gateway", "missing_gateway", false},
		{"source review anomaly", "payment_anomalies", "source_review", "paid_conflict", true},
		{"awaiting funds anomaly", "payment_anomalies", "awaiting_funds", "awaiting_funds", true},
		{"paid conflict anomaly", "payment_anomalies", "paid_conflict", "paid_conflict", true},
		{"missing gateway anomaly", "payment_anomalies", "missing_gateway", "missing_gateway", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommerceFixture(t)
			r, g := newBridge(t, f)
			if err := r.checkGeneration(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.add(t, 1)
			if tc.anomaly {
				sourceExec(t, f.merchant, "UPDATE payments SET status='success',paid_at='2026-01-01',exception_code='closed_order_payment_succeeded',updated_at='2026-01-02' WHERE id=1")
			}
			if tc.anomaly {
				sourceExec(t, f.state, `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at,exception_code,paid_at)
					VALUES(?,1,'old-trade','old-order',?,0,0,10,'closed_order_payment_succeeded','2026-01-01')`, fixtureGateway, tc.outcome)
			} else {
				sourceExec(t, f.state, `INSERT INTO cancellations(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at)
					VALUES(?,1,'old-trade','old-order',?,0,0,10)`, fixtureGateway, tc.outcome)
			}
			sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='new-trade',gateway_order_no='new-order' WHERE id=1")
			if tc.anomaly {
				g.cancelResult = "closed"
				g.reviewStatus = "none"
				g.refunded = false
			} else {
				g.refunded = true
			}
			ok, err := r.Cycle(t.Context(), true)
			if err != nil {
				t.Fatal(err)
			}
			gotCurrent := stateScalar[string](t, f.state, "SELECT outcome FROM "+tc.table+" WHERE trade_id='new-trade' AND order_id='new-order'")
			if gotCurrent != tc.want {
				t.Fatalf("current merchant identity outcome = %q, want %q", gotCurrent, tc.want)
			}
			if stateScalar[int](t, f.state, "SELECT count(*) FROM "+tc.table+" WHERE trade_id='old-trade' AND order_id='old-order'") != 0 {
				t.Fatal("stale merchant identity remained in the active journal")
			}
			if stateScalar[int](t, f.state, "SELECT count(*) FROM superseded_tasks WHERE gateway=? AND payment_id=1 AND kind=? AND trade_id='old-trade' AND order_id='old-order' AND outcome=?", fixtureGateway, map[bool]string{true: "anomaly", false: "cancellation"}[tc.anomaly], tc.outcome) != 1 {
				t.Fatal("stale identity audit was not preserved")
			}
			status, err := statusSnapshot(t.Context(), f.state, fixtureGateway, 20)
			wantPending, wantFailures, wantMissing := int64(0), int64(0), int64(0)
			wantOK := false
			wantConflicts := int64(0)
			switch tc.want {
			case "awaiting_funds":
				wantPending = 1
			case "missing_gateway":
				wantFailures = 1
				if !tc.anomaly {
					wantMissing = 1
				}
			case "paid_conflict":
				wantConflicts = 1
			}
			if ok != wantOK || err != nil || status.Pending != wantPending || status.Failures != wantFailures || status.Missing != wantMissing || status.Conflicts != wantConflicts || status.ReplayComplete != wantOK {
				t.Fatalf("stale identity blocked health: %+v err=%v", status, err)
			}
		})
	}
}

func TestMerchantIdentityRewriteMovesWithdrawnAnomalyToCancellationLane(t *testing.T) {
	f := newCommerceFixture(t)
	r, _ := newBridge(t, f)
	if err := r.checkGeneration(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.add(t, 1)
	sourceExec(t, f.state, `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at,exception_code,paid_at)
		VALUES(?,1,'old-trade','old-order','awaiting_funds',0,0,10,'closed_order_payment_succeeded','2026-01-01')`, fixtureGateway)
	sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='new-trade',gateway_order_no='new-order' WHERE id=1")
	expectCycle(t, r, true, true)
	if stateScalar[int](t, f.state, "SELECT count(*) FROM payment_anomalies") != 0 ||
		stateScalar[int](t, f.state, "SELECT count(*) FROM cancellations WHERE trade_id='new-trade' AND outcome='closed'") != 1 {
		t.Fatal("withdrawn anomaly did not converge in the current cancellation lane")
	}
	if stateScalar[int](t, f.state, `SELECT count(*) FROM superseded_tasks WHERE gateway=? AND payment_id=1
		AND kind='anomaly' AND trade_id='old-trade' AND outcome='awaiting_funds'`, fixtureGateway) != 1 {
		t.Fatal("superseded anomaly evidence was not preserved")
	}
}

func TestMerchantLaneChangeReplacesSupersededEvidence(t *testing.T) {
	t.Run("ordinary conflict becomes a reviewable anomaly", func(t *testing.T) {
		f := newCommerceFixture(t)
		f.add(t, 1)
		sourceExec(t, f.state, `INSERT INTO cancellations(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at)
			VALUES(?,1,'trade1','order1','paid_conflict',0,0,10)`, fixtureGateway)
		sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
			exception_code='closed_order_payment_succeeded',updated_at='2026-01-03' WHERE id=1`)
		r, g := newBridge(t, f)
		g.cancelResult = "paid_conflict"
		if err := r.checkGeneration(t.Context()); err != nil {
			t.Fatal(err)
		}
		expectCycle(t, r, true, false)
		if stateScalar[int](t, f.state, "SELECT count(*) FROM cancellations") != 0 ||
			stateScalar[int](t, f.state, "SELECT count(*) FROM payment_anomalies WHERE trade_id='trade1' AND outcome='paid_conflict'") != 1 ||
			stateScalar[int](t, f.state, `SELECT count(*) FROM superseded_tasks WHERE gateway=? AND payment_id=1
				AND kind='cancellation' AND outcome='paid_conflict'`, fixtureGateway) != 1 {
			t.Fatal("the current anomaly did not replace the old cancellation lane")
		}
		g.reviewStatus, g.refunded = "refund_recorded", true
		if err := r.ReviewConflict(t.Context(), "trade1", "verified refunded receipt"); err != nil {
			t.Fatal(err)
		}
		expectCycle(t, r, true, true)
	})
}

func TestReviewBeforeAnomalyDiscoverySurvivesCrossLaneMigration(t *testing.T) {
	for _, tc := range []struct {
		name, cancelResult string
	}{
		{"paid conflict", "paid_conflict"},
		{"closed", "closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			r, g := newBridge(t, f)
			g.cancelResult = "paid_conflict"
			expectCycle(t, r, true, false)
			g.cancelResult = tc.cancelResult
			sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-02',
				exception_code='closed_order_payment_succeeded',updated_at='2026-01-03' WHERE id=1`)
			if stateScalar[int](t, f.state, "SELECT count(*) FROM payment_anomalies") != 0 {
				t.Fatal("anomaly was expected to remain undiscovered until after review")
			}
			g.reviewStatus, g.refunded = "refund_recorded", true
			if err := r.ReviewConflict(t.Context(), "trade1", "verified the late receipt and refund"); err != nil {
				t.Fatal(err)
			}
			g.now += 10
			expectCycle(t, r, true, true)
			if got := stateScalar[string](t, f.state, `SELECT outcome FROM payment_anomalies
				WHERE payment_id=1 AND trade_id='trade1' AND order_id='order1'
				AND exception_code='closed_order_payment_succeeded' AND paid_at='2026-01-02'`); got != "reviewed_conflict" {
				t.Fatalf("current receipt lost its review during cross-lane migration: %q", got)
			}
			status, err := statusSnapshot(t.Context(), f.state, fixtureGateway, float64(g.now))
			if err != nil || !status.ReplayComplete || status.Conflicts != 0 || status.Pending != 0 {
				t.Fatalf("reviewed receipt re-blocked recovery: %+v err=%v", status, err)
			}
		})
	}
}

func TestReviewedReceiptDoesNotProtectAChangedReceipt(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult = "paid_conflict"
	expectCycle(t, r, true, false)
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-02',
		exception_code='closed_order_payment_succeeded',updated_at='2026-01-03' WHERE id=1`)
	g.reviewStatus, g.refunded = "refund_recorded", true
	if err := r.ReviewConflict(t.Context(), "trade1", "verified the original receipt and refund"); err != nil {
		t.Fatal(err)
	}
	sourceExec(t, f.merchant, `UPDATE payments SET paid_at='2026-01-04',updated_at='2026-01-05' WHERE id=1`)
	g.now += 10
	expectCycle(t, r, true, false)
	if got := stateScalar[string](t, f.state, `SELECT outcome FROM payment_anomalies
		WHERE payment_id=1 AND trade_id='trade1' AND order_id='order1'
		AND exception_code='closed_order_payment_succeeded' AND paid_at='2026-01-04'`); got != "paid_conflict" {
		t.Fatalf("changed receipt inherited the old review: %q", got)
	}
	if stateScalar[int](t, f.state, `SELECT count(*) FROM superseded_tasks
		WHERE payment_id=1 AND kind='anomaly' AND paid_at='2026-01-02' AND outcome='reviewed_conflict'`) != 1 {
		t.Fatal("superseded review evidence was not retained")
	}
}

func TestMerchantIdentityRewriteCarriesConflictUntilCurrentReview(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		anomaly       bool
		gatewayState  string
		reviewStatus  string
		refunded      bool
		wantOutcome   string
	}{
		{"current paid cancellation", "paid_conflict", false, "closed", "refund_recorded", true, "paid_conflict"},
		{"current receipt remains refunded", "source_review", true, "closed", "refund_recorded", true, "paid_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommerceFixture(t)
			r, g := newBridge(t, f)
			if err := r.checkGeneration(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.add(t, 1)
			if tc.anomaly {
				sourceExec(t, f.merchant, "UPDATE payments SET status='success',paid_at='2026-01-01',exception_code='closed_order_payment_succeeded',updated_at='2026-01-02' WHERE id=1")
			}
			table := "payment_anomalies"
			if !tc.anomaly {
				table = "cancellations"
			}
			sourceTable := table
			if tc.anomaly {
				sourceExec(t, f.state, `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at,exception_code,paid_at)
					VALUES(?,1,'old-trade','old-order',?,0,0,10,'closed_order_payment_succeeded','2026-01-01')`, fixtureGateway, tc.outcome)
			} else {
				sourceExec(t, f.state, `INSERT INTO cancellations(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at)
					VALUES(?,1,'old-trade','old-order',?,0,0,10)`, fixtureGateway, tc.outcome)
			}
			sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='new-trade',gateway_order_no='new-order',updated_at='2026-01-03' WHERE id=1")
			g.cancelResult, g.reviewStatus, g.refunded = tc.gatewayState, tc.reviewStatus, tc.refunded
			if !tc.anomaly {
				g.cancelResult = "paid_conflict"
			}
			ok, err := r.Cycle(t.Context(), true)
			if err != nil {
				t.Fatal(err)
			}
			got := stateScalar[string](t, f.state, "SELECT outcome FROM "+sourceTable+" WHERE trade_id='new-trade'")
			if got != tc.wantOutcome {
				t.Fatalf("current identity lost unresolved evidence: %q, want %q", got, tc.wantOutcome)
			}
			if got != "reviewed_conflict" && ok {
				t.Fatal("unreviewed merchant conflict reported healthy")
			}
			g.cancelResult = "paid_conflict"
			if err := r.ReviewConflict(t.Context(), "new-trade", "verified current identity and refund"); err != nil {
				t.Fatal(err)
			}
			if got := stateScalar[string](t, f.state, "SELECT outcome FROM "+sourceTable+" WHERE trade_id='new-trade'"); got != "reviewed_conflict" {
				t.Fatalf("current identity was not reviewed: %q", got)
			}
			g.now++
			expectCycle(t, r, true, true)
			if stateScalar[int](t, f.state, "SELECT count(*) FROM conflict_reviews WHERE trade_id='new-trade' AND generation=?", g.gen) != 1 {
				t.Fatal("current review audit was not retained")
			}
		})
	}
}

func TestMerchantIdentityRewriteRequiresReviewAgainInNewGeneration(t *testing.T) {
	f := newCommerceFixture(t)
	r, g := newBridge(t, f)
	if err := r.checkGeneration(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.add(t, 1)
	sourceExec(t, f.state, `INSERT INTO cancellations(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at)
		VALUES(?,1,'old-trade','old-order','paid_conflict',0,0,10)`, fixtureGateway)
	sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='new-trade',gateway_order_no='new-order' WHERE id=1")
	g.cancelResult = "paid_conflict"
	g.reviewStatus, g.refunded = "refund_recorded", true
	expectCycle(t, r, true, false)
	if err := r.ReviewConflict(t.Context(), "new-trade", "reviewed current identity"); err != nil {
		t.Fatal(err)
	}
	g.gen = strings.Repeat("b", 32)
	g.now++
	expectCycle(t, r, true, false)
	if got := stateScalar[string](t, f.state, "SELECT outcome FROM cancellations WHERE trade_id='new-trade'"); got != "paid_conflict" {
		t.Fatalf("prior-generation review survived recovery: %q", got)
	}
	g.reviewStatus, g.refunded = "none", false
	if err := r.ReviewConflict(t.Context(), "new-trade", "unverified later generation"); err == nil {
		t.Fatal("accepted an unverified review after recovery")
	}
	g.reviewStatus, g.refunded = "refund_recorded", true
	if err := r.ReviewConflict(t.Context(), "new-trade", "reviewed later generation"); err != nil {
		t.Fatal(err)
	}
	g.now++
	expectCycle(t, r, true, true)
	if stateScalar[int](t, f.state, "SELECT count(*) FROM conflict_reviews WHERE trade_id='new-trade'") != 2 {
		t.Fatal("later generation review audit missing")
	}
}

func TestReviewedAnomalyIdentityRewriteDoesNotReplayTheOldTask(t *testing.T) {
	f := newCommerceFixture(t)
	r, g := newBridge(t, f)
	if err := r.checkGeneration(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.add(t, 1)
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
		exception_code='closed_order_payment_succeeded',updated_at='2026-01-02' WHERE id=1`)
	sourceExec(t, f.state, `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at,exception_code,paid_at,checked_generation)
		VALUES(?,1,'trade1','order1','reviewed_conflict',0,0,10,'closed_order_payment_succeeded','2026-01-01',?)`,
		fixtureGateway, g.gen)
	sourceExec(t, f.merchant, `UPDATE payments SET provider_ref='new-trade',gateway_order_no='new-order',updated_at='2026-01-03' WHERE id=1`)
	g.reviewStatus, g.refunded = "none", false
	if ok, err := r.Cycle(t.Context(), true); err != nil || ok {
		t.Fatalf("identity rewrite cycle: healthy=%v err=%v", ok, err)
	}
	if got := stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies WHERE payment_id=1"); got != "awaiting_funds" {
		t.Fatalf("new merchant identity outcome = %q", got)
	}
	if stateScalar[int](t, f.state, "SELECT count(*) FROM payment_anomalies WHERE trade_id='trade1' OR outcome='source_review'") != 0 ||
		stateScalar[int](t, f.state, `SELECT count(*) FROM superseded_tasks WHERE gateway=? AND payment_id=1
			AND trade_id='trade1' AND order_id='order1' AND outcome='reviewed_conflict'`, fixtureGateway) != 1 {
		t.Fatal("reviewed anomaly remained active or lost its superseded audit")
	}
	g.gen = strings.Repeat("b", 32)
	g.now++
	if ok, err := r.Cycle(t.Context(), true); err != nil || ok {
		t.Fatalf("new-generation cycle: healthy=%v err=%v", ok, err)
	}
	status, err := statusSnapshot(t.Context(), f.state, fixtureGateway, 20)
	if err != nil || status.Conflicts != 0 || status.ReplayComplete ||
		stateScalar[int](t, f.state, "SELECT count(*) FROM payment_anomalies WHERE trade_id='trade1' OR outcome='source_review'") != 0 {
		t.Fatalf("old reviewed anomaly blocked recovery: status=%+v err=%v", status, err)
	}
}

func TestReviewedMissingAnomalyIdentityRewriteDoesNotReplayTheOldTask(t *testing.T) {
	f := newCommerceFixture(t)
	r, g := newBridge(t, f)
	if err := r.checkGeneration(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.add(t, 1)
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
		exception_code='closed_order_payment_succeeded',updated_at='2026-01-02' WHERE id=1`)
	sourceExec(t, f.state, `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at,exception_code,paid_at,checked_generation)
		VALUES(?,1,'trade1','order1','reviewed_missing',0,0,10,'closed_order_payment_succeeded','2026-01-01',?)`,
		fixtureGateway, g.gen)
	sourceExec(t, f.merchant, `UPDATE payments SET provider_ref='new-trade',gateway_order_no='new-order',updated_at='2026-01-03' WHERE id=1`)
	g.reviewStatus, g.refunded = "none", false
	expectCycle(t, r, true, false)
	if got := stateScalar[string](t, f.state,
		"SELECT outcome FROM payment_anomalies WHERE trade_id='new-trade' AND order_id='new-order'"); got != "awaiting_funds" {
		t.Fatalf("new merchant identity outcome = %q", got)
	}
	if stateScalar[int](t, f.state, "SELECT count(*) FROM payment_anomalies WHERE trade_id='trade1' OR outcome='source_review'") != 0 ||
		stateScalar[int](t, f.state, `SELECT count(*) FROM superseded_tasks WHERE gateway=? AND payment_id=1
			AND trade_id='trade1' AND order_id='order1' AND outcome='reviewed_missing'`, fixtureGateway) != 1 {
		t.Fatal("reviewed missing anomaly remained active or lost its superseded audit")
	}
	g.gen = strings.Repeat("b", 32)
	g.now++
	expectCycle(t, r, true, false)
	status, err := statusSnapshot(t.Context(), f.state, fixtureGateway, 20)
	if err != nil || status.Conflicts != 0 ||
		stateScalar[int](t, f.state, "SELECT count(*) FROM payment_anomalies WHERE trade_id='trade1' OR outcome='source_review'") != 0 {
		t.Fatalf("old reviewed missing anomaly blocked recovery: status=%+v err=%v", status, err)
	}
}

func TestDispatchStopsBatchWhenGenerationChanges(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	f.add(t, 2)
	r, g := newBridge(t, f)
	g.onCall = func(path string, _ map[string]any) {
		if path == "cancel-transaction" {
			sourceExec(t, f.state, "UPDATE gateway_epochs SET generation=?,scanned=0", strings.Repeat("c", 32))
		}
	}
	if ok, err := r.Cycle(t.Context(), true); ok || err == nil {
		t.Fatal("accepted a batch from a previous generation")
	}
	if g.cancelCalls != 1 || stateScalar[int](t, f.state, "SELECT count(*) FROM cancellations WHERE outcome='queued'") != 2 {
		t.Fatalf("continued stale batch after generation changed: %d calls", g.cancelCalls)
	}
}

func TestMissingConfirmationsRestartOnErrorAndRecovery(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult = "missing_gateway"
	for _, tc := range []struct {
		at       int64
		response string
		streak   int
	}{{10, "missing_gateway", 1}, {15, "error", 0}, {25, "missing_gateway", 1}, {45, "missing_gateway", 2}} {
		g.now = tc.at
		g.cancelResult = tc.response
		expectCycle(t, r, true, false)
		if got := stateScalar[int](t, f.state, "SELECT missing_streak FROM cancellations"); got != tc.streak {
			t.Fatalf("at %d streak %d", tc.at, got)
		}
	}
	g.gen = strings.Repeat("b", 32)
	for i, at := range []int64{46, 51, 61} {
		g.now = at
		expectCycle(t, r, true, false)
		if stateScalar[int](t, f.state, "SELECT missing_streak FROM cancellations") != i+1 {
			t.Fatal("old streak crossed generation")
		}
	}
	if stateScalar[string](t, f.state, "SELECT outcome FROM cancellations") != "missing_gateway" || g.reports[len(g.reports)-1]["missing"] != "1" {
		t.Fatal("missing gateway not visible")
	}
	if err := r.ReviewMissing(t.Context(), "trade1", "operator verified merchant"); err != nil {
		t.Fatal(err)
	}
	if err := r.ReviewMissing(t.Context(), "trade1", "duplicate review"); err == nil {
		t.Fatal("duplicate audit")
	}
	if stateScalar[int](t, f.state, "SELECT count(*) FROM missing_reviews WHERE generation=?", g.gen) != 1 {
		t.Fatal("missing audit")
	}
	g.now++
	expectCycle(t, r, true, true)
	g.gen = strings.Repeat("c", 32)
	if err := r.checkGeneration(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Preserve a terminal old result until durable discovery reaches it.
	sourceExec(t, f.state, "UPDATE cancellations SET outcome='missing_gateway'")
	if err := r.ReviewMissing(t.Context(), "trade1", "stale missing receipt"); err == nil {
		t.Fatal("used a missing receipt from a previous generation")
	}
	g.now++
	expectCycle(t, r, true, false)
	if stateScalar[int](t, f.state, "SELECT attempts FROM cancellations") != 1 {
		t.Fatal("receipt did not restart confirmation")
	}
}

func TestMissingReviewPreservesReceiptsFromEarlierGenerations(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.gen = strings.Repeat("b", 32)
	g.cancelResult = "missing_gateway"
	for _, at := range []int64{10, 15, 25, 45} {
		g.now = at
		expectCycle(t, r, true, false)
	}
	if got := stateScalar[int](t, f.state, "SELECT missing_streak FROM cancellations"); got != 3 {
		t.Fatalf("missing confirmation streak = %d", got)
	}
	earlier := strings.Repeat("a", 32)
	sourceExec(t, f.state, "INSERT INTO epoch_receipts VALUES(?,1,'trade1','order1',?,'closed',9)", fixtureGateway, earlier)

	g.now = 46
	if err := r.ReviewMissing(t.Context(), "trade1", "operator verified merchant"); err != nil {
		t.Fatal(err)
	}
	if got := stateScalar[string](t, f.state, "SELECT outcome FROM epoch_receipts WHERE generation=?", earlier); got != "closed" {
		t.Fatalf("earlier generation receipt was rewritten to %q", got)
	}
	if got := stateScalar[float64](t, f.state, "SELECT updated_at FROM epoch_receipts WHERE generation=?", earlier); got != 9 {
		t.Fatalf("earlier generation receipt timestamp changed to %v", got)
	}
	if got := stateScalar[string](t, f.state, "SELECT outcome FROM epoch_receipts WHERE generation=?", g.gen); got != "reviewed_missing" {
		t.Fatalf("current generation receipt outcome = %q", got)
	}
}

func TestMissingGatewayAnomalyRemainsVisibleAndRequeuesForANewGeneration(t *testing.T) {
	f := newCommerceFixture(t)
	r, g := newBridge(t, f)
	if err := r.checkGeneration(t.Context()); err != nil {
		t.Fatal(err)
	}
	sourceExec(t, f.state, `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,exception_code,paid_at,outcome,attempts,next_at,updated_at)
		VALUES(?,1,'trade1','order1','closed_order_payment_succeeded','2026-01-01','missing_gateway',3,0,10)`, fixtureGateway)
	status, err := statusSnapshot(t.Context(), f.state, fixtureGateway, 20)
	if err != nil || status.Failures != 1 || status.Pending != 0 || status.ReplayComplete {
		t.Fatalf("terminal anomaly was hidden from health: %+v err=%v", status, err)
	}
	g.gen = strings.Repeat("b", 32)
	if err := r.checkGeneration(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies"); got != "queued" {
		t.Fatalf("new generation kept stale missing_gateway outcome %q", got)
	}
}

func TestReviewMissingClosesCarriedAnomaly(t *testing.T) {
	f := newCommerceFixture(t)
	r, g := newBridge(t, f)
	if err := r.checkGeneration(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.add(t, 1)
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
		exception_code='closed_order_payment_succeeded',updated_at='2026-01-02' WHERE id=1`)
	sourceExec(t, f.state, `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at,exception_code,paid_at,checked_generation)
		VALUES(?,1,'old-trade','old-order','missing_gateway',3,0,10,'closed_order_payment_succeeded','2026-01-01',?)`,
		fixtureGateway, strings.Repeat("a", 32))
	sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='new-trade',gateway_order_no='new-order' WHERE id=1")
	g.cancelResult = "closed"
	g.reviewStatus, g.refunded = "none", false
	expectCycle(t, r, true, false)
	if got := stateScalar[string](t, f.state,
		"SELECT outcome FROM payment_anomalies WHERE trade_id='new-trade' AND order_id='new-order'"); got != "missing_gateway" {
		t.Fatalf("carried anomaly outcome = %q", got)
	}

	// A canceled order can still have a late receipt. A missing-order
	// review must never bypass the separate refund review.
	for _, status := range []string{"none", "pending", "recheck_required", "refund_recorded"} {
		g.reviewStatus, g.refunded = status, status == "refund_recorded"
		if err := r.ReviewMissing(t.Context(), "new-trade", "verify prior missing result"); err == nil ||
			sourceCount(t, f.state, "SELECT count(*) FROM missing_reviews") != 0 ||
			stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "missing_gateway" {
			t.Fatalf("accepted a missing-order review despite gateway receipt status %q", status)
		}
	}
	g.cancelResult, g.reviewStatus, g.refunded = "missing_gateway", "none", false
	if err := r.ReviewMissing(t.Context(), "new-trade", "verified missing gateway record"); err != nil {
		t.Fatal(err)
	}
	if got := stateScalar[string](t, f.state,
		"SELECT outcome FROM payment_anomalies WHERE trade_id='new-trade' AND order_id='new-order'"); got != "reviewed_missing" {
		t.Fatalf("reviewed anomaly outcome = %q", got)
	}
	if stateScalar[int](t, f.state,
		"SELECT count(*) FROM missing_reviews WHERE trade_id='new-trade' AND generation=?", g.gen) != 1 {
		t.Fatal("anomaly missing review audit is absent")
	}
	if got := stateScalar[string](t, f.state,
		"SELECT outcome FROM epoch_receipts WHERE payment_id=1 AND trade_id='new-trade' AND generation=?", g.gen); got != "reviewed_missing" {
		t.Fatalf("current generation receipt = %q", got)
	}

	g.gen, g.now = strings.Repeat("b", 32), 20
	g.cancelResult, g.reviewStatus = "missing_gateway", "none"
	expectCycle(t, r, true, false)
	if got := stateScalar[string](t, f.state,
		"SELECT outcome FROM payment_anomalies WHERE trade_id='new-trade' AND order_id='new-order'"); got != "awaiting_funds" {
		t.Fatalf("reviewed anomaly was not reconsidered in a new generation: %q", got)
	}
}

func TestAwaitingFundsBacksOffWithoutClearingRecoveryHold(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
		exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'`)
	r, g := newBridge(t, f)
	for _, tc := range []struct {
		at    int64
		calls int
	}{{10, 1}, {14, 1}, {15, 2}, {20, 2}, {25, 3}} {
		g.now = tc.at
		expectCycle(t, r, true, false)
		if g.cancelCalls != tc.calls || g.reports[len(g.reports)-1]["pending"] != "1" {
			t.Fatalf("at %d: calls=%d, want %d, report=%v", tc.at, g.cancelCalls, tc.calls, g.reports[len(g.reports)-1])
		}
	}
	// A new generation requires fresh evidence even during backoff.
	g.gen, g.now, g.reviewStatus = strings.Repeat("b", 32), 26, "pending"
	expectCycle(t, r, true, false)
	if g.cancelCalls != 4 || stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "paid_conflict" {
		t.Fatal("backoff delayed recovery replay")
	}
}

func TestSlowDispatchUsesCompletionTimeForRetryBackoff(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult = "error"
	g.onCall = func(path string, _ map[string]any) {
		if path == "cancel-transaction" {
			g.onCall = nil
			g.now = 70
		}
	}
	expectCycle(t, r, true, false)
	if got := stateScalar[float64](t, f.state, "SELECT next_at FROM cancellations"); got != 75 {
		t.Fatalf("retry scheduled from stale cycle start: %v", got)
	}
	g.now = 74
	expectCycle(t, r, true, false)
	if g.cancelCalls != 1 {
		t.Fatal("retried before completion-based backoff expired")
	}
	g.now = 75
	g.cancelResult = "closed"
	expectCycle(t, r, true, true)
	if g.cancelCalls != 2 {
		t.Fatal("did not retry after completion-based backoff")
	}
}

func TestGenerationAndReviewIgnoreStaleHTTPCompletions(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	other := strings.Repeat("b", 32)
	g.onCall = func(path string, _ map[string]any) {
		if path == "cancel-sync-generation" {
			sourceExec(t, f.state, "INSERT INTO gateway_epochs(gateway,generation) VALUES(?,?)", fixtureGateway, other)
		}
	}
	if err := r.checkGeneration(t.Context()); err == nil {
		t.Fatal("slow probe replaced newer generation")
	}
	g.gen = other
	next := strings.Repeat("c", 32)
	g.onCall = func(path string, _ map[string]any) {
		if path == "cancel-transaction" {
			sourceExec(t, f.state, "UPDATE gateway_epochs SET generation=?,scanned=0", next)
		}
	}
	if ok, err := r.Cycle(t.Context(), false); ok || err == nil {
		t.Fatal("stale close was accepted")
	}
	if stateScalar[int](t, f.state, "SELECT count(*) FROM epoch_receipts") != 0 {
		t.Fatal("stale network response persisted")
	}
	g.gen = next
	g.onCall = nil
	g.cancelResult = "missing_gateway"
	for _, at := range []int64{11, 16, 26} {
		g.now = at
		expectCycle(t, r, true, false)
	}
	g.onCall = func(path string, _ map[string]any) {
		if path == "cancel-transaction" {
			sourceExec(t, f.state, "UPDATE cancellations SET outcome='queued'")
		}
	}
	if err := r.ReviewMissing(t.Context(), "trade1", "review after identity changed"); err == nil || stateScalar[int](t, f.state, "SELECT count(*) FROM missing_reviews") != 0 {
		t.Fatal("review overwrote concurrent journal change")
	}
}

func TestUnreportedCycleDetectsRemoteGenerationAndReplaysCancellation(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	expectCycle(t, r, true, true)
	if g.cancelCalls != 1 || len(g.reports) != 1 {
		t.Fatal("initial cycle did not close and report")
	}
	g.gen = strings.Repeat("b", 32)
	g.now = 60
	if ok, err := r.Cycle(t.Context(), false); err != nil || !ok {
		t.Fatalf("unreported recovery cycle: healthy=%v err=%v", ok, err)
	}
	if g.cancelCalls != 2 || len(g.reports) != 1 ||
		stateScalar[string](t, f.state, "SELECT generation FROM gateway_epochs") != g.gen ||
		stateScalar[string](t, f.state, "SELECT outcome FROM cancellations") != "closed" {
		t.Fatal("unreported cycle skipped remote recovery generation or cancellation replay")
	}
}

func TestConflictReviewRequiresCurrentAuditAndIsAtomic(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult = "paid_conflict"
	expectCycle(t, r, true, false)
	if g.reports[0]["conflicts"] != "1" {
		t.Fatal(g.reports)
	}
	if err := r.ReviewConflict(t.Context(), "trade1", "unverified"); err == nil {
		t.Fatal("accepted unverified refund")
	}
	g.refunded = true
	g.reviewStatus = "pending"
	if err := r.ReviewConflict(t.Context(), "trade1", "inconsistent evidence"); err == nil || stateScalar[int](t, f.state, "SELECT count(*) FROM conflict_reviews") != 0 {
		t.Fatal("recorded a review despite contradictory refund evidence")
	}
	g.reviewStatus = "refund_recorded"
	var concurrentErr error
	g.onCall = func(path string, _ map[string]any) {
		if path == "cancellation-review" {
			g.onCall = nil
			concurrentErr = r.ReviewConflict(t.Context(), "trade1", "second reviewer")
		}
	}
	if err := r.ReviewConflict(t.Context(), "trade1", "first reviewer"); err == nil || concurrentErr != nil {
		t.Fatalf("concurrent reviews %v %v", err, concurrentErr)
	}
	if stateScalar[int](t, f.state, "SELECT count(*) FROM conflict_reviews") != 1 || stateScalar[string](t, f.state, "SELECT reason FROM conflict_reviews") != "second reviewer" {
		t.Fatal("review audit duplication")
	}
	expectCycle(t, r, true, true)
	g.gen = strings.Repeat("b", 32)
	g.now++
	expectCycle(t, r, true, false)
	if stateScalar[string](t, f.state, "SELECT outcome FROM cancellations") != "paid_conflict" {
		t.Fatal("refund did not replay in new generation")
	}
	sourceExec(t, f.merchant, "UPDATE orders SET status='completed'")
	if err := r.ReviewConflict(t.Context(), "trade1", "no longer canceled"); err == nil {
		t.Fatal("accepted stale merchant identity")
	}
}

func TestMissingReviewRechecksRemoteGenerationAndMerchant(t *testing.T) {
	for _, change := range []string{"gateway restored", "merchant payment changed"} {
		t.Run(change, func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			r, g := newBridge(t, f)
			g.cancelResult = "missing_gateway"
			for _, at := range []int64{11, 16, 26} {
				g.now = at
				expectCycle(t, r, true, false)
			}
			g.onCall = func(path string, _ map[string]any) {
				if path != "cancel-transaction" {
					return
				}
				if change == "gateway restored" {
					g.gen = strings.Repeat("b", 32)
				} else {
					sourceExec(t, f.merchant, "UPDATE orders SET status='completed' WHERE id=1")
				}
			}
			if err := r.ReviewMissing(t.Context(), "trade1", "verified missing"); err == nil ||
				stateScalar[int](t, f.state, "SELECT count(*) FROM missing_reviews") != 0 ||
				stateScalar[string](t, f.state, "SELECT outcome FROM cancellations") != "missing_gateway" {
				t.Fatal("closed missing review against changed evidence")
			}
		})
	}
}

func TestMissingReviewRejectsMerchantTradeIdentityRewrite(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult = "missing_gateway"
	for _, at := range []int64{11, 16, 26} {
		g.now = at
		expectCycle(t, r, true, false)
	}
	calls := g.cancelCalls
	sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='tradeB',updated_at='2026-01-03' WHERE id=1")
	if err := r.ReviewMissing(t.Context(), "trade1", "review old payment identity"); err == nil {
		t.Fatal("reviewed a missing task with a rewritten merchant trade identity")
	}
	if g.cancelCalls != calls ||
		stateScalar[int](t, f.state, "SELECT count(*) FROM missing_reviews") != 0 ||
		stateScalar[string](t, f.state, "SELECT outcome FROM cancellations") != "missing_gateway" ||
		stateScalar[string](t, f.state, "SELECT trade_id FROM cancellations") != "trade1" {
		t.Fatal("rewritten merchant identity reached gateway, journal, or review audit")
	}
}

func TestConflictReviewRejectsMerchantIdentityRewriteBeforeDispatch(t *testing.T) {
	for _, change := range []string{"provider_ref='tradeB'", "gateway_order_no='orderB'"} {
		t.Run(change, func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			r, g := newBridge(t, f)
			g.cancelResult = "paid_conflict"
			expectCycle(t, r, true, false)
			g.reviewStatus, g.refunded = "refund_recorded", true
			calls := g.cancelCalls
			sourceExec(t, f.merchant, "UPDATE payments SET "+change+",updated_at='2026-01-03' WHERE id=1")
			err := r.ReviewConflict(t.Context(), "trade1", "review original payment")
			if err == nil || g.cancelCalls != calls ||
				sourceCount(t, f.state, "SELECT count(*) FROM conflict_reviews") != 0 ||
				sourceCount(t, f.state, "SELECT count(*) FROM cancellations WHERE trade_id='trade1' AND order_id='order1' AND outcome='paid_conflict'") != 1 {
				t.Fatalf("stale review reached a changed payment: err=%v, cancel calls=%d, want %d", err, g.cancelCalls, calls)
			}
		})
	}
}

func TestConflictReviewRechecksMerchantReceipt(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	sourceExec(t, f.merchant, "UPDATE payments SET status='success',paid_at='2026-01-01',exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'")
	r, g := newBridge(t, f)
	g.cancelResult = "paid_conflict"
	expectCycle(t, r, true, false)
	g.reviewStatus, g.refunded = "refund_recorded", true
	g.onCall = func(path string, _ map[string]any) {
		if path == "cancellation-review" {
			sourceExec(t, f.merchant, "UPDATE payments SET paid_at='2026-01-03'")
		}
	}
	for _, when := range []string{"during gateway request", "before discovery catches up"} {
		if err := r.ReviewConflict(t.Context(), "trade1", "review original receipt"); err == nil ||
			stateScalar[int](t, f.state, "SELECT count(*) FROM conflict_reviews") != 0 ||
			stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "paid_conflict" {
			t.Fatalf("accepted changed receipt %s", when)
		}
		g.onCall = nil
	}
	sourceExec(t, f.merchant, "UPDATE payments SET status='expired',paid_at=NULL,exception_code=''")
	if err := r.ReviewConflict(t.Context(), "trade1", "review withdrawn receipt"); err == nil ||
		stateScalar[int](t, f.state, "SELECT count(*) FROM conflict_reviews") != 0 ||
		stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "paid_conflict" {
		t.Fatal("closed a recorded payment conflict after the merchant withdrew the receipt")
	}
	sourceExec(t, f.merchant, "UPDATE payments SET status='success',paid_at='2026-01-03',exception_code='closed_order_payment_succeeded'")
	g.now = 60
	expectCycle(t, r, true, false)
	if err := r.ReviewConflict(t.Context(), "trade1", "verified updated receipt"); err != nil {
		t.Fatal(err)
	}
	if stateScalar[int](t, f.state, "SELECT count(*) FROM conflict_reviews") != 1 {
		t.Fatal("updated receipt missing its audit")
	}
}

func TestAnomalyAwaitingFundsAndReviewSurviveRestart(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	sourceExec(t, f.merchant, "UPDATE payments SET status='success',paid_at='2026-01-01',exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'")
	expectCycle(t, r, true, false)
	if stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "awaiting_funds" {
		t.Fatal("closed instruction treated as refunded")
	}
	g.now = 15
	g.reviewStatus = "pending"
	expectCycle(t, r, true, false)
	if stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "paid_conflict" {
		t.Fatal("missing conflict")
	}
	g.refunded = true
	g.reviewStatus = "refund_recorded"
	if err := r.ReviewConflict(t.Context(), "trade1", "verified compensation"); err != nil {
		t.Fatal(err)
	}
	g.cancelResult = "closed"
	g.reviewStatus = "none"
	expectCycle(t, r, true, true)
	g.gen = strings.Repeat("b", 32)
	g.now = 100
	g.reviewStatus = "none"
	g.refunded = false
	expectCycle(t, r, true, false)
	if stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "awaiting_funds" {
		t.Fatal("prior-generation review cleared later funds")
	}
	g.now = 105
	g.onCall = func(path string, _ map[string]any) {
		if path == "cancellation-review" {
			sourceExec(t, f.state, "UPDATE payment_anomalies SET outcome='reviewed_conflict'")
		}
	}
	expectCycle(t, r, true, true)
	if stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "reviewed_conflict" {
		t.Fatal("network completion overwrote human review")
	}
}

func TestConflictReviewDoesNotOverwriteUnverifiedAnomalies(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult, g.reviewStatus, g.refunded = "paid_conflict", "refund_recorded", true
	expectCycle(t, r, true, false)
	sourceExec(t, f.state, `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,exception_code,paid_at,outcome,next_at,updated_at)
		VALUES(?,1,'trade1','order1','closed_order_payment_succeeded','2026-01-01','queued',0,10)`, fixtureGateway)
	if err := r.ReviewConflict(t.Context(), "trade1", "review prior conflict"); err == nil ||
		sourceCount(t, f.state, "SELECT count(*) FROM conflict_reviews") != 0 ||
		stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "queued" {
		t.Fatal("review silently cleared an unverified receipt")
	}
}

func TestRewrittenConflictChecksNewIdentityBeforeRecordingEvidence(t *testing.T) {
	for _, table := range []string{"cancellations", "payment_anomalies"} {
		t.Run(table, func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			if table == "payment_anomalies" {
				sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
					exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'`)
			}
			r, g := newBridge(t, f)
			g.cancelResult = "paid_conflict"
			expectCycle(t, r, true, false)
			sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='current',gateway_order_no='new-order',updated_at='2026-01-03'")
			g.onCall = func(path string, body map[string]any) {
				if path == "cancel-transaction" && (body["trade_id"] != "current" || body["order_id"] != "new-order") {
					t.Fatal("sent a superseded cancellation")
				}
			}
			g.now, g.cancelResult = 50, "error"
			expectCycle(t, r, true, false)
			if g.cancelCalls != 2 || sourceCount(t, f.state, "SELECT count(*) FROM epoch_receipts WHERE trade_id='current'") != 0 ||
				sourceCount(t, f.state, "SELECT count(*) FROM payment_anomalies WHERE trade_id='current' AND checked_generation<>''") != 0 {
				t.Fatalf("missing request or premature receipt on a failed recheck, calls=%d", g.cancelCalls)
			}
			if err := f.state.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := OpenJournal(t.Context(), f.statePath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			r.state = db
			g.now, g.cancelResult = 54, "closed"
			expectCycle(t, r, true, false)
			if g.cancelCalls != 2 {
				t.Fatal("restarted before retry deadline")
			}
			for _, at := range []int64{55, 95} {
				g.now = at
				expectCycle(t, r, true, false)
				if g.cancelCalls != 3 || stateScalar[string](t, db, "SELECT outcome FROM "+table) != "paid_conflict" {
					t.Fatalf("lost or repeated the inherited conflict, calls=%d", g.cancelCalls)
				}
			}
			if table == "cancellations" {
				if got := stateScalar[string](t, db, "SELECT outcome FROM epoch_receipts WHERE trade_id='current'"); got != "closed" {
					t.Fatalf("recorded inherited status instead of actual gateway reply: %s", got)
				}
			} else if stateScalar[string](t, db, "SELECT checked_generation FROM payment_anomalies") != g.gen {
				t.Fatal("successful recheck was not recorded")
			}
			g.gen, g.now = strings.Repeat("b", 32), 96
			expectCycle(t, r, true, false)
			if g.cancelCalls != 4 || stateScalar[string](t, db, "SELECT outcome FROM "+table) != "paid_conflict" {
				t.Fatalf("new generation skipped the current identity or lost the hold, calls=%d", g.cancelCalls)
			}
		})
	}
}

func TestRewrittenMissingRequiresFreshGatewayResponse(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult = "missing_gateway"
	for _, at := range []int64{10, 15, 25} {
		g.now = at
		expectCycle(t, r, true, false)
	}
	sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='current',gateway_order_no='new-order',updated_at='2026-01-03'")
	f.discover(t, 50)
	if err := r.ReviewMissing(t.Context(), "current", "cannot use old confirmations"); err == nil || g.cancelCalls != 3 {
		t.Fatal("inherited missing confirmations authorized a premature review")
	}
	g.now, g.cancelResult = 50, "closed"
	expectCycle(t, r, true, false)
	if g.cancelCalls != 4 || stateScalar[string](t, f.state, "SELECT outcome FROM epoch_receipts WHERE trade_id='current'") != "closed" {
		t.Fatal("replacement order was never closed")
	}
	if err := r.ReviewMissing(t.Context(), "current", "confirmed correction with merchant"); err != nil {
		t.Fatal(err)
	}
	g.now++
	expectCycle(t, r, true, true)
}

func TestLateReceiptAfterMissingCancellationStaysPending(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult = "missing_gateway"
	for _, at := range []int64{10, 15, 25} {
		g.now = at
		expectCycle(t, r, true, false)
	}
	sourceExec(t, f.merchant, `UPDATE payments SET provider_ref='current',gateway_order_no='new-order',status='success',
		paid_at='2026-01-01',exception_code='closed_order_payment_succeeded',updated_at='2026-01-03'`)
	g.now = 50
	expectCycle(t, r, true, false)
	if stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "awaiting_funds" ||
		sourceCount(t, f.state, "SELECT count(*) FROM cancellations") != 0 {
		t.Fatal("old missing cancellation hid a new merchant receipt")
	}
	if err := r.ReviewMissing(t.Context(), "current", "no payment at gateway"); err == nil {
		t.Fatal("late merchant receipt was released without checking funds")
	}
	g.now, g.cancelResult, g.reviewStatus = 55, "closed", "pending"
	expectCycle(t, r, true, false)
	if stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "paid_conflict" {
		t.Fatal("later gateway evidence did not open a conflict")
	}
}

func TestLegacyInheritedHoldsAreRecheckedOnce(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	f.add(t, 2)
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
		exception_code='closed_order_payment_succeeded',updated_at='2026-01-03' WHERE id=2`)
	r, g := newBridge(t, f)
	if err := r.checkGeneration(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.discover(t, 10)
	// The old writer recorded a gateway result while moving the hold,
	// without incrementing attempts or checking the new identifiers.
	sourceExec(t, f.state, `ALTER TABLE cancellations DROP COLUMN carried_generation;
		ALTER TABLE payment_anomalies DROP COLUMN carried_generation;
		UPDATE cancellations SET outcome='paid_conflict';
		UPDATE payment_anomalies SET outcome='missing_gateway',checked_generation=(SELECT generation FROM gateway_epochs);
		INSERT INTO epoch_receipts SELECT c.gateway,c.payment_id,c.trade_id,c.order_id,e.generation,c.outcome,10
			FROM cancellations c JOIN gateway_epochs e ON c.gateway=e.gateway;
		INSERT INTO superseded_tasks(gateway,payment_id,kind,trade_id,order_id,outcome,attempts,updated_at,next_at,replaced_at)
			SELECT gateway,payment_id,'cancellation','old1','old1',outcome,1,5,5,10 FROM cancellations
			UNION ALL SELECT gateway,payment_id,'anomaly','old2','old2',outcome,3,5,5,10 FROM payment_anomalies`)
	for range 2 {
		if err := r.state.Close(); err != nil {
			t.Fatal(err)
		}
		db, err := OpenJournal(t.Context(), f.statePath)
		if err != nil {
			t.Fatal(err)
		}
		r.state = db
		expectCycle(t, r, true, false)
		if g.cancelCalls != 2 || stateScalar[string](t, db, "SELECT outcome FROM epoch_receipts") != "closed" ||
			stateScalar[string](t, db, "SELECT outcome FROM cancellations") != "paid_conflict" ||
			stateScalar[string](t, db, "SELECT outcome FROM payment_anomalies") != "missing_gateway" {
			t.Fatalf("legacy holds were lost or not checked exactly once: calls=%d", g.cancelCalls)
		}
	}
	defer r.state.Close()
	g.now, g.reviewStatus = 15, "pending"
	expectCycle(t, r, true, false)
	if stateScalar[string](t, r.state, "SELECT outcome FROM payment_anomalies") != "paid_conflict" {
		t.Fatal("a delayed payment was hidden by a legacy missing anomaly")
	}
}

func TestMissingReviewRechecksReappearingPayment(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult = "missing_gateway"
	for _, at := range []int64{10, 15, 25} {
		g.now = at
		expectCycle(t, r, true, false)
	}
	g.cancelResult, g.reviewStatus = "closed", "pending"
	if err := r.ReviewMissing(t.Context(), "trade1", "order reappeared with a deposit"); err == nil ||
		sourceCount(t, f.state, "SELECT count(*) FROM missing_reviews") != 0 {
		t.Fatal("a gateway deposit was closed as a missing order")
	}
}

func TestConflictReviewDoesNotReplaceConcurrentReceipt(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult, g.reviewStatus, g.refunded = "paid_conflict", "refund_recorded", true
	expectCycle(t, r, true, false)
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
		exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'`)
	g.onCall = func(path string, _ map[string]any) {
		if path == "cancellation-review" {
			sourceExec(t, f.state, `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,exception_code,paid_at,outcome,next_at,updated_at)
				VALUES(?,1,'trade1','order1','closed_order_payment_succeeded','2025-12-02','reviewed_missing',0,10)`, fixtureGateway)
		}
	}
	if err := r.ReviewConflict(t.Context(), "trade1", "check concurrent receipt"); err == nil ||
		sourceCount(t, f.state, "SELECT count(*) FROM conflict_reviews") != 0 ||
		stateScalar[string](t, f.state, "SELECT outcome FROM payment_anomalies") != "reviewed_missing" {
		t.Fatal("a concurrent receipt was silently overwritten")
	}
}

func TestWithdrawnReceiptCannotClearAnUnreviewedConflict(t *testing.T) {
	for _, initial := range []string{"pending", "none", "error", "source_review", "missing_gateway", "rewritten", "rewritten-none", "rewritten-error"} {
		t.Run(initial, func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			r, g := newBridge(t, f)
			sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
				exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'`)
			g.reviewStatus = "pending"
			switch initial {
			case "none", "rewritten-none":
				g.reviewStatus = "none"
			case "error", "rewritten-error":
				g.cancelResult = "error"
			}
			expectCycle(t, r, true, false)
			if initial == "source_review" || initial == "missing_gateway" {
				sourceExec(t, f.state, "UPDATE payment_anomalies SET outcome=?", initial)
			}
			sourceExec(t, f.merchant, `UPDATE payments SET status='expired',paid_at=NULL,
				exception_code='',updated_at='2026-01-03'`)
			trade := "trade1"
			if strings.HasPrefix(initial, "rewritten") {
				sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='new',gateway_order_no='new-order'")
				trade = "new"
			}
			g.cancelResult, g.now = "closed", 50
			expectCycle(t, r, true, false)
			if g.reports[len(g.reports)-1]["conflicts"] != "1" ||
				sourceCount(t, f.state, "SELECT count(*) FROM superseded_tasks WHERE kind='anomaly' AND paid_at='2026-01-01'") != 1 {
				t.Fatal("withdrawing merchant evidence lost the hold or the original receipt")
			}
			g.gen, g.now = strings.Repeat("b", 32), 90
			g.cancelResult, g.reviewStatus, g.refunded = "paid_conflict", "refund_recorded", true
			expectCycle(t, r, true, false)
			if err := r.ReviewConflict(t.Context(), trade, "missing merchant evidence"); err == nil ||
				sourceCount(t, f.state, "SELECT count(*) FROM conflict_reviews") != 0 {
				t.Fatal("a gateway refund alone resolved a withdrawn receipt")
			}
			sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-03',
				exception_code='closed_order_payment_succeeded',updated_at='2026-01-04'`)
			g.now = 130
			expectCycle(t, r, true, false)
			if err := r.ReviewConflict(t.Context(), trade, "verified corrected merchant receipt"); err != nil {
				t.Fatal(err)
			}
			expectCycle(t, r, true, true)
		})
	}
}

func TestWithdrawalWhileReplacementAwaitsFirstDispatch(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
		exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'`)
	expectCycle(t, r, true, false)
	// Discovery commits before dispatch. A batch limit or a restart can
	// leave the replacement waiting for its first gateway request.
	sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='second',gateway_order_no='second-order',updated_at='2026-01-03'")
	f.discover(t, 15)
	if sourceCount(t, f.state, `SELECT count(*) FROM payment_anomalies WHERE trade_id='second'
		AND outcome='awaiting_funds' AND attempts=0 AND checked_generation=''`) != 1 {
		t.Fatal("expected an undispatched replacement")
	}
	sourceExec(t, f.merchant, `UPDATE payments SET provider_ref='third',gateway_order_no='third-order',
		status='expired',paid_at=NULL,exception_code='',updated_at='2026-01-04'`)
	g.now = 90
	expectCycle(t, r, true, false)
	if sourceCount(t, f.state, "SELECT count(*) FROM cancellations WHERE trade_id='third' AND outcome='source_review'") != 1 {
		t.Fatal("the first receipt lost its hold before the replacement was checked")
	}
	if err := r.ReviewConflict(t.Context(), "third", "missing merchant evidence"); err == nil {
		t.Fatal("reviewed a withdrawn payment")
	}
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-04',
		exception_code='closed_order_payment_succeeded',updated_at='2026-01-05'`)
	g.now, g.reviewStatus, g.refunded = 130, "refund_recorded", true
	expectCycle(t, r, true, false)
	if err := r.ReviewConflict(t.Context(), "third", "verified corrected receipt"); err != nil {
		t.Fatal(err)
	}
	expectCycle(t, r, true, true)
}

func TestWithdrawalRetainingOneLegacyIdentifierRequiresReview(t *testing.T) {
	for _, field := range []string{"provider_ref", "gateway_order_no"} {
		t.Run(field, func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			r, _ := newBridge(t, f)
			if err := r.checkGeneration(t.Context()); err != nil {
				t.Fatal(err)
			}
			sourceExec(t, f.state, `INSERT INTO payment_anomalies(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at,exception_code,paid_at)
				VALUES(?,1,'trade1','order1','awaiting_funds',0,0,10,'closed_order_payment_succeeded','2026-01-01')`, fixtureGateway)
			sourceExec(t, f.merchant, "UPDATE payments SET "+field+"='replacement'")
			expectCycle(t, r, true, false)
			if stateScalar[string](t, f.state, "SELECT outcome FROM cancellations") != "source_review" {
				t.Fatal("a partially matching legacy receipt was treated as unrelated")
			}
		})
	}
}

func TestSameIdentityClosePreservesLatePaymentDuringCorrection(t *testing.T) {
	for _, reviewed := range []bool{false, true} {
		t.Run(fmt.Sprintf("reviewed-%t", reviewed), func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			r, g := newBridge(t, f)
			// Cancellation always returns closed on a canceled order. Only
			// the review endpoint can reveal payments arriving afterwards.
			sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
				exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'`)
			g.reviewStatus = "pending"
			expectCycle(t, r, true, false)
			if reviewed {
				g.reviewStatus, g.refunded = "refund_recorded", true
				if err := r.ReviewConflict(t.Context(), "trade1", "checked original late refund"); err != nil {
					t.Fatal(err)
				}
			}
			sourceExec(t, f.merchant, `UPDATE payments SET status='expired',paid_at=NULL,
				exception_code='',updated_at='2026-01-03'`)
			g.now = 50
			expectCycle(t, r, true, reviewed)

			sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='current',gateway_order_no='new-order',updated_at='2026-01-04'")
			if !reviewed {
				sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-04',
					exception_code='closed_order_payment_succeeded'`)
			}
			oldRefunded := false
			g.onCall = func(path string, body map[string]any) {
				if path == "cancel-transaction" && body["trade_id"] != "current" {
					t.Fatal("tried to cancel the old identity")
				}
				if path != "cancellation-review" {
					return
				}
				g.reviewStatus, g.refunded = "none", false
				if body["trade_id"] == "trade1" {
					g.reviewStatus, g.refunded = "pending", oldRefunded
				} else if !reviewed {
					g.refunded = true
				}
				if g.refunded {
					g.reviewStatus = "refund_recorded"
				}
			}
			g.now = 90
			expectCycle(t, r, true, reviewed)
			if reviewed {
				g.gen, g.now = strings.Repeat("b", 32), 130
				expectCycle(t, r, true, false)
			}
			if err := r.ReviewConflict(t.Context(), "current", "no proof of old refund"); err == nil {
				t.Fatal("closed reply erased the original late payment")
			}
			oldRefunded = true
			if err := r.ReviewConflict(t.Context(), "current", "checked original late payment again"); err != nil {
				t.Fatal(err)
			}
			expectCycle(t, r, true, true)
		})
	}
}

func TestRestoreRechecksPreviouslyFundedClosedOrder(t *testing.T) {
	for _, mode := range []string{"same identity", "withdrawn", "withdrawn on restore", "legacy correction"} {
		t.Run(mode, func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			r, g := newBridge(t, f)
			if mode == "same identity" {
				g.cancelResult = "paid_conflict"
			} else {
				sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
					exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'`)
			}
			g.reviewStatus, g.refunded = "refund_recorded", true
			expectCycle(t, r, true, false)
			if err := r.ReviewConflict(t.Context(), "trade1", "verified refund"); err != nil {
				t.Fatal(err)
			}
			trade := "trade1"
			g.cancelResult, g.now = "closed", 50
			if mode != "same identity" {
				sourceExec(t, f.merchant, "UPDATE payments SET status='expired',paid_at=NULL,exception_code='',updated_at='2026-01-03'")
				if mode != "withdrawn on restore" {
					expectCycle(t, r, true, true)
				}
				if mode == "legacy correction" {
					// Before this fix the next close overwrote the refund
					// reply, but the exact reviewed anomaly is still archived.
					sourceExec(t, f.state, "UPDATE epoch_receipts SET outcome='closed'")
					sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='new',gateway_order_no='new-order',updated_at='2026-01-04'")
					trade = "new"
				}
			}
			oldStatus := "none"
			g.gen, g.now = strings.Repeat("b", 32), 90
			g.onCall = func(path string, body map[string]any) {
				if path == "cancellation-review" {
					g.reviewStatus = "none"
					if body["trade_id"] == "trade1" {
						g.reviewStatus = oldStatus
					}
					g.refunded = g.reviewStatus == "refund_recorded"
				}
			}
			expectCycle(t, r, true, false)
			for _, status := range []string{"none", "recheck_required"} {
				oldStatus = status
				if err := r.ReviewConflict(t.Context(), trade, "incomplete proof"); err == nil {
					t.Fatalf("accepted previously paid order as empty for %s", oldStatus)
				}
			}
			oldStatus = "refund_recorded"
			if err := r.ReviewConflict(t.Context(), trade, "verified refund after restore"); err != nil {
				t.Fatal(err)
			}
			expectCycle(t, r, true, true)
		})
	}
}

func TestReviewSupersededPaidConflictChecksEachOriginalRefund(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult = "paid_conflict"
	expectCycle(t, r, true, false)
	// Two separate funded orders and one intermediate, unfunded correction.
	for i, trade := range []string{"second", "intermediate", "current"} {
		sourceExec(t, f.merchant, "UPDATE payments SET provider_ref=?,gateway_order_no=?,updated_at=?", trade, trade+"-order", fmt.Sprintf("2026-01-%02d", 3+i))
		g.now += 40
		if i > 0 {
			g.cancelResult = "closed"
		}
		expectCycle(t, r, true, false)
	}
	states := map[string]string{"trade1": "pending", "second": "refund_recorded", "current": "none"}
	g.onCall = func(path string, body map[string]any) {
		trade, _ := body["trade_id"].(string)
		if path == "cancel-transaction" && trade != "current" {
			t.Fatal("sent a cancellation for a superseded identifier")
		}
		if path == "cancellation-review" {
			state, ok := states[trade]
			if !ok {
				t.Fatal("requested refund for an unfunded intermediate order", trade)
			}
			g.reviewStatus, g.refunded = state, state == "refund_recorded"
		}
	}
	reject := func() {
		t.Helper()
		if err := r.ReviewConflict(t.Context(), "current", "incomplete checks"); err == nil ||
			sourceCount(t, f.state, "SELECT count(*) FROM conflict_reviews") != 0 {
			t.Fatal("accepted stale or incomplete evidence", states)
		}
	}
	reject()
	states["trade1"], states["second"] = "refund_recorded", "recheck_required"
	reject()
	states["second"], states["current"] = "refund_recorded", "pending"
	reject()
	states["current"] = "none"
	if err := r.ReviewConflict(t.Context(), "current", "matched both refunds and empty replacement"); err != nil {
		t.Fatal(err)
	}
	expectCycle(t, r, true, true)
	g.gen, g.now = strings.Repeat("b", 32), g.now+40
	states["second"] = "recheck_required"
	expectCycle(t, r, true, false)
	if err := r.ReviewConflict(t.Context(), "current", "outdated refund"); err == nil {
		t.Fatal("accepted an obsolete original refund after restore")
	}
	states["second"] = "refund_recorded"
	if err := r.ReviewConflict(t.Context(), "current", "rechecked original refunds after restore"); err != nil {
		t.Fatal(err)
	}
	expectCycle(t, r, true, true)
	if sourceCount(t, f.state, "SELECT count(*) FROM conflict_reviews WHERE trade_id='current'") != 2 {
		t.Fatal("manual reviews were not recorded under the current identity")
	}
}

func TestSupersededRefundDoesNotReplaceCurrentEvidence(t *testing.T) {
	for _, change := range []string{"missing old reply", "missing current reply", "late receipt", "old payment still pending", "source changed", "old reply changed", "generation changed"} {
		t.Run(change, func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			r, g := newBridge(t, f)
			g.cancelResult = "paid_conflict"
			expectCycle(t, r, true, false)
			sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='new',gateway_order_no='new-order',updated_at='2026-01-03'")
			g.now, g.cancelResult = 50, "closed"
			expectCycle(t, r, true, false)
			switch change {
			case "missing old reply":
				sourceExec(t, f.state, "DELETE FROM epoch_receipts WHERE trade_id='trade1'")
			case "missing current reply":
				sourceExec(t, f.state, "DELETE FROM epoch_receipts WHERE trade_id='new'")
			case "late receipt":
				sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-03',
					exception_code='closed_order_payment_succeeded',updated_at='2026-01-04'`)
			case "old payment still pending":
				g.cancelResult = "paid_conflict"
			}
			checked := false
			g.onCall = func(path string, body map[string]any) {
				if path == "cancel-sync-generation" && checked && change == "generation changed" {
					g.gen = strings.Repeat("b", 32)
				}
				if path != "cancellation-review" {
					return
				}
				checked = true
				g.refunded = body["trade_id"] == "trade1"
				if change == "old payment still pending" {
					g.refunded = !g.refunded
				}
				g.reviewStatus = "none"
				if g.refunded {
					g.reviewStatus = "refund_recorded"
				}
				switch change {
				case "source changed":
					sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='changed'")
				case "old reply changed":
					sourceExec(t, f.state, "DELETE FROM epoch_receipts WHERE trade_id='trade1'")
				}
			}
			if err := r.ReviewConflict(t.Context(), "new", "incomplete evidence"); err == nil ||
				sourceCount(t, f.state, "SELECT count(*) FROM conflict_reviews") != 0 ||
				stateScalar[string](t, f.state, "SELECT outcome FROM cancellations") != "paid_conflict" {
				t.Fatal("incomplete or stale evidence discharged the conflict")
			}
		})
	}
}

func TestSupersededAnomalyRequiresOriginalRefund(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy-%t", legacy), func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',
				exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'`)
			r, g := newBridge(t, f)
			g.cancelResult = "paid_conflict"
			expectCycle(t, r, true, false)
			if legacy {
				// Earlier journals only recorded the outcome and generation
				// directly on the anomaly, without an epoch receipt.
				sourceExec(t, f.state, "DELETE FROM epoch_receipts")
			}
			sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='new',gateway_order_no='new-order',updated_at='2026-01-03'")
			oldRefund := false
			g.onCall = func(path string, body map[string]any) {
				if path == "cancel-transaction" && body["trade_id"] != "new" {
					t.Fatal("canceled an old identity")
				}
				if path == "cancellation-review" {
					g.refunded = body["trade_id"] == "new" || oldRefund
					g.reviewStatus = "pending"
					if g.refunded {
						g.reviewStatus = "refund_recorded"
					}
				}
			}
			g.now = 50
			expectCycle(t, r, true, false)
			if err := r.ReviewConflict(t.Context(), "new", "only the new receipt is refunded"); err == nil {
				t.Fatal("skipped the previous anomalous deposit")
			}
			oldRefund = true
			if err := r.ReviewConflict(t.Context(), "new", "verified both refunds"); err != nil {
				t.Fatal(err)
			}
			expectCycle(t, r, true, true)
		})
	}
}

func TestEarlierRefundNeedsReplayAfterFurtherCorrection(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	r, g := newBridge(t, f)
	g.cancelResult = "paid_conflict"
	expectCycle(t, r, true, false)
	g.cancelResult, g.now = "closed", 50
	sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='second',gateway_order_no='second-order',updated_at='2026-01-03'")
	expectCycle(t, r, true, false)
	oldStatus := "refund_recorded"
	g.onCall = func(path string, body map[string]any) {
		if path == "cancellation-review" {
			g.reviewStatus = "none"
			if body["trade_id"] == "trade1" {
				g.reviewStatus = oldStatus
			}
			g.refunded = g.reviewStatus == "refund_recorded"
		}
	}
	if err := r.ReviewConflict(t.Context(), "second", "verified original receipt"); err != nil {
		t.Fatal(err)
	}
	sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='third',gateway_order_no='third-order',updated_at='2026-01-04'")
	g.now = 90
	expectCycle(t, r, true, true)
	g.gen, g.now, oldStatus = strings.Repeat("b", 32), 130, "recheck_required"
	expectCycle(t, r, true, false)
	if err := r.ReviewConflict(t.Context(), "third", "refund requires recheck"); err == nil {
		t.Fatal("replayed the first refund without current evidence")
	}
	oldStatus = "refund_recorded"
	if err := r.ReviewConflict(t.Context(), "third", "verified refund after restore"); err != nil {
		t.Fatal(err)
	}
	expectCycle(t, r, true, true)
}

func TestRefundReviewedBeforeCorrectionStillNeedsReplayAfterRestore(t *testing.T) {
	for _, mode := range []string{"discovered first", "simultaneous cancellation", "simultaneous anomaly"} {
		t.Run(mode, func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			if mode == "simultaneous anomaly" {
				sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-01-01',exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'`)
			}
			r, g := newBridge(t, f)
			g.cancelResult, g.reviewStatus, g.refunded = "paid_conflict", "refund_recorded", true
			expectCycle(t, r, true, false)
			if err := r.ReviewConflict(t.Context(), "trade1", "verified original refund"); err != nil {
				t.Fatal(err)
			}
			sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='current',gateway_order_no='new-order',status='expired',paid_at=NULL,exception_code='',updated_at='2026-01-03'")
			g.cancelResult, g.now = "closed", 50
			if mode == "discovered first" {
				expectCycle(t, r, true, true)
			}
			g.gen, g.now = strings.Repeat("b", 32), 90
			oldStatus := "recheck_required"
			g.onCall = func(path string, body map[string]any) {
				if path == "cancellation-review" {
					g.reviewStatus = "none"
					if body["trade_id"] == "trade1" {
						g.reviewStatus = oldStatus
					}
					g.refunded = g.reviewStatus == "refund_recorded"
				}
			}
			expectCycle(t, r, true, false)
			if err := r.ReviewConflict(t.Context(), "current", "outdated refund"); err == nil {
				t.Fatal("already reviewed refund bypassed restoration")
			}
			oldStatus = "refund_recorded"
			if err := r.ReviewConflict(t.Context(), "current", "verified restored refund"); err != nil {
				t.Fatal(err)
			}
			expectCycle(t, r, true, true)
		})
	}
}
