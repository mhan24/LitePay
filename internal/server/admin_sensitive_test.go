package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"litepay/internal/config"
	"litepay/internal/model"
	"litepay/internal/settings"
	"litepay/internal/store"
)

func TestSensitiveAdminActionsRequirePasswordAndRevokeOnLimit(t *testing.T) {
	ctx := context.Background()

	// Part A: AdminAccountSave (/admin/settings/account) requires valid current_password,
	// rejects empty/wrong password without mutating credentials, and revokes session on limit.
	t.Run("account_save_requires_password_and_revokes_on_limit", func(t *testing.T) {
		st, err := store.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		cfg := config.Default()
		cfg.Server.Production = false
		cfg.Admin.Username = "admin"
		cfg.Admin.Password = "sensitive-operation-password"
		mgr := settings.New(cfg, st)
		if err := mgr.Load(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
		if err != nil {
			t.Fatal(err)
		}
		token, csrf, err := newAdminAuth(mgr.Get()).issue()
		if err != nil {
			t.Fatal(err)
		}
		postAccount := func(cookie, csrfToken, password, newUser string) *httptest.ResponseRecorder {
			values := url.Values{
				"csrf":           {csrfToken},
				"admin_username": {newUser},
			}
			if password != "" {
				values.Set("current_password", password)
			}
			req := httptest.NewRequest(http.MethodPost, "/admin/settings/account", strings.NewReader(values.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if cookie != "" {
				req.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
			}
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)
			return w
		}

		// Missing auth / missing CSRF still rejected.
		if w := postAccount("", csrf, cfg.Admin.Password, "changed"); w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "/admin/login") {
			t.Fatalf("unauthenticated account save accepted: %d %s", w.Code, w.Header().Get("Location"))
		}
		if w := postAccount(token, "bad-csrf", cfg.Admin.Password, "changed"); w.Code != http.StatusForbidden {
			t.Fatalf("bad CSRF accepted: %d", w.Code)
		}

		beforePayload, err := st.LoadSettingPayload(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, password := range []string{"", "wrong"} {
			w := postAccount(token, csrf, password, "changed")
			if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "t=err") {
				t.Fatalf("account save with password %q accepted: %d %s", password, w.Code, w.Header().Get("Location"))
			}
			afterPayload, err := st.LoadSettingPayload(ctx)
			if err != nil || afterPayload != beforePayload || mgr.Get().Admin.Username != "admin" || mgr.Get().Admin.Password != cfg.Admin.Password {
				t.Fatalf("rejected account save mutated credentials: err=%v user=%q", err, mgr.Get().Admin.Username)
			}
		}

		// Brute-force limit revokes session even when the valid password is supplied afterwards.
		for range adminUserAttemptLimit {
			postAccount(token, csrf, "wrong", "changed")
		}
		w := postAccount(token, csrf, cfg.Admin.Password, "changed")
		if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "/admin/login") {
			t.Fatalf("exhausted session accepted: %d %s", w.Code, w.Header().Get("Location"))
		}
		if mgr.Get().Admin.Username != "admin" || mgr.Get().Admin.Password != cfg.Admin.Password {
			t.Fatal("revoked request mutated credentials")
		}
	})

	t.Run("account_save_succeeds_with_valid_password", func(t *testing.T) {
		st, err := store.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		cfg := config.Default()
		cfg.Server.Production = false
		cfg.Admin.Username = "admin"
		cfg.Admin.Password = "sensitive-operation-password"
		mgr := settings.New(cfg, st)
		if err := mgr.Load(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
		if err != nil {
			t.Fatal(err)
		}
		token, csrf, err := newAdminAuth(mgr.Get()).issue()
		if err != nil {
			t.Fatal(err)
		}
		values := url.Values{
			"csrf":             {csrf},
			"current_password": {cfg.Admin.Password},
			"admin_username":   {"admin-updated"},
		}
		req := httptest.NewRequest(http.MethodPost, "/admin/settings/account", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: adminCookieName, Value: token})
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		if w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "t=err") {
			t.Fatalf("valid account save failed: %d %s", w.Code, w.Header().Get("Location"))
		}
		if mgr.Get().Admin.Username != "admin-updated" {
			t.Fatalf("expected updated username, got %q", mgr.Get().Admin.Username)
		}
	})

	// Part B: Payee credential changes need current_password as well as a valid
	// session and CSRF; the other non-account routes need only the session and CSRF.
	t.Run("non_account_actions_enforce_auth_csrf_and_password_for_credentials", func(t *testing.T) {
		secretFields := []struct{ scope, field string }{
			{"binance", "binance_api_key"}, {"binance", "binance_api_secret"},
			{"okx", "okx_api_key"}, {"okx", "okx_api_secret"}, {"okx", "okx_passphrase"},
			{"bybit", "bybit_api_key"}, {"bybit", "bybit_api_secret"},
			{"bitget", "bitget_api_key"}, {"bitget", "bitget_api_secret"}, {"bitget", "bitget_passphrase"},
			{"merchant", "telegram_bot_token"},
		}
		for _, tc := range secretFields {
			t.Run("secret_"+tc.field, func(t *testing.T) {
				st, err := store.Open(":memory:")
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()
				cfg := config.Default()
				cfg.Server.Production = false
				cfg.Admin.Password = "sensitive-operation-password"
				mgr := settings.New(cfg, st)
				if err := mgr.Load(ctx); err != nil {
					t.Fatal(err)
				}
				engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
				if err != nil {
					t.Fatal(err)
				}
				token, csrf, err := newAdminAuth(mgr.Get()).issue()
				if err != nil {
					t.Fatal(err)
				}
				password := ""
				post := func(cookie, csrfToken string) *httptest.ResponseRecorder {
					values := url.Values{
						"csrf":             {csrfToken},
						"settings_scope":   {tc.scope},
						tc.field:           {"changed-secret"},
						"current_password": {password},
					}
					req := httptest.NewRequest(http.MethodPost, "/admin/settings", strings.NewReader(values.Encode()))
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					if cookie != "" {
						req.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
					}
					w := httptest.NewRecorder()
					engine.ServeHTTP(w, req)
					return w
				}
				if w := post("", csrf); w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "/admin/login") {
					t.Fatalf("unauthenticated secret update accepted: %d", w.Code)
				}
				if w := post(token, ""); w.Code != http.StatusForbidden {
					t.Fatalf("missing CSRF accepted: %d", w.Code)
				}
				if w := post(token, "invalid-csrf"); w.Code != http.StatusForbidden {
					t.Fatalf("invalid CSRF accepted: %d", w.Code)
				}
				if w := post(token, csrf); w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "t=err") {
					t.Fatalf("secret update without current_password accepted: %d %s", w.Code, w.Header().Get("Location"))
				}
				password = cfg.Admin.Password
				w := post(token, csrf)
				if w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "t=err") {
					t.Fatalf("secret update with current_password failed: %d %s", w.Code, w.Header().Get("Location"))
				}
				raw, err := json.Marshal(settings.Snapshot(mgr.Get()))
				if err != nil {
					t.Fatal(err)
				}
				var snapshot map[string]any
				if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot[tc.field] != "changed-secret" {
					t.Fatalf("secret %s not updated: err=%v val=%v", tc.field, err, snapshot[tc.field])
				}
			})
		}

		t.Run("site_reveal_rotate_reconcile_refund", func(t *testing.T) {
			st, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			cfg := config.Default()
			cfg.Server.Production = false
			cfg.Admin.Password = "sensitive-operation-password"
			mgr := settings.New(cfg, st)
			if err := mgr.Load(ctx); err != nil {
				t.Fatal(err)
			}
			engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
			if err != nil {
				t.Fatal(err)
			}

			// Prepare one expired order with confirmed tx for reconcile, and one canceled order with tx for refund-record.
			if _, err := st.Create(ctx, model.Order{TradeNo: "rec-no-pw", OutTradeNo: "rec-no-pw", OriginUnits: 1000000, ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
				t.Fatal(err)
			}
			recOrder, err := st.Select(ctx, "rec-no-pw", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
			if err != nil {
				t.Fatal(err)
			}
			st.DB().Model(&model.PaymentAttempt{}).Where("order_id = ?", recOrder.ID).Update("settle_until", time.Now().Add(-time.Second))
			if _, err := st.Process(ctx, model.Transaction{Provider: "binance", EventID: "ev-rec-no-pw", Reference: "ref-rec", Currency: "USDT", Receiver: "receiver", Units: recOrder.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}, ""); err != nil {
				t.Fatal(err)
			}
			st.DB().Model(recOrder).Update("status", model.Expired)

			if _, err := st.Create(ctx, model.Order{TradeNo: "ref-no-pw", OutTradeNo: "ref-no-pw", OriginUnits: 2000000, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			refOrder, err := st.Select(ctx, "ref-no-pw", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Cancel(ctx, refOrder.TradeNo); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Process(ctx, model.Transaction{Provider: "binance", EventID: "ev-ref-no-pw", Currency: "USDT", Receiver: "receiver", Units: refOrder.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}, ""); err != nil {
				t.Fatal(err)
			}

			token, csrf, err := newAdminAuth(mgr.Get()).issue()
			if err != nil {
				t.Fatal(err)
			}
			send := func(path string, values url.Values, cookie, csrfToken string) *httptest.ResponseRecorder {
				form := url.Values{}
				for k, v := range values {
					form[k] = v
				}
				if csrfToken != "" {
					form.Set("csrf", csrfToken)
				}
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				if cookie != "" {
					req.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
				}
				w := httptest.NewRecorder()
				engine.ServeHTTP(w, req)
				return w
			}

			// 1. Reveal token (/admin/integration)
			originalToken := mgr.Get().BEpusdt.APIToken
			if w := send("/admin/integration", nil, "", csrf); w.Code != http.StatusSeeOther || strings.Contains(w.Body.String(), originalToken) {
				t.Fatalf("unauthenticated reveal accepted: %d", w.Code)
			}
			if w := send("/admin/integration", nil, token, "bad-csrf"); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), originalToken) {
				t.Fatalf("bad CSRF reveal accepted: %d", w.Code)
			}
			if w := send("/admin/integration", nil, token, csrf); w.Code != http.StatusSeeOther || strings.Contains(w.Body.String(), originalToken) {
				t.Fatalf("reveal without password accepted: %d", w.Code)
			}
			if w := send("/admin/integration", url.Values{"current_password": {cfg.Admin.Password}}, token, csrf); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), originalToken) {
				t.Fatalf("reveal with password failed: %d", w.Code)
			}

			// 2. Rotate token (/admin/settings/token)
			if w := send("/admin/settings/token", nil, "", csrf); w.Code != http.StatusSeeOther || mgr.Get().BEpusdt.APIToken != originalToken {
				t.Fatalf("unauthenticated rotate accepted: %d", w.Code)
			}
			if w := send("/admin/settings/token", nil, token, ""); w.Code != http.StatusForbidden || mgr.Get().BEpusdt.APIToken != originalToken {
				t.Fatalf("missing CSRF rotate accepted: %d", w.Code)
			}
			if w := send("/admin/settings/token", nil, token, csrf); w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "t=err") || mgr.Get().BEpusdt.APIToken == originalToken {
				t.Fatalf("rotate without password failed: %d %s", w.Code, w.Header().Get("Location"))
			}

			// 3. Reconcile payment (/admin/orders/:trade_no/reconcile)
			recVals := url.Values{"provider": {"binance"}, "event_id": {"ev-rec-no-pw"}, "reason": {"verified"}}
			if w := send("/admin/orders/rec-no-pw/reconcile", recVals, "", csrf); w.Code != http.StatusSeeOther {
				t.Fatalf("unauthenticated reconcile accepted: %d", w.Code)
			}
			if w := send("/admin/orders/rec-no-pw/reconcile", recVals, token, "bad"); w.Code != http.StatusForbidden {
				t.Fatalf("bad CSRF reconcile accepted: %d", w.Code)
			}
			if w := send("/admin/orders/rec-no-pw/reconcile", recVals, token, csrf); w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "t=err") {
				t.Fatalf("reconcile without password failed: %d %s", w.Code, w.Header().Get("Location"))
			}

			// 4. Record refund (/admin/orders/:trade_no/refund-record)
			recovery, err := st.Recovery(ctx)
			if err != nil {
				t.Fatal(err)
			}
			refVals := url.Values{"provider": {"binance"}, "event_id": {"ev-ref-no-pw"}, "reference": {"ext-ref"}, "reason": {"verified refund"}, "generation": {recovery.Generation}}
			if w := send("/admin/orders/ref-no-pw/refund-record", refVals, "", csrf); w.Code != http.StatusSeeOther {
				t.Fatalf("unauthenticated refund-record accepted: %d", w.Code)
			}
			if w := send("/admin/orders/ref-no-pw/refund-record", refVals, token, ""); w.Code != http.StatusForbidden {
				t.Fatalf("missing CSRF refund-record accepted: %d", w.Code)
			}
			if w := send("/admin/orders/ref-no-pw/refund-record", refVals, token, csrf); w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "t=err") {
				t.Fatalf("refund-record without password failed: %d %s", w.Code, w.Header().Get("Location"))
			}

			// 5. Site save (/admin/settings/site) — test last because it rotates admin_path and logs out session.
			siteVals := url.Values{"admin_path": {"/panel-no-pw"}, "store_url": {"https://shop.example"}}
			if w := send("/admin/settings/site", siteVals, "", csrf); w.Code != http.StatusSeeOther || mgr.Get().AdminPath() != cfg.AdminPath() {
				t.Fatalf("unauthenticated site save accepted: %d", w.Code)
			}
			if w := send("/admin/settings/site", siteVals, token, "bad"); w.Code != http.StatusForbidden || mgr.Get().AdminPath() != cfg.AdminPath() {
				t.Fatalf("bad CSRF site save accepted: %d", w.Code)
			}
			if w := send("/admin/settings/site", siteVals, token, csrf); w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "t=err") || mgr.Get().AdminPath() != cfg.AdminPath() {
				t.Fatalf("site save without password accepted: %d %s path=%s", w.Code, w.Header().Get("Location"), mgr.Get().AdminPath())
			}
			siteVals.Set("current_password", cfg.Admin.Password)
			if w := send("/admin/settings/site", siteVals, token, csrf); w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "t=err") || mgr.Get().AdminPath() != "/panel-no-pw" {
				t.Fatalf("site save with password failed: %d %s path=%s", w.Code, w.Header().Get("Location"), mgr.Get().AdminPath())
			}
		})
	})
}

func TestDisplaySettingsDoNotRequirePasswordAndCannotEditDeployment(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Password = "display-settings-password"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	token, csrf, err := newAdminAuth(mgr.Get()).issue()
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"csrf": {csrf}, "settings_scope": {"checkout"}, "checkout_note": {"updated note"}, "production": {"true"}, "base_url": {"https://attacker.example"}, "notify_hosts": {"attacker.example"}}
	req := httptest.NewRequest("POST", "/admin/settings", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: adminCookieName, Value: token})
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != 303 || strings.Contains(w.Header().Get("Location"), "t=err") || mgr.Get().Checkout.Note != "updated note" {
		t.Fatal("display update required password", w.Header().Get("Location"))
	}
	if mgr.Get().Server.Production != cfg.Server.Production || mgr.Get().Server.BaseURL != cfg.Server.BaseURL || strings.Join(mgr.Get().Server.NotifyHosts, ",") != strings.Join(cfg.Server.NotifyHosts, ",") {
		t.Fatal("startup-only controls became editable")
	}
	req = httptest.NewRequest("GET", "/admin/settings", nil)
	req.AddCookie(&http.Cookie{Name: adminCookieName, Value: token})
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	env, settingsView := decodeBootstrapData[struct {
		Admin struct {
			Username string `json:"username"`
			Path     string `json:"path"`
		} `json:"admin"`
	}](t, w.Body.String())
	if w.Code != 200 || env.Page != "admin_settings" || settingsView.Admin.Username != cfg.Admin.Username {
		t.Fatal("missing admin settings bootstrap payload on /admin/settings", w.Code, env.Page)
	}
	req = httptest.NewRequest("GET", "/admin/integration", nil)
	req.AddCookie(&http.Cookie{Name: adminCookieName, Value: token})
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal("GET /admin/integration failed", w.Code)
	}
}

func TestAdminAccountRejectsWhitespacePasswordAndNormalizesRefundAndLogsAudits(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.Server.Production = false
	cfg.Admin.Username = "admin"
	cfg.Admin.Password = "initial-admin-password-123"
	mgr := settings.New(cfg, st)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	engine, err := New(mgr, st, verifiedPoller(t, mgr, st))
	if err != nil {
		t.Fatal(err)
	}
	token, csrf, err := newAdminAuth(mgr.Get()).issue()
	if err != nil {
		t.Fatal(err)
	}

	// 1. All-whitespace new_password must be rejected.
	spaces := strings.Repeat(" ", 12)
	form := url.Values{
		"csrf":             {csrf},
		"current_password": {cfg.Admin.Password},
		"admin_username":   {"admin"},
		"new_password":     {spaces},
		"confirm_password": {spaces},
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/settings/account", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: adminCookieName, Value: token})
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "t=err") {
		t.Fatalf("expected all-whitespace password to be rejected, got code=%d loc=%s", w.Code, w.Header().Get("Location"))
	}
	if mgr.Get().Admin.Password != cfg.Admin.Password {
		t.Fatal("whitespace password mutated admin password")
	}

	// 2. AdminRecordRefund normalizes provider casing and whitespace around event_id.
	_, err = st.Create(ctx, model.Order{TradeNo: "ws-refund", OutTradeNo: "ws-merchant", OriginUnits: 10000000, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	o, err := st.Select(ctx, "ws-refund", "binance", "USDT", "receiver", 2, 10000, 10000, 99, 120)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Cancel(ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Process(ctx, model.Transaction{Provider: "binance", EventID: "ws-ev-1", Receiver: "receiver", Currency: "USDT", Units: o.PayUnits, OccurredAt: time.Now(), State: model.Confirmed}, ""); err != nil {
		t.Fatal(err)
	}
	recovery, err := st.Recovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	refundForm := url.Values{
		"generation": {recovery.Generation},
		"csrf":       {csrf},
		"provider":   {" BINANCE "},
		"event_id":   {" ws-ev-1 "},
		"reference":  {"ref-ws-1"},
		"reason":     {"verified refund"},
	}
	req = httptest.NewRequest(http.MethodPost, "/admin/orders/ws-refund/refund-record", strings.NewReader(refundForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: adminCookieName, Value: token})
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "t=err") {
		t.Fatalf("expected normalized refund record to succeed, got code=%d loc=%s", w.Code, w.Header().Get("Location"))
	}

	// 3. Account/site/token updates emit audit logs.
	siteForm := url.Values{
		"csrf":             {csrf},
		"admin_path":       {"/panel-v2"},
		"store_url":        {"https://shop.example"},
		"current_password": {cfg.Admin.Password},
	}
	req = httptest.NewRequest(http.MethodPost, "/admin/settings/site", strings.NewReader(siteForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: adminCookieName, Value: token})
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "t=err") {
		t.Fatalf("site update failed: code=%d loc=%s", w.Code, w.Header().Get("Location"))
	}
	logs := logBuf.String()
	if strings.Contains(logs, o.TradeNo) || !strings.Contains(logs, tradeLogRef(o.TradeNo)) {
		t.Fatal("order audit log must use the non-secret reference")
	}
	if !strings.Contains(logs, "管理员登记取消到账的外部退款凭证") || !strings.Contains(logs, "后台访问入口或跳转地址已更新") {
		t.Fatalf("missing expected audit logs, got:\n%s", logs)
	}
}
