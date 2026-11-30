# 浏览器视觉验收

从仓库根目录执行。修改 `ui/templates/`、组件或构建样式后先运行 `make ui`，浏览器验收使用生成后的工作树。使用本机 Go、Node.js、Chrome 或 Chromium，以及开发工具目录内的 `playwright-core`。截图运行真实的 LitePay HTTP 路由，在内存 SQLite 中生成演示订单，用模拟交易所扫描器进入可付款状态。浏览器通过本地随机端口访问它，测试退出即关闭。示例环境为 Node.js 22、playwright-core 1.65.1、Chrome 158。Chrome 可执行文件路径可通过 `CHROME_BIN` 指定。

首次准备浏览器驱动库可以复用已有模块，或单独安装到用户缓存目录。该工具不进入应用镜像或浏览器前端。

```sh
visual_tools="${XDG_CACHE_HOME:-$HOME/.cache}/litepay-visual"
npm install --prefix "$visual_tools" --ignore-scripts --no-audit --no-fund playwright-core@1.65.1
export NODE_PATH="$visual_tools/node_modules"
```

1. **保存基线。** 在编辑模板前运行下列命令。输出目录使用本次任务的新目录，保留旧报告。

   ```sh
   visual_review="$(mktemp -d)"
   VISUAL_OUT="$visual_review/before" go test -tags visual -run '^TestVisualReview$' -count=1 -v ./internal/server
   ```

2. **确认问题。** 打开原始 PNG；记录编号、页面状态、屏宽、首屏主任务、实际影响和预期修改。关注原始订单金额与精确应付金额能否一眼区分，禁用原因、危险操作和未确认状态是否有文字支持。观察文字换行、留白、表格分组和焦点。截图发现问题时保留原图。
3. **修复并复拍。** 从同一个 shell、同一个仓库和浏览器运行，保持字体、语言、主题、缩放、夹具和页面状态相同。倒计时、创建和截止时间随运行时钟变化。

   ```sh
   VISUAL_OUT="$visual_review/after" go test -tags visual -run '^TestVisualReview$' -count=1 -v ./internal/server
   ```

4. **逐图判断。** 左右对照同名 PNG。每项问题记录「已修复 / 待修复 / 待产品确认」和证据。对待修复项继续步骤 2–4。记录输出中的浏览器版本、视口、文字对比度抽样、端到端交互和额外业务测试结果。将选定的脱敏证据和报告存入独立的 `docs/design/reviews/<日期或任务>/`。本次首次演练留存了完整前后图集。[示例](reviews/2026-11-30/README.md)

默认采样覆盖平台、币种、转账、截止与取消、到账弹窗和通知状态、退款凭证登记与复核，以及后台登录、概览、订单列表与详情、搜索无结果、接入、设置和错误页。对话框测试通过真实状态轮询触发。脚本核对 HTTP 响应、主标题、CSS 视口宽度、当前主题、关键文字与实色底的对比度、真实复制结果、Tab 焦点及页面脚本错误。浏览器模拟 320、390、768、1280、1440 CSS px 宽度；证据是原始视口截图。颜色断言针对不透明 sRGB 的可见主标题、摘要金额、应付金额、导语和后台副标题；复杂背景、交互状态、表格小字仍需逐项审查。长期复跑沿用同一浏览器与系统中文字体，使用相同版本的浏览器驱动。

主题验收通过页面上的「主题」选择器操作浅色、深色与跟随系统，检查刷新、跨页和跨标签页同步，再切换系统偏好。收银台和后台使用同一套验收夹具，主题截图位于输出目录的 `theme/`。[主题复查记录](reviews/theme/README.md)

支付设置依次打开四个收款平台、收银台、订单规则、商户回调和管理员八个面板。对照保存、清空、核验和密钥轮换的前提与后果，检查窄屏上的字段说明能否和对应输入框一起阅读。[全站文案重写与前后截图](reviews/copy-rewrite/README.md)

按改动增加状态。修改退款、支付成功、长表单、异常告警或订单详情时，在测试数据库中准备对应数据，通过正常路由到达目标状态，按任务截图，检查键盘返回路径、读屏通知和关联的 Go 业务测试。操作受影响时，还应检查禁用、加载、错误与恢复状态。移动端输入法、读屏语音、真实交易所及商户回调需要各自的验收环境。截图测试只使用演示订单、账号和 UID。[浏览器脚本](../../scripts/visual-review.cjs) · [Go 夹具](../../internal/server/visual_review_test.go)
