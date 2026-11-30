# 收银台与商户后台 · 浏览器复审

![手机转账及桌面概览，实际浏览器截图](preview.png)

## 2026-11-30 复审结论

用户选定「克制、专业的支付工具」，随后指定 Stripe 的设计参考。复审重点是原订单金额与实际转账金额的层级、手机操作顺序，以及商户队列和订单的连续阅读。参考中的墨蓝文字、靛紫操作色、浅底和数字排版落在真实交易界面上。[指定参考](https://getdesign.md/stripe/design-md)

| 改版前的证据和影响 | 修改及复审 |
| --- | --- |
| 桌面付款面的薄荷色摘要占据大面积高对比区域，原额与正在复制的应付额竞争。 | 左侧摘要收在浅色底上，右侧单一付款面集中呈现 **24.81 USDT** 和对应复制按钮。**24.801 USD** 带原订单标签。手机先呈现转账操作，后接摘要。[桌面](after/18-transfer-desktop.png) · [手机](after/04-transfer-mobile.png) |
| 窄屏的渠道、进度和数据分散在外层票据边框内，可用渠道和当前步骤主要靠绿色加重。 | 当前步骤带下划线、可用渠道保留品牌标志和名称，禁用行有明确状态；主操作集中使用靛紫。切换平台、币种和复制金额走通。[平台](after/02-platform-mobile.png) · [币种](after/03-currency-mobile.png) |
| 商户概览的整条粉色待办即便全为零也抢先吸引注意；导航、列头与数据处于相近明度。 | 桌面采用深色侧导航和一个浅色工作面，平板使用顶部导航；待办、订单及扫描状态沿同一网格排布。手机订单字段成对可读，危险操作单列可辨。[桌面](after/17-dashboard-desktop.png) · [平板](after/08-dashboard-tablet.png) · [订单](after/10-orders-mobile.png) |
| 买家取消、查无订单以及后台错误的后续动作需要独立于色彩判断。 | 标题、说明、订单摘要或返回操作按状态呈现；320px 买家结果及错误页没有横向溢出。[取消](after/06-result-mobile.png) · [后台错误](after/15-admin-error.png) · [买家错误](after/16-buyer-error.png) |

## 验证范围

取任务开始时本地代码副本，复用真实 HTTP 路由、模拟交易所与同两笔合成订单。复拍换入新版模板、主题与模板所用的显示标签映射。时间和倒计时随运行变化。Chrome 158.0.8127.36、zh-CN，18 个画面均启用减少动态效果；图 05 为深色。17、18 从概览与转账的桌面浅色状态补拍。[复跑指南](../../visual-review.md)

- 两次浏览器运行均完成平台选择、币种选择、转账指令、取消结果及登录后查询。手机和桌面均能操作；Chrome 剪贴板读回精确应付金额 `24.81`，复制结果区域宣布成功。登录表中实际按 Tab 可进入密码框并显示焦点。桌面付款时先经过左侧两个订单号复制，再到金额和 UID；手机顺序随内容位置对调。两种宽度的隐藏摘要副本均没有进入 Tab 序列。
- 页面根元素在各采样视口中均无横向溢出。手机触屏模拟允许双倍放大（实测视觉视口缩放值 2），恢复原倍率后，86 × 44 CSS px 的主复制按钮通过触控验证。18 组静态画面中的可见主标题、金额及导语抽样最低对比度为 6.30∶1；深色转账页采样最低为 14.67∶1。
- 浏览器观察到的外部 HTTP(S) 请求、页面脚本异常和 CSP 拒绝日志均为零。桌面平台页仍请求 4 个渠道图标，转账页 1 个，概览页 0 个；三页独立 JS、样式表请求均为零。在同一合成数据下，三个页面未压缩 HTML 分别从 37,626、36,557、32,565 字节变为 38,986、37,989、33,568 字节。这是资源开销抽样。
- 本组截图覆盖合成数据、指定状态和 Chrome。读屏语音、Safari、真机输入法、生产负载及资金实际到账仍属独立验收范围。

## 逐屏记录

| 界面 / CSS 视口 | 改版前 | 改版后 |
| --- | --- | --- |
| 01 选择平台 · 1440 × 900 | [前](before/01-platform-desktop.png) | [后](after/01-platform-desktop.png) |
| 02 选择平台 · 390 × 844 | [前](before/02-platform-mobile.png) | [后](after/02-platform-mobile.png) |
| 03 选择币种 · 390 × 844 | [前](before/03-currency-mobile.png) | [后](after/03-currency-mobile.png) |
| 04 付款指令 · 390 × 844 | [前](before/04-transfer-mobile.png) | [后](after/04-transfer-mobile.png) |
| 05 付款指令 · 1440 × 900，深色 | [前](before/05-transfer-dark.png) | [后](after/05-transfer-dark.png) |
| 06 取消结果 · 320 × 720 | [前](before/06-result-mobile.png) | [后](after/06-result-mobile.png) |
| 07 后台登录 · 390 × 844 | [前](before/07-login-mobile.png) | [后](after/07-login-mobile.png) |
| 08 收款概览 · 768 × 1024 | [前](before/08-dashboard-tablet.png) | [后](after/08-dashboard-tablet.png) |
| 09 订单列表 · 1440 × 900 | [前](before/09-orders-desktop.png) | [后](after/09-orders-desktop.png) |
| 10 订单列表 · 390 × 844 | [前](before/10-orders-mobile.png) | [后](after/10-orders-mobile.png) |
| 11 无匹配订单 · 390 × 844 | [前](before/11-empty-search.png) | [后](after/11-empty-search.png) |
| 12 订单详情 · 390 × 844 | [前](before/12-order-detail.png) | [后](after/12-order-detail.png) |
| 13 商户接入 · 1280 × 900 | [前](before/13-integration.png) | [后](after/13-integration.png) |
| 14 支付设置 · 390 × 844 | [前](before/14-settings.png) | [后](after/14-settings.png) |
| 15 后台订单不存在 · 390 × 844 | [前](before/15-admin-error.png) | [后](after/15-admin-error.png) |
| 16 买家订单不存在 · 320 × 720 | [前](before/16-buyer-error.png) | [后](after/16-buyer-error.png) |
| 17 收款概览 · 1440 × 900 | [前](before/17-dashboard-desktop.png) | [后](after/17-dashboard-desktop.png) |
| 18 付款指令 · 1440 × 900，浅色 | [前](before/18-transfer-desktop.png) | [后](after/18-transfer-desktop.png) |
