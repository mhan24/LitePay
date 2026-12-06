// Run against the synthetic Go checkout with `make check-visual`.
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require('playwright-core');

const [base, out, longGatewayID, longMerchantID] = process.argv.slice(2);
const cashier = '/pay/DEMO-GATEWAY-1001';

async function watchBrowser(context, faults) {
  context.on('weberror', error => faults.push(error.error().message));
  context.on('request', request => {
    const url = new URL(request.url());
    if ((url.protocol === 'https:' || url.protocol === 'http:') && url.origin !== new URL(base).origin) {
      faults.push('External browser request: ' + url.origin + url.pathname);
    }
  });
  await context.exposeBinding('recordLitePayCSPViolation', (_, violation) => faults.push(violation));
  await context.addInitScript(() => {
    document.addEventListener('securitypolicyviolation', event => {
      window.recordLitePayCSPViolation('CSP ' + event.effectiveDirective + ': ' + event.blockedURI);
    });
  });
}

async function reviewThemes(browser, faults) {
  const context = await browser.newContext({
    viewport: {width: 390, height: 844}, locale: 'zh-CN', colorScheme: 'light', reducedMotion: 'reduce'
  });
  await watchBrowser(context, faults);
  const page = await context.newPage();
  // The accessible name states the action, so it flips with the active theme.
  const toggle = target => target.getByRole('button', {name: /^切换(深色|浅色)模式$/});
  const folder = path.join(out, 'theme');
  await fs.mkdir(folder, {recursive: true});

  // stored is the manual override in localStorage, or null when following the OS.
  async function verify(target, stored, active) {
    await toggle(target).waitFor();
    await target.waitForFunction(active => {
      const root = document.documentElement;
      return root.dataset.theme === active && getComputedStyle(root).colorScheme === active &&
        document.querySelector('meta[name="color-scheme"]').content === active;
    }, active);
    const label = active === 'dark' ? '切换浅色模式' : '切换深色模式';
    const button = toggle(target);
    assert.equal(await button.getAttribute('aria-label'), label);
    assert.equal(await button.getAttribute('title'), label);
    assert.equal(await button.getAttribute('aria-pressed'), null);
    assert.equal(await target.evaluate(() => localStorage.getItem('litepay-theme')), stored);
  }
  async function shot(name) {
    await page.evaluate(async () => {
      await document.fonts.ready;
      window.scrollTo(0, 0);
      await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
      name + ' horizontal overflow');
    await page.screenshot({path: path.join(folder, name + '.png'), animations: 'disabled'});
  }

  try {
    await page.goto(base + cashier);
    await verify(page, null, 'light');
    await shot('01-cashier-light');
    await page.emulateMedia({colorScheme: 'dark'});
    await verify(page, null, 'dark');
    await page.emulateMedia({colorScheme: 'light'});
    await verify(page, null, 'light');

    await page.locator('.counter-brand').focus();
    await page.keyboard.press('Tab');
    assert.ok(await toggle(page).evaluate(button => button.matches(':focus-visible')), 'theme toggle focus');
    await page.keyboard.press('Enter');
    await verify(page, 'dark', 'dark');
    // Toggling back to the OS theme clears the override and resumes following the system.
    await page.keyboard.press('Space');
    await verify(page, null, 'light');
    await page.emulateMedia({colorScheme: 'dark'});
    await verify(page, null, 'dark');
    await page.emulateMedia({colorScheme: 'light'});
    await verify(page, null, 'light');
    await page.keyboard.press('Enter');
    await verify(page, 'dark', 'dark');
    // A manual choice wins over later OS changes and survives reload.
    await page.emulateMedia({colorScheme: 'light'});
    await page.reload();
    await verify(page, 'dark', 'dark');
    await shot('02-cashier-dark');

    const peer = await context.newPage();
    await peer.goto(base + cashier);
    await peer.emulateMedia({colorScheme: 'light'});
    await verify(peer, 'dark', 'dark');
    await page.goto(base + '/admin/login');
    await verify(page, 'dark', 'dark');
    await shot('03-login-dark');
    await page.getByLabel('用户名', {exact: true}).fill('demo');
    await page.getByLabel('密码', {exact: true}).fill('visual-review-only');
    await page.getByRole('button', {name: '登录', exact: true}).click();
    await page.waitForURL(base + '/admin');
    await page.setViewportSize({width: 1440, height: 900});
    await verify(page, 'dark', 'dark');
    await shot('04-dashboard-dark');
    // Clicking back to light (the active OS theme) clears litepay-theme across tabs.
    await toggle(page).click();
    await verify(page, null, 'light');
    await verify(peer, null, 'light');
    await shot('05-dashboard-light');
    await page.setViewportSize({width: 320, height: 720});
    await shot('06-dashboard-320');
    const bounds = await toggle(page).boundingBox();
    assert.ok(bounds && bounds.x >= 0 && bounds.x + bounds.width <= 320, 'mobile theme toggle');
    const overlaps = (a, b) => a.x < b.x + b.width && b.x < a.x + a.width && a.y < b.y + b.height && b.y < a.y + a.height;
    const brand = await page.locator('.topbar .brand').boundingBox();
    assert.ok(brand && !overlaps(brand, bounds), 'theme toggle must not cover the brand at 320px');
    const navEnd = await page.locator('.topbar nav a').last().boundingBox();
    const account = await page.locator('.topbar .userbox').boundingBox();
    assert.ok(navEnd && account && !overlaps(navEnd, account) && !overlaps(account, bounds),
      'navigation, account controls and theme toggle must not overlap at 320px');

    // Because toggling back cleared the override, OS dark changes take effect again immediately.
    await page.emulateMedia({colorScheme: 'dark'});
    await verify(page, null, 'dark');
    await verify(peer, null, 'light');
    await page.reload();
    await verify(page, null, 'dark');
    console.log('Theme toggle: OS light/dark, click, Enter/Space, reload, cross-tab sync, restore system-follow and 320px navigation passed');
  } finally {
    await context.close();
  }
}

async function run() {
  await fs.mkdir(out, {recursive: true});
  const browser = await chromium.launch(process.env.CHROME_BIN
    ? {executablePath: process.env.CHROME_BIN}
    : {channel: 'chrome'});
  try {
    const page = await browser.newPage({viewport: {width: 1440, height: 900}, colorScheme: 'light', locale: 'zh-CN'});
    const faults = [];
    await watchBrowser(page.context(), faults);
    console.log('Chromium', browser.version());
    await page.context().grantPermissions(['clipboard-read', 'clipboard-write'], {origin: base});
    async function open(route, status = 200) {
      const response = await page.goto(base + route);
      assert.equal(response.status(), status, route);
    }
    async function expectReceiptPlacement(stacked) {
      const receipt = page.locator('main aside[aria-label="订单信息"]');
      assert.equal(await receipt.count(), 1, 'the order receipt is rendered once');
      const summary = await receipt.boundingBox();
      const payment = await page.locator('main .ticket-face').boundingBox();
      assert.ok(summary && payment, 'receipt and payment section are visible');
      assert.ok(stacked ? payment.y + payment.height <= summary.y : summary.x + summary.width <= payment.x,
        'receipt follows the payment section on mobile and sits to its left on desktop');
    }
    async function expectComponents(scope, slots) {
      for (const slot of slots) {
        const visible = scope.locator('[data-slot="' + slot + '"]:visible');
        assert.ok(await visible.count() > 0, page.url() + ' is missing visible ' + slot);
      }
    }
    async function capture(name, heading, width, height, theme = 'light', slots = ['card', 'card-title']) {
      await page.setViewportSize({width, height});
      await page.emulateMedia({colorScheme: theme, reducedMotion: 'reduce'});
      await page.getByRole('heading', {level: 1, name: heading, exact: true}).waitFor();
      await page.waitForFunction(theme => document.documentElement.dataset.theme === theme, theme);
      await page.evaluate(() => document.fonts.ready);
      await page.evaluate(async () => {
        window.scrollTo(0, 0);
        await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      });
      await expectComponents(page.locator('main'), slots);
      const styles = await page.evaluate(() => {
        const sheet = [...document.styleSheets].find(sheet => sheet.href &&
          new URL(sheet.href).origin === location.origin && new URL(sheet.href).pathname.startsWith('/assets/ui/'));
        if (!sheet || !sheet.cssRules.length || sheet.disabled) throw new Error('missing compiled UI stylesheet');
        const probe = document.createElement('span');
        // A span takes the compiled Button's display only when its CSS is active.
        probe.className = 'sc-button';
        document.body.appendChild(probe);
        const display = getComputedStyle(probe).display;
        const primary = getComputedStyle(probe).backgroundColor;
        probe.style.backgroundColor = 'var(--accent)';
        const accent = getComputedStyle(probe).backgroundColor;
        probe.remove();
        return {display, primary, accent, path: new URL(sheet.href).pathname};
      });
      assert.equal(styles.display, 'inline-flex', 'compiled shadcn Button from ' + styles.path);
      assert.equal(styles.primary, styles.accent, 'compiled primary should follow the active LitePay accent');
      await page.screenshot({path: path.join(out, name + '.png'), animations: 'disabled'});
      const contentWidth = await page.evaluate(() => document.documentElement.scrollWidth);
      assert.ok(contentWidth <= width, name + ' horizontal overflow: ' + contentWidth);
      const minContrast = await page.locator('main h1, .payment-value strong, .stub-total strong, .ticket-lead, .pagehead .sub')
        .evaluateAll(nodes => {
          function luminance(rgb) {
            const linear = rgb.slice(0, 3).map(value => {
              const n = value / 255;
              return n <= 0.04045 ? n / 12.92 : ((n + 0.055) / 1.055) ** 2.4;
            });
            return linear[0] * 0.2126 + linear[1] * 0.7152 + linear[2] * 0.0722;
          }
          // These surfaces use opaque sRGB text over solid fills.
          const rgb = value => value.match(/[\d.]+/g).map(Number);
          return Math.min(...nodes.filter(node => node.getClientRects().length).map(node => {
            const foreground = rgb(getComputedStyle(node).color);
            let surface = node;
            while (surface && getComputedStyle(surface).backgroundColor === 'rgba(0, 0, 0, 0)') {
              surface = surface.parentElement;
            }
            if (!surface) throw new Error('missing opaque background for ' + node.tagName);
            const background = rgb(getComputedStyle(surface).backgroundColor);
            if ((foreground[3] ?? 1) !== 1 || (background[3] ?? 1) !== 1) {
              throw new Error('review translucent colors separately');
            }
            const [low, high] = [luminance(foreground), luminance(background)].sort((a, b) => a - b);
            return (high + 0.05) / (low + 0.05);
          }));
        });
      assert.ok(Number.isFinite(minContrast) && minContrast >= 4.5, name + ' sampled text contrast ' + minContrast);
      console.log(name, width + '×' + height, theme, heading, 'sampled min contrast', minContrast.toFixed(2), 'slots', slots.join(','));
    }

    await reviewThemes(browser, faults);
    await open(cashier);
    await capture('01-platform-desktop', '选择付款方式', 1440, 900, 'light', ['card', 'button', 'badge']);
    await expectReceiptPlacement(false);
    assert.ok(await page.locator('.stub-total').isVisible(), 'desktop shows the amount in the receipt');
    assert.ok(await page.locator('.mobile-order').isHidden());
    const rates = await page.locator('button[data-provider]:not(:disabled) .provider-rate').allInnerTexts();
    assert.ok(rates.length > 0, 'cashier must show a provider success rate on enabled providers');
    for (const rate of rates) assert.match(rate.trim(), /^(本站成功率 \d+%（\d+ 笔）|暂无统计)$/);
    assert.equal(await page.locator('button[data-provider]:disabled .provider-rate').count(), 0,
      'disabled providers must not show success rate noise');
    await capture('platform-tablet', '选择付款方式', 768, 1024, 'light', ['card', 'button', 'badge']);
    await capture('platform-narrow', '选择付款方式', 320, 720, 'light', ['card', 'button', 'badge']);
    await expectReceiptPlacement(true);
    await capture('02-platform-mobile', '选择付款方式', 390, 844, 'light', ['card', 'button', 'badge']);
    await expectReceiptPlacement(true);
    assert.match(await page.locator('.mobile-order:visible').innerText(), /24\.801\s*USD/);
    assert.ok(await page.locator('.stub-total').isHidden(), 'mobile amount appears only before the payment form');
    assert.ok(await page.locator('button[data-provider]:not(:disabled) .provider-rate:visible').count() > 0, 'mobile success rate');
    await page.locator('button[data-provider=binance]').click();
    const inlineUSDT = page.locator('button[data-select-provider=binance][data-currency=USDT]');
    await inlineUSDT.waitFor({state: 'visible'});
    await capture('03-currency-mobile', '选择付款方式', 390, 844, 'light', ['card', 'button', 'badge']);
    await inlineUSDT.click();
    await capture('04-transfer-mobile', '核对并转账', 390, 844, 'light', ['item', 'button', 'alert']);
    await capture('transfer-narrow', '核对并转账', 320, 720, 'light', ['item', 'button', 'alert']);
    assert.equal(await page.locator('#copy-amount').getAttribute('data-copy'), '24.81');
    await capture('05-transfer-dark', '核对并转账', 1440, 900, 'dark', ['item', 'button', 'alert']);
    const amountCopy = page.getByRole('button', {name: '复制应付金额', exact: true});
    const amountCopyBounds = await amountCopy.boundingBox();
    await amountCopy.click();
    await amountCopy.getByText('已复制', {exact: true}).waitFor();
    assert.deepEqual(await amountCopy.boundingBox(), amountCopyBounds, 'copy feedback keeps the action in place');
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), '24.81');
    assert.match(await page.locator('#copy-response').textContent(), /已复制应付金额/);
    await page.getByRole('button', {name: '复制收款 UID', exact: true}).click();
    await page.waitForFunction(() => document.querySelector('#copy-response').textContent === '已复制收款 UID');
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), '900000001');
    const merchantCopy = page.getByRole('button', {name: '复制商户订单号', exact: true});
    await merchantCopy.focus();
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => document.querySelector('#copy-response').textContent === '已复制商户订单号');
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), 'DEMO-SHOP-20261130-1001');
    assert.ok(await merchantCopy.evaluate(button => button === document.activeElement), 'order copy keeps keyboard focus');
    await page.setViewportSize({width: 320, height: 720});
    assert.ok(await merchantCopy.evaluate(button => button === document.activeElement), 'order copy keeps focus when the receipt moves');
    const gatewayCopy = page.getByRole('button', {name: '复制网关订单号', exact: true});
    await gatewayCopy.focus();
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => document.querySelector('#copy-response').textContent === '已复制网关订单号');
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), 'DEMO-GATEWAY-1001');
    await page.setViewportSize({width: 1440, height: 900});
    assert.ok(await gatewayCopy.evaluate(button => button === document.activeElement), 'order copy keeps focus when restoring desktop width');
    await page.setViewportSize({width: 320, height: 720});
    await page.evaluate(() => {
      navigator.clipboard.writeText = () => Promise.reject(new Error('clipboard unavailable'));
      document.execCommand = () => false;
    });
    await amountCopy.click();
    const copyError = page.locator('.ticket-face [data-copy-error]');
    await copyError.waitFor();
    assert.match(await copyError.innerText(), /手动复制/);
    await page.waitForFunction(() => document.querySelector('#copy-response').textContent === '');
    assert.ok(await copyError.isVisible(), 'manual copy guidance persists after its announcement');
    await page.evaluate(() => {
      delete navigator.clipboard.writeText;
      delete document.execCommand;
    });
    await amountCopy.click();
    await amountCopy.getByText('已复制', {exact: true}).waitFor();
    assert.ok(await copyError.isHidden(), 'a successful retry clears the manual copy guidance');
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), '24.81');
    await open('/pay/DEMO-GATEWAY-1002');
    await capture('06-result-mobile', '订单已取消', 320, 720);
    await expectReceiptPlacement(true);

    await open('/admin/login');
    await capture('07-login-mobile', '登录管理后台', 390, 844, 'light', ['card', 'label', 'input', 'button']);
    const password = page.locator('#password');
    const restingShadow = await password.evaluate(input => getComputedStyle(input).boxShadow);
    await page.keyboard.press('Tab');
    assert.equal(await page.evaluate(() => document.activeElement.id), 'password');
    assert.ok(await password.evaluate((input, resting) => {
      const style = getComputedStyle(input);
      const outline = style.outlineStyle !== 'none' && parseFloat(style.outlineWidth) > 0;
      const ring = style.boxShadow !== 'none' && style.boxShadow !== resting;
      return input.matches(':focus-visible') && (outline || ring);
    }, restingShadow));
    await page.getByLabel('用户名', {exact: true}).fill('demo');
    await page.getByLabel('密码', {exact: true}).fill('visual-review-only');
    await page.getByRole('button', {name: '登录', exact: true}).click();
    await page.waitForURL(base + '/admin');
    await capture('08-dashboard-tablet', '收款概览', 768, 1024, 'light', ['card', 'table', 'table-row']);
    await page.locator('nav a[href="/admin/orders"]').click();
    await capture('09-orders-desktop', '订单列表', 1440, 900, 'light', ['table', 'input', 'button']);
    assert.equal(await page.locator('.topbar nav [aria-current="page"]').innerText(), '订单列表');
    assert.match(await page.locator('tr').filter({hasText: 'DEMO-SHOP-20261130-1001'}).innerText(), /DEMO-GATEWAY-1001/);
    await capture('10-orders-mobile', '订单列表', 390, 844, 'light', ['table', 'input', 'button']);
    await open('/admin/orders?q=NONEXISTENT');
    await capture('11-empty-search', '订单列表', 390, 844, 'light', ['table', 'input', 'button']);
    await open('/admin/orders/DEMO-GATEWAY-1001');
    await capture('12-order-detail', '订单详情', 390, 844, 'light', ['card', 'button', 'native-select']);
    const provider = page.locator('#reconcile-provider');
    assert.equal(await provider.selectOption('bybit').then(() => provider.inputValue()), 'bybit');
    await open('/admin/integration');
    await capture('13-integration', '商城接入', 1280, 900, 'light', ['card', 'button']);
    assert.equal(await page.locator('main [name=current_password]').count(), 0, 'integration needs no password');
    await Promise.all([
      page.waitForLoadState('load'),
      page.getByRole('button', {name: '查看完整 Token', exact: true}).click()
    ]);
    await page.getByText('本次提交已展示完整凭据').waitFor();
    const token = (await page.locator('.token-box code').innerText()).trim();
    assert.ok(token.length >= 16 && !token.includes('*'), 'one-click reveal should show the full token');
    const tokenCard = page.locator('section').filter({has: page.getByRole('heading', {name: 'API Token', exact: true})});
    await tokenCard.getByRole('button', {name: '复制', exact: true}).click();
    await tokenCard.getByRole('status').getByText('已复制API Token。').waitFor();
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), token);
    await open('/admin/settings');
    await capture('14-settings', '支付设置', 390, 844, 'light', ['card', 'label', 'input', 'button']);
    assert.equal(await page.locator('[name=current_password]').count(), 1, 'only the account form asks for the password');
    await capture('settings-desktop', '支付设置', 1440, 900, 'light', ['card', 'label', 'input', 'button']);
    const settingsNav = await page.locator('.settings-nav').boundingBox();
    const settingsForm = await page.locator('[data-settings-panel="binance"]').boundingBox();
    assert.ok(settingsNav && settingsForm && settingsNav.x + settingsNav.width <= settingsForm.x,
      'desktop settings categories sit beside the active form');
    const settingViews = ['okx', 'bybit', 'bitget', 'checkout', 'orders', 'merchant', 'account'];
    for (const [index, view] of settingViews.entries()) {
      const tab = page.locator('[data-settings-view="' + view + '"]');
      await tab.click();
      await page.locator('[data-settings-panel="' + view + '"]:visible').first().waitFor();
      await capture((23 + index) + '-settings-' + view, '支付设置', 390, 844);
    }
    await open('/admin/orders/NONEXISTENT', 404);
    await capture('15-admin-error', '未找到订单', 390, 844, 'light', ['card', 'alert', 'button']);
    await open('/pay/NONEXISTENT', 404);
    await capture('16-buyer-error', '找不到这笔订单', 320, 720);
    // The fixture posts the receipt after the transfer page is rendered.
    // Polling then opens the payment dialog before the result page is visited.
    await open('/pay/DEMO-GATEWAY-1003');
    const paidDialog = page.getByRole('dialog', {name: '款项已到账'});
    await paidDialog.waitFor();
    await expectComponents(paidDialog, ['button']);
    assert.match(await paidDialog.innerText(), /商城还未确认收到付款通知/);
    const bounds = await paidDialog.boundingBox();
    assert.ok(bounds && bounds.x >= 0 && bounds.x + bounds.width <= 320);
    await page.screenshot({path: path.join(out, '17-payment-dialog.png'), animations: 'disabled'});
    await paidDialog.getByRole('link').click();
    await capture('18-receipt-notification-pending', '款项已到账', 390, 844);
    assert.match(await page.locator('.result-body').innerText(), /商城还未确认收到付款通知/);

    await open('/pay/DEMO-GATEWAY-1004');
    await capture('19-receipt-after-cancellation', '转账待商户核对', 390, 844);
    await open('/admin/orders/DEMO-GATEWAY-1004');
    const refundForm = page.locator('form[action$="/refund-record"]');
    assert.equal(await refundForm.locator('[name=current_password]').count(), 0, 'refund record needs no password');
    await refundForm.locator('[name=reference]').fill('DEMO-REFUND-1004');
    await refundForm.locator('[name=reason]').fill('已核对演示退款记录');
    await page.setViewportSize({width: 390, height: 844});
    const confirmDialog = page.getByRole('dialog', {name: '确认操作'});
    // Escape and the cancel button both keep the order untouched.
    await refundForm.getByRole('button').click();
    await confirmDialog.waitFor();
    assert.match(await confirmDialog.innerText(), /确认登记此笔退款凭证/);
    assert.equal(await page.evaluate(() => document.activeElement.textContent), '取消');
    const dialogBounds = await confirmDialog.boundingBox();
    assert.ok(dialogBounds && dialogBounds.x >= 0 && dialogBounds.x + dialogBounds.width <= 390, 'confirm dialog width');
    await page.screenshot({path: path.join(out, '30-confirm-dialog.png'), animations: 'disabled'});
    await page.keyboard.press('Escape');
    await confirmDialog.waitFor({state: 'hidden'});
    await refundForm.getByRole('button').click();
    await confirmDialog.getByRole('button', {name: '取消', exact: true}).click();
    await confirmDialog.waitFor({state: 'hidden'});
    assert.ok(!new URL(page.url()).searchParams.has('msg'), 'cancel must not submit');
    await refundForm.getByRole('button').click();
    await Promise.all([
      page.waitForURL(url => url.pathname.endsWith('DEMO-GATEWAY-1004') && url.searchParams.has('msg')),
      confirmDialog.getByRole('button', {name: '确认执行', exact: true}).click()
    ]);
    await open('/pay/DEMO-GATEWAY-1004');
    await capture('20-refund-recorded', '退款凭证已登记', 320, 720);
    assert.doesNotMatch(await page.locator('body').innerText(), /DEMO-REFUND-1004/);
    await open('/pay/DEMO-GATEWAY-1005');
    await capture('21-refund-recheck', '退款凭证需重新核对', 390, 844);
    await open('/pay/DEMO-GATEWAY-1006');
    await capture('22-settling', /正在核对到账/, 390, 844);

    await open('/pay/' + encodeURIComponent(longGatewayID));
    await capture('long-receipt', '选择付款方式', 320, 720, 'dark');
    const invalidLink = await page.request.get(base + '/pay/' + encodeURIComponent(longGatewayID + '7'));
    assert.equal(invalidLink.status(), 400, 'checkout rejects a gateway ID one byte above the supported limit');
    for (const [label, expected] of [['复制商户订单号', longMerchantID], ['复制网关订单号', longGatewayID]]) {
      const button = page.getByRole('button', {name: label, exact: true});
      const fits = await button.evaluate((control, id) => {
        const details = control.closest('dd');
        const range = document.createRange();
        const value = details.querySelector('span');
        range.selectNodeContents(value);
        const lines = [...range.getClientRects()];
        const bounds = details.getBoundingClientRect();
        return value.textContent === id && lines.length > 1 && lines.every(line => line.left >= bounds.left && line.right <= bounds.right + 1);
      }, expected);
      assert.ok(fits, label + ' renders the complete order number within the receipt');
      await button.click();
      await page.waitForFunction(async id => await navigator.clipboard.readText() === id, expected);
    }

    // A narrow desktop page still has a fine pointer. Exercise the coarse-pointer
    // rules for the two controls used to transfer funds on a phone.
    const touchPage = await browser.newPage({
      viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true, locale: 'zh-CN'
    });
    await watchBrowser(touchPage.context(), faults);
    await touchPage.goto(base + cashier);
    for (const name of ['复制应付金额', '复制收款 UID']) {
      const button = touchPage.getByRole('button', {name, exact: true});
      const bounds = await button.boundingBox();
      assert.ok(bounds && bounds.width >= 44 && bounds.height >= 44, name + ' touch target');
    }
    const themeToggle = touchPage.getByRole('button', {name: '切换深色模式', exact: true});
    const themeBounds = await themeToggle.boundingBox();
    assert.ok(themeBounds && themeBounds.height >= 44 && themeBounds.width >= 44, 'theme touch target');
    await themeToggle.tap();
    await touchPage.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
    await touchPage.context().close();
    assert.deepEqual(faults, []);
  } finally {
    await browser.close();
  }
}

run().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
