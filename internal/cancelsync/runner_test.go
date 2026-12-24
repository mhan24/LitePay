package cancelsync

import (
	"encoding/json"
	"errors"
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
