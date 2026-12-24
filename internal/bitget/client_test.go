package bitget

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"litepay/internal/model"
	"litepay/internal/sign"
)

func TestAccountUIDAndSignature(t *testing.T) {
	const (
		apiKey     = "bg-key"
		apiSecret  = "bg-secret"
		passphrase = "bg-pass"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/market/time":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "00000",
				"data": map[string]any{"serverTime": "1700000000123"},
			})
		case "/api/v3/account/info":
			ts := r.Header.Get("ACCESS-TIMESTAMP")
			reqPath := r.URL.RequestURI()
			wantSig := sign.HmacSHA256Base64(ts+"GET"+reqPath, apiSecret)
			if r.Header.Get("ACCESS-KEY") != apiKey || r.Header.Get("ACCESS-PASSPHRASE") != passphrase || r.Header.Get("ACCESS-SIGN") != wantSig {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "00000",
				"data": map[string]any{"userId": "55667788", "parentId": ""},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := New(apiKey, apiSecret, passphrase, srv.URL, 100)
	cli.UseTestTransport()
	uid, err := cli.AccountUID(context.Background())
	if err != nil {
		t.Fatalf("AccountUID failed: %v", err)
	}
	if uid != "55667788" {
		t.Fatalf("uid = %q, want 55667788", uid)
	}
}

func TestAccountUIDRejectsSubAccount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":"00000","data":{"userId":"222","parentId":"111"}}`)
	}))
	defer srv.Close()
	c := New("k", "s", "p", srv.URL, 100)
	c.UseTestTransport()
	c.syncTime = false
	if _, err := c.AccountUID(t.Context()); err == nil {
		t.Fatal("accepted sub-account")
	}
}

func TestV3ErrorsDoNotRetryOtherEndpoints(t *testing.T) {
	for _, path := range []string{"/api/v3/account/info", "/api/v3/account/deposit-records"} {
		t.Run(path, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != path {
					t.Errorf("unexpected request to %s", r.URL.Path)
				}
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"code":"25245","msg":"Account mode error"}`)
			}))
			defer srv.Close()
			c := New("k", "s", "p", srv.URL, 100)
			c.UseTestTransport()
			c.syncTime = false
			if path == "/api/v3/account/deposit-records" {
				c.receiver = "90001"
			}
			rows, err := c.History(t.Context(), time.UnixMilli(1000), time.UnixMilli(2000))
			var apiErr *APIError
			if rows != nil || !errors.As(err, &apiErr) || apiErr.Code != "25245" || calls.Load() != 1 || !strings.Contains(err.Error(), "UTA") {
				t.Fatalf("rows=%v err=%v requests=%d", rows, err, calls.Load())
			}
		})
	}
}

func TestHistoryPaginationFilteringAndStates(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/api/v3/account/deposit-records" || q.Get("startTime") != "1000" || q.Get("endTime") != "2000" || q.Get("limit") != "2" {
			t.Errorf("unexpected deposit request %s", r.URL.RequestURI())
		}
		ts := r.Header.Get("ACCESS-TIMESTAMP")
		if r.Header.Get("ACCESS-SIGN") != sign.HmacSHA256Base64(ts+"GET"+r.URL.RequestURI(), "s") {
			t.Error("invalid query signature")
		}
		switch calls.Add(1) {
		case 1:
			if q.Has("cursor") {
				t.Error("first page must omit cursor")
			}
			fmt.Fprint(w, `{"code":"00000","data":[
    {"orderId":"302","coin":"USDT","type":"deposit","size":"99","status":"success","dest":"on_chain","createdTime":"1500"},
    {"orderId":"100000000000000000000","recordId":"100000000000000000000","coin":"usdt","type":"deposit","size":"15.25","status":"success","dest":"internal_transfer","createdTime":"1500"}
   ]}`)
		case 2:
			if q.Get("cursor") != "302" {
				t.Errorf("cursor %s", q.Get("cursor"))
			}
			fmt.Fprint(w, `{"code":"00000","data":[
    {"orderId":"301","coin":"USDC","type":"deposit","size":"3.5","status":"pending","dest":"internal_transfer","createdTime":"1400"},
    {"orderId":"300","coin":"USDT","type":"deposit","size":"1.12345678","status":"success","dest":"internal_transfer","createdTime":"1300"}
   ]}`)
		case 3:
			if q.Get("cursor") != "300" {
				t.Errorf("cursor %s", q.Get("cursor"))
			}
			fmt.Fprint(w, `{"code":"00000","data":[]}`)
		default:
			t.Error("extra page")
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New("k", "s", "p", srv.URL, 2)
	c.UseTestTransport()
	c.syncTime, c.receiver = false, "90001"
	rows, err := c.History(t.Context(), time.UnixMilli(1000), time.UnixMilli(2000))
	if err != nil || len(rows) != 3 || calls.Load() != 3 {
		t.Fatalf("rows=%v err=%v pages=%d", rows, err, calls.Load())
	}
	if rows[0].Provider != "bitget" || rows[0].Receiver != "90001" || rows[0].EventID != "100000000000000000000" || rows[0].Reference != rows[0].EventID || rows[0].State != model.Confirmed || rows[0].Units != 15250000 || rows[0].Currency != "USDT" {
		t.Fatal(rows[0])
	}
	if rows[1].State != model.Unconfirmed || rows[1].Reason != "deposit_not_completed" {
		t.Fatal(rows[1])
	}
	if rows[2].State != model.Rejected || rows[2].Reason != "invalid_amount" || rows[2].RawAmount != "1.12345678" {
		t.Fatal(rows[2])
	}
}

func TestTimestampErrorResyncsAndRetriesOnce(t *testing.T) {
	var timeCalls atomic.Int32
	var accountCalls atomic.Int32
	const syncedTimeMS = int64(1700000600000)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/market/time":
			if timeCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "00000",
				"data": map[string]any{"serverTime": strconv.FormatInt(syncedTimeMS, 10)},
			})
		case "/api/v3/account/info":
			if accountCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "40005", "msg": "timestamp expired"})
				return
			}
			ms, err := strconv.ParseInt(r.Header.Get("ACCESS-TIMESTAMP"), 10, 64)
			if err != nil || ms < syncedTimeMS || ms > syncedTimeMS+5000 {
				t.Errorf("unexpected retried ACCESS-TIMESTAMP: %q (%v)", r.Header.Get("ACCESS-TIMESTAMP"), err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "00000", "data": map[string]any{"userId": "55667788"}})
		}
	}))
	defer srv.Close()

	cli := New("k", "s", "p", srv.URL, 100)
	cli.UseTestTransport()
	uid, err := cli.AccountUID(context.Background())
	if err != nil || uid != "55667788" {
		t.Fatalf("expected resync recovery on 40005, got uid=%q err=%v", uid, err)
	}
	if timeCalls.Load() != 2 || accountCalls.Load() != 2 {
		t.Fatalf("unexpected call counts: time=%d account=%d", timeCalls.Load(), accountCalls.Load())
	}
}

func TestContextCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
	}))
	defer func() {
		close(release)
		srv.Close()
	}()

	cli := New("secret-key", "secret-val", "secret-pass", srv.URL, 100)
	cli.UseTestTransport()
	cli.syncTime = false
	defer cli.CloseIdleConnections()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := cli.AccountUID(ctx)
		errCh <- err
	}()
	<-started
	cancel()
	err := <-errCh
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled to be preserved, got %v", err)
	}
	if strings.Contains(err.Error(), srv.URL) || strings.Contains(err.Error(), "secret-") {
		t.Fatalf("canceled error leaked endpoint or credentials: %v", err)
	}
}

func TestDepositEvidence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":"00000","data":[
   {"orderId":"90","type":"deposit","coin":"USDT","size":"1","status":"fail","dest":"internal_transfer","createdTime":"1500"},
   {"orderId":"89","type":"withdraw","coin":"USDT","size":"1","status":"success","dest":"internal_transfer","createdTime":"1500"},
   {"orderId":"88","type":"deposit","coin":"USDT","size":"1","status":"unknown","dest":"internal_transfer","createdTime":"1500"},
   {"orderId":"87","type":"deposit","coin":"USDT","size":"1","status":"success","dest":"internal","createdTime":"1500"},
   {"orderId":"86","type":"deposit","coin":"USDT","size":"1","status":"success","createdTime":"1500"},
   {"orderId":"85","coin":"USDT","size":"1","status":"success","dest":"internal_transfer","createdTime":"1500"},
   {"orderId":"84","type":"deposit","coin":"USDT","size":"1","status":"success","dest":"internal_transfer","createdTime":"999"}
  ]}`)
	}))
	defer srv.Close()
	c := New("k", "s", "p", srv.URL, 100)
	c.UseTestTransport()
	c.syncTime, c.receiver = false, "receiver"
	rows, err := c.History(t.Context(), time.UnixMilli(1000), time.UnixMilli(2000))
	want := []string{"deposit_failed", "not_internal_deposit", "deposit_not_completed", "not_internal_deposit", "internal_transfer_unverified", "not_internal_deposit"}
	if err != nil || len(rows) != len(want) {
		t.Fatal(rows, err)
	}
	for i, reason := range want {
		state := model.Rejected
		if i == 2 || i == 4 {
			state = model.Unconfirmed
		}
		if rows[i].State != state || rows[i].Reason != reason {
			t.Errorf("row %d: %+v", i, rows[i])
		}
	}
}

func TestInvalidSecondPageDiscardsHistory(t *testing.T) {
	for _, body := range []string{`{"list":[],"cursor":""}`, `null`, `[{"id":"1","coin":"USDT","ts":"1500"}]`,
		`[{"orderId":"42","coin":"USDT","createdTime":"1500","dest":"on_chain"}]`,
		`[{"orderId":"100","coin":"USDT","createdTime":"1500"}]`,
		`[{"orderId":"abc","coin":"USDT","createdTime":"1500"}]`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !r.URL.Query().Has("cursor") {
				fmt.Fprint(w, `{"code":"00000","data":[{"orderId":"42","coin":"USDT","size":"1","type":"deposit","dest":"internal_transfer","status":"success","createdTime":"1500"}]}`)
				return
			}
			fmt.Fprintf(w, `{"code":"00000","data":%s}`, body)
		}))
		c := New("k", "s", "p", srv.URL, 1)
		c.UseTestTransport()
		c.syncTime, c.receiver = false, "receiver"
		rows, err := c.History(t.Context(), time.UnixMilli(1000), time.UnixMilli(2000))
		srv.Close()
		if err == nil || rows != nil {
			t.Errorf("accepted %s: %v %v", body, rows, err)
		}
	}
}
