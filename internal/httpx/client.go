// Package httpx 提供只访问公网、限制响应大小并禁止重定向的 HTTP 客户端。
package httpx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

const (
	maxResponseBytes = 4 << 20
	dialTimeout      = 10 * time.Second
)

type dialDeadlineKey struct{}

// CanonicalHostname normalizes DNS labels using the HTTP transport's IDNA lookup
// profile. IPv6 zone identifiers are case-sensitive. An empty result is invalid.
func CanonicalHostname(host string) string {
	if strings.Contains(host, ":") {
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return ""
		}
		return ip.String()
	}
	for i := 0; i < len(host); i++ {
		if host[i] >= utf8.RuneSelf {
			ascii, err := idna.Lookup.ToASCII(host)
			if err != nil {
				return ""
			}
			return strings.ToLower(ascii)
		}
	}
	return strings.ToLower(host)
}

// NonDefaultPort returns the decimal port, or "" for the scheme's default.
func NonDefaultPort(u *url.URL) (string, bool) {
	port := u.Port()
	if port == "" {
		return "", true
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return "", false
	}
	if (u.Scheme == "https" && n == 443) || (u.Scheme == "http" && n == 80) {
		return "", true
	}
	return strconv.FormatUint(n, 10), true
}

// ParseWebURL checks the HTTP(S) links accepted by settings and rendered to buyers.
func ParseWebURL(raw string) *url.URL {
	if strings.ContainsAny(raw, "\r\n\t") {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || strings.Contains(u.Host, "\\") {
		return nil
	}
	if _, valid := NonDefaultPort(u); !valid {
		return nil
	}
	return u
}

// Client 是交易所 API 使用的 HTTP 客户端。
type Client struct {
	inner *http.Client
}

// NewClient 返回只访问公网地址、不跟随重定向的 HTTP 客户端。
// testsOnly 仅用于本地测试注入；生产代码不得传入 true。
func NewClient(timeout time.Duration, testsOnly bool) *Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	// Keep enough idle HTTP/1 connections for concurrent callback workers.
	transport.MaxIdleConnsPerHost = 32
	if !testsOnly {
		transport.DialContext = publicDialer
	}
	return &Client{inner: &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// CloseIdleConnections 关闭当前客户端连接池中的空闲连接。
func (c *Client) CloseIdleConnections() {
	if c != nil && c.inner != nil {
		c.inner.CloseIdleConnections()
	}
}

// Do 执行请求，并完整读取不超过 4 MiB 的响应正文。
func (c *Client) Do(req *http.Request) (int, []byte, error) {
	// net/http detaches its dial context from the request. Keep the original
	// budget for address selection, including a callback's shorter lease.
	deadline := time.Now().Add(c.inner.Timeout)
	if d, ok := req.Context().Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	req = req.WithContext(context.WithValue(req.Context(), dialDeadlineKey{}, deadline))
	resp, err := c.inner.Do(req) // #nosec G704 -- Production uses publicDialer to reject non-public DNS results and dial validated IPs directly; proxies and redirects are disabled.
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := readBody(resp)
	return resp.StatusCode, body, err
}

func readBody(resp *http.Response) ([]byte, error) {
	// Reserve space for a known length plus the EOF read. Chunked and
	// transparently decompressed bodies still use the same hard limit.
	if resp.Body == http.NoBody {
		return nil, nil
	}
	var buf bytes.Buffer
	if n := resp.ContentLength; n > 0 {
		if n > maxResponseBytes {
			return nil, errors.New("交易所响应超过 4 MiB")
		}
		buf.Grow(int(n) + bytes.MinRead)
	}
	if _, err := buf.ReadFrom(io.LimitReader(resp.Body, maxResponseBytes+1)); err != nil {
		return nil, err
	}
	if buf.Len() > maxResponseBytes {
		return nil, errors.New("交易所响应超过 4 MiB")
	}
	return buf.Bytes(), nil
}

func publicDialer(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(dialTimeout)
	if d, ok := ctx.Value(dialDeadlineKey{}).(time.Time); ok && d.Before(deadline) {
		deadline = d
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{KeepAlive: 30 * time.Second}
	return dialPublicIPs(ctx, network, port, ips, dialer.DialContext)
}

type dialFunc func(context.Context, string, string) (net.Conn, error)

type dialResult struct {
	conn net.Conn
	err  error
}

func dialPublicIPs(ctx context.Context, network, port string, ips []netip.Addr, dial dialFunc) (net.Conn, error) {
	if len(ips) == 0 {
		return nil, errors.New("域名没有可用地址")
	}
	// Validate the entire answer before dialing. Never resolve a hostname again
	// after validation, even when falling back to the other address family.
	var primary, alternate []netip.Addr
	for _, ip := range ips {
		if !publicIP(ip) {
			return nil, errors.New("不允许访问内部或保留网络")
		}
		if ip.Unmap().Is4() == ips[0].Unmap().Is4() {
			primary = append(primary, ip)
		} else {
			alternate = append(alternate, ip)
		}
	}
	if len(alternate) == 0 {
		return dialFamily(ctx, network, port, primary, dial)
	}

	// Race at most two TCP connections. The HTTP request is sent only once,
	// on the winning connection. A late success must close its socket.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan dialResult)
	run := func(group []netip.Addr) {
		conn, err := dialFamily(ctx, network, port, group, dial)
		select {
		case results <- dialResult{conn, err}:
		case <-ctx.Done():
			if conn != nil {
				conn.Close()
			}
		}
	}
	go run(primary)
	delay := 300 * time.Millisecond
	if deadline, ok := ctx.Deadline(); ok {
		delay = min(delay, time.Until(deadline)/2)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	return raceDialFamilies(ctx, results, timer.C, timer.Stop, func() { go run(alternate) })
}

func raceDialFamilies(ctx context.Context, results <-chan dialResult, fallback <-chan time.Time,
	stopFallback func() bool, launchAlternate func()) (net.Conn, error) {
	var firstErr error
	alternateStarted := false
	startAlternate := func() {
		if alternateStarted {
			return
		}
		alternateStarted = true
		launchAlternate()
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-fallback:
			startAlternate()
		case r := <-results:
			if r.err == nil {
				return r.conn, nil
			}
			if firstErr != nil {
				return nil, firstErr
			}
			firstErr = r.err
			// A false Stop result means the fallback may already be ready,
			// not that its value was consumed. Launch it unconditionally.
			_ = stopFallback()
			startAlternate()
		}
	}
}

func dialFamily(ctx context.Context, network, port string, ips []netip.Addr, dial dialFunc) (net.Conn, error) {
	deadline, bounded := ctx.Deadline()
	if !bounded {
		deadline = time.Now().Add(dialTimeout)
	}
	var lastErr error
	for i, ip := range ips {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		addr := net.JoinHostPort(ip.String(), port)
		if bounded && i == len(ips)-1 {
			return dial(ctx, network, addr)
		}
		// Share the remaining budget so a silent address cannot starve later ones.
		attempt, cancel := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(ips)-i))
		conn, dialErr := dial(attempt, network, addr)
		cancel()
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

var reservedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("100:0:0:1::/64"), // Dummy IPv6 prefix
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"), // Documentation
	netip.MustParsePrefix("5f00::/16"), // SRv6 segment identifiers
	netip.MustParsePrefix("fec0::/10"),
}

func publicIP(ip netip.Addr) bool {
	if ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, prefix := range reservedPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}
