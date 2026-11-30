# shadcn/ui 全站重构 · 浏览器验收

![手机转账与桌面商户订单，截取自同一轮合成订单验收](preview.png)

2026-11-30，使用 Chrome 158.0.8127.36、简体中文、六笔演示订单、内存 SQLite 和真实 HTTP 路由。基线冻结在引入 shadcn/ui 前，复审使用同一套夹具和视口。倒计时、创建时间和演示凭据的脱敏片段由每次运行产生。

## 检查与修复

| 首次渲染中的问题 | 修复后复审 |
| --- | --- |
| 手机转账的复制控件变矮，重选按钮带有浏览器默认灰底 | 金额与 UID 按钮均通过 390px 粗指针设备的 44 × 44 CSS px 最小热区检查。重选按钮背景透明，文字与复制 UID 使用项目靛紫；实际点击主按钮后反馈成功，剪贴板读回精确值 `24.81`。[付款指令](after/04-transfer-mobile.png) |
| 登录首字段同时出现两圈焦点 | 保留单一清晰边界。按 Tab 后密码框取得焦点并显示焦点指示，账号与密码登录成功。[后台登录](after/07-login-mobile.png) |
| 手机订单页常规订单号被挤为两行，整块红色关闭按钮盖过付款状态 | 390px 首行可读完整靛紫色合成订单链接；关闭订单保留红字和边框。桌面金额仍按列对齐，搜索无结果有文字反馈。[手机](after/10-orders-mobile.png) · [桌面](after/09-orders-desktop.png) · [无结果](after/11-empty-search.png) |

## 组件、业务与资源

- 每类页面均在浏览器的业务主区域检查可见的 `data-slot` 元素。选择页核对 Card、Button、Badge；转账页核对 Item、Button、Alert；后台表单核对 Label、Input 和 Button；概览和订单列表核对 Table。结果页核对 Card、CardTitle，到账弹窗内核对查看结果的 Button。验收另检查同源编译样式表实际加载，以及编译后的 Button 排版和当前主题主色生效。[测试脚本](../../../../scripts/visual-review.cjs)
- 订单详情「按到账证据补单」里的收款平台使用 NativeSelect。浏览器检查可见的组件槽，实选 Bybit，并确认原生 select 与表单字段 provider 的值均为 `bybit`。[实际选中结果](native-select.png)
- 支付从选择 Binance 与 USDT 进入 `24.81 USDT` 的转账指令，摘要保留 `24.801 USD`。真实轮询触发到账弹窗；商城通知待确认、取消后到账、退款凭证已登记、历史凭证需复核和过期待核对分别进入各自页面。测试在后台提交演示退款凭证，并验证买家页不会透露其编号。
- 22 个画面覆盖 320、390、768、1280、1440 CSS px。转账同时检查浅深色。页面宽度与主内容对比度断言通过，抽测标题、导语和金额最低 6.30∶1，深色转账页最低 14.67∶1。浅深主题的主色、正文、内容表面、页底和导航色与基线相同。
- 初次进入收银台新增一个内容哈希命名的同源组件 CSS，浏览器测得解码后 38,386 字节。转账页和商户订单页复用了缓存，资源传输字节为 0。未观察到外部 HTTP(S) 请求、独立 JavaScript 文件请求、CSP 拒绝日志或页面脚本异常。
- 本轮使用桌面 Chrome 和模拟触屏。读屏语音、原生移动浏览器、生产负载及真实交易所到账另行验收。[复跑步骤](../../visual-review.md)

## 同状态截图

| 场景 | CSS 视口 | 重构前 | 重构后 |
| --- | --- | --- | --- |
| 01 桌面选择平台 | 1440 × 900 | [截图](before/01-platform-desktop.png) | [截图](after/01-platform-desktop.png) |
| 02 手机选择平台 | 390 × 844 | [截图](before/02-platform-mobile.png) | [截图](after/02-platform-mobile.png) |
| 03 选择币种 | 390 × 844 | [截图](before/03-currency-mobile.png) | [截图](after/03-currency-mobile.png) |
| 04 手机转账 | 390 × 844 | [截图](before/04-transfer-mobile.png) | [截图](after/04-transfer-mobile.png) |
| 05 深色桌面转账 | 1440 × 900 | [截图](before/05-transfer-dark.png) | [截图](after/05-transfer-dark.png) |
| 06 取消结果 | 320 × 720 | [截图](before/06-result-mobile.png) | [截图](after/06-result-mobile.png) |
| 07 管理员登录 | 390 × 844 | [截图](before/07-login-mobile.png) | [截图](after/07-login-mobile.png) |
| 08 收款概览 | 768 × 1024 | [截图](before/08-dashboard-tablet.png) | [截图](after/08-dashboard-tablet.png) |
| 09 桌面订单列表 | 1440 × 900 | [截图](before/09-orders-desktop.png) | [截图](after/09-orders-desktop.png) |
| 10 手机订单列表 | 390 × 844 | [截图](before/10-orders-mobile.png) | [截图](after/10-orders-mobile.png) |
| 11 无匹配订单 | 390 × 844 | [截图](before/11-empty-search.png) | [截图](after/11-empty-search.png) |
| 12 订单详情 | 390 × 844 | [截图](before/12-order-detail.png) | [截图](after/12-order-detail.png) |
| 13 商户接入 | 1280 × 900 | [截图](before/13-integration.png) | [截图](after/13-integration.png) |
| 14 支付设置 | 390 × 844 | [截图](before/14-settings.png) | [截图](after/14-settings.png) |
| 15 后台订单不存在 | 390 × 844 | [截图](before/15-admin-error.png) | [截图](after/15-admin-error.png) |
| 16 买家订单不存在 | 320 × 720 | [截图](before/16-buyer-error.png) | [截图](after/16-buyer-error.png) |
| 17 到账通知弹窗 | 320 × 720 | [截图](before/17-payment-dialog.png) | [截图](after/17-payment-dialog.png) |
| 18 已到账且商城通知待确认 | 390 × 844 | [截图](before/18-receipt-notification-pending.png) | [截图](after/18-receipt-notification-pending.png) |
| 19 取消后到账核对 | 390 × 844 | [截图](before/19-receipt-after-cancellation.png) | [截图](after/19-receipt-after-cancellation.png) |
| 20 退款凭证已登记 | 320 × 720 | [截图](before/20-refund-recorded.png) | [截图](after/20-refund-recorded.png) |
| 21 退款记录需重核 | 390 × 844 | [截图](before/21-refund-recheck.png) | [截图](after/21-refund-recheck.png) |
| 22 付款已截止且资金核对中 | 390 × 844 | [截图](before/22-settling.png) | [截图](after/22-settling.png) |
