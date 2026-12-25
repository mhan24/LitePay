package okx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"litepay/internal/exchange"
	"litepay/internal/model"
	"litepay/internal/sign"
)

type flexString = exchange.Text

const defaultBaseURL = "https://openapi.okx.com"

type Client struct {
	exchange.BaseClient
	apiKey, apiSecret, passphrase, baseURL string
	limit                                  int
	syncTime                               bool
	receiver                               string
}

func New(key, secret, pass, base string, limit int) *Client {
	if base == "" {
		base = defaultBaseURL
	}
	if limit < 1 || limit > 100 {
		limit = 100
	}
	return &Client{BaseClient: exchange.NewBaseClient(200 * time.Millisecond), apiKey: key, apiSecret: secret, passphrase: pass, baseURL: strings.TrimRight(base, "/"), limit: limit, syncTime: true}
}

func (c *Client) AccountUID(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	body, err := c.get(ctx, "/api/v5/account/config", nil)
	if err != nil {
		return "", err
	}
	var rows []struct {
		UID exchange.Text `json:"uid"`
	}
	if json.Unmarshal(body, &rows) != nil || len(rows) != 1 || rows[0].UID == "" {
		return "", fmt.Errorf("OKX missing account UID")
	}
	uid := string(rows[0].UID)
	c.SetReceiver(&c.receiver, uid)
	return uid, nil
}

func (c *Client) History(ctx context.Context, start, end time.Time) ([]model.Transaction, error) {
	ctx, cancel, err := c.PrepareHistory(ctx, "OKX", start, end, &c.receiver, c.AccountUID)
	if err != nil {
		return nil, err
	}
	defer cancel()
	startMs, endMs := start.UnixMilli(), end.UnixMilli()
	out, index, boundary, after := []model.Transaction{}, map[string]int{}, map[string]struct{}{}, endMs+1
	for page := 0; page < 20; page++ {
		rows, err := c.page(ctx, after)
		if err != nil {
			return nil, err
		}
		oldest := after
		for _, t := range rows {
			ms := t.OccurredAt.UnixMilli()
			if ms == after-1 {
				delete(boundary, t.EventID)
			}
			oldest = min(oldest, ms)
			if out, err = exchange.AppendHistory(out, index, t); err != nil {
				return nil, err
			}
		}
		if len(boundary) != 0 {
			if len(rows) >= c.limit {
				return nil, fmt.Errorf("OKX crowded timestamp boundary: %w", exchange.ErrHistoryLimit)
			}
			return nil, errors.New("OKX receipt disappeared from overlapping history pages")
		}
		if len(rows) < c.limit || oldest < startMs {
			return slices.DeleteFunc(out, func(t model.Transaction) bool { return t.OccurredAt.UnixMilli() < startMs }), nil
		}
		if next := oldest + 1; next >= after {
			return nil, fmt.Errorf("OKX incomplete timestamp boundary: %w", exchange.ErrHistoryLimit)
		} else {
			for _, t := range rows {
				if t.OccurredAt.UnixMilli() == oldest {
					boundary[t.EventID] = struct{}{}
				}
			}
			after = next
		}
	}
	return nil, fmt.Errorf("OKX: %w", exchange.ErrHistoryLimit)
}

func (c *Client) page(ctx context.Context, after int64) ([]model.Transaction, error) {
	body, e := c.get(ctx, "/api/v5/asset/deposit-history", url.Values{"type": {"3"}, "limit": {strconv.Itoa(c.limit)}, "after": {strconv.FormatInt(after, 10)}})
	if e != nil {
		return nil, e
	}
	var rows []struct {
		ID        exchange.Text `json:"depId"`
		Reference exchange.Text `json:"fromWdId"`
		Currency  exchange.Text `json:"ccy"`
		Amount    exchange.Text `json:"amt"`
		State     exchange.Text `json:"state"`
		Time      exchange.Text `json:"ts"`
	}
	if json.Unmarshal(body, &rows) != nil || rows == nil {
		return nil, fmt.Errorf("OKX invalid deposit response")
	}
	receiver := c.Receiver(&c.receiver)
	out, seen := make([]model.Transaction, 0, len(rows)), map[string]bool{}
	for _, r := range rows {
		ms, e := r.Time.Millis()
		if e != nil || ms >= after || r.ID == "" || strings.TrimSpace(string(r.Currency)) == "" || seen[string(r.ID)] {
			return nil, fmt.Errorf("OKX invalid deposit evidence")
		}
		seen[string(r.ID)] = true
		n, amountErr := r.Amount.SignedUnits()
		t := model.Transaction{Provider: "okx", EventID: string(r.ID), Reference: string(r.Reference), Receiver: receiver, Currency: strings.ToUpper(string(r.Currency)), Units: n, OccurredAt: time.UnixMilli(ms), State: model.Confirmed}
		switch {
		case amountErr != nil:
			t.Units, t.State, t.Reason, t.RawAmount = 0, model.Rejected, "invalid_amount", string(r.Amount)
		case n <= 0:
			t.State, t.Reason = model.Rejected, "not_internal_deposit"
		case r.Reference == "":
			t.State, t.Reason = model.Unconfirmed, "internal_transfer_unverified"
		case r.State != "2":
			t.State, t.Reason = model.Unconfirmed, "deposit_not_completed"
		}
		out = append(out, t)
	}
	return out, nil
}

func (c *Client) get(ctx context.Context, path string, q url.Values) (json.RawMessage, error) {
	if strings.TrimSpace(c.apiKey) == "" || strings.TrimSpace(c.apiSecret) == "" || strings.TrimSpace(c.passphrase) == "" {
		return nil, fmt.Errorf("未配置 OKX API Key / Secret / Passphrase")
	}
	return c.SignedGet(ctx, "OKX", c.baseURL, path, q.Encode(), &c.syncTime, c.syncServerTime,
		func(now time.Time, reqPath, _ string) map[string]string {
			ts := now.UTC().Format("2006-01-02T15:04:05.000Z")
			return map[string]string{
				"Accept": "application/json", "Content-Type": "application/json",
				"OK-ACCESS-KEY": c.apiKey, "OK-ACCESS-SIGN": sign.HmacSHA256Base64(ts+"GET"+reqPath, c.apiSecret),
				"OK-ACCESS-TIMESTAMP": ts, "OK-ACCESS-PASSPHRASE": c.passphrase,
			}
		},
		func(status int, body []byte) (json.RawMessage, error) {
			var env struct {
				Code flexString      `json:"code"`
				Data json.RawMessage `json:"data"`
			}
			decodeErr := json.Unmarshal(body, &env)
			return exchange.ParseEnvelope("OKX", status, string(env.Code), "0", env.Data, decodeErr, "未返回明确的数据数组",
				func(s int, code string) error {
					return &APIError{HTTPStatus: s, Code: exchange.NumericCode(code, 5, 5)}
				})
		},
		func(err error) bool {
			var apiErr *APIError
			return errors.As(err, &apiErr) && apiErr.Code == "50102"
		},
	)
}

func (c *Client) syncServerTime(ctx context.Context) error {
	return c.SyncTime(ctx, "OKX", c.baseURL, "/api/v5/public/time", func(body []byte) (int64, error) {
		var p struct {
			Code flexString
			Data []struct{ TS flexString }
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return 0, err
		}
		if p.Code != "0" || len(p.Data) == 0 {
			return 0, fmt.Errorf("OKX 时间接口响应无效")
		}
		ms, err := strconv.ParseInt(string(p.Data[0].TS), 10, 64)
		if err != nil || ms <= 0 {
			return 0, fmt.Errorf("OKX invalid server timestamp")
		}
		return ms, nil
	})
}
