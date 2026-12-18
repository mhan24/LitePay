# LitePay

轻量、自托管的交易所站内转账支付网关，无缝兼容 **BEpusdt** 协议。

支持 **Binance**、**OKX**、**Bybit**、**Bitget** 四个交易所的 **USDT / USDC** 站内 0 手续费转账收款。商城以 USD 下单，买家在收银台自由选择交易所与稳定币，网关自动分配唯一精确小数尾差、通过只读 API 实时核对入账并向商城发送异步回调。

---

## 核心特性

- **交易所站内 0 手续费收款**：支持 Binance / OKX / Bybit / Bitget 站内转账，无需链上 Gas，秒级到账核销。
- **精确尾差并发防碰撞**：自动为并发订单分配独立小数尾差槽位与过期冷却窗口，严格防止串单与重复核销。
- **无缝兼容 BEpusdt 协议**：直接对接独角数卡、发卡系统及各类支持 BEpusdt v1 接口的商城，支持回调退避重试与多版本密钥平滑轮换。
- **现代收银台与管理控制台**：内置基于 React 19 + Tailwind CSS v4 + shadcn/ui + Radix UI（Stripe 视觉体系）构建的单页应用，通过 `//go:embed` 直接打包进 Go 单二进制，开箱即用，支持浅色 / 深色主题与移动端适配。
- **安全与审计优先**：
  - 仅需交易所**只读 API 权限**，凭据经主密钥加密存储于 SQLite（WAL 模式）。
  - 后台采用 HttpOnly HMAC 签名会话、CSRF 校验、登录频控、密码修改二次认证与自定义隐藏管理入口路径。
  - 完整记录付款指令、入账流水、回调投递日志、历史补查与已取消订单退款复核审计链路。

---

## 技术栈

| 层级 | 实现 |
| --- | --- |
| 后端服务 | Go · Gin · 纯 Go SQLite（无 cgo） |
| 交易所对账 | 统一 Provider 注册表（Binance / OKX / Bybit / Bitget 只读轮询与历史补扫） |
| 前端界面 | React 19 · TypeScript · Tailwind CSS v4 · shadcn/ui · Radix UI · esbuild |
| 部署形态 | 单二进制内嵌静态资源 · 只读根文件系统 Docker 容器 |

---

## 快速开始

### 1. 源码构建与运行

需要 Go 1.26+ 与 Node.js 22+：

```bash
# 安装前端依赖并构建内嵌 SPA 资源包
npm --prefix ui ci
make ui

# 运行静态检查与单元测试
make check

# 编译单二进制并启动
go build -o litepay .
./litepay -config config.yaml
```

### 2. Docker 构建与部署

```bash
# 构建多阶段只读容器镜像
docker build -t litepay:local .

# 启动本地编排
make up
```

运行 `make help` 查看全部开发与容器命令。配置与编排模板见 [config.example.yaml](config.example.yaml) 与 [compose.yaml](compose.yaml)。

---

## 商城接入

1. **配置收款通道**：登录管理后台，在 **支付配置** 中填写收款 UID、只读 API Key / Secret（OKX 与 Bitget 需填写 Passphrase），点击「核验并保存」开启通道。
2. **获取接口参数**：在 **商城接入** 页面查看网关地址、接口端点与 **BEpusdt API Token**：
   - 创建交易：`POST /api/v1/order/create-order`
   - 取消交易：`POST /api/v1/order/cancel-transaction`
3. **独角数卡必填设置**（不按此填写会下单失败或回调被拒收）：
   - BEpusdt 支付渠道的订单模式选 **收银台（cashier）**，不要用默认的交易模式；
   - 渠道法币填 **USD**（默认 CNY）；
   - 站点货币设为 **USD**。
4. **处理异步回调**：商城收到 `status = 2` 通知后，按 BEpusdt 规范校验签名与订单金额，按 `order_id` 幂等发货，并返回 HTTP `200` 纯文本 `ok`。

---

## 生产配置与运维

### 安全与加密

- **管理员密码哈希**：生产配置 `admin.password` 建议使用 bcrypt 哈希（可用 `htpasswd -nBC 12 admin` 生成），并以单引号包裹写入配置文件。在后台修改过的密码会覆盖配置文件中的值；一旦更改配置文件中的 `admin.password` 并重启，后台保存的账号与密码即被丢弃，以配置文件为准（密码泄露时用此方式重置）。修改收款 UID / API 凭据、后台入口和查看完整 API Token 均需再次输入当前密码。
- **凭据加密主密钥**：通过 `server.master_key_file` 或环境变量 `LITEPAY_MASTER_KEY_FILE` 挂载只读 32 字节随机密钥文件（例如 `openssl rand -hex 32 > master.key`），并与数据库备份分开保管。轮换主密钥时在隔离容器内运行：
  ```bash
  /app/litepay -config /app/config.yaml -rotate-master-key-from /run/secrets/old.key
  ```
- **生产白名单与反代**：生产环境需配置 HTTPS `server.base_url`、回调域名白名单 `server.notify_hosts`，经反向代理部署时配置 `server.trusted_proxies`。
- **健康检查**：提供 `GET /healthz`（存活）与 `GET /readyz`（就绪）。

### 数据库备份与恢复

镜像内置 `/app/litepay-db` 用于 SQLite（WAL）一致性在线热备、校验与恢复，挂载整个数据目录即可安全执行：

```bash
# 在线一致性热备
litepay-db backup --database /app/data/litepay.db --output /backups/litepay.db

# 校验备份完整性
litepay-db check --database /backups/litepay.db

# 恢复到新路径（需匹配原主密钥）
litepay-db restore --database /backups/litepay.db --output /app/data/litepay.db
```

### 异常核对与退款审计

- **重发回调 / 人工补单**：可在后台 **订单详情** 中执行重发商户通知、历史窗口补查或按已验证流水补单，所有操作自动写入审计日志。
- **关单后到账退款**：若订单取消后仍收到买家站内转账，系统会自动暂停自动核销并进入 **已取消入账复核** 队列；核实原始交易所流水并原路手工退款后，在订单详情登记外部退款凭证号即可结案。
