package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"litepay/internal/amount"
	"litepay/internal/httpx"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/sign"
	"litepay/internal/store"
)

type Notifier struct {
	cfg     *settings.Manager
	st      *store.Store
	http    *httpx.Client
	onAlert func(key, text string)
}

func (n *Notifier) SetAlertHook(fn func(key, text string)) {
	n.onAlert = fn
}

func NewNotifier(cfg *settings.Manager, st *store.Store) *Notifier {
	return &Notifier{cfg: cfg, st: st, http: httpx.NewClient(60*time.Second, false)}
}

// UseTestTransport 只用于端到端测试：回调发送到本地模拟商城，不走公网拨号限制。
func (n *Notifier) UseTestTransport() {
	n.http = httpx.NewClient(15*time.Second, true)
}
func retryDelaySeconds(delays []int, attempts int) int {
	if len(delays) == 0 {
		return 5
	}
	idx := min(max(attempts-1, 0), len(delays)-1)
	if delays[idx] <= 0 {
		return 5
	}
	return delays[idx]
}

func (n *Notifier) Deliver(ctx context.Context) (bool, error) {
	did, _, err := n.deliver(ctx, nil)
	return did, err
}

func callbackAmount(units int64) (wire, signed json.Number) {
	wire = json.Number(amount.String(units))
	if amount.MallCompatible(units) {
		return wire, wire
	}
	// Dujiao parses the JSON number as float64 and signs its %v rendering.
	value, _ := wire.Float64() // amount.String always returns a finite decimal.
	signed = json.Number(strconv.FormatFloat(value, 'g', -1, 64))
	if units > 0 && units < amount.MinMall {
		// Preserve the wire spelling used for historical sub-minimum orders.
		return signed, signed
	}
	return wire, signed
}

func (n *Notifier) deliver(ctx context.Context, reserved func()) (did bool, orderID uint, err error) {
	var unsent *model.Callback
	defer func() {
		if r := recover(); r != nil {
			slog.Error("回调任务发生异常", "internal_order_id", orderID, "panic_type", fmt.Sprintf("%T", r), "stack", string(debug.Stack()))
			err = errors.New("回调任务发生内部异常")
			if unsent != nil {
				err = n.releaseCallback(ctx, *unsent, err)
			}
		}
	}()
	cfg := n.cfg.Get()
	if cfg.Server.CancelSyncRequired {
		ready, err := n.st.PaymentOperationsReady(ctx)
		if err != nil || !ready {
			return false, 0, err
		}
	}
	maxAttempts := cfg.Notify.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	timeoutSeconds := cfg.Notify.TimeoutSeconds
	if timeoutSeconds <= 0 {
		timeoutSeconds = 10
	}
	task, o, err := n.st.ReserveCallback(ctx, maxAttempts, timeoutSeconds)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	orderID = o.ID
	unsent = task
	if reserved != nil {
		reserved()
	}
	eventID, key, err := n.st.CallbackSigningData(ctx, *task)
	if err != nil {
		return false, orderID, n.releaseCallback(ctx, *task, err)
	}
	original, signedOriginal := callbackAmount(o.OriginUnits)
	actual, signedActual := callbackAmount(o.PayUnits)
	payload := map[string]any{"trade_id": o.TradeNo, "order_id": o.OutTradeNo, "amount": signedOriginal, "actual_amount": signedActual, "token": o.Receiver, "block_transaction_id": eventID, "status": 2}
	payload["signature"] = sign.BEpusdtSignGeneric(payload, key)
	payload["amount"], payload["actual_amount"] = original, actual
	body, err := json.Marshal(payload)
	if err != nil {
		return false, orderID, n.releaseCallback(ctx, *task, err)
	}
	deadline := time.Now().Add(time.Duration(timeoutSeconds) * time.Second)
	if task.LeaseUntil.Before(deadline) {
		deadline = task.LeaseUntil
	}
	requestCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, o.NotifyURL, bytes.NewReader(body))
	status := 0
	ok := false
	message := "callback_request_failed"
	if err == nil {
		err = cfg.ValidateNotifyURL(o.NotifyURL)
		if err != nil {
			message = "callback_policy_rejected"
		}
	}
	if err == nil {
		// The bridge can fail while this task's payload and signing key are loaded.
		if n.cfg.Get().Server.CancelSyncRequired {
			if ready, guardErr := n.st.PaymentOperationsReady(ctx); guardErr != nil || !ready {
				return false, orderID, n.releaseCallback(ctx, *task, guardErr)
			}
		}
		if allowed, guardErr := n.st.CallbackCanSend(ctx, *task); guardErr != nil || !allowed {
			return false, orderID, n.releaseCallback(ctx, *task, guardErr)
		}
		req.Header.Set("Content-Type", "application/json")
		var response []byte
		// After dispatch a panic cannot establish whether the merchant received the request.
		unsent = nil
		status, response, err = n.http.Do(req)
		// Cancellation can interrupt the wait for headers or the ACK body.
		// A non-2xx response is already a definite failure.
		if err != nil && (status == 0 || status >= 200 && status < 300) && ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			save, done := callbackWriteContext(ctx, task.LeaseUntil)
			defer done()
			return false, orderID, errors.Join(err, n.st.InterruptCallback(save, *task, status))
		}
		if err == nil {
			ack := strings.TrimSpace(string(response))
			ok = status >= 200 && status < 300 && (ack == "success" || ack == "ok")
			message = "merchant_not_acknowledged"
		}
	}
	if ok {
		message = ""
	}
	batchAttempt := task.Attempts - task.AttemptBase
	if batchAttempt <= 0 {
		batchAttempt = task.Attempts
	}
	delay := retryDelaySeconds(cfg.Notify.RetryDelays, batchAttempt)
	save, done := callbackWriteContext(ctx, task.LeaseUntil)
	defer done()
	err = n.st.FinishCallback(save, *task, status, ok, message, time.Duration(delay)*time.Second)
	if err == nil && !ok && task.Attempts >= task.AttemptLimit {
		slog.Error("商户通知重试已耗尽，需核对商城后重新通知", "internal_order_id", o.ID)
		if n.onAlert != nil {
			n.onAlert("cb_exhausted_"+o.TradeNo, fmt.Sprintf("LitePay 回调重试已耗尽：订单 %s (%s)，请核对商城后手动重发。", o.OutTradeNo, o.TradeNo))
		}
	}
	return true, orderID, err
}

// Keep the result or release writable throughout the reservation. Dropping the
// write after a transient database wait can redeliver an ACK or lose unsent quota.
func callbackWriteContext(ctx context.Context, leaseUntil time.Time) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), max(2*time.Second, time.Until(leaseUntil)))
}

// releaseCallback 归还一次未发出的预约，避免白白消耗商户重试额度；原始 cause 原样返回供上层记录日志。
func (n *Notifier) releaseCallback(ctx context.Context, task model.Callback, cause error) error {
	save, done := callbackWriteContext(ctx, task.LeaseUntil)
	defer done()
	next := time.Now()
	if cause != nil && ctx.Err() == nil {
		delay := retryDelaySeconds(n.cfg.Get().Notify.RetryDelays, 1)
		next = next.Add(time.Duration(delay) * time.Second)
	}
	if err := n.st.ReleaseCallbackAt(save, task, next); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

func (n *Notifier) Run(ctx context.Context) {
	workers := n.cfg.Get().Server.CallbackWorkers
	if workers <= 0 {
		workers = 8
	}
	workers = min(workers, 32)
	// Only one worker probes an idle queue. Hand off polling as soon as a
	// lease is acquired so HTTP requests can still use the full worker pool.
	poll := make(chan struct{}, 1)
	poll <- struct{}{}
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			for ctx.Err() == nil {
				select {
				case <-ctx.Done():
					return
				case <-poll:
				}
				reserved := false
				_, orderID, err := n.deliver(ctx, func() {
					reserved = true
					poll <- struct{}{}
				})
				if err != nil && ctx.Err() == nil {
					slog.Error("回调任务处理失败", "internal_order_id", orderID, "error", err)
					sleepCtx(ctx, time.Second)
				} else if !reserved {
					sleepCtx(ctx, 250*time.Millisecond)
				}
				if !reserved {
					poll <- struct{}{}
				}
			}
		})
	}
	group.Wait()
}
