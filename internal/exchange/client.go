package exchange

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"litepay/internal/httpx"
	"litepay/internal/model"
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

func (b *BaseClient) SyncOnce(ctx context.Context, name string, flag *bool, syncFn func(context.Context) error) {
	b.ClockMu.Lock()
	need := *flag
	*flag = false
	b.ClockMu.Unlock()
	if need {
		if err := syncFn(ctx); err != nil {
			slog.Debug(name+" 时间同步失败，继续使用本机时间", "error_type", fmt.Sprintf("%T", err))
		}
	}
}

func (b *BaseClient) SetReceiver(dst *string, uid string) {
	b.ClockMu.Lock()
	*dst = uid
	b.ClockMu.Unlock()
}

func (b *BaseClient) Receiver(src *string) string {
	b.ClockMu.RLock()
	v := *src
	b.ClockMu.RUnlock()
	return v
}

func (b *BaseClient) EnsureReceiver(ctx context.Context, src *string, fetch func(context.Context) (string, error)) error {
	if b.Receiver(src) != "" {
		return nil
	}
	_, err := fetch(ctx)
	return err
}

func (b *BaseClient) PrepareHistory(ctx context.Context, name string, start, end time.Time, receiver *string, fetch func(context.Context) (string, error)) (context.Context, context.CancelFunc, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	if start.IsZero() || end.Before(start) {
		cancel()
		return nil, nil, fmt.Errorf("%s invalid history time range", name)
	}
	if err := b.EnsureReceiver(ctx, receiver, fetch); err != nil {
		cancel()
		return nil, nil, err
	}
	return ctx, cancel, nil
}

func (b *BaseClient) SyncTime(ctx context.Context, name, baseURL string, endpoints []string, parseMs func([]byte) (int64, error)) error {
	single := len(endpoints) == 1
	for _, ep := range endpoints {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+ep, nil)
		if err != nil {
			return err
		}
		reqStart := time.Now()
		status, body, err := b.HTTP.Do(req)
		if err != nil || status != http.StatusOK {
			if single {
				if err != nil {
					return err
				}
				return fmt.Errorf("%s 时间接口返回 HTTP %d", name, status)
			}
			continue
		}
		if ms, err := parseMs(body); err == nil && ms > 0 {
			b.SetServerTime(reqStart, ms)
			return nil
		} else if single {
			if err != nil {
				return err
			}
			return fmt.Errorf("%s invalid server timestamp", name)
		}
	}
	return fmt.Errorf("%s 时间接口响应无效", name)
}

func (b *BaseClient) SignedGet(
	ctx context.Context, name, baseURL, path, qs string, syncFlag *bool, syncFn func(context.Context) error,
	headers func(now time.Time, reqPath, qs string) map[string]string,
	parse func(status int, body []byte) (json.RawMessage, error), isExpired func(error) bool,
) (json.RawMessage, error) {
	reqPath := path
	if qs != "" {
		reqPath += "?" + qs
	}
	return RetryOnClockSkew(ctx, func() (json.RawMessage, error) {
		if err := b.WaitRateLimit(ctx); err != nil {
			return nil, err
		}
		b.SyncOnce(ctx, name, syncFlag, syncFn)
		status, body, err := b.DoGet(ctx, name, baseURL+reqPath, headers(b.Now(), reqPath, qs))
		if err != nil {
			return nil, err
		}
		return parse(status, body)
	}, isExpired, syncFn)
}

func ParseEnvelope(name string, status int, code, okCode string, data json.RawMessage, parseErr error, emptyMsg string, makeErr func(int, string) error) (json.RawMessage, error) {
	if status != http.StatusOK {
		return nil, makeErr(status, code)
	}
	if parseErr != nil {
		return nil, fmt.Errorf("%s 响应格式无效", name)
	}
	if code != okCode {
		return nil, makeErr(status, code)
	}
	if len(data) == 0 || strings.TrimSpace(string(data)) == "null" {
		return nil, fmt.Errorf("%s %s", name, emptyMsg)
	}
	return data, nil
}

func PaginateCursor(name string, maxPages int, fetch func(page int, cursor string) ([]model.Transaction, string, error)) ([]model.Transaction, error) {
	out := []model.Transaction{}
	index := map[string]int{}
	seenCursors := map[string]bool{}
	cursor := ""
	for page := 0; page < maxPages; page++ {
		rows, next, err := fetch(page, cursor)
		if err != nil {
			return nil, err
		}
		for _, t := range rows {
			if out, err = AppendHistory(out, index, t); err != nil {
				return nil, err
			}
		}
		if next == "" {
			return out, nil
		}
		if seenCursors[next] {
			return nil, fmt.Errorf("%s repeated pagination cursor", name)
		}
		seenCursors[next] = true
		cursor = next
	}
	return nil, fmt.Errorf("%s: %w", name, ErrHistoryLimit)
}
