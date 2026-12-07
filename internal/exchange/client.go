package exchange

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"litepay/internal/httpx"
)

// FormatAPIError formats a bounded exchange error code using a static reason table.
func FormatAPIError(name string, status int, rawCode string, minLen, maxLen int, reasons map[string]string) string {
	code := NumericCode(rawCode, minLen, maxLen)
	if code == "" {
		return fmt.Sprintf("%s API 返回 HTTP %d（未提供可识别的错误码）", name, status)
	}
	reason := reasons[code]
	if reason == "" {
		reason = fmt.Sprintf("请求被 %s 拒绝，请根据错误码核对 API 配置", name)
	}
	return fmt.Sprintf("%s API 请求失败（HTTP %d，错误码 %s）：%s", name, status, code, reason)
}

// BaseClient shares rate limiting, server clock synchronization, and HTTP transport
// lifecycle across read-only exchange API clients.
type BaseClient struct {
	rateMu          sync.Mutex
	nextRequest     time.Time
	requestInterval time.Duration
	HTTP            *httpx.Client
	ClockMu         sync.RWMutex
	now             func() time.Time
}

func NewBaseClient(interval time.Duration) BaseClient {
	return BaseClient{
		requestInterval: interval,
		HTTP:            httpx.NewClient(15*time.Second, false),
		now:             time.Now,
	}
}

func (b *BaseClient) UseTestTransport() {
	b.HTTP = httpx.NewClient(15*time.Second, true)
	b.requestInterval = 0
}

func (b *BaseClient) CloseIdleConnections() {
	if b != nil && b.HTTP != nil {
		b.HTTP.CloseIdleConnections()
	}
}

func (b *BaseClient) WaitRateLimit(ctx context.Context) error {
	b.rateMu.Lock()
	if delay := time.Until(b.nextRequest); delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			b.rateMu.Unlock()
			return ctx.Err()
		case <-timer.C:
		}
	}
	b.nextRequest = time.Now().Add(b.requestInterval)
	b.rateMu.Unlock()
	return nil
}

func (b *BaseClient) Now() time.Time {
	b.ClockMu.RLock()
	fn := b.now
	b.ClockMu.RUnlock()
	return fn()
}

func (b *BaseClient) SetServerTime(reqStart time.Time, serverMs int64) {
	midpoint := reqStart.Add(time.Since(reqStart) / 2)
	server := time.UnixMilli(serverMs)
	b.ClockMu.Lock()
	b.now = func() time.Time { return server.Add(time.Since(midpoint)) }
	b.ClockMu.Unlock()
}

// DoGet executes a signed GET request and returns HTTP status + body with standardized network errors.
func (b *BaseClient) DoGet(ctx context.Context, name, rawURL string, headers map[string]string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("%s invalid request", name)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	status, body, err := b.HTTP.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, nil, fmt.Errorf("%s network request failed: %w", name, ctxErr)
		}
		return 0, nil, fmt.Errorf("%s network request failed", name)
	}
	return status, body, nil
}

// RetryOnClockSkew runs once, and retries once after resyncing server time when isExpired matches.
func RetryOnClockSkew(ctx context.Context, once func() (json.RawMessage, error), isExpired func(error) bool, resync func(context.Context) error) (json.RawMessage, error) {
	data, err := once()
	if err != nil && isExpired(err) {
		if resync(ctx) == nil {
			return once()
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
	}
	return data, err
}
