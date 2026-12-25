package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/sign"
	"litepay/internal/store"
)

func TestCancellationRefundReviewRequiresAdminCSRFAndFreshSignedStatus(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "local-refund-review"
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Create(ctx, model.Order{TradeNo: "refund-test", OutTradeNo: "merchant-refund", OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "refund-test", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if err = st.Cancel(ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	_, err = st.Process(ctx, model.Transaction{Provider: "binance", EventID: "canceled-funds", Receiver: "receiver", Currency: "USDT", Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}, "")
	if err != nil {
		t.Fatal(err)
	}
	cookie, csrf, err := newAdminAuth(mgr.Get()).issue()
	if err != nil {
		t.Fatal(err)
	}
	recovery, err := st.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	post := func(cookie, csrf string) *httptest.ResponseRecorder {
		v := url.Values{"csrf": {csrf}, "generation": {recovery.Generation}, "provider": {"binance"}, "event_id": {"canceled-funds"}, "reference": {"external-refund-proof"}, "reason": {"verified original funds and actual refund"}}
		r := httptest.NewRequest("POST", "/admin/orders/refund-test/refund-record", strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		return w
	}
	if w := post("", csrf); w.Code != 303 {
		t.Fatal(w.Code)
	}
	if w := post(cookie, ""); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if summary, err := st.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo); err != nil || summary.Current() {
		t.Fatal("unexpected refund status", summary, err)
	}
	if w := getRequest(engine, "/pay/refund-test"); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	} else {
		env, cd := decodeBootstrapData[CashierData](t, w.Body.String())
		if env.Page != "result" || !cd.CancellationReview || cd.RefundRecorded || cd.RefundRecheck {
			t.Fatalf("expected pending cancellation review result: %s %+v", env.Page, cd)
		}
	}

	if w := post(cookie, csrf); w.Code != 303 || strings.Contains(w.Header().Get("Location"), "t=err") {
		t.Fatal(w.Code, w.Header().Get("Location"))
	}
	if w := getRequest(engine, "/pay/refund-test"); strings.Contains(w.Body.String(), "external-refund-proof") {
		t.Fatal("public page leaked private reference", w.Body.String())
	} else {
		_, cd := decodeBootstrapData[CashierData](t, w.Body.String())
		if !cd.CancellationReview || !cd.RefundRecorded {
			t.Fatalf("public page lost refund_recorded status: %+v", cd)
		}
	}
	if err := st.DB().Exec("UPDATE cancellation_reviews SET resolved_at='invalid date' WHERE event_id=?", "canceled-funds").Error; err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/admin/orders/refund-test", nil)
	r.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, r)
	_, detail := decodeBootstrapData[struct {
		Reviews []struct {
			Amount   string `json:"amount"`
			Currency string `json:"currency"`
			Current  bool   `json:"current"`
		} `json:"cancellation_reviews"`
		Audits []struct {
			RefundReference string `json:"refund_reference"`
		} `json:"cancellation_review_audits"`
	}](t, w.Body.String())
	if w.Code != 200 || len(detail.Reviews) != 1 || detail.Reviews[0].Amount != "10" || detail.Reviews[0].Currency != "USDT" || detail.Reviews[0].Current || len(detail.Audits) != 1 {
		t.Fatalf("unexpected admin order detail: code=%d detail=%+v", w.Code, detail)
	}
	if w := post(cookie, csrf); w.Code != 303 || strings.Contains(w.Header().Get("Location"), "t=err") {
		t.Fatal("could not re-register refund", w.Code, w.Header().Get("Location"))
	}
	query := map[string]any{"trade_id": o.TradeNo, "order_id": o.OutTradeNo, "timestamp": fmt.Sprint(time.Now().Unix())}
	send := func(valid bool, stamp int64) *httptest.ResponseRecorder {
		query["timestamp"] = fmt.Sprint(stamp)
		delete(query, "signature")
		query["signature"] = sign.BEpusdtSignGeneric(query, mgr.Get().BEpusdt.APIToken)
		if !valid {
			query["signature"] = "fake"
		}
		raw, _ := json.Marshal(query)
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/order/cancellation-review", bytes.NewReader(raw)))
		return w
	}
	if w := send(false, time.Now().Unix()); strings.Contains(w.Body.String(), `"refund_recorded":true`) {
		t.Fatal(w.Body.String())
	}
	if w := send(true, time.Now().Add(-2*time.Minute).Unix()); strings.Contains(w.Body.String(), `"refund_recorded":true`) {
		t.Fatal("stale review accepted")
	}
	if w := send(true, time.Now().Unix()); !strings.Contains(w.Body.String(), `"refund_recorded":true`) {
		t.Fatal(w.Body.String())
	}
	if err = st.BeginRecovery(ctx, "recovered snapshot"); err != nil {
		t.Fatal(err)
	}
	if w := post(cookie, csrf); !strings.Contains(w.Header().Get("Location"), "t=err") {
		t.Error("a form opened before recovery re-authorized an old refund")
	}
	recovery.Generation = ""
	if w := post(cookie, csrf); !strings.Contains(w.Header().Get("Location"), "t=err") {
		t.Error("missing review generation accepted")
	}
	if w := send(true, time.Now().Unix()+1); !strings.Contains(w.Body.String(), `"refund_recorded":false`) {
		t.Fatal("old-generation refund review accepted", w.Body.String())
	}
}

func TestSignedStatusRecognizesRefundedAmbiguousDispute(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "local-ambiguous-review"
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create(ctx, model.Order{
		TradeNo: "ambiguous-refund", OutTradeNo: "merchant-ambiguous-refund",
		OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "ambiguous-refund", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if err = st.DB().Model(&model.PaymentAttempt{}).Where("order_id=?", o.ID).
		Update("recovered_from_event", "unsupported-source").Error; err != nil {
		t.Fatal(err)
	}
	receipt := model.Transaction{
		Provider: o.Provider, EventID: "ambiguous-refund-receipt", Reference: "ambiguous-refund-receipt",
		Receiver: o.Receiver, Currency: o.Currency, Units: o.PayUnits,
		OccurredAt: time.Now(), State: model.Confirmed,
	}
	if result, err := st.Process(ctx, receipt, ""); err != nil || result != "unverified_attempt" {
		t.Fatalf("ambiguous receipt: result=%q err=%v", result, err)
	}
	if _, err = st.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err != nil {
		t.Fatal(err)
	}
	detail, err := st.OrderDetail(ctx, o.TradeNo)
	if err != nil {
		t.Fatal(err)
	}
	if err = st.RecordCancellationDispute(ctx, o.TradeNo, model.CancellationDisputeAudit{
		Provider: receipt.Provider, EventID: receipt.EventID,
		Generation: detail.CancellationSummary.Generation, Operator: "admin", Outcome: "refunded",
		Reference: "external-refund", Reason: "verified refund of the ambiguous deposit",
	}); err != nil {
		t.Fatal(err)
	}
	query := map[string]any{
		"trade_id": o.TradeNo, "order_id": o.OutTradeNo,
		"timestamp": fmt.Sprint(time.Now().Unix()),
	}
	query["signature"] = sign.BEpusdtSignGeneric(query, mgr.Get().BEpusdt.APIToken)
	raw, err := json.Marshal(query)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/order/cancellation-review", bytes.NewReader(raw)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"refund_recorded":true`) ||
		!strings.Contains(w.Body.String(), `"cancellation_review_status":"refund_recorded"`) {
		t.Fatalf("signed status did not recognize the reviewed refund: %d %s", w.Code, w.Body.String())
	}
}

func TestPaidCancellationStatusTracksEachRefundAndRecoveryGeneration(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "local-refund-status"
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create(ctx, model.Order{TradeNo: "paid-refunds", OutTradeNo: "merchant-paid-refunds", OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "paid-refunds", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"payment-A", "payment-B"} {
		if _, err = st.Process(ctx, model.Transaction{Provider: "binance", EventID: id, Receiver: "receiver", Currency: "USDT", Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}, ""); err != nil {
			t.Fatal(err)
		}
	}
	var checkSeq int64
	assertStatus := func(want string, current bool) {
		t.Helper()
		checkSeq++
		w := getRequest(engine, "/api/order/status?order_id="+o.TradeNo)
		var response struct {
			Data struct {
				Status    string `json:"status"`
				Phase     string `json:"payment_phase"`
				Review    string `json:"cancellation_review_status"`
				Current   bool   `json:"refund_review_generation_current"`
				Accepting bool   `json:"accepting_payment"`
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != 200 {
			t.Fatal(w.Code, w.Body.String(), err)
		}
		if response.Data.Status != model.Paid || response.Data.Phase != "paid" || response.Data.Review != want || response.Data.Current != current || response.Data.Accepting {
			t.Fatal(response, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "private-refund") || strings.Contains(w.Body.String(), "review_generation\"") {
			t.Fatal("public status leaked private data", w.Body.String())
		}
		query := map[string]any{"trade_id": o.TradeNo, "order_id": o.OutTradeNo, "timestamp": fmt.Sprint(time.Now().Unix() - 20 + checkSeq)}
		query["signature"] = sign.BEpusdtSignGeneric(query, mgr.Get().BEpusdt.APIToken)
		raw, _ := json.Marshal(query)
		signed := httptest.NewRecorder()
		engine.ServeHTTP(signed, httptest.NewRequest("POST", "/api/v1/order/cancellation-review", bytes.NewReader(raw)))
		if !strings.Contains(signed.Body.String(), fmt.Sprintf(`"refund_recorded":%t`, current)) {
			t.Fatal("signed and public status disagree", signed.Body.String())
		}
	}
	assertStatus("none", false)
	if _, err = st.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("paid order canceled")
	}
	assertStatus("pending", false)
	refund := func(id string) {
		t.Helper()
		if err := st.RecordCancellationRefund(ctx, o.TradeNo, "binance", id, "operator", "private-refund-"+id, "actual external refund verified"); err != nil {
			t.Fatal(err)
		}
	}
	assertPublicResult := func(wantRecorded, wantRecheck bool) {
		t.Helper()
		w := getRequest(engine, "/pay/"+o.TradeNo)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "private-refund") {
			t.Fatalf("unexpected public result: %d %s", w.Code, w.Body.String())
		}
		env, cd := decodeBootstrapData[CashierData](t, w.Body.String())
		if env.Page != "result" || !cd.CancellationReview || cd.RefundRecorded != wantRecorded || cd.RefundRecheck != wantRecheck {
			t.Fatalf("public result = (page=%s review=%t recorded=%t recheck=%t), want recorded=%t recheck=%t",
				env.Page, cd.CancellationReview, cd.RefundRecorded, cd.RefundRecheck, wantRecorded, wantRecheck)
		}
	}
	refund("payment-A")
	assertStatus("pending", false)
	assertPublicResult(false, false)
	refund("payment-B")
	assertStatus("refund_recorded", true)
	assertPublicResult(true, false)
	if err = st.BeginRecovery(ctx, "restored payment database"); err != nil {
		t.Fatal(err)
	}
	assertStatus("recheck_required", false)
	assertPublicResult(false, true)
	cookie, _, err := newAdminAuth(mgr.Get()).issue()
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/admin/orders/"+o.TradeNo, nil)
	r.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, r)
	_, adminDetail := decodeBootstrapData[struct {
		GenerationCurrent bool             `json:"refund_review_generation_current"`
		Transactions      []TransactionDTO `json:"transactions"`
		Reviews           []struct {
			Current bool `json:"current"`
		} `json:"cancellation_reviews"`
	}](t, w.Body.String())
	hasAdditional := false
	for _, tx := range adminDetail.Transactions {
		if tx.Reason == "additional_payment" {
			hasAdditional = true
		}
	}
	if w.Code != 200 || adminDetail.GenerationCurrent || !hasAdditional || len(adminDetail.Reviews) != 2 || adminDetail.Reviews[0].Current {
		t.Fatalf("admin disagrees with result status: code=%d detail=%+v", w.Code, adminDetail)
	}
	refund("payment-A")
	assertStatus("recheck_required", false)
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, r)
	_, auditDetail := decodeBootstrapData[struct {
		Audits []struct {
			Provider string `json:"provider"`
			EventID  string `json:"event_id"`
			Current  bool   `json:"current_generation"`
		} `json:"cancellation_review_audits"`
	}](t, w.Body.String())
	audits := auditDetail.Audits
	if len(audits) != 3 || audits[0].EventID != "payment-A" || audits[0].Current || audits[1].EventID != "payment-B" ||
		audits[1].Current || audits[2].Provider != o.Provider || audits[2].EventID != "payment-A" || !audits[2].Current {
		t.Fatal("refund audits lost the receipt or generation", audits)
	}
	details, err := st.CancellationReviewDetails(ctx, o.ID)
	if err != nil || len(details) != 2 || details[0].EventID != "payment-A" || !details[0].Current ||
		details[1].EventID != "payment-B" || details[1].Current {
		t.Fatalf("refunds did not retain their individual review status: %+v, %v", details, err)
	}
	refund("payment-B")
	assertStatus("refund_recorded", true)
	if err := st.DB().Model(&model.Callback{}).Where("order_id=?", o.ID).Updates(map[string]any{"attempts": 5, "next_at": time.Now().Add(-time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequest("GET", "/admin", nil)
	r.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, r)
	_, dash := decodeBootstrapData[struct {
		Exhausted int           `json:"exhausted_callbacks"`
		Callbacks []CallbackDTO `json:"callbacks"`
	}](t, w.Body.String())
	if w.Code != 200 || dash.Exhausted != 0 || len(dash.Callbacks) != 0 {
		t.Fatalf("completed refund appeared in the dashboard callback queue: code=%d dash=%+v", w.Code, dash)
	}
	if err := st.DB().Where("provider=? AND event_id=?", "binance", "payment-B").Delete(&model.Transaction{}).Error; err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequest("GET", "/admin/orders/"+o.TradeNo, nil)
	r.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, r)
	page, detail := decodeBootstrapData[struct {
		Error string `json:"error"`
	}](t, w.Body.String())
	if w.Code != http.StatusInternalServerError || page.Page != "admin_error" || !strings.Contains(detail.Error, "到账流水缺失") {
		t.Fatalf("missing receipt was not distinguished from a missing order: HTTP %d page=%s detail=%+v", w.Code, page.Page, detail)
	}
}

func TestAdminCanReviewDisputedExtraReceiptWithoutConfirmingFunds(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "local-dispute-test"
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create(ctx, model.Order{TradeNo: "disputed", OutTradeNo: "merchant-extra", OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "disputed", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	tx := model.Transaction{Provider: o.Provider, EventID: "A", Receiver: o.Receiver, Currency: o.Currency, Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}
	if result, err := st.Process(ctx, tx, ""); err != nil || result != "paid" {
		t.Fatal(result, err)
	}
	tx.EventID = "B"
	if result, err := st.Process(ctx, tx, ""); err != nil || result != "additional_payment" {
		t.Fatal(result, err)
	}
	tx.Units++
	if result, err := st.Process(ctx, tx, ""); err != nil || result != model.Ambiguous {
		t.Fatal(result, err)
	}
	if _, err = st.CancelReference(ctx, o.TradeNo, o.OutTradeNo); err == nil {
		t.Fatal("expected paid conflict")
	}
	if err = st.RecordCancellationRefund(ctx, o.TradeNo, o.Provider, "A", "admin", "refund-A", "refunded original funds"); err != nil {
		t.Fatal(err)
	}
	review, err := st.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo)
	if err != nil || review.Current() || review.Uncovered != 1 {
		t.Fatal(review, err)
	}
	cookie, csrf, err := newAdminAuth(mgr.Get()).issue()
	if err != nil {
		t.Fatal(err)
	}
	post := func(token, proof string) *httptest.ResponseRecorder {
		v := url.Values{"csrf": {proof}, "provider": {o.Provider}, "event_id": {"B"}, "generation": {review.Generation}, "outcome": {"excluded"}, "reference": {"private-case-B"}, "reason": {"exchange confirmed duplicate"}}
		r := httptest.NewRequest("POST", "/admin/orders/disputed/dispute-review", strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: adminCookieName, Value: token})
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		return w
	}
	if w := post("", csrf); w.Code != http.StatusSeeOther {
		t.Errorf("unauthenticated review returned %d", w.Code)
	}
	if w := post(cookie, ""); w.Code != http.StatusForbidden {
		t.Errorf("missing CSRF returned %d", w.Code)
	}
	if w := post(cookie, csrf); w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "t=err") {
		t.Errorf("could not audit dispute: %d %s", w.Code, w.Header().Get("Location"))
	}
	if r, err := st.CancellationReviewByReference(ctx, o.TradeNo, o.OutTradeNo); err != nil || !r.Current() || r.Total != 1 || r.Uncovered != 0 {
		t.Fatal("dispute still blocks the single audited refund", r, err)
	}
	req := httptest.NewRequest("GET", "/admin/orders/disputed", nil)
	req.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
	detail := httptest.NewRecorder()
	engine.ServeHTTP(detail, req)
	if detail.Code != 200 || !strings.Contains(detail.Body.String(), "private-case-B") {
		t.Fatal("missing private audit history", detail.Code)
	}
	for _, path := range []string{"/pay/disputed", "/api/order/status?order_id=disputed"} {
		if w := getRequest(engine, path); w.Code != 200 || strings.Contains(w.Body.String(), "private-case-B") || strings.Contains(w.Body.String(), review.Generation) {
			t.Fatal("public response exposed dispute details", path, w.Code)
		}
	}
	if err := st.BeginRecovery(ctx, "restore"); err != nil {
		t.Fatal(err)
	}
	if w := post(cookie, csrf); !strings.Contains(w.Header().Get("Location"), "t=err") {
		t.Fatal("old page authorized a new generation")
	}
}
