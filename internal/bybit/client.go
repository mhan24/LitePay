package bybit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"litepay/internal/exchange"
	"litepay/internal/model"
	"litepay/internal/sign"
)

type flexString = exchange.Text

const defaultBaseURL = "https://api.bybit.com"

type Client struct {
	exchange.BaseClient
	apiKey, apiSecret, baseURL string
	recvWindow, limit          int
	syncTime                   bool
	receiver                   string
}

func New(apiKey, apiSecret, baseURL string, recvWindow, limit int) *Client {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	if recvWindow <= 0 || recvWindow > 60000 {
		recvWindow = 5000
	}
	if limit < 1 || limit > 50 {
		limit = 50
	}
	return &Client{
		BaseClient: exchange.NewBaseClient(100 * time.Millisecond),
		apiKey:     apiKey, apiSecret: apiSecret, baseURL: strings.TrimRight(baseURL, "/"),
		recvWindow: recvWindow, limit: limit, syncTime: true,
	}
}

func (c *Client) AccountUID(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	body, err := c.get(ctx, "/v5/user/query-api", nil)
	if err != nil {
		return "", err
	}
	var payload struct {
		UserID   flexString `json:"userID"`
		IsMaster *bool      `json:"isMaster"`
	}
	uid := ""
	if json.Unmarshal(body, &payload) != nil || strings.TrimSpace(string(payload.UserID)) == "" {
		return "", fmt.Errorf("Bybit missing account UID")
	}
	if payload.IsMaster == nil {
		return "", fmt.Errorf("Bybit missing account master status")
	}
	if !*payload.IsMaster {
		return "", fmt.Errorf("Bybit API Key 必须属于主账号（外部站内转账无法直接转入子账号）")
	}
	uid = strings.TrimSpace(string(payload.UserID))
	c.SetReceiver(&c.receiver, uid)
	return uid, nil
}

func (c *Client) History(ctx context.Context, start, end time.Time) ([]model.Transaction, error) {
	ctx, cancel, err := c.PrepareHistory(ctx, "Bybit", start, end, &c.receiver, c.AccountUID)
	if err != nil {
		return nil, err
	}
	defer cancel()
	startMs, endMs := start.UnixMilli(), end.UnixMilli()
	return exchange.PaginateCursor("Bybit", 20, func(cursor string) ([]model.Transaction, string, error) {
		return c.page(ctx, startMs, endMs, cursor)
	})
}

func (c *Client) page(ctx context.Context, startMs, endMs int64, cursor string) ([]model.Transaction, string, error) {
	q := url.Values{"startTime": {strconv.FormatInt(startMs, 10)}, "endTime": {strconv.FormatInt(endMs, 10)}, "limit": {strconv.Itoa(c.limit)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	body, err := c.get(ctx, "/v5/asset/deposit/query-internal-record", q)
	if err != nil {
		return nil, "", err
	}
	var res struct {
		NextPageCursor *flexString `json:"nextPageCursor"`
		Rows           []struct {
			ID, Type, Coin, Amount, Status, CreatedTime, TxID, ComplianceStatus flexString
		} `json:"rows"`
	}
	if json.Unmarshal(body, &res) != nil || res.Rows == nil || res.NextPageCursor == nil {
		return nil, "", fmt.Errorf("Bybit invalid internal deposit response")
	}
	receiver := c.Receiver(&c.receiver)
	out := make([]model.Transaction, 0, len(res.Rows))
	seen := map[string]bool{}
	for _, r := range res.Rows {
		id, coin := strings.TrimSpace(string(r.ID)), strings.ToUpper(strings.TrimSpace(string(r.Coin)))
		ms, e := r.CreatedTime.Millis()
		earliest := startMs
		if len(r.CreatedTime) == 10 {
			ms *= 1000
			earliest = startMs / 1000 * 1000
		}
		if e != nil || ms < earliest || ms > endMs || id == "" || coin == "" || seen[id] {
			return nil, "", fmt.Errorf("Bybit invalid internal deposit evidence")
		}
		seen[id] = true
		n, amountErr := r.Amount.SignedUnits()
		ref := strings.TrimSpace(string(r.TxID))
		if ref == "" {
			ref = id
		}
		t := model.Transaction{
			Provider: "bybit", EventID: id, Reference: ref, Receiver: receiver,
			Currency: coin, Units: n, OccurredAt: time.UnixMilli(ms), State: model.Confirmed,
		}
		status, depositType, compliance := strings.TrimSpace(string(r.Status)), strings.TrimSpace(string(r.Type)), strings.TrimSpace(string(r.ComplianceStatus))
		switch {
		case amountErr != nil:
			t.Units, t.State, t.Reason, t.RawAmount = 0, model.Rejected, "invalid_amount", string(r.Amount)
		case n <= 0 || (depositType != "" && depositType != "1"):
			t.State, t.Reason = model.Rejected, "not_internal_deposit"
		case status == "3":
			t.State, t.Reason = model.Rejected, "deposit_failed"
		case depositType == "":
			t.State, t.Reason = model.Unconfirmed, "internal_transfer_unverified"
		case status != "2":
			t.State, t.Reason = model.Unconfirmed, "deposit_not_completed"
		case compliance != "" && compliance != "0" && compliance != "3":
			t.State, t.Reason = model.Unconfirmed, "compliance_pending"
		}
		out = append(out, t)
	}
	return out, string(*res.NextPageCursor), nil
}

func (c *Client) get(ctx context.Context, path string, q url.Values) (json.RawMessage, error) {
	if strings.TrimSpace(c.apiKey) == "" || strings.TrimSpace(c.apiSecret) == "" {
		return nil, fmt.Errorf("未配置 Bybit API Key / Secret")
	}
	return c.SignedGet(ctx, "Bybit", c.baseURL, path, q.Encode(), &c.syncTime, c.syncServerTime,
		func(now time.Time, _, qs string) map[string]string {
			ts, rw := strconv.FormatInt(now.UnixMilli(), 10), strconv.Itoa(c.recvWindow)
			return map[string]string{
				"Accept": "application/json", "X-BAPI-API-KEY": c.apiKey,
				"X-BAPI-SIGN":      sign.HmacSHA256Hex(ts+c.apiKey+rw+qs, c.apiSecret),
				"X-BAPI-TIMESTAMP": ts, "X-BAPI-RECV-WINDOW": rw,
			}
		},
		func(status int, body []byte) (json.RawMessage, error) {
			var env struct {
				RetCode flexString      `json:"retCode"`
				Result  json.RawMessage `json:"result"`
			}
			decodeErr := json.Unmarshal(body, &env)
			return exchange.ParseEnvelope("Bybit", status, string(env.RetCode), "0", env.Result, decodeErr, "未返回明确的结果对象",
				func(s int, code string) error {
					return &APIError{HTTPStatus: s, Code: exchange.NumericCode(code, 4, 6)}
				})
		},
		func(err error) bool {
			var apiErr *APIError
			return errors.As(err, &apiErr) && apiErr.Code == "10002"
		},
	)
}

func (c *Client) syncServerTime(ctx context.Context) error {
	return c.SyncTime(ctx, "Bybit", c.baseURL, "/v5/market/time", func(body []byte) (int64, error) {
		var p struct {
			RetCode, Time flexString
			Result        struct{ TimeSecond, TimeNano flexString }
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return 0, err
		}
		if string(p.RetCode) != "0" {
			return 0, fmt.Errorf("Bybit 时间接口响应无效")
		}
		if nano, err := strconv.ParseInt(strings.TrimSpace(string(p.Result.TimeNano)), 10, 64); err == nil && nano > 0 {
			return nano / int64(time.Millisecond), nil
		}
		if t, err := p.Time.Millis(); err == nil {
			return t, nil
		}
		if sec, err := strconv.ParseInt(strings.TrimSpace(string(p.Result.TimeSecond)), 10, 64); err == nil && sec > 0 {
			return sec * 1000, nil
		}
		return 0, nil
	})
}
