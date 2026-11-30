package exchange_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"litepay/internal/bitget"
	"litepay/internal/bybit"
	"litepay/internal/okx"
)

func TestCancellationDuringClockResync(t *testing.T) {
	type client interface {
		UseTestTransport()
		AccountUID(context.Context) (string, error)
	}
	for _, tc := range []struct {
		name, clock, expired string
		newClient            func(base string) client
	}{
		{"okx", `{"code":"0","data":[{"ts":"1700000000000"}]}`, `{"code":"50102"}`, func(base string) client { return okx.New("k", "s", "p", base, 10) }},
		{"bybit", `{"retCode":0,"time":1700000000000}`, `{"retCode":10002}`, func(base string) client { return bybit.New("k", "s", base, 5000, 10) }},
		{"bitget", `{"code":"00000","data":{"serverTime":"1700000000000"}}`, `{"code":"40008"}`, func(base string) client { return bitget.New("k", "s", "p", base, 10) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var expired atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/time") {
					expired.Store(true)
					fmt.Fprint(w, tc.expired)
					return
				}
				if expired.Load() {
					cancel()
					http.Error(w, "resync interrupted", http.StatusServiceUnavailable)
					return
				}
				fmt.Fprint(w, tc.clock)
			}))
			defer srv.Close()
			c := tc.newClient(srv.URL)
			c.UseTestTransport()
			if _, err := c.AccountUID(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("got %v, want context cancellation", err)
			}
		})
	}
}
