package bitget

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
	if needsClassicAPI(err) {
		body, err = c.get(ctx, "/api/v2/spot/account/info", nil)
	}
	if err != nil {
		return "", err
	}
	var payload struct {
		UserID   flexString `json:"userId"`
		UID      flexString `json:"uid"`
		ParentID flexString `json:"parentId"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return "", fmt.Errorf("Bitget invalid account info response")
	}
	uid := firstNonEmpty(string(payload.UserID), string(payload.UID))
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
	startMs, endMs, useV3, included := start.UnixMilli(), end.UnixMilli(), true, map[string]bool{}
	return exchange.PaginateCursor("Bitget", 20, func(page int, cursor string) ([]model.Transaction, string, error) {
		rows, next, err := c.page(ctx, useV3, startMs, endMs, cursor, included)
		if useV3 && page == 0 && needsClassicAPI(err) {
			useV3 = false
			return c.page(ctx, false, startMs, endMs, "", included)
		}
		return rows, next, err
	})
}

func needsClassicAPI(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (apiErr.HTTPStatus == http.StatusNotFound || apiErr.Code == "25245" || apiErr.Code == "40085")
}

func (c *Client) page(ctx context.Context, useV3 bool, startMs, endMs int64, cursor string, included map[string]bool) ([]model.Transaction, string, error) {
	endpoint := "/api/v3/account/deposit-records"
	q := url.Values{"startTime": {strconv.FormatInt(startMs, 10)}, "endTime": {strconv.FormatInt(endMs, 10)}, "limit": {strconv.Itoa(c.limit)}}
	if !useV3 {
		endpoint = "/api/v2/spot/wallet/deposit-records"
		if cursor != "" {
			q.Set("idLessThan", cursor)
		}
	} else if cursor != "" {
		q.Set("cursor", cursor)
	}
	body, err := c.get(ctx, endpoint, q)
	if err != nil {
		return nil, "", err
	}
	type rawRow struct {
		OrderID, ID, TradeID, TxID, Coin, Size, Amount, Status, Dest, RecordType, Type, CTime, CreatedTime, TS flexString
	}
	var rows []rawRow
	var nextCursor string
	isObject := strings.HasPrefix(strings.TrimSpace(string(body)), "{")
	if isObject {
		var container struct {
			List   []rawRow    `json:"list"`
			Cursor *flexString `json:"cursor"`
		}
		if json.Unmarshal(body, &container) != nil || container.List == nil || container.Cursor == nil {
			return nil, "", fmt.Errorf("Bitget invalid deposit records response")
		}
		rows, nextCursor = container.List, string(*container.Cursor)
	} else if json.Unmarshal(body, &rows) != nil || rows == nil {
		return nil, "", fmt.Errorf("Bitget invalid deposit records response")
	}

	receiver := c.Receiver(&c.receiver)
	out := make([]model.Transaction, 0, len(rows))
	seen := map[string]bool{}
	deriveCursor := !isObject && len(rows) >= c.limit
	smallestID := ""
	for _, r := range rows {
		id := firstNonEmpty(string(r.OrderID), string(r.ID))
		coin := strings.ToUpper(strings.TrimSpace(string(r.Coin)))
		tsField := firstNonEmpty(r.CTime, r.CreatedTime, r.TS)
		ms, e := tsField.Millis()
		if e != nil || id == "" || coin == "" || seen[id] {
			return nil, "", fmt.Errorf("Bitget invalid deposit evidence")
		}
		seen[id] = true
		if deriveCursor && !useV3 {
			nextCursor = id
		} else if deriveCursor {
			if strings.Trim(id, "0123456789") != "" {
				return nil, "", fmt.Errorf("Bitget invalid numeric pagination ID")
			}
			digits := strings.TrimLeft(id, "0")
			if nextCursor == "" || len(digits) < len(smallestID) || len(digits) == len(smallestID) && digits < smallestID {
				nextCursor, smallestID = id, digits
			}
		}
		dest := strings.ToLower(firstNonEmpty(string(r.Dest), string(r.RecordType)))
		keep := dest != "on_chain" && dest != "onchain" && ms >= startMs && ms <= endMs
		if previous, ok := included[id]; ok && previous != keep {
			return nil, "", fmt.Errorf("Bitget conflicting deposit evidence across pages")
		}
		included[id] = keep
		if !keep {
			continue
		}
		rawAmt := firstNonEmpty(r.Size, r.Amount)
		n, amountErr := rawAmt.SignedUnits()
		t := model.Transaction{
			Provider: "bitget", EventID: id, Reference: firstNonEmpty(string(r.TradeID), string(r.TxID), id),
			Receiver: receiver, Currency: coin, Units: n, OccurredAt: time.UnixMilli(ms), State: model.Confirmed,
		}
		status := strings.ToLower(strings.TrimSpace(string(r.Status)))
		switch {
		case amountErr != nil:
			t.Units, t.State, t.Reason, t.RawAmount = 0, model.Rejected, "invalid_amount", string(rawAmt)
		case n <= 0 || r.Type != "" && !strings.EqualFold(string(r.Type), "deposit"):
			t.State, t.Reason = model.Rejected, "not_internal_deposit"
		case dest == "":
			t.State, t.Reason = model.Unconfirmed, "internal_transfer_unverified"
		case dest != "internal_transfer" && dest != "internal":
			t.State, t.Reason = model.Rejected, "not_internal_deposit"
		case isFailedDepositStatus(status):
			t.State, t.Reason = model.Rejected, "deposit_failed"
		case status != "success":
			t.State, t.Reason = model.Unconfirmed, "deposit_not_completed"
		}
		out = append(out, t)
	}
	return out, nextCursor, nil
}

func firstNonEmpty[T ~string](vals ...T) T {
	for _, v := range vals {
		if s := strings.TrimSpace(string(v)); s != "" {
			return T(s)
		}
	}
	return ""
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
			return exchange.ParseEnvelope("Bitget", status, string(env.Code), "00000", env.Data, json.Unmarshal(body, &env), "未返回明确的数据载荷",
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
	return c.SyncTime(ctx, "Bitget", c.baseURL, []string{"/api/v3/public/time", "/api/v2/public/time"}, func(body []byte) (int64, error) {
		var p struct {
			Code, RequestTime flexString
			Data              struct{ ServerTime flexString }
		}
		if json.Unmarshal(body, &p) != nil || string(p.Code) != "00000" {
			return 0, fmt.Errorf("Bitget 时间接口响应无效")
		}
		if ms, err := p.Data.ServerTime.Millis(); err == nil && ms > 0 {
			return ms, nil
		}
		return p.RequestTime.Millis()
	})
}

func isFailedDepositStatus(status string) bool {
	switch status {
	case "fail", "failed", "reject", "rejected", "cancel", "canceled", "cancelled",
		"pending_fail", "pending_review_fail", "wallet_fail", "deposit_check_fail":
		return true
	}
	return false
}
