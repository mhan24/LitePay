# 小额付款验收：到账、商户通知与商城交付核对

## 2026-11-22 生产记录

- **Binance Pay 与 OKX 累计核销 12 笔真实付款**：Binance Pay 含 5 笔 USDT、4 笔 USDC，OKX 含 3 笔 USDT，金额范围 `0.52` 至 `3.51` USDT/USDC（涵盖整额与递增 `0.01` 的独占档位），从资金到账至自动核销耗时约 `0.4` 至 `6.0` 秒。
- **12 笔商户通知均首次确认**：`notify_logs` 显示全部记录为 `attempt=1` 且 `HTTP 200`。网关以 HTTP 2xx 且正文为 `success` 或 `ok` 判定通知送达；确认商品是否实际交付以及是否仅交付一次，须按商户订单号对照商城订单与发货记录。
- **Bybit 与 Bitget 已跑通只读核验与持续扫描**：两平台 `scan_cursors` 均正常推进且 `last_error` 为空，尚待真实资金首单闭环验收（步骤见第 6、7 节）。

> [!NOTE]
> **金额口径规范**：创建订单与选定付款方式分配的应付金额（`PayUnits`）均严格限制在 `[0.0001, 1000000)` 区间内（覆盖向上对齐、档位递增与重选路径）。若无可用合法档位，系统直接拒绝选单，不截断、不调低、不四舍五入，也不残留档位占用。

---

## 1. 自动化测试与生产核验证据

本地端到端测试采用模拟商户验证回调签名与幂等发货；已核对的独角数卡回调契约接收 `status=2`，成功返回 `success`、失败返回 `fail`（参见 [dujiao-next 适配器实现](https://github.com/dujiao-next/dujiao-next/blob/5c2f06ad56b82d6a6d68886704bca0b7d04ceb06/internal/modules/payment/infrastructure/gateway/bepusdt/bepusdt.go)）。

| 验证项目 | 结论 | 验证依据 |
| --- | --- | --- |
| Binance / OKX / Bybit / Bitget 只读账户核验与轮询 | **生产已验证** | 生产库 `scan_cursors` 四平台游标实时推进、`last_error` 为空；Bybit 与 Bitget 强制校验主账号 UID |
| Binance Pay（USDT / USDC）到账、核销与回调 | **9 笔已核销，首次回调确认** | 生产订单 `#2, #5, #6, #7, #21, #23, #27, #37, #41`（USDT 5 笔、USDC 4 笔，`0.52`～`3.50`），回调均 `attempt=1`、`HTTP 200` |
| OKX 站内转账（USDT）到账、核销与回调 | **3 笔已核销，首次回调确认** | 生产订单 `#24, #26, #36`（`3.50` USDT × 2、`3.51` USDT 档位递增 × 1），回调均 `attempt=1`、`HTTP 200` |
| Binance 出账拒绝认领与 OKX 未匹配流水留证 | **生产已验证** | 生产库 `transactions` 含 2 笔 `not_incoming_payment`（`rejected`）与 2 笔 `no_match`（留证未误领） |
| 独角数卡取消同步与双向健康心跳 | **生产已验证** | `integration_healths`（`dujiao_cancel_sync` `healthy=1, conflicts=0, failures=0`），已同步 15 笔取消记录 |
| 订单金额与应付金额区间 `[0.0001, 1000000)` 校验 | **单测覆盖** | `TestBEpusdtCreateRejectsInteroperabilityRange`、`TestSelectRejectsAmountsAboveMallLimit` 等用例 |
| 拒绝无残留占用与资金证据唯一核销 | **事务与唯一约束保障** | `TestAtomicClaimOwnershipAndCooldown` 及生产 12 笔真实订单唯一归属验证 |
| 回调签名与商城（dujiao-next）适配 | **单测与生产通知双验证** | `internal/server/endtoend_test.go` 覆盖签名与幂等发货；生产 12 次回调均首轮确认 |

---

以下分渠道验收时各自独立取证：网关记录证明到账、核销与商户通知送达，商品交付状态一律以商城侧订单与发货记录为准。

## 2. 待真实资金实测项（Bybit / Bitget 及换绑收款账户）

- **流水可见延迟与返回结构**：实测 Bybit V5 `/v5/asset/deposit/query-internal-record` 与 Bitget V3/V2 `deposit-records` 在站内转账后的可见延迟与真实字段格式。
- **中间态与合规状态流转**：
  - Bybit 内部转账是否先出现 `status=1`（Processing）或 `complianceStatus=1/2`，随后再转为 `status=2`（Success）。
  - Bitget 内部转账是否准确返回 `dest=internal_transfer`，并由待处理态推进为 `status=success`。
- **最低转账限额匹配**：核对 Bybit 与 Bitget 对 USDT / USDC 站内转账的单笔下限，确认与后台「最低应付金额」配置匹配。

---

## 3. 前置准备

以下路径以默认后台前缀 `/admin` 为例；如已修改前缀请替换为实际路径。

1. **支付设置（`/admin/settings`）**：确认目标平台的只读 API 凭据（OKX 与 Bitget 须同时填写 Passphrase）、主账号收款 UID、开放币种（USDT / USDC）、收银台排序、应付金额小数位（默认 `2` 位）、最低应付金额、金额步长及最大尾差档位。
2. **商城接入（`/admin/integration`）**：核对网关地址与 API Token；查看完整 Token 时输入当前登录密码并点击「查看完整 Token」。
3. **测试金额**：先核实平台当前最低站内转账限额，建议从 `1` USDT 或 `1` USDC 起测；订单金额与应付金额均须落入 `[0.0001, 1000000)` 区间。
4. **付款账户**：指定本次验收的**唯一付款账户**，必须与商户收款 UID 不同，且已完成实名认证可发起站内转账。

---

## 4. Binance Pay 验收步骤

| 步骤 | 操作动作 | 记录与判定标准 |
| :---: | --- | --- |
| 1 | 在商城下单并跳转至 LitePay 收银台 | 记下商户订单号与订单金额 |
| 2 | 在收银台选择 Binance 与 USDT / USDC | 进入「核对并转账」页，分别使用「复制应付金额」和「复制收款 UID」，核对剪贴板内容与页面一致 |
| 3 | 记录网关订单号与精确应付金额 | 打开 `/admin/orders/{trade_no}` 核对「网关订单号」和含全部小数位的「应付金额」（不得四舍五入） |
| 4 | 发起小额站内转账 | 在 Binance App 通过 Binance Pay 向收款 UID 转入精确应付金额，记录纯数字 `orderId` 或 `transactionId` |
| 5 | 等待并核对自动核销 | 观察订单由「已选付款方式」（`READY`，仅代表付款指令已生成）变为「已核销」（`PAID`），确认详情已记录核销时间 |
| 6 | 核对唯一归属、通知与交付 | 在「到账流水」确认仅有该笔流水标为「已归入此订单」；在「商户通知」确认记录为「商城已确认收到」；再到商城核对同一商户订单号已支付且仅交付一次 |

---

## 5. OKX 站内转账验收步骤

| 步骤 | 操作动作 | 记录与判定标准 |
| :---: | --- | --- |
| 1 | 商城下单并在收银台选择 OKX 与 USDT / USDC | 页面展示精确应付金额和 OKX 收款 UID |
| 2 | 记录网关订单号与精确应付金额 | 要求同第 4 节第 3 步 |
| 3 | 发起小额内部转账 | 在 OKX 向收款 UID 发起内部转账，记录付款方提现编号（`fromWdId`）、转账时间及精确金额 |
| 4 | 等待并核对自动核销 | 订单变为 `PAID`，「到账流水」中已认领流水的事件编号为充值 `depId`（仅认领 `state=2`） |
| 5 | 核对唯一归属、通知与交付 | 要求同第 4 节第 6 步 |

---

## 6. Bybit 站内转账最小验收步骤（待首笔真实资金验证）

| 步骤 | 操作动作 | 记录与判定标准 |
| :---: | --- | --- |
| 1 | 商城下单并在收银台选择 Bybit 与 USDT / USDC | 页面展示精确应付金额与 Bybit 主账号收款 UID |
| 2 | 记录网关订单号与精确应付金额 | 在 `/admin/orders/{trade_no}` 核对「网关订单号」与「应付金额」 |
| 3 | 发起小额内部转账 | 在 Bybit 选择 Internal Transfer 转入收款 UID，逐位照抄应付金额，记录 `txID`、时间与金额 |
| 4 | 核对流水扫描与核销 | 等待 `/v5/asset/deposit/query-internal-record` 扫描：若先出现 `status=1`（Processing），网关应先保留为待确认证据；转为 `status=2`（Success）后订单变更为 `PAID` |
| 5 | 核对唯一归属、通知与交付 | 按第 4 节第 6 步分别在网关与商城侧完成核对 |

---

## 7. Bitget 站内转账最小验收步骤（待首笔真实资金验证）

| 步骤 | 操作动作 | 记录与判定标准 |
| :---: | --- | --- |
| 1 | 商城下单并在收银台选择 Bitget 与 USDT / USDC | 页面展示精确应付金额与 Bitget 主账号收款 UID |
| 2 | 记录网关订单号与精确应付金额 | 在 `/admin/orders/{trade_no}` 核对「网关订单号」与「应付金额」 |
| 3 | 发起小额内部转账 | 在 Bitget 站内转账转入收款 UID，逐位照抄应付金额，记录 `orderId`/`tradeId`、时间与金额 |
| 4 | 核对流水扫描与核销 | 等待 UTA V3 `/api/v3/account/deposit-records` 或经典账户 V2 `/api/v2/spot/wallet/deposit-records` 扫描：确认只认领 `dest=internal_transfer` 且 `status=success` 的流水并核销为 `PAID` |
| 5 | 核对唯一归属、通知与交付 | 按第 4 节第 6 步分别在网关与商城侧完成核对 |

---

## 8. 异常与终止处理原则

- **超时未核销**：超过订单有效期及宽限期仍未自动核销时，**切勿重复付款**；保留完整转账截图与交易编号，将 `provider / 事件编号 / 金额 / 时间` 交由管理员在交易所与商城核查。
- **回调未确认**：先记录后台报错与 HTTP 状态码（如有），再对照商户订单号查验商城日志与真实发货状态——即便通知响应超时丢失，商城仍可能已发货。手动重发通知前，必须确认订单未取消、尚未发货且商城同意履约。
- **金额不符**：实际入账与应付金额哪怕相差最小精度单位，网关也严禁自动核销并会保留流水证据；该类订单只能转交人工在商城线下核处，禁止修改入账金额强行匹配。
- **单证单验**：同一笔资金凭证只用于单次小额验收，验收结论仅对对应账户、指定币种及当次测试时段有效。
