# LitePay 产品文案审计 · 2026-11-30

收银台原先把不掌握的交易所费用写成“免手续费”，还将已付款订单和部分人工复核任务拼成“历史付款成功率”。这两项会影响买家选择。已删除对外主张，保留平台排序、注册邀请、允许币种、转账及到账查询。旧统计的分母混合了订单数与任务数，也没有统计全部尝试。[原统计查询](../../../../internal/store/store.go)

## 开源项目的取舍

以下项目按本次审计时官方仓库默认分支的 HEAD 读取 README、规则或实现及使用示例。链接固定到核对的提交，便于以后复查差异。项目使用现有 Go 模板和原生 JavaScript，检查在开发机和 CI 运行，本次没有安装上游工具或新增应用依赖。

| 上游 | 使用方式及所读实现 | LitePay 的取舍 |
| --- | --- | --- |
| Humanizer | 安装代理技能后以 `/humanizer` 审阅全文；规则包括铺垫、强行对照、重复标题和没有依据的评价。 [规则源码](https://github.com/blader/humanizer/blob/a32f24407364c74c812b43c15926d638bee1e072/SKILL.md) | 先删重复，再核对信息。支付提示无需模仿个人经历、增加叙述节奏。 |
| Humanizer-zh | 通过 skills CLI 或手工加载中文版技能，可指定保留原文体或只审阅。规则在改写前后校对施事者、条件和确定程度。 [中文规则](https://github.com/op7418/Humanizer-zh/blob/f4518a8eab97b8bfebc66a89d34320a89bef6930/SKILL.md) | “已登记”“已到账”“待核对”逐一对照证据。反模式只提示复核，外部商品名保留。 |
| Impeccable | CLI 安装后可调用 clarify，按标题、表单、错误、空状态和可访问名称检查界面，再到窄屏复查。 [clarify](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/.agents/skills/impeccable/reference/clarify.md) | 用实际截图核对转账尾数、错误恢复路径和对话框。复用既有浏览器夹具。 |
| Vale | 指定的仓库重定向至 vale-cli/vale。以 `.vale.ini` 选择检查范围和 YAML 样式，用 `vale 文件` 执行；重复规则有作用域和例外。 [使用说明](https://github.com/vale-cli/vale/blob/e2c4d9714de804c2bc2a559c13792c8091b056b0/README.md) · [重复规则实现](https://github.com/vale-cli/vale/blob/e2c4d9714de804c2bc2a559c13792c8091b056b0/internal/check/repetition.go) | 借用分级诊断、受限例外。项目的模板分支和 Go 提示仍须单独提取，当前规模采用一个本地检查入口。 |
| textlint | 配置规则、插件及过滤器后，CLI 对解析出的文本运行规则。HTML 示例另配解析插件和句长规则。 [HTML 用例](https://github.com/textlint/textlint/tree/554d387bb4e014aa90aca073bed9f0f89253c58c/examples/html-plugin) · [过滤规则实现](https://github.com/textlint/textlint/blob/554d387bb4e014aa90aca073bed9f0f89253c58c/packages/%40textlint/kernel/src/descriptor/TextlintFilterRuleDescriptor.ts) | 借用“先提取，再判定”的结构，在源码位置报告。无需为少量模板维护 Node 规则依赖。 |
| 中文文案排版指北 | 直接对照简体中文版的混排、全半角标点、数字和专有名词示例。 [简体指北](https://github.com/sparanoid/chinese-copywriting-guidelines/blob/2c2d89c8c7cf8c2b96509e58626e73f6bc223347/README.zh-Hans.md) | 正文统一写“收款 UID”“24.81 USDT”。原始标识符、URL、协议样例以及剪贴板数字保持业务格式。 |

## 审计范围与修改

| 来源 | 核查与处理 |
| --- | --- |
| 买家路由、HTML、共享组件与 JS | 核查平台、币种、已选方式重选、复制、轮询、弹窗、截止与退款各分支。缩短导语和重复币种说明，修正平台按钮列出订单不允许的币种，区分原单金额、应付金额和实际到账。移除无条件的费率与成功率宣传。 |
| 管理后台 | 核查登录、导航、概览、订单列表、详情、接入、设置和失败页。去掉登录和列表的填充说明，区分查询无结果、记录缺失、平台已启用和实际扫描就绪。凭证登记、历史密钥兼容、关闭及重发通知保留各自前提。 |
| 后端消息和配置 | 对照服务端错误映射、查询结果、设置校验、API 契约和测试。创建订单接口在收款扫描未就绪时提示到概览检查平台状态。已知的后台状态转为可读名称；未知历史值保留供排查。后台查无订单给出中文恢复路径。交易所错误码和签名字段沿用协议。 |
| 文档、商品、搜索及语言资源 | 核对 README 介绍和操作文档。商品名及收银台备注来自商户。本项目没有独立商品详情、公共营销页、SEO 描述或翻译资源文件。检查现有 HTML title、zh-CN 和 noindex；保留私有交易页的索引设置。 |
| 开发流程 | 新增根目录文案规范、术语、反模式、案例、偏好、验收清单以及带用例的检查器。AGENTS.md 要求先核对状态再改文案；现有 push 和 pull_request 工作流执行检查。 |

## 逐屏复核

使用本地 Chrome 158，Go 服务处理真实路由，内存 SQLite 中的合成订单驱动页面分支。基线来自修改前保存的本地产品源码；扩展场景后以同样夹具分别重跑基线与当前源码。每行均链接两张原始 PNG。工作区同时有其他界面设计改动，因此两轮的颜色和间距也有差异。以下结论针对可读文字、状态和操作。

| 步骤与宽度（CSS px） | 发现和复核结果 | 截图 |
| --- | --- | --- |
| 01 平台选择，1440 | 导语改为同一交易所内的 UID 转账要求；订单金额和可用币种仍可见。 | [前](before/01-platform-desktop.png) · [后](after/01-platform-desktop.png) |
| 02 平台选择，390 | 可用与暂不可用仍有文字区分，删除费用承诺后首屏可读到摘要。 | [前](before/02-platform-mobile.png) · [后](after/02-platform-mobile.png) |
| 03 币种选择，390 | 删除每个币种下相同的“0 手续费”，保留平台、币种和重选入口。 | [前](before/03-currency-mobile.png) · [后](after/03-currency-mobile.png) |
| 04 转账，390 | 同时辨认应付 24.81 USDT 和收款 UID；尾数、全部小数位及防止重复付款提示保留。 | [前](before/04-transfer-mobile.png) · [后](after/04-transfer-mobile.png) |
| 05 转账，1440 深色 | 应付金额和 24.801 USD 原单分列。点击复制金额后，剪贴板读回 24.81。 | [前](before/05-transfer-dark.png) · [后](after/05-transfer-dark.png) |
| 06 取消，320 | 标题说明取消；正文直接指出已转账时联系商户。长商户订单号可换行。 | [前](before/06-result-mobile.png) · [后](after/06-result-mobile.png) |
| 07 登录，390 | 删除功能目录式副标题。字段有可见标签，从账号按 Tab 到达密码框，演示账号登录成功。 | [前](before/07-login-mobile.png) · [后](after/07-login-mobile.png) |
| 08 概览，768 | 删去标题下的导航式说明，待核对数字与对应队列仍可区分。 | [前](before/08-dashboard-tablet.png) · [后](after/08-dashboard-tablet.png) |
| 09 订单，1440 | 查询区直接接在标题下，状态列区分已选付款方式与核销。 | [前](before/09-orders-desktop.png) · [后](after/09-orders-desktop.png) |
| 10 订单，390 | 移动布局显示订单号、付款方式和状态。危险操作有明确对象。 | [前](before/10-orders-mobile.png) · [后](after/10-orders-mobile.png) |
| 11 搜索无结果，390 | 保留搜索值，提示核对完整订单号，未把无结果写成系统错误。 | [前](before/11-empty-search.png) · [后](after/11-empty-search.png) |
| 12 订单详情，390 | 商户订单号补上字段名，与网关订单号分开，长标识换行。 | [前](before/12-order-detail.png) · [后](after/12-order-detail.png) |
| 13 接入，1280 | 删除费用承诺。回调条件列出 HTTP 2xx 和响应正文；核对了未填写网关地址时的提示。 | [前](before/13-integration.png) · [后](after/13-integration.png) |
| 14 支付设置，390 | 已配置的平台显示启用状态；字段标签提示只读查询权限和留空保留原值。 | [前](before/14-settings.png) · [后](after/14-settings.png) |
| 15 后台订单不存在，390 | 原“操作未能完成 / record not found”改为具体缺失对象，返回订单列表操作可见。 | [前](before/15-admin-error.png) · [后](after/15-admin-error.png) |
| 16 买家无效链接，320 | 保留未找到订单的标题，说明返回商城核对订单，再打开付款链接。 | [前](before/16-buyer-error.png) · [后](after/16-buyer-error.png) |
| 17 到账弹窗，320 | 初次复查发现通知状态藏在弹窗背后。已在弹窗自身说明商城未确认收到通知及勿重复付款；复核标题焦点和查看订单状态入口。 | [前](before/17-payment-dialog.png) · [后](after/17-payment-dialog.png) |
| 18 到账待通知，390 | 标题只确认款项到账，正文说明商城尚未确认收到付款通知，未承诺发货。 | [前](before/18-receipt-notification-pending.png) · [后](after/18-receipt-notification-pending.png) |
| 19 取消后到账，390 | 显示已记录的到账金额，引导核对交付并处理退款，未宣称退款完成。 | [前](before/19-receipt-after-cancellation.png) · [后](after/19-receipt-after-cancellation.png) |
| 20 退款凭证已登记，320 | 通过后台表单登记演示凭证后查看买家页，要求核对原付款账户；买家页面未显示凭证编号。 | [前](before/20-refund-recorded.png) · [后](after/20-refund-recorded.png) |
| 21 历史凭证待核对，390 | 标题与已登记状态有别，说明联系商户核对凭证。 | [前](before/21-refund-recheck.png) · [后](after/21-refund-recheck.png) |
| 22 付款截止，390 | 保留停止转账、资金核对和商城订单指引，金额标注为原应付金额。 | [前](before/22-settling.png) · [后](after/22-settling.png) |

## 验证与边界

- 文案检查对源码给出位置、规则和严重度。两处 `✓` 是已选平台、币种的可视反馈，图形对读屏隐藏，按钮通过 `aria-pressed` 提供状态。保留这两处，不为整份文件关闭装饰检查。
- 另用 320 × 720 视口验证错误登录后仍可重新输入，以及 128 字符商户订单号可完整换行。[错误登录](edge/invalid-login.png) · [长订单号](edge/long-order.png)
- 浏览器回放核对 HTTP 响应、脚本异常、实际剪贴板、登录焦点、窄屏横向溢出以及选定文字的实色对比度。22 个画面包括一个实际轮询打开的对话框。合成订单没有触发真实转账、交易所费用或真实商城交付。截图不能验证真实设备、全部语言环境或读屏语音。[复跑方法](../../visual-review.md)
- 若要重新展示平台成功率，需由业务方确定成功事件、付款尝试分母、去重、统计周期及小样本处理。若要展示手续费，需明确平台、账户和转账方式的适用规则与维护来源。商户维护的商品名与付款备注按实际配置复核。上述内容均未替商户编造。

## 本地检查记录

| 检查 | 结果 |
| --- | --- |
| `make check-copywriting` | 4 个回归用例通过。扫描 77 个文件，0 项错误，两处选中符号警告已按上文复核。 |
| `go test ./...`、`go test -race ./...`、`go vet ./...`、`go build ./...` | 使用 Go 1.27.4 全部通过。取消同步的 PostgreSQL 合同测试连接本机临时测试库。 |
| Chrome 视觉回放 | 两轮各 22 张图，修改后补验两个 320 px 边界状态。回放通过，实际复制值、焦点、退款凭证登记和通知未确认状态均已核对。 |
| 静态检查 | `govulncheck` 未报告漏洞。使用 go.mod 的 Go 1.26.11 运行 CI 固定版本的 gosec，仓库分发范围内 63 个 Go 文件无报告项。对整个本地工作区运行时，Git 已忽略的 `cmd/apiverify` 有两条 G304 文件路径告警，不在本轮改动和 CI 检出范围内。 |
| 其他 CI 检查 | 订单过期容量基准、Compose 仅复用镜像配置校验、运行脚本语法检查通过。 |
