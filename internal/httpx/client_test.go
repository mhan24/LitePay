package httpx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

func TestPublicDialerFallsBackWithinRequestBudget(t *testing.T) {
	v4 := netip.MustParseAddr("1.1.1.1")
	v6 := netip.MustParseAddr("2606:4700:4700::1111")
	for _, tc := range []struct {
		name    string
		ips     []netip.Addr
		timeout time.Duration
		maxWait time.Duration
	}{
		{"v6 to v4", []netip.Addr{v6, v6.Next(), v4}, 2 * time.Second, time.Second},
		{"v4 to v6", []netip.Addr{v4, v4.Next(), v6}, 2 * time.Second, time.Second},
		{"same family", []netip.Addr{v4, v4.Next(), v4.Next().Next()}, 10 * time.Second, 8 * time.Second},
		{"short budget", []netip.Addr{v6, v4}, 100 * time.Millisecond, 75 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
				defer cancel()
				start := time.Now()
				good := net.JoinHostPort(tc.ips[len(tc.ips)-1].String(), "443")
				client, peer := net.Pipe()
				defer client.Close()
				defer peer.Close()
				dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
					if network == "tcp" && addr == good {
						return client, nil
					}
					<-ctx.Done()
					return nil, ctx.Err()
				}
				conn, err := dialPublicIPs(ctx, "tcp", "443", tc.ips, dial)
				if err != nil || conn != client || time.Since(start) > tc.maxWait {
					t.Fatalf("fallback after %v: conn=%v err=%v", time.Since(start), conn, err)
				}
			})
		})
	}
}

func TestPublicDialerClosesLateSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ips := []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("2606:4700:4700::1111")}
		late, peer := net.Pipe()
		defer peer.Close()
		good, server := net.Pipe()
		defer good.Close()
		defer server.Close()
		dial := func(ctx context.Context, _, addr string) (net.Conn, error) {
			if addr == "1.1.1.1:443" {
				<-ctx.Done()
				return late, nil
			}
			return good, nil
		}
		conn, err := dialPublicIPs(t.Context(), "tcp", "443", ips, dial)
		if err != nil || conn != good {
			t.Fatalf("unexpected winner: %v %v", conn, err)
		}
		synctest.Wait()
		peer.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatalf("late connection not closed: %v", err)
		}
	})
}

func TestPublicDialerImmediateFailureAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ips := []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("2606:4700:4700::1111")}
		start := time.Now()
		refused := errors.New("refused")
		attempts := make(chan string, 2)
		dial := func(ctx context.Context, _, addr string) (net.Conn, error) {
			attempts <- addr
			return nil, refused
		}
		_, err := dialPublicIPs(t.Context(), "tcp", "443", ips, dial)
		if !errors.Is(err, refused) || len(attempts) != 2 || time.Since(start) != 0 {
			t.Fatalf("immediate failures: %d attempts after %v, err=%v", len(attempts), time.Since(start), err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = dialPublicIPs(ctx, "tcp", "443", ips, dial)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled dial: %v", err)
		}
	})
}

func TestDialRaceStartsAlternateWhenFallbackWasAlreadyReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		refused := errors.New("refused at fallback deadline")
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		results := make(chan dialResult)
		go func() { results <- dialResult{err: refused} }()
		client, peer := net.Pipe()
		defer client.Close()
		defer peer.Close()
		stopped, alternateStarts := false, 0
		conn, err := raceDialFamilies(ctx, results, make(chan time.Time),
			func() bool { stopped = true; return false },
			func() {
				alternateStarts++
				go func() { results <- dialResult{conn: client} }()
			})
		if err != nil || conn != client || !stopped || alternateStarts != 1 {
			t.Fatalf("conn=%v err=%v stopped=%v alternate starts=%d", conn, err, stopped, alternateStarts)
		}
	})
}

func TestClientCarriesCallbackDeadlineIntoDial(t *testing.T) {
	client := NewClient(time.Minute, false)
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	refused := errors.New("stop before network")
	client.inner.Transport.(*http.Transport).DialContext = func(dialCtx context.Context, _, _ string) (net.Conn, error) {
		if got, _ := dialCtx.Value(dialDeadlineKey{}).(time.Time); !got.Equal(deadline) {
			return nil, errors.New("lost callback deadline")
		}
		return nil, refused
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://merchant.test/callback", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = client.Do(req); !errors.Is(err, refused) {
		t.Fatalf("unexpected transport result: %v", err)
	}
}

func TestPublicDialerChecksAllAddressesBeforeConnecting(t *testing.T) {
	ips := []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("::1")}
	dial := func(context.Context, string, string) (net.Conn, error) {
		t.Error("dialing despite non-public DNS result")
		return nil, errors.New("unexpected dial")
	}
	if _, err := dialPublicIPs(t.Context(), "tcp", "443", ips, dial); err == nil {
		t.Fatal("accepted mixed public/private DNS results")
	}
}

func TestPublicIPRejectsInternalAndReservedRanges(t *testing.T) {
	for _, raw := range []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.1.1",
		"100.64.0.1", "192.0.2.1", "198.51.100.1", "203.0.113.1", "::1", "fc00::1", "fe80::1",
		"100:0:0:1::1", "3fff:fff::1", "5f00::1",
		"2001:db8::1%lo0", "64:ff9b::1%eth0", "2606:4700:4700::1111%lo0", "100::1", "2001::1", "2001:2::1", "::127.0.0.1", "::ffff:127.0.0.1", "192.88.99.1", "fec0::1",
	} {
		if publicIP(netip.MustParseAddr(raw)) {
			t.Fatalf("accepted internal address %s", raw)
		}
	}
	for _, raw := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		if !publicIP(netip.MustParseAddr(raw)) {
			t.Fatalf("rejected public address %s", raw)
		}
	}
}

func TestClientRejectsOversizedResponseAndDoesNotFollowRedirects(t *testing.T) {
	var redirected bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/target", http.StatusFound)
		case "/target":
			redirected = true
			w.WriteHeader(http.StatusOK)
		case "/oversized":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("a"), maxResponseBytes+1))
		}
	}))
	defer srv.Close()

	cli := NewClient(5*time.Second, true)
	defer cli.CloseIdleConnections()

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/redirect", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer secret-token")
	status, _, err := cli.Do(req)
	if err != nil || status != http.StatusFound || redirected {
		t.Fatalf("expected 302 without following redirect, got status=%d redirected=%v err=%v", status, redirected, err)
	}

	bigReq, err := http.NewRequest(http.MethodGet, srv.URL+"/oversized", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cli.Do(bigReq); err == nil {
		t.Fatal("expected oversized response > 4 MiB to be rejected")
	}

	var nilClient *Client
	nilClient.CloseIdleConnections()
}

func BenchmarkResponseBody(b *testing.B) {
	payload := make([]byte, 128<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "131072")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	c := NewClient(time.Second, true)
	defer c.CloseIdleConnections()
	b.SetBytes(int64(len(payload)))
	for b.Loop() {
		req, _ := http.NewRequestWithContext(b.Context(), http.MethodGet, srv.URL, nil)
		if status, body, err := c.Do(req); err != nil || status != 200 || len(body) != len(payload) {
			b.Fatal(status, len(body), err)
		}
	}
}

func TestReadBodyLimits(t *testing.T) {
	for _, tc := range []struct {
		name   string
		length int64
		size   int
		fail   bool
	}{
		{"small", 2, 2, false},
		{"at limit", maxResponseBytes, maxResponseBytes, false},
		{"oversized header", maxResponseBytes + 1, 0, true},
		{"unknown length", -1, 1024, false},
		{"understated length", 1, maxResponseBytes + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{ContentLength: tc.length, Body: io.NopCloser(bytes.NewReader(make([]byte, tc.size)))}
			body, err := readBody(resp)
			if (err != nil) != tc.fail || (!tc.fail && len(body) != tc.size) {
				t.Fatal(len(body), err)
			}
		})
	}
	if b, err := readBody(&http.Response{ContentLength: maxResponseBytes + 1, Body: http.NoBody}); err != nil || len(b) != 0 {
		t.Fatal("HEAD", err)
	}
}

func TestShortHTTPResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "8")
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	c := NewClient(time.Second, true)
	defer c.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	if _, body, err := c.Do(req); !errors.Is(err, io.ErrUnexpectedEOF) || body != nil {
		t.Fatal(body, err)
	}
}
