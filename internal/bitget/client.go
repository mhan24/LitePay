package bitget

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

const defaultBaseURL = "https://api.bitget.com"

type Client struct {
	exchange.BaseClient
	apiKey, apiSecret, passphrase, baseURL string
	limit                                  int
	syncTime                               bool
	receiver                               string
}

func New(apiKey, apiSecret, passphrase, baseURL string, limit int) *Client {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	if limit < 1 || limit > 100 {
		limit = 100
	}
	return &Client{
		BaseClient: exchange.NewBaseClient(150 * time.Millisecond),
		apiKey:     apiKey, apiSecret: apiSecret, passphrase: passphrase,
		baseURL: strings.TrimRight(baseURL, "/"), limit: limit, syncTime: true,
	}
}

func (c *Client) AccountUID(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	body, err := c.get(ctx, "/api/v3/account/info", nil)
	if err != nil {
		return "", err
	}
	var payload struct {
		UserID   flexString `json:"userId"`
		ParentID flexString `json:"parentId"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return "", fmt.Errorf("Bitget invalid account info response")
	}
	uid := string(payload.UserID)
	if uid == "" {
		return "", fmt.Errorf("Bitget missing account UID")
	}
	if parent := strings.TrimSpace(string(payload.ParentID)); parent != "" && parent != "0" {
		return "", fmt.Errorf("Bitget API Key 必须属于主账号（外部站内转账无法直接转入子账号）")
	}
	c.SetReceiver(&c.receiver, uid)
	return uid, nil
}

func (c *Client) History(ctx context.Context, start, end time.Time) ([]model.Transaction, error) {
	ctx, cancel, err := c.PrepareHistory(ctx, "Bitget", start, end, &c.receiver, c.AccountUID)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return exchange.PaginateCursor("Bitget", 20, func(cursor string) ([]model.Transaction, string, error) {
		return c.page(ctx, start.UnixMilli(), end.UnixMilli(), cursor)
	})
}

// Order IDs are decimal strings. Compare by length first to avoid integer overflow.
func orderLess(a, b string) bool {
	return len(a) < len(b) || len(a) == len(b) && a < b
}

func (c *Client) page(ctx context.Context, startMs, endMs int64, cursor string) ([]model.Transaction, string, error) {
	q := url.Values{"startTime": {strconv.FormatInt(startMs, 10)}, "endTime": {strconv.FormatInt(endMs, 10)}, "limit": {strconv.Itoa(c.limit)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	body, err := c.get(ctx, "/api/v3/account/deposit-records", q)
	if err != nil {
		return nil, "", err
	}
	var rows []struct {
		OrderID, RecordID, Coin, Size, Status, Dest, Type, CreatedTime flexString
	}
	if json.Unmarshal(body, &rows) != nil || rows == nil || len(rows) > c.limit {
		return nil, "", fmt.Errorf("Bitget invalid deposit records response")
	}
	receiver := c.Receiver(&c.receiver)
	out, seen := make([]model.Transaction, 0, len(rows)), map[string]bool{}
	next := ""
	for _, r := range rows {
		id, coin := string(r.OrderID), strings.ToUpper(string(r.Coin))
		ms, e := r.CreatedTime.Millis()
		if e != nil || id == "" || id[0] == '0' || strings.Trim(id, "0123456789") != "" || coin == "" || seen[id] {
			return nil, "", fmt.Errorf("Bitget invalid deposit evidence")
		}
		seen[id] = true
		// All IDs must decrease across pages, including filtered on-chain deposits.
		if cursor != "" && !orderLess(id, cursor) {
			return nil, "", fmt.Errorf("Bitget invalid deposit pagination order")
		}
		if len(rows) == c.limit && (next == "" || orderLess(id, next)) {
			next = id
		}
		if r.Dest == "on_chain" || ms < startMs || ms > endMs {
			continue
		}
		n, amountErr := r.Size.SignedUnits()
		t := model.Transaction{
			Provider: "bitget", EventID: id, Reference: string(r.RecordID),
			Receiver: receiver, Currency: coin, Units: n, OccurredAt: time.UnixMilli(ms), State: model.Confirmed,
		}
		switch {
		case amountErr != nil:
			t.Units, t.State, t.Reason, t.RawAmount = 0, model.Rejected, "invalid_amount", string(r.Size)
		case n <= 0 || r.Type != "deposit":
			t.State, t.Reason = model.Rejected, "not_internal_deposit"
		case r.Dest == "":
			t.State, t.Reason = model.Unconfirmed, "internal_transfer_unverified"
		case r.Dest != "internal_transfer":
			t.State, t.Reason = model.Rejected, "not_internal_deposit"
		case r.Status == "fail":
			t.State, t.Reason = model.Rejected, "deposit_failed"
		case r.Status != "success":
			t.State, t.Reason = model.Unconfirmed, "deposit_not_completed"
		}
		out = append(out, t)
	}
	return out, next, nil
}

func (c *Client) get(ctx context.Context, path string, q url.Values) (json.RawMessage, error) {
	if strings.TrimSpace(c.apiKey) == "" || strings.TrimSpace(c.apiSecret) == "" || strings.TrimSpace(c.passphrase) == "" {
		return nil, fmt.Errorf("未配置 Bitget API Key / Secret / Passphrase")
	}
	return c.SignedGet(ctx, "Bitget", c.baseURL, path, q.Encode(), &c.syncTime, c.syncServerTime,
		func(now time.Time, reqPath, _ string) map[string]string {
			ts := strconv.FormatInt(now.UnixMilli(), 10)
			return map[string]string{
				"Accept": "application/json", "Content-Type": "application/json", "locale": "en-US",
				"ACCESS-KEY": c.apiKey, "ACCESS-SIGN": sign.HmacSHA256Base64(ts+"GET"+reqPath, c.apiSecret),
				"ACCESS-TIMESTAMP": ts, "ACCESS-PASSPHRASE": c.passphrase,
			}
		},
		func(status int, body []byte) (json.RawMessage, error) {
			var env struct {
				Code flexString      `json:"code"`
				Data json.RawMessage `json:"data"`
			}
			decodeErr := json.Unmarshal(body, &env)
			return exchange.ParseEnvelope("Bitget", status, string(env.Code), "00000", env.Data, decodeErr, "未返回明确的数据载荷",
				func(s int, code string) error {
					return &APIError{HTTPStatus: s, Code: exchange.NumericCode(code, 5, 5)}
				})
		},
		func(err error) bool {
			var apiErr *APIError
			return errors.As(err, &apiErr) && (apiErr.Code == "40005" || apiErr.Code == "40008")
		},
	)
}

func (c *Client) syncServerTime(ctx context.Context) error {
	return c.SyncTime(ctx, "Bitget", c.baseURL, "/api/v3/market/time", func(body []byte) (int64, error) {
		var p struct {
			Code flexString
			Data struct{ ServerTime flexString }
		}
		if json.Unmarshal(body, &p) != nil || p.Code != "00000" {
			return 0, fmt.Errorf("Bitget 时间接口响应无效")
		}
		return p.Data.ServerTime.Millis()
	})
}
