package cancelsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGatewayRejectsInvalidRepliesAndRedirects(t *testing.T) {
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Store(true)
	}))
	defer target.Close()
	for _, tc := range []struct {
		name, body string
		status     int
		control    bool
	}{
		{"wrong order", `{"status_code":200,"data":{"trade_id":"trade","order_id":"different"}}`, 200, false},
		{"wrong trade", `{"status_code":200,"data":{"trade_id":"different","order_id":"order"}}`, 200, false},
		{"malformed JSON", "{", 200, false},
		{"missing business code", `{"message":"record not found"}`, 200, false},
		{"unexpected business code", `{"status_code":503,"message":"已支付订单不能关闭"}`, 200, false},
		{"redirect", "", 307, false},
		{"HTTP error", `{"status_code":200}`, 503, true},
		{"oversized cancel", strings.Repeat(" ", 65537), 200, false},
		{"oversized control", strings.Repeat(" ", 4097), 200, true},
		{"negative control", `{"status_code":400,"message":"private failure detail"}`, 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.status == 307 {
					w.Header().Set("Location", target.URL)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			r := NewRunner(nil, nil, server.URL, server.Client())
			var err error
			if tc.control {
				_, err = r.post(t.Context(), "/api/v1/order/cancel-sync-generation", map[string]any{"timestamp": "1"}, "private", true)
			} else {
				_, err = r.cancel(t.Context(), "trade", "order", "private")
			}
			if err == nil || strings.Contains(err.Error(), "private") || redirected.Load() {
				t.Fatalf("invalid reply: %v, redirected %v", err, redirected.Load())
			}
		})
	}
	r := NewRunner(nil, nil, target.URL, target.Client())
	if _, err := r.cancel(t.Context(), "", "order", "private"); err == nil {
		t.Fatal("empty trade")
	}
	if _, err := r.cancel(t.Context(), "trade", " ", "private"); err == nil {
		t.Fatal("empty order")
	}
	if _, err := r.cancel(t.Context(), "trade", "order", " "); err == nil || redirected.Load() {
		t.Fatal("missing token or identifiers reached gateway")
	}
}

func TestGatewayNormalizesAcceptedIdentifierWhitespace(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["trade_id"] != "trade" || body["order_id"] != "order" {
			t.Fatalf("gateway received unnormalized identifiers: %#v", body)
		}
		switch r.URL.Path {
		case "/api/v1/order/cancel-transaction":
			fmt.Fprint(w, `{"status_code":200,"data":{"trade_id":"trade","order_id":"order"}}`)
		case "/api/v1/order/cancellation-review":
			fmt.Fprint(w, `{"status_code":200,"data":{"trade_id":"trade","order_id":"order","cancellation_review_status":"none","refund_recorded":false}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	runner := NewRunner(nil, nil, server.URL, server.Client())
	if outcome, err := runner.cancel(t.Context(), " trade\t", "\norder ", "private"); err != nil || outcome != "closed" {
		t.Fatalf("cancel: outcome=%q err=%v", outcome, err)
	}
	if data, err := runner.reviewStatus(t.Context(), " trade\t", "\norder ", "private"); err != nil || data.ReviewStatus != "none" {
		t.Fatalf("review: data=%+v err=%v", data, err)
	}
}

func TestCLIOnceUsesDurableQueueAndReportAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name, failPath, wantOutcome string
		report                      bool
		wantCode                    int
	}{
		{"transport timeout", "cancel-transaction", "retry", false, 1},
		{"report timeout", "cancel-sync-status", "closed", true, 1},
		{"report acknowledged", "", "closed", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			r, g := newBridge(t, f)
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			http.DefaultTransport = bridgeTransport(func(req *http.Request) (*http.Response, error) {
				deadline, ok := req.Context().Deadline()
				limit := 3 * time.Second
				if strings.HasSuffix(req.URL.Path, "/cancel-transaction") {
					limit = 10 * time.Second
				}
				if !ok || time.Until(deadline) > limit || time.Until(deadline) < limit-time.Second {
					t.Fatal("incorrect gateway timeout")
				}
				if tc.failPath != "" && strings.HasSuffix(req.URL.Path, "/"+tc.failPath) {
					req.Body.Close()
					return nil, context.DeadlineExceeded
				}
				return r.client.Transport.RoundTrip(req)
			})
			args := []string{"--once", "--gateway", fixtureGateway, "--database", f.path, "--state", f.statePath}
			if tc.report {
				args = append(args, "--report-health")
			}
			code := Command(t.Context(), args, io.Discard)
			if got := stateScalar[string](t, f.state, "SELECT outcome FROM cancellations"); code != tc.wantCode || got != tc.wantOutcome {
				t.Fatalf("code=%d outcome=%s", code, got)
			}
			success := stateScalar[float64](t, f.state, "SELECT last_success FROM health")
			if (success > 0) != (tc.wantCode == 0) {
				t.Fatalf("last_success=%f", success)
			}
			if tc.wantCode == 0 && (len(g.reports) != 1 || g.reports[0]["healthy"] != "true") {
				t.Fatal(g.reports)
			}
		})
	}
}

func TestCLIGatewayAliasesShareJournalAndRescan(t *testing.T) {
	const alias = "https://PAY.Example.com:443"
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			r, g := newBridge(t, f)
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			http.DefaultTransport = r.client.Transport
			want := fixtureGateway
			if legacy {
				want = alias
				sourceExec(t, f.state, "INSERT INTO discovery(gateway) VALUES(?)", alias)
			}
			for i, gateway := range []string{fixtureGateway, alias + "/", "https://pay.example.com:0443"} {
				args := []string{"--once", "--report-health", "--gateway", gateway, "--database", f.path, "--state", f.statePath}
				if i == 2 {
					args = append(args, "--rescan-history")
				}
				var stderr strings.Builder
				if code := Command(t.Context(), args, &stderr); code != 0 {
					t.Fatalf("gateway %q exit %d: %s", gateway, code, &stderr)
				}
				if g.cancelCalls != 1 || stateScalar[int](t, f.state, "SELECT count(*) FROM discovery") != 1 ||
					stateScalar[string](t, f.state, "SELECT gateway FROM cancellations") != want {
					t.Fatalf("separate journal or duplicate cancellation for %q", gateway)
				}
			}
		})
	}
}

func TestCLIAmbiguousLegacyJournalIsPreserved(t *testing.T) {
	f := newCommerceFixture(t)
	sourceExec(t, f.state, "INSERT INTO discovery(gateway,next_audit) VALUES(?,123)", fixtureGateway)
	sourceExec(t, f.state, "INSERT INTO missing_reviews(gateway) VALUES('https://pay.example.COM:443')")
	var stderr strings.Builder
	code := Command(t.Context(), []string{"--once", "--gateway", fixtureGateway, "--database", f.path,
		"--state", f.statePath, "--rescan-history"}, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "multiple journal keys") ||
		stateScalar[int](t, f.state, "SELECT next_audit FROM discovery") != 123 ||
		stateScalar[int](t, f.state, "SELECT count(*) FROM missing_reviews") != 1 {
		t.Fatalf("ambiguous keys modified or used, exit %d: %s", code, &stderr)
	}
}

func TestGatewayOriginString(t *testing.T) {
	for raw, want := range map[string]string{
		"https://σ.example:443/":         "https://xn--4xa.example",
		"https://[fe80::1%25en0]:0443":   "https://[fe80::1%25en0]",
		"http://[0:0:0:0:0:0:0:1]:08081": "http://[::1]:8081",
		"https://Pay.Example.com./":      "https://pay.example.com.",
	} {
		origin, err := parseGatewayOrigin(raw)
		if err != nil || origin.String() != want {
			t.Errorf("%q became %q, want %q (%v)", raw, origin.String(), want, err)
		}
	}
}

func TestCLIOnceInterruptedDuringCycle(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	var interrupted bool
	http.DefaultTransport = bridgeTransport(func(req *http.Request) (*http.Response, error) {
		interrupted = true
		cancel()
		req.Body.Close()
		return nil, context.Canceled
	})
	code := Command(ctx, []string{"--once", "--gateway", fixtureGateway, "--database", f.path, "--state", f.statePath}, io.Discard)
	if !interrupted || code != 1 {
		t.Fatalf("interrupted=%v exit=%d", interrupted, code)
	}
}

func TestHealthReportAfterGenerationFailure(t *testing.T) {
	f := newCommerceFixture(t)
	r, g := newBridge(t, f)
	transport := r.client.Transport
	r.client.Transport = bridgeTransport(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/cancel-sync-generation") {
			req.Body.Close()
			return nil, errors.New("timeout")
		}
		return transport.RoundTrip(req)
	})
	if ok, err := r.Cycle(t.Context(), true); ok || err == nil {
		t.Fatal(ok, err)
	}
	if len(g.reports) != 1 || g.reports[0]["healthy"] != "false" || g.reports[0]["generation"] != "" || g.reports[0]["replay_complete"] != "false" || g.reports[0]["discovery_pending"] != "1" {
		t.Fatal(g.reports)
	}
	// A previously healthy snapshot must not certify a subsequent failed cycle.
	failing := r.client.Transport
	r.client.Transport = transport
	expectCycle(t, r, true, true)
	r.client.Transport = failing
	g.now++
	if ok, err := r.Cycle(t.Context(), true); ok || err == nil {
		t.Fatal(ok, err)
	}
	if len(g.reports) != 3 || g.reports[2]["healthy"] != "false" || g.reports[2]["replay_complete"] != "false" || g.reports[2]["discovery_pending"] != "1" {
		t.Fatal("failed generation check reported completed discovery or replay", g.reports)
	}
}

func TestLocalRecoveryWaitsUntilAllPaymentIDsScanned(t *testing.T) {
	f := newCommerceFixture(t)
	sourceExec(t, f.merchant, `WITH RECURSIVE ids(i) AS(SELECT 1 UNION ALL SELECT i+1 FROM ids WHERE i<501) INSERT INTO payments(id) SELECT i FROM ids`)
	sourceExec(t, f.state, "INSERT INTO gateway_epochs(gateway,generation) VALUES(?,?)", fixtureGateway, strings.Repeat("a", 32))
	r, _ := newBridge(t, f)
	expectCycle(t, r, false, false)
	if stateScalar[float64](t, f.state, "SELECT last_success FROM health") != 0 {
		t.Fatal("checkpoint skipped")
	}
	expectCycle(t, r, false, true)
}
