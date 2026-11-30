// Invoked by TestVisualReview. Uses a local Chrome installation and a
// development-only installation of playwright-core (see the review guide).
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require('playwright-core');

const [base, out] = process.argv.slice(2);
const cashier = '/pay/DEMO-GATEWAY-1001';

async function reviewThemes(browser) {
  const context = await browser.newContext({
    viewport: {width: 390, height: 844}, locale: 'zh-CN', colorScheme: 'light', reducedMotion: 'reduce'
  });
  const page = await context.newPage();
  const selector = target => target.getByRole('combobox', {name: '主题', exact: true});
  const folder = path.join(out, 'theme');
  await fs.mkdir(folder, {recursive: true});

  async function verify(target, preference, active) {
    await selector(target).waitFor();
    await target.waitForFunction(active => {
      const root = document.documentElement;
      return root.dataset.theme === active && getComputedStyle(root).colorScheme === active &&
        document.querySelector('meta[name="color-scheme"]').content === active;
    }, active);
    assert.equal(await selector(target).inputValue(), preference);
    assert.equal(await target.evaluate(() => localStorage.getItem('litepay-theme')),
      preference === 'system' ? null : preference);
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
    await verify(page, 'system', 'light');
    assert.deepEqual(await selector(page).locator('option').allTextContents(), ['跟随系统', '浅色', '深色']);
    await shot('01-cashier-light');
    await page.emulateMedia({colorScheme: 'dark'});
    await verify(page, 'system', 'dark');
    await page.emulateMedia({colorScheme: 'light'});
    await verify(page, 'system', 'light');

    await selector(page).click();
    await page.keyboard.press('Escape');
    await page.locator('.counter-brand').focus();
    await page.keyboard.press('Tab');
    assert.ok(await selector(page).evaluate(select => select.matches(':focus-visible')));
    // Chromium's native select supports type-ahead. Send the Unicode key via
    // the browser input protocol so the OS popup is not a test dependency.
    const keyboard = await context.newCDPSession(page);
    await keyboard.send('Input.dispatchKeyEvent', {type: 'keyDown', key: '深', text: '深'});
    await keyboard.send('Input.dispatchKeyEvent', {type: 'keyUp', key: '深'});
    await keyboard.detach();
    await verify(page, 'dark', 'dark');
    await page.reload();
    await verify(page, 'dark', 'dark');
    await shot('02-cashier-dark');

    const peer = await context.newPage();
    await peer.goto(base + cashier);
    await peer.emulateMedia({colorScheme: 'dark'});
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
    await selector(page).selectOption('light');
    await verify(page, 'light', 'light');
    await verify(peer, 'light', 'light');
    await shot('05-dashboard-light');
    await page.setViewportSize({width: 320, height: 720});
    await shot('06-dashboard-320');
    const bounds = await selector(page).boundingBox();
    assert.ok(bounds && bounds.x >= 0 && bounds.x + bounds.width <= 320, 'mobile theme selector');
    const navEnd = await page.locator('.topbar nav a').last().boundingBox();
    const account = await page.locator('.topbar .userbox').boundingBox();
    assert.ok(navEnd && account && (navEnd.x + navEnd.width <= account.x ||
      navEnd.y + navEnd.height <= account.y || account.y + account.height <= navEnd.y),
      'navigation must not cover the account controls at 320px');

    await selector(page).selectOption('system');
    await verify(page, 'system', 'light');
    await verify(peer, 'system', 'dark');
    await page.emulateMedia({colorScheme: 'dark'});
    await verify(page, 'system', 'dark');
    await page.reload();
    await verify(page, 'system', 'dark');
    console.log('Theme selector: system, keyboard selection, reload, routes, tabs and 320px navigation passed');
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
    console.log('Chromium', browser.version());
    await page.context().grantPermissions(['clipboard-read', 'clipboard-write'], {origin: base});
    page.on('pageerror', error => faults.push(error.message));
    async function open(route, status = 200) {
      const response = await page.goto(base + route);
      assert.equal(response.status(), status, route);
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

    await reviewThemes(browser);
    await open(cashier);
    await capture('01-platform-desktop', '选择付款平台', 1440, 900, 'light', ['card', 'button', 'badge']);
    await capture('02-platform-mobile', '选择付款平台', 390, 844, 'light', ['card', 'button', 'badge']);
    await page.locator('button[data-provider=binance]').click();
    await capture('03-currency-mobile', '选择付款币种', 390, 844, 'light', ['card', 'button', 'badge']);
    await page.locator('button[data-currency=USDT]').click();
    await capture('04-transfer-mobile', '核对并转账', 390, 844, 'light', ['item', 'button', 'alert']);
    assert.equal(await page.locator('#copy-amount').getAttribute('data-copy'), '24.81');
    await capture('05-transfer-dark', '核对并转账', 1440, 900, 'dark', ['item', 'button', 'alert']);
    await page.getByRole('button', {name: '复制应付金额', exact: true}).click();
    await page.getByRole('button', {name: '已复制', exact: true}).waitFor();
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), '24.81');
    assert.match(await page.locator('#copy-response').textContent(), /已复制应付金额/);
    await open('/pay/DEMO-GATEWAY-1002');
    await capture('06-result-mobile', '订单已取消', 320, 720);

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
    await capture('10-orders-mobile', '订单列表', 390, 844, 'light', ['table', 'input', 'button']);
    await open('/admin/orders?q=NONEXISTENT');
    await capture('11-empty-search', '订单列表', 390, 844, 'light', ['table', 'input', 'button']);
    await open('/admin/orders/DEMO-GATEWAY-1001');
    await capture('12-order-detail', '订单详情', 390, 844, 'light', ['card', 'button', 'native-select']);
    const provider = page.locator('#reconcile-provider');
    assert.equal(await provider.selectOption('bybit').then(() => provider.inputValue()), 'bybit');
    await open('/admin/integration');
    await capture('13-integration', '商城接入', 1280, 900, 'light', ['card', 'label', 'input', 'button']);
    await open('/admin/settings');
    await capture('14-settings', '支付设置', 390, 844, 'light', ['card', 'label', 'input', 'button']);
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
    await refundForm.locator('[name=current_password]').fill('visual-review-only');
    await refundForm.locator('[name=reference]').fill('DEMO-REFUND-1004');
    await refundForm.locator('[name=reason]').fill('已核对演示退款记录');
    await Promise.all([
      page.waitForURL(url => url.pathname.endsWith('DEMO-GATEWAY-1004') && url.searchParams.has('msg')),
      refundForm.getByRole('button').click()
    ]);
    await open('/pay/DEMO-GATEWAY-1004');
    await capture('20-refund-recorded', '退款凭证已登记', 320, 720);
    assert.doesNotMatch(await page.locator('body').innerText(), /DEMO-REFUND-1004/);
    await open('/pay/DEMO-GATEWAY-1005');
    await capture('21-refund-recheck', '退款凭证需重新核对', 390, 844);
    await open('/pay/DEMO-GATEWAY-1006');
    await capture('22-settling', /正在核对到账/, 390, 844);
    // A narrow desktop page still has a fine pointer. Exercise the coarse-pointer
    // rules for the two controls used to transfer funds on a phone.
    const touchPage = await browser.newPage({
      viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true, locale: 'zh-CN'
    });
    await touchPage.goto(base + cashier);
    for (const name of ['复制应付金额', '复制收款 UID']) {
      const button = touchPage.getByRole('button', {name, exact: true});
      const bounds = await button.boundingBox();
      assert.ok(bounds && bounds.width >= 44 && bounds.height >= 44, name + ' touch target');
    }
    const themePicker = touchPage.getByRole('combobox', {name: '主题', exact: true});
    const themeBounds = await themePicker.boundingBox();
    assert.ok(themeBounds && themeBounds.height >= 44 && themeBounds.width >= 44, 'theme touch target');
    await themePicker.tap();
    await themePicker.selectOption('dark');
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
