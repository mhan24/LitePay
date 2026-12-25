import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { after, before, test } from "node:test";
import { chromium } from "playwright-core";

const bundle = await readFile(new URL("../../internal/server/static/app/app.js", import.meta.url));
const styles = await readFile(new URL("../../internal/server/static/app/app.css", import.meta.url));
let browser;
before(async () => {
  browser = await chromium.launch(process.env.CHROME_PATH ? { executablePath: process.env.CHROME_PATH } : { channel: "chrome" });
});
after(async () => browser?.close());

const order = {
  trade_no: "T1", out_trade_no: "M1", origin_money: "10", amount: "10.01",
  currency: "USDT", status: "READY", provider: "binance", provider_name: "Binance",
  uid: "1234", has_payee: true, total_seconds: 600, remain_seconds: 300,
};

async function openPage(t, initial, url = "/pay/T1") {
  const page = await browser.newPage({ colorScheme: "light" });
  const errors = [];
  page.on("pageerror", e => errors.push(e.message));
  t.after(async () => {
    await page.close();
    assert.deepEqual(errors, []);
  });
  page.setDefaultTimeout(4000);
  await page.route("**/*", route => {
    if (route.request().isNavigationRequest()) {
      const body = `<!doctype html><link rel="stylesheet" href="/app.css"><div id="root"></div><script type="application/json" id="litepay-bootstrap">${JSON.stringify(initial)}</script><script type="module" src="/app.js"></script>`;
      return route.fulfill({ contentType: "text/html; charset=utf-8", body });
    }
    if (new URL(route.request().url()).pathname === "/app.js") {
      return route.fulfill({ contentType: "application/javascript", body: bundle });
    }
    if (new URL(route.request().url()).pathname === "/app.css") {
      return route.fulfill({ contentType: "text/css", body: styles });
    }
    return route.abort();
  });
  await page.goto("https://litepay.test" + url);
  return page;
}

test("selection shows the gateway's actual reason for refusing payment", async t => {
  const data = { ...order, needs_currency: true, currency_options: [{ enabled: true, currency: "USDT" }] };
  const page = await openPage(t, { page: "cashier", data });
  const msg = "付款方式切换过快。请等 2 秒再选";
  await page.route("**/api/order/payment", route => route.fulfill({ status: 429, json: { code: 1, msg } }));
  await page.getByText("去付款").click();
  assert.equal(await page.getByRole("status").innerText(), msg);
});

test("unexpected payment responses never expose an HTML error document", async t => {
  const data = { ...order, needs_currency: true, currency_options: [{ enabled: true, currency: "USDT" }] };
  const fallback = "无法确认操作结果，请刷新页面核对";
  const plain = "无法读取表单，请刷新页面后重试";
  for (const [status, type, body, message] of [
    [502, "text/html", "<html><body>Bad Gateway</body></html>", fallback],
    [400, "text/plain", "<html>Bad Request</html>", fallback],
    [400, "text/plain", plain, plain],
  ]) {
    const page = await openPage(t, { page: "cashier", data });
    await page.route("**/api/order/payment", route => route.fulfill({ status, contentType: type + "; charset=utf-8", body }));
    await page.getByText("去付款").click();
    assert.equal(await page.getByRole("status").innerText(), message);
    assert.doesNotMatch(await page.locator("body").innerText(), /<html|Bad Gateway/);
  }
});

test("reselection removes only the selection parameters after the quote is ready", async t => {
  const data = { ...order, needs_currency: true, currency_options: [{ enabled: true, currency: "USDT" }] };
  const page = await openPage(t, { page: "cashier", data }, "/pay/T1?reselect=1&provider=binance&keep=1#pay");
  let posts = 0;
  await page.route("**/api/order/payment", route => {
    posts++;
    return route.fulfill({ json: { code: 0 } });
  });
  await page.route("**/pay/T1", route => route.fulfill({ json: { page: "cashier", data: order } }));
  await page.getByText("去付款").click();
  await page.getByText("复制收款 UID").waitFor();
  assert.equal(page.url(), "https://litepay.test/pay/T1?keep=1#pay");
  assert.equal(posts, 1);
});

test("a stale zero-second quote cannot trigger an immediate reload loop", async t => {
  const initial = { page: "cashier", data: { ...order, remain_seconds: 0 } };
  const page = await openPage(t, { page: "cashier", data: order });
  let reads = 0;
  await page.route("**/api/order/status?*", route => route.fulfill({ json: { code: 0, data: { payment_phase: "settling" } } }));
  await page.route("**/pay/T1", route => {
    reads++;
    return route.fulfill({ json: reads <= 2 ? initial : { page: "result", data: { ...order, status: "EXPIRED" } } });
  });
  await page.getByText("重新查询", { exact: true }).waitFor();
  assert.equal(reads, 1);
  assert.equal(await page.getByText("复制收款 UID").count(), 0);
});

test("checkout retries invalid responses without showing a different order or repeating selection", async t => {
  const data = { ...order, needs_currency: true, currency_options: [{ enabled: true, currency: "USDT" }] };
  const page = await openPage(t, { page: "cashier", data });
  let posts = 0;
  await page.route("**/api/order/payment", route => {
    posts++;
    return route.fulfill({ json: { code: 0 } });
  });
  const responses = [
    { json: { page: "cashier", data: { ...order, trade_no: "T2", uid: "other-receiver" } } },
    { json: { page: "result", data: { ...order, status: "PAID", trade_no: "T2" } } },
    { status: 503, json: { page: "buyer_error", data: { can_reselect: true, trade_no: "T2" } } },
    { status: 503, json: { page: "cashier", data: order } },
    { status: 502, contentType: "text/html", body: "Bad Gateway" },
    { json: { page: "cashier", data: order } },
  ];
  let reads = 0;
  await page.route("**/pay/T1", route => route.fulfill(responses[reads++]));
  await page.getByText("去付款").click();
  for (let i = 1; i < responses.length; i++) {
    const retry = page.getByRole("button", { name: "重新查询" });
    await retry.waitFor();
    assert.equal(reads, i);
    assert.equal(await page.getByText("复制收款 UID").count(), 0);
    assert.equal(await page.getByRole("link", { name: "切换其他可用交易所" }).count(), 0);
    const next = page.waitForResponse("**/pay/T1");
    await retry.click();
    await next;
  }
  await page.getByText("复制收款 UID").waitFor();
  assert.equal(posts, 1);
  assert.equal(reads, responses.length);
});

test("checkout preserves the gateway's reselection option for the current order", async t => {
  const data = { ...order, can_reselect: true };
  const page = await openPage(t, { page: "cashier", data });
  await page.route("**/pay/T1?reselect=1", route => route.fulfill({ status: 503, json: {
    page: "buyer_error", data: { title: "当前平台暂时无法收款", can_reselect: true, trade_no: "T1" },
  } }));
  await page.getByText("更换方式", { exact: true }).click();
  assert.equal(await page.getByRole("link", { name: "切换其他可用交易所" }).getAttribute("href"), "/pay/T1?reselect=1");
});

test("a paid order waits for merchant acknowledgement before announcing it", async t => {
  const data = { ...order, status: "PAID", notify_status: "PENDING", return_url: "https://shop.test/return" };
  const page = await openPage(t, { page: "result", data });
  await page.locator("h1").waitFor();
  assert.doesNotMatch(await page.locator("body").innerText(), /商城已收到付款通知|秒后自动跳转/);
  let attempts = 0;
  await page.route("**/pay/T1", route => {
    if (++attempts === 1) return route.fulfill({ status: 503, json: { page: "buyer_error", data: { title: "暂时无法查询订单" } } });
    return route.fulfill({ json: { page: "result", data: { ...data, notify_status: "SUCCESS" } } });
  });
  await page.waitForResponse("**/pay/T1", { timeout: 7000 });
  await page.getByText(/商城已收到付款通知/).waitFor({ timeout: 7000 });
  await page.getByText(/秒后自动跳转/).waitFor();
});

test("an unpaid result never presents a quoted amount as received", async t => {
  for (const status of ["CANCELED", "EXPIRED", "READY"]) {
    const data = { ...order, status, settlement_pending: status === "READY", remain_seconds: 0 };
    const page = await openPage(t, { page: "result", data });
    await page.locator("h1").waitFor();
    assert.doesNotMatch(await page.locator("body").innerText(), /到账金额|10\.01/);
  }
});

const admin = { active: "orders", user: "admin", csrf: "test-session", title: "订单详情" };
test("dashboard counts each pending callback once and separates automated settlement", async t => {
  const data = {
    base: { ...admin, active: "dashboard" }, ready_channels: 0, active_channels: 1,
    queues: { callback_waiting: 4, callback_in_flight: 1, oldest_callback_seconds: 15,
      historical_pending: 0, cancellation_review_waiting: 1, final_review_waiting: 8 },
    exhausted_callbacks: 0, merchant_review_callbacks: 2, review_confirmations: 3, cancel_health: {},
    cancellation_review_queue: [{ trade_no: "T1", event_id: "deposit", provider: "binance", provider_label: "Binance" }],
    channels: [{ key: "binance", name: "Binance", display_name: "Binance", configured: true, ready: false,
      has_scan: true, last_success: "12-24 08:00", reason: "需要重新核验账户" }],
    orders: [], evidence: [], callbacks: [], ton_checkpoints: [],
    confirmation_reviews: [
      { provider: "okx", provider_label: "OKX", event_id: "associated", trade_no: "T2", deadline: "12-21 09:00" },
      { provider: "okx", provider_label: "OKX", event_id: "unassigned", deadline: "12-21 09:10" },
    ],
  };
  const page = await openPage(t, { page: "admin_dashboard", data }, "/admin");
  const count = label => page.getByText(label, { exact: true }).first().locator("../..").locator(".font-mono-num").first().innerText();
  assert.equal(await count("待确认回调"), "4");
  assert.equal(await count("待人工复核"), "6");
  assert.match(await page.locator("main").innerText(), /退款复核 1 · 回调核对 2 · 结算复核 3/);
  assert.match(await page.locator("main").innerText(), /需要重新核验账户/);
  await page.getByRole("button", { name: "前往处理" }).click();
  assert.equal(await page.getByRole("link", { name: /T1/ }).getAttribute("href"), "/admin/orders/T1");
  assert.equal(page.url(), "https://litepay.test/admin");
  await page.getByRole("button", { name: /待人工复核/ }).click();
  const review = page.getByRole("row").filter({ hasText: "associated" });
  assert.equal(await review.getByRole("link", { name: "T2" }).getAttribute("href"), "/admin/orders/T2");
  assert.equal(await page.getByRole("row").filter({ hasText: "unassigned" }).getByRole("link").count(), 0);
});

const detail = {
  base: admin, order: { ...order, status: "PAID" }, providers: [],
  transactions: [], callbacks: [{ state: "merchant_review", delivered: false }],
  logs: [], payment_attempts: [{ provider: "binance", currency: "USDT" }],
  payment_recoveries: [], recoveries: [], confirmations: [], historical_scans: [],
  cancellation_reviews: [], cancellation_review_audits: [], uncovered_cancellation_receipts: 0,
};
const review = {
  id: 1, provider: "binance", event_id: "e1", amount: "10.01", currency: "USDT",
  evidence_state: "confirmed", state: "refund_recorded", refund_reference: "r-100", operator: "admin",
};

test("successful receipts show the settlement method and only exceptions get a warning", async t => {
  const tx = { provider: "okx", provider_label: "OKX", state: "confirmed", state_label: "到账已确认", claimed: true };
  const data = { ...detail, transactions: [
    { ...tx, event_id: "auto", reason: "claimed", reason_label: "已自动核销" },
    { ...tx, event_id: "manual", reason: "manual_reconciled", reason_label: "已人工补单核销" },
    { ...tx, event_id: "extra", claimed: false, reason: "additional_payment", reason_label: "额外到账" },
  ] };
  const page = await openPage(t, { page: "admin_order", data }, "/admin/orders/T1");
  await page.getByText("关联到账流水").waitFor();
  assert.deepEqual(await page.getByText(/^说明：/).allTextContents(), ["说明：额外到账"]);
  assert.equal(await page.getByText("已自动核销", { exact: true }).count(), 1);
  assert.equal(await page.getByText("已人工补单核销", { exact: true }).count(), 1);
});

test("confirmation review identifies the exchange event even without a claimed receipt", async t => {
  const data = { ...detail, confirmations: [
    { provider: "okx", provider_label: "OKX", event_id: "awaiting-evidence", state: "manual_review", state_label: "待人工复核", deadline: "12-21 09:00" },
  ] };
  const page = await openPage(t, { page: "admin_order", data }, "/admin/orders/T1");
  await page.getByText("入账确认观察窗").waitFor();
  const task = page.getByText("事件：awaiting-evidence", { exact: true }).locator("..");
  assert.match(await task.innerText(), /OKX[\s\S]*待人工复核[\s\S]*12-21 09:00/);
});

test("current refunds cannot be registered again and stale records keep their evidence", async t => {
  for (const current of [true, false]) {
    const data = { ...detail, refund_review_generation_current: current, cancellation_reviews: [{ ...review, current }] };
    const page = await openPage(t, { page: "admin_order", data }, "/admin/orders/T1");
    await page.getByText("已取消订单入账退款登记").waitFor();
    assert.match(await page.locator("body").innerText(), /r-100/);
    assert.equal(await page.getByPlaceholder(/外部退款/).count(), current ? 0 : 1);
    assert.equal(await page.getByText("立即重发回调").count(), 0);
  }
});

test("order actions require a reason before submission", async t => {
  const page = await openPage(t, { page: "admin_order", data: detail }, "/admin/orders/T1");
  const retry = page.getByRole("button", { name: "立即重发回调" });
  const scan = page.getByRole("button", { name: "提交历史补查" });
  await retry.waitFor();
  assert.ok(await retry.isDisabled());
  assert.ok(await scan.isDisabled());
  await page.getByPlaceholder(/重发/).fill("已核对订单");
  await page.getByPlaceholder(/补查/).fill("核对入账");
  assert.ok(await retry.isEnabled());
  assert.ok(await scan.isEnabled());
});

const integration = { page: "admin_integration", data: { base: { ...admin, active: "integration" }, token_mask: "****", can_rotate_token: true } };
const orders = { page: "admin_orders", data: { base: admin, orders: [], status_filters: [] } };

test("initial admin flash reaches the toast on a full page load", async t => {
  for (const warn of [false, true]) {
    const flash = warn ? "操作完成，需核对" : "信息已更新";
    const data = { ...orders.data, base: { ...admin, flash, flash_ok: true, flash_warn: warn } };
    const page = await openPage(t, { ...orders, data }, "/admin/orders");
    await page.getByText(flash, { exact: true }).waitFor({ timeout: 2000 });
  }
});

test("expired admin actions follow the server login redirect", async t => {
  for (const token of [false, true]) {
    const page = await openPage(t, token ? integration : { page: "admin_order", data: detail },
      token ? "/admin/integration" : "/admin/orders/T1");
    const endpoint = token ? "**/admin/integration" : "**/admin/orders/T1/rescan";
    await page.route(endpoint, route => route.fulfill({ status: 401, json: { ok: false, redirect: "/console/login" } }));
    await page.getByPlaceholder(token ? "当前登录密码" : /补查/).fill("recheck");
    await page.getByRole("button", { name: token ? "审计并查看完整 Token" : "提交历史补查" }).click();
    await page.waitForURL("**/console/login", { timeout: 2000 });
  }
});

test("theme toggles stay synchronized across the header, account menu and mobile layout", async t => {
  const page = await openPage(t, orders, "/admin/orders");
  const root = page.locator("html");
  await page.getByRole("button", { name: "切换深色主题" }).click();
  await page.getByRole("button", { name: /会话已保护/ }).click();
  assert.equal(await root.getAttribute("data-theme"), "dark");
  const menuToggle = page.locator("aside").getByRole("button", { name: /切换.*主题/ });
  assert.equal(await menuToggle.innerText(), "切换浅色主题");
  await menuToggle.click();
  await page.setViewportSize({ width: 390, height: 800 });
  await page.getByRole("button", { name: "切换深色主题" }).waitFor();
  assert.equal(await root.getAttribute("data-theme"), "light");
});

test("the desktop account menu still closes after opening and closing the mobile drawer", async t => {
  const page = await openPage(t, orders, "/admin/orders");
  await page.setViewportSize({ width: 390, height: 800 });
  await page.getByRole("button", { name: "打开菜单" }).click();
  await page.getByRole("button", { name: "关闭菜单" }).click();
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.getByRole("button", { name: /会话已保护/ }).click();
  await page.getByText(/管理员账户 ·/).waitFor();
  await page.getByRole("searchbox").click();
  assert.equal(await page.getByText(/管理员账户 ·/).count(), 0);
});

test("an older navigation response cannot replace a more recent page", async t => {
  const page = await openPage(t, { page: "admin_order", data: detail }, "/admin/orders/T1");
  let release;
  const slow = new Promise(resolve => { release = resolve; });
  let finish;
  const done = new Promise(resolve => { finish = resolve; });
  await page.route("**/admin/integration", async route => {
    await slow;
    try { await route.fulfill({ json: integration }); } finally { finish(); }
  });
  await page.route("**/admin/orders", route => route.fulfill({ json: orders }));
  const pending = page.waitForRequest("**/admin/integration");
  await page.getByRole("link", { name: "商城接入" }).first().click();
  await pending;
  await page.getByRole("link", { name: "订单管理" }).first().click();
  const search = page.getByRole("searchbox");
  await search.fill("latest");
  release();
  await done;
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.equal(new URL(page.url()).pathname, "/admin/orders");
  assert.equal(await search.inputValue(), "latest");
});

test("a completed action from a previous page leaves the current draft intact", async t => {
  const page = await openPage(t, { page: "admin_order", data: detail }, "/admin/orders/T1");
  let finish;
  const action = new Promise(resolve => { finish = resolve; });
  await page.route("**/admin/orders/T1/rescan", async route => {
    await action;
    await route.fulfill({ json: { ok: true, message: "已提交历史补查" } });
  });
  let reads = 0;
  await page.route("**/admin/orders", route => {
    reads++;
    return route.fulfill({ json: orders });
  });
  await page.getByPlaceholder(/补查/).fill("核对入账");
  const pending = page.waitForRequest("**/admin/orders/T1/rescan");
  await page.getByRole("button", { name: "提交历史补查" }).click();
  await pending;
  await page.getByRole("link", { name: "订单管理" }).first().click();
  const search = page.getByRole("searchbox");
  await search.fill("M2");
  finish();
  await page.getByText("已提交历史补查", { exact: true }).waitFor();
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.equal(reads, 1);
  assert.equal(await search.inputValue(), "M2");
});

test("late Token response cannot replace the next admin page", async t => {
  const page = await openPage(t, integration, "/admin/integration");
  let resolveReveal;
  const reveal = new Promise(resolve => { resolveReveal = resolve; });
  await page.route("**/admin/integration", async route => {
    await reveal;
    await route.fulfill({ json: { ...integration, data: { ...integration.data, token: "test-token" } } });
  });
  await page.route("**/admin/orders", route => route.fulfill({ json: orders }));
  await page.getByPlaceholder("当前登录密码").fill("test");
  const pending = page.waitForRequest("**/admin/integration");
  await page.getByText("审计并查看完整 Token").click();
  await pending;
  await page.getByRole("link", { name: "订单管理" }).first().click();
  await page.getByText("没有符合条件的订单").waitFor();
  const responded = page.waitForResponse("**/admin/integration");
  resolveReveal();
  await (await responded).finished();
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.match(await page.locator("body").innerText(), /没有符合条件的订单/);
  assert.equal(await page.getByText(/已显示完整 API Token/).count(), 0);
});

const card = { key: "binance", display_name: "Binance", name: "Binance", uid: "12345", currencies: ["USDT"],
  poll_interval: 6, lookback_buffer: 4, save_label: "保存配置", verify_label: "核验并保存" };
const settings = { base: { ...admin, active: "settings" },
  provider_cards: [card, { ...card, key: "okx", name: "OKX", display_name: "OKX", uid: "765" }], known_currencies: ["USDT"] };

test("a slow settings save refreshes the saved card without discarding another draft", async t => {
  for (const delayedMethod of ["POST", "GET"]) {
    const page = await openPage(t, { page: "admin_settings", data: settings }, "/admin/settings");
    let release;
    const slow = new Promise(resolve => { release = resolve; });
    const saved = { ...settings, updated_at: "saved", has_saved: true, provider_cards: [{ ...card, uid: "56789" }, settings.provider_cards[1]] };
    await page.route("**/admin/settings*", async route => {
      const method = route.request().method();
      if (method === delayedMethod) await slow;
      await route.fulfill({ json: method === "POST" ? { ok: true } : { page: "admin_settings", data: saved } });
    });
    const uid = page.getByPlaceholder("交易所主账号 UID");
    await uid.fill("56789");
    await page.getByPlaceholder(/仅修改币种/).fill("test");
    const pending = page.waitForRequest(req => req.method() === delayedMethod && req.url().includes("/admin/settings"));
    await page.getByText("核验并保存", { exact: true }).click();
    await pending;
    assert.ok(await uid.isDisabled(), "the in-progress save could overwrite edits to this form");
    await page.getByRole("button", { name: /OKX/ }).click();
    await uid.fill("editing");
    release();
    await page.getByText(/上次保存/).waitFor();
    assert.equal(await uid.inputValue(), "editing", delayedMethod);
    await page.getByRole("button", { name: /Binance/ }).click();
    assert.equal(await uid.inputValue(), "56789");
  }
});

test("clearing an exchange without a password keeps the password field accessible", async t => {
  const page = await openPage(t, { page: "admin_settings", data: settings }, "/admin/settings");
  await page.getByText("清空本平台", { exact: true }).click();
  await page.getByText(/前需输入当前密码/).waitFor({ timeout: 2000 });
  assert.equal(await page.getByRole("button", { name: "确认清空" }).count(), 0);
  await page.getByPlaceholder(/仅修改币种/).click();
});

test("clearing an exchange reloads all saved fields", async t => {
  const data = settings;
  const page = await openPage(t, { page: "admin_settings", data }, "/admin/settings");
  await page.route("**/admin/settings", route => route.request().method() === "POST"
    ? route.fulfill({ json: { ok: true } })
    : route.fulfill({ json: { page: "admin_settings", data: { ...data, updated_at: "saved", has_saved: true, provider_cards: [{ ...card, uid: "", currencies: [], poll_interval: 4 }] } } }));
  await page.getByPlaceholder(/仅修改币种/).fill("test");
  await page.getByText("清空本平台", { exact: true }).click();
  await page.getByRole("button", { name: "确认清空" }).click();
  await page.getByText(/上次保存/).waitFor();
  assert.equal(await page.getByPlaceholder("交易所主账号 UID").inputValue(), "");
  assert.equal(await page.getByLabel("启用 USDT").getAttribute("aria-checked"), "false");
});

test("a failed status poll pauses transfers until the same quote is confirmed", async t => {
  const page = await openPage(t, { page: "cashier", data: order });
  let reads = 0;
  await page.route("**/api/order/status?*", route => {
    if (++reads === 1) return route.fulfill({ status: 503, json: { code: 1, msg: "暂时无法获取订单状态" } });
    return route.fulfill({ json: { code: 0, data: { ...order, payment_phase: "accepting_payment", accepting_payment: true } } });
  });
  const uid = page.getByText("复制收款 UID");
  await uid.waitFor();
  await page.getByText("暂时无法确认收款状态", { exact: true }).waitFor();
  assert.equal(await uid.count(), 0);
  await uid.waitFor({ timeout: 6000 });
  assert.equal(reads, 2);
});

test("a matching amount on another order cannot extend the current transfer", async t => {
  const page = await openPage(t, { page: "cashier", data: order });
  await page.route("**/api/order/status?*", route => route.fulfill({ json: { code: 0, data: {
    ...order, trade_no: "T2", remain_seconds: 900, payment_phase: "accepting_payment", accepting_payment: true,
  } } }));
  await page.route("**/pay/T1", route => route.fulfill({
    json: { page: "result", data: { ...order, status: "PAID", notify_status: "SUCCESS" } },
  }));
  await page.getByText("复制收款 UID").waitFor();
  await page.getByText(/商城已收到付款通知/).waitFor();
  assert.equal(await page.getByText("复制收款 UID").count(), 0);
});

test("an interrupted status refresh hides transfer instructions and recovers", async t => {
  const page = await openPage(t, { page: "cashier", data: order });
  await page.route("**/api/order/status?*", route => route.fulfill({ json: { code: 0, data: { status: "PAID" } } }));
  let reads = 0;
  await page.route("**/pay/T1", route => {
    if (++reads === 1) return route.abort();
    return route.fulfill({ json: { page: "result", data: { ...order, status: "PAID", notify_status: "SUCCESS" } } });
  });
  await page.getByText("复制收款 UID").waitFor();
  await page.getByText("重新查询", { exact: true }).waitFor();
  assert.equal(await page.getByText("复制收款 UID").count(), 0);
  await page.getByText("重新查询", { exact: true }).click();
  await page.getByText(/商城已收到付款通知/).waitFor();
});
