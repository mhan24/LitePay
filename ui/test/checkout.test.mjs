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

async function openPage(t, initial, url = "/pay/T1", beforeLoad) {
  const page = await browser.newPage({ colorScheme: "light" });
  const errors = [];
  page.on("pageerror", e => errors.push(e.message));
  t.after(async () => {
    await page.close();
    assert.deepEqual(errors, []);
  });
  page.setDefaultTimeout(4000);
  if (beforeLoad) await page.addInitScript(beforeLoad);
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

test("a quote that expires during the checkout refresh stays hidden", async t => {
  const data = { ...order, needs_currency: true, currency_options: [{ enabled: true, currency: "USDT" }] };
  const page = await openPage(t, { page: "cashier", data });
  await page.clock.install();
  let posts = 0;
  await page.route("**/api/order/payment", route => {
    posts++;
    return route.fulfill({ json: { code: 0 } });
  });
  await page.route("**/pay/T1", async route => {
    await page.clock.fastForward(2500);
    await route.fulfill({ json: { page: "cashier", data: { ...order, remain_seconds: 2 } } });
  });
  await page.getByText("去付款").click();
  await page.getByText("重新查询", { exact: true }).waitFor();
  assert.equal(await page.getByText("复制收款 UID").count(), 0);
  assert.equal(posts, 1);
});

test("checkout discounts script loading time before displaying a quote", async t => {
  const page = await openPage(t, { page: "cashier", data: { ...order, remain_seconds: 1 } });
  // Keep real navigation timings. Playwright's simulated clock replaces them.
  await page.route("**/app.js", async route => {
    await new Promise(resolve => setTimeout(resolve, 1200));
    await route.fulfill({ contentType: "application/javascript", body: bundle });
  });
  await page.route("**/pay/T1", route => route.request().isNavigationRequest() ? route.fallback() : route.fulfill({
    json: { page: "result", data: { ...order, status: "EXPIRED", remain_seconds: 0 } },
  }));
  await page.reload();
  const uid = page.getByText("复制收款 UID");
  const expired = page.getByRole("heading", { name: "订单已过期" });
  await uid.or(expired).waitFor();
  assert.equal(await uid.count(), 0);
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
    assert.equal(await page.getByRole("link", { name: "选择其他付款方式" }).count(), 0);
    const next = page.waitForResponse("**/pay/T1");
    await retry.click();
    await next;
  }
  await page.getByText("复制收款 UID").waitFor();
  assert.equal(posts, 1);
  assert.equal(reads, responses.length);
});

test("a generic transient checkout read failure retries without becoming a static dead end", async t => {
  const data = { ...order, needs_currency: true, currency_options: [{ enabled: true, currency: "USDT" }] };
  const page = await openPage(t, { page: "cashier", data });
  let reads = 0;
  await page.route("**/api/order/payment", route => route.fulfill({ json: { code: 0 } }));
  await page.route("**/pay/T1", route => {
    if (++reads === 1) return route.fulfill({ status: 503, json: { page: "buyer_error", data: {
      title: "暂时无法获取订单状态", detail: "请稍后刷新页面；如已转账，请勿重复付款。", can_reselect: false, retryable: true,
    } } });
    return route.fulfill({ json: { page: "cashier", data: { ...order, uid: "confirmed-receiver" } } });
  });
  await page.getByText("去付款").click();
  await page.getByRole("button", { name: "重新查询" }).waitFor();
  assert.equal(await page.getByRole("heading", { name: "暂时无法获取订单状态" }).count(), 0);
  await page.getByText("复制收款 UID").waitFor({ timeout: 6000 });
  assert.equal(reads, 2);
});

test("a rate-limited checkout read retries instead of becoming a static dead end", async t => {
  const data = { ...order, can_reselect: true };
  const page = await openPage(t, { page: "cashier", data });
  let reads = 0;
  await page.route("**/pay/T1?reselect=1", route => {
    if (++reads === 1) return route.fulfill({ status: 429, headers: { "Retry-After": "1" }, json: { page: "buyer_error", data: {
      title: "查询过于频繁", detail: "查询订单状态过于频繁，请稍后再试", can_reselect: false, retryable: true,
    } } });
    return route.fulfill({ json: { page: "cashier", data } });
  });
  await page.getByText("更换方式", { exact: true }).click();
  await page.getByRole("button", { name: "重新查询" }).waitFor();
  assert.equal(await page.getByRole("heading", { name: "查询过于频繁" }).count(), 0);
  await page.getByText("复制收款 UID").waitFor({ timeout: 6000 });
  assert.equal(reads, 2);
});

test("checkout preserves the gateway's reselection option for the current order", async t => {
  const data = { ...order, can_reselect: true };
  const page = await openPage(t, { page: "cashier", data });
  await page.route("**/pay/T1?reselect=1", route => route.fulfill({ status: 503, json: {
    page: "buyer_error", data: { title: "当前平台暂时无法收款", can_reselect: true, trade_no: "T1" },
  } }));
  await page.getByText("更换方式", { exact: true }).click();
  assert.equal(await page.getByRole("link", { name: "选择其他付款方式" }).getAttribute("href"), "/pay/T1?reselect=1");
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
  pending_disputes: [], dispute_audits: [], shared_receipts: [], review_generation: "current-test-generation",
};
const review = {
  id: 1, provider: "binance", event_id: "e1", amount: "10.01", currency: "USDT",
  evidence_state: "confirmed", state: "refund_recorded", refund_reference: "r-100", operator: "admin",
};

test("an interrupted callback is visible without counting twice against the retry budget", async t => {
  const data = { ...detail, callbacks: [{ state: "delivered", delivered: true, attempts: 1 }], logs: [
    { attempt: 1, success: true, status_code: 200 },
    { attempt: 1, success: false, status_code: 0, error: "callback_interrupted", error_label: "商城是否收到尚未确认，本次不计入重试次数" },
  ] };
  const page = await openPage(t, { page: "admin_order", data }, "/admin/orders/T1");
  await page.getByText("商户回调与投递日志").waitFor();
  assert.equal(await page.getByText(/第 1 次投递/).count(), 1);
  assert.match(await page.locator("main").innerText(), /投递中断[\s\S]*不计入重试次数/);
});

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

test("multiple refund forms submit only the selected receipt in the displayed recovery generation", async t => {
  const data = { ...detail, cancellation_reviews: [
    { ...review, provider_label: "Binance", current: false },
    { ...review, id: 2, provider: "okx", provider_label: "OKX", current: false, refund_reference: "r-200" },
  ], cancellation_review_audits: [
    { provider_label: "Binance", event_id: "e1", refund_reference: "r-100", current_generation: false },
    { provider_label: "OKX", event_id: "e1", refund_reference: "r-200", current_generation: false },
  ] };
  const page = await openPage(t, { page: "admin_order", data }, "/admin/orders/T1");
  const old = page.getByText("OKX · e1（恢复前记录）", { exact: true });
  await old.waitFor();
  assert.match(await old.locator("..").innerText(), /r-200/);
  await page.getByPlaceholder(/外部退款/).nth(1).fill("r-200");
  await page.getByPlaceholder(/核对说明/).nth(1).fill("确认原路退款");
  const submit = page.getByRole("button", { name: "登记退款凭证", exact: true });
  assert.ok(await submit.first().isDisabled());
  const endpoint = "**/admin/orders/T1/refund-record";
  await page.route(endpoint, route => route.fulfill({ json: { ok: false, message: "需刷新" } }));
  await submit.nth(1).click();
  const request = page.waitForRequest(endpoint);
  await page.getByRole("button", { name: "确认登记", exact: true }).click();
  assert.deepEqual(Object.fromEntries(new URLSearchParams((await request).postData())), {
    csrf: admin.csrf, provider: "okx", event_id: "e1", generation: data.review_generation, reference: "r-200", reason: "确认原路退款",
  });
  await page.getByText("需刷新").waitFor();
  assert.equal(await page.getByPlaceholder(/外部退款/).first().inputValue(), "");
});

test("disputed events require a separate, generation-bound decision without approving a payment", async t => {
  const data = { ...detail, uncovered_cancellation_receipts: 1, cancellation_reviews: [{ ...review, current: true }],
    shared_receipts: [{ provider: "okx", provider_label: "OKX", event_id: "extra-1", trade_no: "T-OTHER", amount: "10.01", currency: "USDT" }],
    pending_disputes: [{ provider: "okx", provider_label: "OKX", event_id: "extra-1", state: "ambiguous", reason_label: "明细冲突" }],
    dispute_audits: [{ provider_label: "OKX", event_id: "extra-1", outcome: "excluded", reference: "old-case", current: false }],
  };
  const page = await openPage(t, { page: "admin_order", data }, "/admin/orders/T1");
  const submit = page.getByRole("button", { name: "记录核对结论" });
  await submit.waitFor();
  assert.equal(await page.getByText("登记退款凭证", { exact: true }).count(), 0);
  assert.equal(await page.getByText("立即重发回调").count(), 0);
  assert.match(await page.locator("body").innerText(), /old-case/);
  assert.match(await page.locator("body").innerText(), /共用一份核对结论/);
  assert.equal(await page.getByRole("link", { name: "T-OTHER" }).getAttribute("href"), "/admin/orders/T-OTHER");
  await page.getByPlaceholder(/平台工单号/).fill(" new-case ");
  await page.getByPlaceholder(/冲突核对说明/).fill(" 平台确认重复 ");
  assert.ok(await submit.isDisabled());
  await page.getByRole("combobox", { name: "冲突核对结论" }).selectOption("excluded");
  const endpoint = "**/admin/orders/T1/dispute-review";
  await page.route(endpoint, route => route.fulfill({ json: { ok: true } }));
  await page.route("**/admin/orders/T1", route => route.fulfill({ json: { page: "admin_order", data: { ...data,
    pending_disputes: [], uncovered_cancellation_receipts: 0, dispute_audits: [{ ...data.dispute_audits[0], reference: "new-case", current: true }],
  } } }));
  await submit.click();
  const confirm = page.getByRole("button", { name: "确认记录" });
  await confirm.waitFor();
  assert.match(await page.getByRole("alertdialog").innerText(), /extra-1.*new-case/);
  assert.match(await page.getByRole("alertdialog").innerText(), /所有候选订单/);
  const request = page.waitForRequest(endpoint);
  await confirm.click();
  const fields = new URLSearchParams((await request).postData());
  assert.deepEqual(Object.fromEntries(fields), { csrf: admin.csrf, provider: "okx", event_id: "extra-1", generation: data.review_generation,
    outcome: "excluded", reference: "new-case", reason: "平台确认重复" });
  await submit.waitFor({ state: "detached" });
  assert.match(await page.locator("body").innerText(), /new-case/);
});

test("a stale recorded refund offers only a current-generation refunded conclusion", async t => {
  const data = {
    ...detail,
    cancellation_reviews: [{ ...review, current: false }],
    uncovered_cancellation_receipts: 1,
    pending_disputes: [{
      provider: "binance", provider_label: "Binance", event_id: "e1", state: "confirmed",
      state_label: "到账已确认", reason_label: "已登记退款",
    }],
  };
  const page = await openPage(t, { page: "admin_order", data }, "/admin/orders/T1");
  await page.getByText("原归属依据已失效", { exact: false }).waitFor();
  assert.equal(await page.getByRole("button", { name: "登记退款凭证", exact: true }).count(), 0);
  const outcome = page.getByRole("combobox", { name: "冲突核对结论" });
  assert.deepEqual(await outcome.locator("option").allTextContents(), ["请选择平台核对结论", "已核实外部退款"]);
  await outcome.selectOption("refunded");
  await page.getByPlaceholder(/原外部退款凭证/).fill("r-100");
  await page.getByPlaceholder(/冲突核对说明/).fill("恢复后核对原退款");
  const submit = page.getByRole("button", { name: "记录核对结论" });
  assert.ok(await submit.isEnabled());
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

test("token rotation waits for the new integration data", async t => {
  const page = await openPage(t, integration, "/admin/integration");
  const gate = Promise.withResolvers();
  t.after(() => gate.resolve());
  await page.route("**/admin/settings/token", route => route.fulfill({ json: { ok: true } }));
  await page.route("**/admin/integration", async route => {
    await gate.promise;
    await route.fulfill({ json: { ...integration, data: { ...integration.data, token_mask: "new-mask" } } });
  });
  const rotate = page.getByRole("button", { name: "轮换密钥" });
  await rotate.click();
  const next = page.waitForRequest("**/admin/integration");
  await page.getByRole("button", { name: "确认轮换" }).click();
  await next;
  assert.ok(await rotate.isDisabled());
  assert.ok(await page.getByRole("button", { name: "审计并查看完整 Token" }).isDisabled());
  gate.resolve();
  await page.getByText("new-mask", { exact: true }).waitFor();
  assert.ok(await rotate.isEnabled());
});

test("order list close waits for updated rows before another action", async t => {
  const page = await openPage(t, { ...orders, data: { ...orders.data, orders: [order] } }, "/admin/orders");
  const gate = Promise.withResolvers();
  t.after(() => gate.resolve());
  await page.route("**/admin/orders/T1/close", route => route.fulfill({ json: { ok: true } }));
  await page.route("**/admin/orders", async route => {
    await gate.promise;
    await route.fulfill({ json: orders });
  });
  const close = page.getByRole("button", { name: "关闭", exact: true });
  await close.click();
  const next = page.waitForRequest("**/admin/orders");
  await page.getByRole("button", { name: "确认关闭订单" }).click();
  await next;
  assert.ok(await close.isDisabled());
  assert.ok(await page.getByRole("button", { name: "刷新列表" }).isDisabled());
  gate.resolve();
  await page.getByText("没有符合条件的订单").waitFor();
  assert.equal(await close.count(), 0);
  assert.ok(await page.getByRole("button", { name: "刷新列表" }).isEnabled());
});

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

test("a write completion refresh is not lost behind an earlier same-page read", async t => {
  const page = await openPage(t, { page: "admin_order", data: detail }, "/admin/orders/T1");
  let release;
  const held = new Promise(resolve => { release = resolve; });
  let reads = 0;
  const fresh = { ...detail, order: { ...detail.order, name: "server-after-write" }, summary: { fresh: true } };
  await page.route("**/admin/orders/T1", async route => {
    if (++reads === 1) {
      await held;
      return route.fulfill({ json: { page: "admin_order", data: detail } });
    }
    return route.fulfill({ json: { page: "admin_order", data: fresh } });
  });
  await page.route("**/admin/orders/T1/rescan", route =>
    route.fulfill({ json: { ok: true, message: "已提交历史补查" } }));
  const started = page.waitForRequest(req => req.method() === "GET" && new URL(req.url()).pathname === "/admin/orders/T1");
  await page.getByRole("button", { name: "刷新状态" }).click();
  await started;
  await page.getByPlaceholder(/补查/).fill("核对入账");
  await page.getByRole("button", { name: "提交历史补查" }).click();
  await page.getByText("已提交历史补查", { exact: true }).waitFor();
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.equal(reads, 1, "the follow-up read started before the in-flight read finished");
  assert.ok(await page.getByRole("button", { name: "刷新状态" }).isDisabled(), "queued readback released the write lock");
  const second = page.waitForRequest(req => req.method() === "GET" && new URL(req.url()).pathname === "/admin/orders/T1");
  release();
  await second;
  await page.getByText("server-after-write", { exact: true }).waitFor();
  assert.equal(reads, 2);
});

test("a write completion refreshes after a same-page read finishes first", async t => {
  const page = await openPage(t, { page: "admin_order", data: detail }, "/admin/orders/T1");
  let releaseRead, releaseWrite;
  const heldRead = new Promise(resolve => { releaseRead = resolve; });
  const heldWrite = new Promise(resolve => { releaseWrite = resolve; });
  let reads = 0;
  const fresh = { ...detail, order: { ...detail.order, name: "server-after-write" } };
  await page.route("**/admin/orders/T1", async route => {
    if (++reads === 1) {
      await heldRead;
      return route.fulfill({ json: { page: "admin_order", data: detail } });
    }
    return route.fulfill({ json: { page: "admin_order", data: fresh } });
  });
  await page.route("**/admin/orders/T1/rescan", async route => {
    await heldWrite;
    return route.fulfill({ json: { ok: true, message: "已提交历史补查" } });
  });
  const readRequest = page.waitForRequest(req => req.method() === "GET" && new URL(req.url()).pathname === "/admin/orders/T1");
  const readResponse = page.waitForResponse(response =>
    response.request().method() === "GET" && new URL(response.url()).pathname === "/admin/orders/T1");
  await page.getByRole("button", { name: "刷新状态" }).click();
  await readRequest;
  await page.getByPlaceholder(/补查/).fill("核对入账");
  const writeRequest = page.waitForRequest("**/admin/orders/T1/rescan");
  await page.getByRole("button", { name: "提交历史补查" }).click();
  await writeRequest;
  releaseRead();
  await readResponse;
  const secondRead = page.waitForRequest(req => req.method() === "GET" && new URL(req.url()).pathname === "/admin/orders/T1");
  releaseWrite();
  await page.getByText("已提交历史补查", { exact: true }).waitFor();
  await secondRead;
  await page.getByText("server-after-write", { exact: true }).waitFor();
  assert.equal(reads, 2);
});

test("same-page refresh keeps the order search draft mounted", async t => {
  const page = await openPage(t, orders, "/admin/orders");
  await page.route("**/admin/orders", route => route.fulfill({ json: orders }));
  const search = page.getByRole("searchbox");
  await search.fill("unfinished search");
  const refreshed = page.waitForRequest(req => req.method() === "GET" && new URL(req.url()).pathname === "/admin/orders");
  const response = page.waitForResponse(req => req.request().method() === "GET" && new URL(req.url()).pathname === "/admin/orders");
  await page.getByRole("button", { name: "刷新列表" }).click();
  await refreshed;
  await response;
  assert.equal(await search.inputValue(), "unfinished search");
});

test("same-page detail refresh keeps drafts and an open confirmation", async t => {
  const data = { ...detail, cancellation_reviews: [{ ...review, current: false }] };
  const page = await openPage(t, { page: "admin_order", data }, "/admin/orders/T1");
  await page.route("**/admin/orders/T1", route => route.fulfill({ json: { page: "admin_order", data } }));
  await page.getByPlaceholder(/补查/).fill("keep rescan reason");
  await page.getByPlaceholder(/外部退款/).fill("keep refund reference");
  await page.getByPlaceholder(/核对说明/).fill("keep refund reason");
  await page.getByRole("button", { name: "登记退款凭证" }).click();
  await page.getByRole("alertdialog").waitFor();
  const response = page.waitForResponse("**/admin/orders/T1");
  await page.getByRole("button", { name: "刷新状态" }).evaluate(element => element.click());
  await response;
  assert.equal(await page.getByRole("alertdialog").count(), 1);
  assert.equal(await page.getByPlaceholder(/补查/).inputValue(), "keep rescan reason");
  assert.equal(await page.getByPlaceholder(/外部退款/).inputValue(), "keep refund reference");
  assert.equal(await page.getByPlaceholder(/核对说明/).inputValue(), "keep refund reason");
});

test("a recovery generation change drops the old refund and dispute drafts and confirmation", async t => {
  const data = { ...detail, cancellation_reviews: [{ ...review, current: false }],
    pending_disputes: [{ provider: "okx", provider_label: "OKX", event_id: "extra", state: "ambiguous" }],
  };
  const page = await openPage(t, { page: "admin_order", data }, "/admin/orders/T1");
  await page.route("**/admin/orders/T1", route => route.fulfill({ json: { page: "admin_order", data: {
    ...data, review_generation: "after-restore", order: { ...data.order, name: "after-restore" },
  } } }));
  await page.getByLabel("冲突核对结论").selectOption("excluded");
  await page.getByPlaceholder(/平台工单号/).fill("old-ticket");
  await page.getByPlaceholder(/冲突核对说明/).fill("old-dispute");
  await page.getByPlaceholder(/^外部退款/).fill("old-reference");
  await page.getByPlaceholder(/^核对说明/).fill("old-reason");
  await page.getByRole("button", { name: "登记退款凭证" }).click();
  await page.getByRole("alertdialog").waitFor();
  await page.getByRole("button", { name: "刷新状态" }).evaluate(element => element.click());
  await page.getByText("after-restore", { exact: true }).waitFor();
  assert.equal(await page.getByRole("alertdialog").count(), 0);
  assert.equal(await page.getByLabel("冲突核对结论").inputValue(), "");
  for (const placeholder of [/平台工单号/, /冲突核对说明/, /^外部退款/, /^核对说明/]) {
    assert.equal(await page.getByPlaceholder(placeholder).inputValue(), "");
  }
  assert.ok(await page.getByRole("button", { name: "登记退款凭证" }).isDisabled());
  assert.ok(await page.getByRole("button", { name: "记录核对结论" }).isDisabled());
});

test("a failed same-page refresh keeps detail drafts and the open confirmation", async t => {
  for (const response of [
    { status: 503, json: { page: "admin_error", data: { base: { ...admin, title: "后台数据读取失败" }, error: "请刷新页面后重试" } } },
    { status: 502, contentType: "text/html", body: "<html>Bad Gateway</html>" },
  ]) {
    const data = { ...detail, cancellation_reviews: [{ ...review, current: false }] };
    const page = await openPage(t, { page: "admin_order", data }, "/admin/orders/T1");
    await page.route("**/admin/orders/T1", route => route.fulfill(response));
    await page.getByPlaceholder(/补查/).fill("keep failed refresh reason");
    await page.getByPlaceholder(/外部退款/).fill("keep failed refresh reference");
    await page.getByPlaceholder(/核对说明/).fill("keep failed refresh reason");
    await page.getByRole("button", { name: "登记退款凭证" }).click();
    await page.getByRole("alertdialog").waitFor();
    const requestDone = page.waitForRequest(req => req.method() === "GET" && new URL(req.url()).pathname === "/admin/orders/T1");
    const responseDone = page.waitForResponse(req => req.request().method() === "GET" && new URL(req.url()).pathname === "/admin/orders/T1");
    await page.getByRole("button", { name: "刷新状态" }).evaluate(element => element.click());
    await requestDone;
    await responseDone;
    await page.getByText("页面加载失败，请检查网络或刷新重试", { exact: true }).waitFor();
    assert.equal(await page.getByRole("alertdialog").count(), 1);
    assert.equal(await page.getByPlaceholder(/补查/).inputValue(), "keep failed refresh reason");
    assert.equal(await page.getByPlaceholder(/外部退款/).inputValue(), "keep failed refresh reference");
    assert.equal(await page.getByPlaceholder(/核对说明/).inputValue(), "keep failed refresh reason");
    await page.close();
  }
});

test("a slow write prevents a same-page refresh from unlocking order actions", async t => {
  const data = { ...detail, order: { ...detail.order, status: "READY" } };
  const page = await openPage(t, { page: "admin_order", data }, "/admin/orders/T1");
  let release;
  const held = new Promise(resolve => { release = resolve; });
  await page.route("**/admin/orders/T1/rescan", async route => {
    await held;
    await route.fulfill({ json: { ok: false, message: "still running" } });
  });
  await page.getByPlaceholder(/补查/).fill("slow audit");
  const pending = page.waitForRequest("**/admin/orders/T1/rescan");
  await page.getByRole("button", { name: "提交历史补查" }).click();
  await pending;
  assert.ok(await page.getByRole("button", { name: "刷新状态" }).isDisabled());
  assert.ok(await page.getByRole("button", { name: "关闭此订单" }).isDisabled());
  release();
  await page.getByText("still running").waitFor();
});

test("a completed order write stays locked through readback and preserves unrelated edits", async t => {
  for (const success of [true, false]) {
    const page = await openPage(t, { page: "admin_order", data: detail }, "/admin/orders/T1");
    const gate = Promise.withResolvers();
    t.after(() => gate.resolve());
    let posts = 0;
    await page.route("**/admin/orders/T1/rescan", route => {
      posts++;
      return route.fulfill({ json: { ok: true } });
    });
    await page.route("**/admin/orders/T1", async route => {
      await gate.promise;
      await route.fulfill(success ? { json: { page: "admin_order", data: detail } } : { status: 503, body: "unavailable" });
    });
    const submit = page.getByRole("button", { name: "提交历史补查" });
    const refresh = page.getByRole("button", { name: "刷新状态" });
    await page.getByPlaceholder(/补查/).fill("check history");
    const read = page.waitForRequest("**/admin/orders/T1");
    await submit.click();
    await read;
    await page.getByText("操作成功", { exact: true }).waitFor();
    assert.ok(await submit.isDisabled());
    assert.ok(await refresh.isDisabled());
    await page.getByPlaceholder(/重发/).fill("keep this draft");
    assert.ok(await page.getByRole("button", { name: "立即重发回调" }).isDisabled());
    await submit.evaluate(button => button.click());
    gate.resolve();
    await page.waitForFunction(() => [...document.querySelectorAll("button")].some(b => b.textContent.includes("刷新状态") && !b.disabled));
    if (!success) await page.getByText(/页面加载失败/).waitFor();
    assert.equal(posts, 1);
    assert.equal(await page.getByPlaceholder(/补查/).inputValue(), "");
    assert.equal(await page.getByPlaceholder(/重发/).inputValue(), "keep this draft");
    assert.ok(await page.getByRole("button", { name: "立即重发回调" }).isEnabled());
  }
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
  enabled: true, api_key_mask: "abcd********wxyz", has_secret: true, has_passphrase: false, requires_passphrase: false,
  poll_interval: 6, lookback_buffer: 4, save_label: "保存配置", verify_label: "核验并保存" };
const settings = { base: { ...admin, active: "settings" },
  provider_cards: [card, { ...card, key: "okx", name: "OKX", display_name: "OKX", uid: "765" }], known_currencies: ["USDT"], collection_on: true };

test("account and site saves share a lock until the sign-in redirect", async t => {
  for (const target of ["account", "site"]) {
    const data = { ...settings, admin: { username: "admin", path: "/admin", store_url: "" } };
    const page = await openPage(t, { page: "admin_settings", data }, "/admin/settings?view=account", () => {
      const later = window.setTimeout;
      window.setTimeout = (fn, ms, ...args) => {
        if (ms === 600) { window.redirect = fn; return 1; }
        return later(fn, ms, ...args);
      };
    });
    let requests = 0;
    const gate = Promise.withResolvers();
    t.after(() => gate.resolve());
    await page.route("**/admin/settings/" + target, async route => {
      requests++;
      await gate.promise;
      await route.fulfill({ json: { ok: true, message: "saved once", redirect: "/console/login" } });
    });
    const account = page.getByRole("button", { name: "更新凭据并重新登录" });
    const site = page.getByRole("button", { name: "保存入口配置并重新登录" });
    const button = target === "account" ? account : site;
    await page.getByPlaceholder("输入当前登录密码以验证身份").nth(target === "account" ? 0 : 1).fill("test password");
    const submitting = page.waitForRequest("**/admin/settings/" + target);
    await button.click();
    await submitting;
    assert.ok(await account.isDisabled() && await site.isDisabled());
    gate.resolve();
    await page.getByText("saved once", { exact: true }).waitFor();
    assert.ok(await account.isDisabled() && await site.isDisabled());
    await button.evaluate(b => b.click());
    await page.evaluate(() => window.redirect());
    await page.waitForURL("**/console/login");
    assert.equal(requests, 1);
  }
});

test("a failed account save unlocks both forms even after a tab switch", async t => {
  const data = { ...settings, admin: { username: "admin", path: "/admin", store_url: "" } };
  const page = await openPage(t, { page: "admin_settings", data }, "/admin/settings?view=account");
  const gate = Promise.withResolvers();
  t.after(() => gate.resolve());
  await page.route("**/admin/settings/account", async route => {
    await gate.promise;
    await route.fulfill({ status: 400, json: { ok: false, message: "rejected by test" } });
  });
  const account = page.getByRole("button", { name: "更新凭据并重新登录" });
  const site = page.getByRole("button", { name: "保存入口配置并重新登录" });
  await page.getByPlaceholder("输入当前登录密码以验证身份").first().fill("password");
  const write = page.waitForRequest("**/admin/settings/account");
  await account.click();
  await write;
  await page.getByRole("button", { name: /Binance/ }).click();
  await page.getByRole("button", { name: "管理员与入口" }).click();
  assert.ok(await account.isDisabled() && await site.isDisabled());
  gate.resolve();
  await page.getByText("rejected by test", { exact: true }).waitFor();
  assert.ok(await account.isEnabled() && await site.isEnabled());
});

test("failed navigation resumes the interrupted write readback and keeps actions locked", async t => {
  const page = await openPage(t, { page: "admin_order", data: detail }, "/admin/orders/T1");
  const interrupted = Promise.withResolvers(), navigation = Promise.withResolvers(), retry = Promise.withResolvers();
  const fresh = { ...detail, order: { ...detail.order, name: "readback-after-interruption" } };
  let reads = 0, writes = 0;
  await page.route("**/admin/orders/T1/rescan", route => {
    writes++;
    return route.fulfill({ json: { ok: true } });
  });
  await page.route("**/admin/orders/T1", async route => {
    if (++reads === 1) {
      await interrupted.promise;
      return route.fulfill({ json: { page: "admin_order", data: detail } });
    }
    await retry.promise;
    return route.fulfill({ json: { page: "admin_order", data: fresh } });
  });
  await page.route("**/admin/settings", async route => {
    await navigation.promise;
    await route.abort();
  });
  const refresh = page.getByRole("button", { name: "刷新状态" });
  await page.getByPlaceholder(/补查/).fill("核对入账");
  const read = page.waitForRequest("**/admin/orders/T1");
  await page.getByRole("button", { name: "提交历史补查" }).click();
  await read;
  const push = page.waitForRequest("**/admin/settings");
  await page.getByRole("link", { name: "支付配置" }).first().click();
  await push;
  interrupted.resolve();
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.ok(await refresh.isDisabled(), "interrupted readback released the write lock");
  const resumed = page.waitForRequest("**/admin/orders/T1");
  navigation.resolve();
  await resumed;
  assert.ok(await refresh.isDisabled());
  retry.resolve();
  await page.getByText("readback-after-interruption", { exact: true }).waitFor();
  assert.ok(await refresh.isEnabled());
  assert.equal(reads, 2);
  assert.equal(writes, 1);
});

test("an order write completing during navigation cannot refresh the new settings page", async t => {
  const page = await openPage(t, { page: "admin_order", data: detail }, "/admin/orders/T1");
  const action = Promise.withResolvers(), navigation = Promise.withResolvers(), extraRead = Promise.withResolvers();
  let reads = 0;
  await page.route("**/admin/orders/T1/rescan", async route => {
    await action.promise;
    await route.fulfill({ json: { ok: true, message: "已提交历史补查" } });
  });
  await page.route("**/admin/settings", async route => {
    await (++reads === 1 ? navigation.promise : extraRead.promise);
    await route.fulfill({ json: { page: "admin_settings", data: settings } });
  });
  await page.getByPlaceholder(/补查/).fill("核对入账");
  const write = page.waitForRequest("**/admin/orders/T1/rescan");
  await page.getByRole("button", { name: "提交历史补查" }).click();
  await write;
  const read = page.waitForRequest("**/admin/settings");
  await page.getByRole("link", { name: "支付配置" }).first().click();
  await read;
  action.resolve();
  await page.getByText("已提交历史补查", { exact: true }).waitFor();
  navigation.resolve();
  const uid = page.getByPlaceholder("交易所主账号 UID");
  await uid.fill("editing");
  extraRead.resolve();
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.equal(reads, 1);
  assert.equal(await uid.inputValue(), "editing");
});

async function saveWhileSwitchingSettings(t, delayedMethod) {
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
  return { page, uid, release };
}

test("a slow settings save refreshes the saved card without discarding another draft", async t => {
  for (const delayedMethod of ["POST", "GET"]) {
    const { page, uid, release } = await saveWhileSwitchingSettings(t, delayedMethod);
    await uid.fill("editing");
    release();
    await page.getByText(/上次保存/).waitFor();
    assert.equal(await uid.inputValue(), "editing", delayedMethod);
    await page.getByRole("button", { name: /Binance/ }).click();
    assert.equal(await uid.inputValue(), "56789");
  }
});

test("returning to a saving settings panel keeps it locked and loads the saved values", async t => {
  for (const delayedMethod of ["POST", "GET"]) {
    const { page, uid, release } = await saveWhileSwitchingSettings(t, delayedMethod);
    await page.getByRole("button", { name: /Binance/ }).click();
    const locked = await uid.isDisabled();
    release();
    await page.getByText(/上次保存/).waitFor();
    assert.equal(await uid.inputValue(), "56789", delayedMethod);
    assert.ok(locked, "returning to the card allowed a second save");
    assert.ok(await uid.isEnabled());
  }
});

test("a submitted settings baseline survives a failed readback", async t => {
  const page = await openPage(t, { page: "admin_settings", data: settings }, "/admin/settings");
  const posts = [];
  await page.route("**/admin/settings*", route => {
    if (route.request().method() === "POST") {
      posts.push(Object.fromEntries(new URLSearchParams(route.request().postData())));
      return route.fulfill({ json: { ok: true } });
    }
    return route.fulfill({ status: 503, contentType: "text/html", body: "Bad Gateway" });
  });
  await page.getByPlaceholder("交易所主账号 UID").fill("56789");
  await page.getByPlaceholder(/仅修改币种/).fill("current-secret");
  await page.getByText("核验并保存", { exact: true }).click();
  await page.getByText(/配置已保存，暂时无法刷新/).waitFor();
  assert.equal(posts.length, 1);
  assert.equal(posts[0].binance_uid, "56789");
  assert.equal(posts[0].current_password, "current-secret");

  await page.getByText("轮询间隔（秒）").locator("..").locator("input").fill("7");
  const next = page.waitForRequest(req => req.method() === "POST" && req.url().includes("/admin/settings"));
  await page.getByText("核验并保存", { exact: true }).click();
  const fields = Object.fromEntries(new URLSearchParams((await next).postData()));
  assert.equal(fields.binance_poll_interval, "7");
  assert.equal(fields.binance_uid, "56789");
  assert.equal(fields.current_password, "");
  assert.equal(posts.length, 2);
});

test("a failed settings readback keeps all provider fields as the next baseline", async t => {
  const data = { ...settings, known_currencies: ["USDT", "USDC"] };
  const page = await openPage(t, { page: "admin_settings", data }, "/admin/settings");
  const posts = [];
  await page.route("**/admin/settings*", route => {
    if (route.request().method() === "POST") {
      posts.push(Object.fromEntries(new URLSearchParams(route.request().postData())));
      return route.fulfill({ json: { ok: true } });
    }
    return route.fulfill({ status: 503, contentType: "text/html", body: "Bad Gateway" });
  });
  await page.getByPlaceholder("交易所主账号 UID").fill("56789");
  await page.getByLabel("启用 USDT").click();
  await page.getByLabel("启用 USDC").click();
  await page.getByText("轮询间隔（秒）").locator("..").locator("input").fill("7");
  await page.getByText("回看窗口（分钟）").locator("..").locator("input").fill("8");
  await page.locator('input[type="url"]').fill("https://shop.example/register");
  await page.getByPlaceholder(/仅修改币种/).fill("current-secret");
  await page.getByText("核验并保存", { exact: true }).click();
  await page.getByText(/配置已保存，暂时无法刷新/).waitFor();
  await page.getByRole("button", { name: /OKX/ }).click();
  await page.getByRole("button", { name: /Binance/ }).click();
  assert.equal(await page.getByPlaceholder("交易所主账号 UID").inputValue(), "56789");
  assert.equal(await page.getByLabel("启用 USDT").getAttribute("aria-checked"), "false");
  assert.equal(await page.getByLabel("启用 USDC").getAttribute("aria-checked"), "true");
  assert.equal(await page.getByText("轮询间隔（秒）").locator("..").locator("input").inputValue(), "7");
  assert.equal(await page.getByText("回看窗口（分钟）").locator("..").locator("input").inputValue(), "8");
  assert.equal(await page.locator('input[type="url"]').inputValue(), "https://shop.example/register");
  await page.getByText("轮询间隔（秒）").locator("..").locator("input").fill("9");
  const next = page.waitForRequest(req => req.method() === "POST" && req.url().includes("/admin/settings"));
  await page.getByText("核验并保存", { exact: true }).click();
  const fields = Object.fromEntries(new URLSearchParams((await next).postData()));
  assert.equal(fields.binance_uid, "56789");
  assert.equal(fields.binance_poll_interval, "9");
  assert.equal(fields.binance_lookback, "8");
  assert.equal(fields.binance_register_url, "https://shop.example/register");
  assert.deepEqual(new URLSearchParams((await next).postData()).getAll("binance_currencies"), ["USDC"]);
  assert.equal(fields.current_password, "");
  assert.equal(posts.length, 2);
});

test("failed settings readback reconciles provider and collection state", async t => {
  const disabled = { ...card, enabled: false, uid: "", api_key_mask: "（未配置）", has_secret: false };
  const enabling = { ...settings, collection_on: false, provider_cards: [disabled, settings.provider_cards[1]] };
  const page = await openPage(t, { page: "admin_settings", data: enabling }, "/admin/settings");
  await page.route("**/admin/settings*", route => route.request().method() === "POST"
    ? route.fulfill({ json: { ok: true } })
    : route.fulfill({ status: 503, contentType: "text/html", body: "Bad Gateway" }));
  await page.getByPlaceholder("交易所主账号 UID").fill("56789");
  await page.getByText("只读 API Key").locator("..").locator("input").fill("new-api-key");
  await page.getByPlaceholder("请输入 API Secret").fill("new-api-secret");
  await page.getByPlaceholder(/仅修改币种/).fill("current-secret");
  await page.getByText("核验并保存", { exact: true }).click();
  await page.getByText(/配置已保存，暂时无法刷新/).waitFor();
  await page.getByText("已启用", { exact: true }).waitFor();
  await page.getByText("收款已开启", { exact: true }).waitFor();

  const disabling = await openPage(t, {
    page: "admin_settings",
    data: { ...settings, provider_cards: [card, { ...settings.provider_cards[1], enabled: false }] },
  }, "/admin/settings");
  await disabling.route("**/admin/settings*", route => route.request().method() === "POST"
    ? route.fulfill({ json: { ok: true } })
    : route.fulfill({ status: 503, contentType: "text/html", body: "Bad Gateway" }));
  await disabling.getByLabel("启用 USDT").click();
  const request = disabling.waitForRequest(req => req.method() === "POST" && req.url().includes("/admin/settings"));
  await disabling.getByText("保存配置", { exact: true }).click();
  const fields = new URLSearchParams((await request).postData());
  assert.equal(fields.get("binance_currencies_present"), "on");
  assert.deepEqual(fields.getAll("binance_currencies"), []);
  await disabling.getByText(/配置已保存，暂时无法刷新/).waitFor();
  await disabling.getByText("未启用", { exact: true }).waitFor();
  await disabling.getByText("尚未启用通道", { exact: true }).waitFor();
});

test("a failed readback after clearing an exchange resets the durable form baseline", async t => {
  const data = { ...settings, provider_cards: [{ ...card, register_url: "https://old.example/register" }, settings.provider_cards[1]] };
  const page = await openPage(t, { page: "admin_settings", data }, "/admin/settings");
  await page.route("**/admin/settings*", route => route.request().method() === "POST"
    ? route.fulfill({ json: { ok: true } })
    : route.fulfill({ status: 503, contentType: "text/html", body: "Bad Gateway" }));
  await page.getByPlaceholder(/仅修改币种/).fill("current-secret");
  await page.getByText("清空本平台", { exact: true }).click();
  await page.getByRole("button", { name: "确认清空" }).click();
  await page.getByText(/配置已保存，暂时无法刷新/).waitFor();
  await page.getByRole("button", { name: /OKX/ }).click();
  await page.getByRole("button", { name: /Binance/ }).click();
  assert.equal(await page.getByPlaceholder("交易所主账号 UID").inputValue(), "");
  assert.equal(await page.getByLabel("启用 USDT").getAttribute("aria-checked"), "false");
  assert.equal(await page.getByText("轮询间隔（秒）").locator("..").locator("input").inputValue(), "4");
  assert.equal(await page.getByText("回看窗口（分钟）").locator("..").locator("input").inputValue(), "2");
  assert.equal(await page.locator('input[type="url"]').inputValue(), "");
  await page.getByText("轮询间隔（秒）").locator("..").locator("input").fill("7");
  const next = page.waitForRequest(req => req.method() === "POST" && req.url().includes("/admin/settings"));
  await page.getByText("核验并保存", { exact: true }).click();
  const fields = Object.fromEntries(new URLSearchParams((await next).postData()));
  assert.equal(fields.binance_uid, "");
  assert.equal(fields.binance_poll_interval, "7");
  assert.equal(fields.binance_lookback, "2");
  assert.equal(fields.current_password, "");
});

test("a hung settings save times out and unlocks the form", async t => {
  const page = await openPage(t, { page: "admin_settings", data: settings }, "/admin/settings");
  await page.clock.install();
  let blocked, release;
  const hold = new Promise(resolve => { release = resolve; });
  await page.route("**/admin/settings*", async route => {
    if (route.request().method() !== "POST") return route.abort();
    blocked = route;
    await hold;
  });
  const poll = page.getByText("轮询间隔（秒）").locator("..").locator("input");
  await poll.fill("7");
  const request = page.waitForRequest(req => req.method() === "POST" && req.url().includes("/admin/settings"));
  await page.getByText("保存配置", { exact: true }).click();
  await request;
  assert.ok(await poll.isDisabled());
  await page.clock.runFor(15001);
  await page.getByText("网络异常，请重试", { exact: true }).waitFor();
  assert.ok(await poll.isEnabled());
  release();
  await blocked.abort().catch(() => {});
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

test("selection tracks canceled, paused and already-selected orders without resubmitting", async t => {
  for (const status of ["CANCELED", "paused", "READY"]) {
    const data = { ...order, status: "PENDING", uid: "", needs_currency: true, currency_options: [{ enabled: true, currency: "USDT" }] };
    const page = await openPage(t, { page: "cashier", data });
    let posts = 0;
    await page.route("**/api/order/payment", route => { posts++; return route.abort(); });
    const payload = status === "paused" ? { page: "buyer_error", data: { title: "收款已暂停", detail: "请稍后刷新" } }
      : status === "CANCELED" ? { page: "result", data: { ...order, status } } : { page: "cashier", data: order };
    await page.route("**/pay/T1", route => route.fulfill({ status: status === "paused" ? 503 : 200, json: payload }));
    await page.route("**/api/order/status?*", route => route.fulfill({ json: { code: 0, data: { ...order,
      status: status === "paused" ? "PENDING" : status, accepting_payment: status === "READY",
      payment_phase: status === "READY" ? "accepting_payment" : "closed" } } }));
    await page.getByText("去付款").waitFor();
    await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
    const heading = status === "paused" ? "收款已暂停" : status === "CANCELED" ? "订单已取消" : "核对并完成站内转账";
    await page.getByRole("heading", { name: heading }).waitFor();
    assert.equal(posts, 0);
    assert.equal(await page.getByText("去付款").count(), 0);
  }
});

test("a valid pending or reselecting checkout stays on the buyer's choice", async t => {
  for (const [status, accepting] of [["PENDING", true], ["PENDING", false], ["READY", false]]) {
    const data = { ...order, status, uid: "", needs_currency: true, currency_options: [{ enabled: true, currency: "USDT" }] };
    const page = await openPage(t, { page: "cashier", data });
    let refreshes = 0;
    await page.route("**/pay/T1*", route => { refreshes++; return route.abort(); });
    await page.route("**/api/order/status?*", route => route.fulfill({ json: { code: 0, data: {
      ...order, status, provider: accepting ? "" : "okx", currency: "", amount: "", payment_phase: accepting ? "accepting_payment" : "settling",
      accepting_payment: accepting, reselection_available: !accepting, remain_seconds: 50,
    } } }));
    await page.getByText("去付款").waitFor();
    await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
    await page.getByText(/剩余 00:[45]/).waitFor();
    assert.equal(refreshes, 0);
    assert.ok(await page.getByText("去付款").isVisible());
  }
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

test("a hung payment selection times out and refreshes the checkout", async t => {
  const data = { ...order, needs_currency: true, currency_options: [{ enabled: true, currency: "USDT" }] };
  const page = await openPage(t, { page: "cashier", data });
  await page.clock.install();
  let blocked, release;
  const hold = new Promise(resolve => { release = resolve; });
  await page.route("**/api/order/payment", async route => {
    blocked = route;
    await hold;
  });
  await page.route("**/pay/T1", route => route.fulfill({ json: { page: "cashier", data: order } }));
  const request = page.waitForRequest("**/api/order/payment");
  await page.getByText("去付款").click();
  await request;
  assert.equal(await page.getByText("复制收款 UID").count(), 0);
  await page.clock.runFor(15001);
  await page.getByText("复制收款 UID").waitFor();
  release();
  await blocked.abort().catch(() => {});
});

test("a hung status refresh times out when AbortSignal.any is unavailable", async t => {
  const data = { ...order, needs_currency: true, currency_options: [{ enabled: true, currency: "USDT" }] };
  const page = await openPage(t, { page: "cashier", data }, "/pay/T1", () => {
    Object.defineProperty(AbortSignal, "any", { configurable: true, value: undefined });
  });
  await page.clock.install();
  let blocked, release;
  const hold = new Promise(resolve => { release = resolve; });
  await page.route("**/api/order/payment", route => route.fulfill({ json: { code: 0 } }));
  await page.route("**/pay/T1", async route => {
    if (route.request().method() !== "GET") return route.continue();
    blocked = route;
    await hold;
  });
  const request = page.waitForRequest(req => req.method() === "GET" && req.url() === "https://litepay.test/pay/T1");
  await page.getByText("去付款").click();
  await request;
  assert.equal(await page.getByText("正在更新订单状态").count(), 1);
  await page.clock.runFor(12001);
  await page.getByText("暂时无法查询订单").waitFor();
  assert.equal(await page.getByRole("button", { name: "重新查询" }).count(), 1);
  release();
  await blocked.abort().catch(() => {});
});

test("a delayed status response cannot extend the original payment deadline", async t => {
  const page = await openPage(t, { page: "cashier", data: { ...order, remain_seconds: 4 } });
  const start = new Date("2026-01-01T00:00:00Z");
  await page.clock.install({ time: start });
  await page.clock.pauseAt(new Date(start.getTime() + 1000));
  await page.reload();
  const uid = page.getByText("复制收款 UID");
  await uid.waitFor();
  let release;
  const pending = new Promise(resolve => { release = resolve; });
  await page.route("**/api/order/status?*", async route => {
    await pending;
    await route.fulfill({ json: { code: 0, data: {
      ...order, remain_seconds: 3, payment_phase: "accepting_payment", accepting_payment: true,
    } } });
  });
  await page.route("**/pay/T1", route => route.fulfill({
    json: { page: "result", data: { ...order, status: "EXPIRED", remain_seconds: 0 } },
  }));
  const response = page.waitForResponse("**/api/order/status?*");
  await page.clock.runFor(3200);
  release();
  await (await response).finished();
  await page.clock.runFor(1000);
  await uid.waitFor({ state: "hidden" });
  assert.equal(await uid.count(), 0);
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

test("provider preview names the platform and allows returning to the full list", async t => {
  const data = { ...order, status: "PENDING", needs_currency: true, can_reselect: true,
    currency_options: [{ enabled: true, currency: "USDT" }] };
  const page = await openPage(t, { page: "cashier", data }, "/pay/T1?provider=binance&keep=1");
  await page.route("**/pay/T1?reselect=1", route => route.fulfill({ json: { page: "cashier", data: {
    ...order, status: "PENDING", needs_provider: true, providers: [
      { key: "okx", name: "OKX", enabled: true, currencies: [{ enabled: true, currency: "USDC" }] },
    ],
  } } }));
  await page.getByText("选择 Binance 付款币种").waitFor();
  await page.getByText("更换方式", { exact: true }).click();
  await page.getByText("选择 OKX 付款币种").waitFor();
  assert.equal(page.url(), "https://litepay.test/pay/T1?keep=1");
});

test("a gateway timeout after changing payment reloads the stored instruction without reposting", async t => {
  const data = { ...order, needs_currency: true, selection_changes: 1, currency_options: [{ enabled: true, currency: "USDC" }] };
  const page = await openPage(t, { page: "cashier", data }, "/pay/T1?reselect=1");
  let posts = 0;
  await page.route("**/api/order/payment", route => {
    posts++;
    return route.fulfill({ status: 504, contentType: "text/html", body: "Bad Gateway" });
  });
  await page.route("**/pay/T1", route => route.fulfill({ json: { page: "cashier", data: {
    ...order, selection_changes: 2, currency: "USDC", amount: "10.02",
  } } }));
  await page.getByText("去付款").click();
  await page.getByText("复制收款 UID").waitFor();
  assert.match(await page.locator("body").innerText(), /USDC/);
  assert.equal(posts, 1);
});

test("a second tab changing the quote ends the previous reselection", async t => {
  const data = { ...order, needs_currency: true, selection_changes: 1, currency_options: [{ enabled: true, currency: "USDT" }] };
  const page = await openPage(t, { page: "cashier", data }, "/pay/T1?reselect=1");
  const current = { ...order, selection_changes: 2, provider: "okx", provider_name: "OKX", uid: "9876" };
  await page.route("**/api/order/status?*", route => route.fulfill({ json: { code: 0, data: {
    ...current, accepting_payment: true, payment_phase: "accepting_payment",
  } } }));
  await page.route("**/pay/T1", route => route.fulfill({ json: { page: "cashier", data: current } }));
  await page.getByText("去付款").waitFor();
  await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
  await page.getByText("复制收款 UID").waitFor();
  assert.match(await page.locator("body").innerText(), /9876/);
});

test("a stale checkout submission keeps the newer quote and never resubmits", async t => {
  const data = { ...order, needs_currency: true, selection_changes: 0, currency_options: [{ enabled: true, currency: "USDC" }] };
  const page = await openPage(t, { page: "cashier", data });
  const submitted = [];
  await page.route("**/api/order/payment", route => {
    submitted.push(new URLSearchParams(route.request().postData()).get("selection_changes"));
    return route.fulfill({ status: 409, json: { code: 1, msg: "付款方式已更新" } });
  });
  await page.route("**/api/order/status?*", route => route.abort());
  await page.route("**/pay/T1", route => route.fulfill({ json: { page: "cashier", data: {
    ...order, selection_changes: 1, currency: "USDT", uid: "current-receiver",
  } } }));
  await page.getByText("去付款").click();
  await page.getByText("current-receiver").waitFor({ timeout: 3000 });
  assert.deepEqual(submitted, ["0"]);
});
