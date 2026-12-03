# 2026-12-03 v2 · 极简中性黑白灰视觉重构与交互简化

依据用户在 [审美反馈](../../feedback.md) 中提出的 v2 复核意见，本次将全站由绿色系统替换为 **Minimal Monochrome Neutral（极简中性黑白灰）**，将主题下拉框改为单图标切换按钮，接入无障碍 `<dialog class="lp-confirm-dialog">` 确认弹窗，恢复收银台通道成功率统计，并把管理后台 `current_password` 二次验证收敛至修改管理员账号与密码。

基线（`before/`）取自合入 v2 改动前的 `4ba06ba` 清洁主分支工作树；复核（`after/`）使用同一套合成演示订单（`24.801 USD`，`Binance / USDT` 精确应付 `24.81 USDT` 等）与 `demo` 演示账号在本地服务完成，Chromium 版本 `158.0.8127.88`。[复跑步骤](../../visual-review.md)

## 核心变化与逐屏审查

| 界面与视口 | 审查结果与对比 | 截图 |
| --- | --- | --- |
| 01–02 选平台（1440×900 / 390×844） | 移除旧版绿色主色条与绿色高亮，采用 `#fafafa`/`#ffffff`/`#18181b` 单色高对比界面；右上角改为太阳/月亮单图标按钮 `[data-theme-toggle]`；可用平台展示 `本站成功率 XX%（N 笔）` 或 `暂无统计`，已禁用的 OKX/Bybit/Bitget 隐藏统计噪音仅显示 `暂不可用`。最低抽样对比度 `7.73`。 | [桌面前](before/01-platform-desktop.png) · [桌面后](after/01-platform-desktop.png) · [手机后](after/02-platform-mobile.png) |
| 04–05 转账页（390×844 浅色 / 1440×900 深色） | 浅色模式主复制按钮为纯黑 `#18181b` 配白字，深色模式为纯白 `#fafafa` 配深墨字 `#09090b`，金额校验提示保留语义琥珀边框。浅色最低抽样对比度 `18.10`，深色 `18.07`。 | [浅色后](after/04-transfer-mobile.png) · [深色前](before/05-transfer-dark.png) · [深色后](after/05-transfer-dark.png) |
| 07–08 登录与概览（390×844 / 768×1024 / 320×720） | 后台采用 `#09090b` 纯黑顶栏配 `#fafafa` 当前项底线；320px 窄屏顶栏、图标主题按钮、导航与退出账号无重叠、无溢出。 | [登录](after/07-login-mobile.png) · [概览](after/08-dashboard-tablet.png) · [320px](after/theme-06-dashboard-320.png) · [深色概览](after/theme-04-dashboard-dark.png) |
| 09–12 订单列表与详情（1440×900 / 390×844） | 订单列表与详情保持清晰单色表头与分区；详情页退款登记、人工补单、关单改为调用自定义 `<dialog class="lp-confirm-dialog">` 确认框（Escape 与「取消」均不提交，确认后正常执行）。 | [列表](after/09-orders-desktop.png) · [详情](after/12-order-detail.png) · [确认弹窗](after/30-confirm-dialog.png) |
| 13–14 商城接入与设置（1280×900 / 390×844） | 接入页移除密码输入框，支持一键提交查看完整 Token，Token 轮换区保留危险红边隔离与二次确认弹窗；设置页仅「管理员」面板保留 `current_password` 字段，平台标签统一为 `Binance`/`OKX`/`Bybit`/`Bitget`。 | [接入前](before/13-integration.png) · [接入后](after/13-integration.png) · [设置后](after/14-settings.png) |

## 首轮复核发现与修复闭环

1. **D1（主题切换恢复跟随系统与无障碍属性）**：初版点击 `[data-theme-toggle]` 始终写入 `localStorage`，切回与系统一致的外观后无法恢复 `matchMedia` 监听且带有冗余 `aria-pressed`。修复后当切换结果与系统 `prefers-color-scheme` 一致时清除 `litepay-theme` 并恢复跟随系统，同时移除 `aria-pressed`。
2. **D2a / D2b（通道成功率口径与禁用噪音）**：初版标签 `成功率 XX%（N 笔）` 缺少口径限定且在禁用平台上仍渲染 `暂无统计`。修复后服务端改用 `本站成功率 XX%（N 笔）`，模板仅在 `{{if and .Enabled .SuccessLabel}}` 时显示。

## 验证覆盖与结果

- **UI 构建与生成一致性**：`make ui` 与 `make check-ui` 通过。
- **文案检查**：`make check-copywriting` 通过（扫描 78 个文件，0 项错误，0 项待复核）。
- **Go 构建、静态检查与全量单测**：`go vet ./...`、`go build ./...`、`go test -count=1 ./...` 全部通过（覆盖 `admin_sensitive_test.go` 等权限与成功率用例）。
- **浏览器自动化与主题验证**：`TestVisualReview`（`internal/server`）通过，覆盖 29 张常规页面截图 + `30-confirm-dialog.png` + 6 张主题切换截图（首次访问跟随系统浅/深色、点击与 `Enter`/`Space` 翻转、切回系统主题清除覆盖、刷新持久化、跨标签页同步、320px 顶栏防遮挡、粗指针 44×44 触控区、一键查看完整 Token、自定义确认弹窗 Escape/取消/确认、剪贴板复制与全部 8 个设置面板），所有抽样文本对比度均 `>= 7.41`，各视口无水平溢出或脚本异常。
- **未验证范围**：真实交易所到账回调、物理移动设备触控与读屏语音、高并发生产性能不在本轮合成回放覆盖范围内。
