package cancelsync

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"litepay/internal/sign"
)

type gatewayData struct {
	TradeID        string `json:"trade_id"`
	OrderID        string `json:"order_id"`
	Generation     string `json:"generation"`
	ReviewStatus   string `json:"cancellation_review_status"`
	RefundRecorded bool   `json:"refund_recorded"`
}
type gatewayReply struct {
	Code    int         `json:"status_code"`
	Message string      `json:"message"`
	Data    gatewayData `json:"data"`
}

func (r *Runner) post(ctx context.Context, endpoint string, values map[string]any, token string, control bool) (gatewayReply, error) {
	var reply gatewayReply
	if strings.TrimSpace(token) == "" {
		return reply, errors.New("missing gateway token")
	}
	timeout, limit := 10*time.Second, int64(65536)
	if control {
		for key, value := range values {
			if value == "" {
				// An empty recovery generation is itself evidence that the
				// local journal is unknown. Keep it in the signed negative
				// heartbeat so the gateway can fail closed immediately.
				if key == "generation" {
					continue
				}
				delete(values, key)
			}
		}
		var nonce [8]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return reply, err
		}
		values["nonce"] = hex.EncodeToString(nonce[:])
		timeout, limit = 3*time.Second, 4096
	}
	values["signature"] = sign.BEpusdtSignGeneric(values, token)
	raw, err := json.Marshal(values)
	if err != nil {
		return reply, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	origin, err := parseGatewayOrigin(r.gateway)
	if err != nil {
		return reply, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin.String()+endpoint, bytes.NewReader(raw))
	if err != nil {
		return reply, errors.New("invalid gateway URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 LitePay-CancelSync/1.0")
	resp, err := r.client.Do(req) // #nosec G704 -- Only the operator-configured gateway origin is used; endpoints are fixed, and redirects disabled.
	if err != nil {
		return reply, errors.New("gateway request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return reply, fmt.Errorf("gateway HTTP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return reply, errors.New("could not read gateway reply")
	}
	if int64(len(body)) > limit {
		return reply, errors.New("gateway response too large")
	}
	if err = json.Unmarshal(body, &reply); err != nil {
		return reply, errors.New("invalid gateway response")
	}
	if control && reply.Code != 200 {
		return reply, errors.New("gateway rejected signed request")
	}
	return reply, nil
}

func (r *Runner) cancel(ctx context.Context, trade, order, token string) (string, error) {
	trade, order = strings.TrimSpace(trade), strings.TrimSpace(order)
	if trade == "" || order == "" {
		return "", errors.New("missing cancellation identity")
	}
	resp, err := r.post(ctx, "/api/v1/order/cancel-transaction", map[string]any{"trade_id": trade, "order_id": order}, token, false)
	if err != nil {
		return "", err
	}
	switch resp.Code {
	case http.StatusOK:
		if resp.Data.TradeID != trade || resp.Data.OrderID != order {
			return "", errors.New("gateway returned mismatched cancellation identifiers")
		}
		return "closed", nil
	case http.StatusBadRequest:
		switch resp.Message {
		case "已支付订单不能关闭":
			return "paid_conflict", nil
		case "record not found":
			return "missing_gateway", nil
		}
	}
	return "", errors.New("gateway rejected cancellation")
}

func (r *Runner) reviewStatus(ctx context.Context, trade, order, token string) (gatewayData, error) {
	trade, order = strings.TrimSpace(trade), strings.TrimSpace(order)
	if trade == "" || order == "" {
		return gatewayData{}, errors.New("missing cancellation identity")
	}
	resp, err := r.post(ctx, "/api/v1/order/cancellation-review", map[string]any{"timestamp": strconv.FormatInt(r.now().Unix(), 10), "trade_id": trade, "order_id": order}, token, true)
	if err != nil {
		return gatewayData{}, err
	}
	if resp.Data.TradeID != trade || resp.Data.OrderID != order {
		return gatewayData{}, errors.New("gateway review identity mismatch")
	}
	switch resp.Data.ReviewStatus {
	case "none", "pending", "recheck_required", "refund_recorded":
		if resp.Data.RefundRecorded == (resp.Data.ReviewStatus == "refund_recorded") {
			return resp.Data, nil
		}
	}
	return gatewayData{}, errors.New("invalid cancellation review status")
}

func (r *Runner) inspectAnomaly(ctx context.Context, trade, order, token string) (string, error) {
	result, err := r.cancel(ctx, trade, order, token)
	if err != nil || result == "paid_conflict" {
		return result, err
	}
	data, err := r.reviewStatus(ctx, trade, order, token)
	if err != nil {
		return "", err
	}
	if data.ReviewStatus == "none" {
		return "awaiting_funds", nil
	}
	return "paid_conflict", nil
}
