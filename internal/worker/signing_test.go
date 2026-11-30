package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/sign"
	"litepay/internal/store"
)

func TestLegacyLargePaymentCallback(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	mgr := settings.New(cfg, st)
	ctx := t.Context()
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	const original = "8999999999.999998"
	const actual = "8999999999.999999"
	merchant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		var fields map[string]json.RawMessage
		if err != nil || json.Unmarshal(raw, &fields) != nil || string(fields["amount"]) != original || string(fields["actual_amount"]) != actual {
			t.Error("wire amounts lost their exact micro-units")
			w.WriteHeader(400)
			return
		}
		// Dujiao decodes numbers with json.Unmarshal and signs fmt's %v spelling.
		var values map[string]any
		if err := json.Unmarshal(raw, &values); err != nil {
			t.Error(err)
			return
		}
		for _, field := range []string{"amount", "actual_amount"} {
			values[field] = fmt.Sprint(values[field])
		}
		if !sign.BEpusdtVerifyGeneric(values, mgr.Get().BEpusdt.APIToken) {
			t.Error("merchant signature mismatch")
			w.WriteHeader(400)
			return
		}
		fmt.Fprint(w, "success")
	}))
	defer merchant.Close()
	// Historical PAID orders already have their evidence and callback in the database.
	order := model.Order{TradeNo: "legacy", OutTradeNo: "merchant", OriginUnits: 8_999_999_999_999_998, PayUnits: 8_999_999_999_999_999, Status: model.Paid, NotifyURL: merchant.URL, SigningKeyID: mgr.Get().BEpusdt.TokenVersion}
	if err := st.DB().Create(&order).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&model.Transaction{Provider: "binance", EventID: "event", State: model.Confirmed, OrderID: &order.ID, Units: order.PayUnits}).Error; err != nil {
		t.Fatal(err)
	}
	// Older drivers stored the numeric offset followed by the local zone name.
	if err := st.DB().Exec("UPDATE transactions SET occurred_at=? WHERE order_id=?", "2025-08-12 20:21:22 +0530 historic-east", order.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&model.Callback{OrderID: order.ID, SigningKeyID: order.SigningKeyID}).Error; err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(mgr, st)
	n.UseTestTransport()
	if did, err := n.Deliver(ctx); !did || err != nil {
		t.Fatal(did, err)
	}
	var task model.Callback
	if err := st.DB().First(&task, order.ID).Error; err != nil || task.DeliveredAt == nil {
		t.Fatal(task, err)
	}
}

func TestTokenRotationPinsHistoricalCallbacks(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	mgr := settings.New(cfg, st)
	if err = mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	old := mgr.Get().BEpusdt
	var got int
	merchant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&body); err != nil {
			t.Error(err)
			return
		}
		// The merchant decodes JSON numbers as float64 and includes their %v text in the signature.
		for _, field := range []string{"amount", "actual_amount"} {
			body[field] = fmt.Sprint(body[field])
		}
		if body["amount"] != "5e-05" || body["actual_amount"] != "0.0001" {
			t.Errorf("unexpected legacy callback amounts: %v, %v", body["amount"], body["actual_amount"])
		}
		if !sign.BEpusdtVerifyGeneric(body, old.APIToken) || sign.BEpusdtVerifyGeneric(body, mgr.Get().BEpusdt.APIToken) {
			t.Error("historical signing key changed")
		}
		got++
		fmt.Fprint(w, "success")
	}))
	defer merchant.Close()
	_, err = st.Create(ctx, model.Order{TradeNo: "key-old", OutTradeNo: "key-old", OriginUnits: 50, ExpiresAt: time.Now().Add(time.Hour), NotifyURL: merchant.URL})
	if err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "key-old", "binance", "USDT", "receiver", 6, 10, 1, 5, 120)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Process(ctx, model.Transaction{Provider: "binance", EventID: "key-event", Reference: "key-ref", Currency: "USDT", Receiver: "receiver", Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = mgr.RotateAPIToken(ctx, "operator"); err != nil {
		t.Fatal(err)
	}
	if mgr.Get().BEpusdt.TokenVersion == old.TokenVersion {
		t.Fatal("key version did not change")
	}
	n := NewNotifier(mgr, st)
	n.UseTestTransport()
	if did, err := n.Deliver(ctx); err != nil || !did || got != 1 {
		t.Fatal(did, got, err)
	}
	var task model.Callback
	st.DB().First(&task)
	if task.SigningKeyID != old.TokenVersion {
		t.Fatal(task.SigningKeyID)
	}
	newer, err := st.Create(ctx, model.Order{TradeNo: "key-new", OutTradeNo: "key-new", OriginUnits: 1, ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil || newer.SigningKeyID != mgr.Get().BEpusdt.TokenVersion {
		t.Fatal(newer, err)
	}
	reload := settings.New(cfg, st)
	if err = reload.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if reload.Get().BEpusdt.TokenVersion != mgr.Get().BEpusdt.TokenVersion {
		t.Fatal("key version lost across load")
	}
}
