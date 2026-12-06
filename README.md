# LitePay

轻量、自托管的交易所站内转账支付网关，无缝兼容 **BEpusdt** 协议。

支持 **Binance**、**OKX**、**Bybit**、**Bitget** 四个交易所的 **USDT / USDC** 站内 0 手续费转账收款。商城以 USD 下单，买家在收银台自由选择交易所与稳定币，网关自动分配唯一精确小数尾差、通过只读 API 实时核对入账并向商城发送异步回调。

---

## 核心特性

- **交易所站内 0 手续费收款**：支持 Binance / OKX / Bybit / Bitget 站内转账，无需链上 Gas，秒级到账核销。
- **精确尾差并发防碰撞**：自动为并发订单分配独立小数尾差槽位与过期冷却窗口，严格防止串单与重复核销。
- **无缝兼容 BEpusdt 协议**：直接对接独角数卡、发卡系统及各类支持 BEpusdt v1 接口的商城，支持回调退避重试与多版本密钥平滑轮换。
- **现代收银台与管理控制台**：内置基于 React 19 + Tailwind CSS v4 + shadcn/ui + Radix UI 构建的单页应用，通过 `//go:embed` 直接打包进 Go 单二进制，开箱即用，支持浅色 / 深色主题与移动端适配。
- **安全与审计优先**：
  - 仅需交易所**只读 API 权限**，凭据经主密钥加密存储于 SQLite（WAL 模式）。
  - 后台采用 HttpOnly HMAC 签名会话、CSRF 校验、登录频控、密码修改二次认证与隐藏管理入口路径。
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

### 1. 构建与运行（源码）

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

### 2. Docker 运行

```bash
# 构建多阶段只读容器镜像
docker build -t litepay:local .

# 启动本地编排
make up
```

运行 `make help` 查看全部开发与容器命令。

---

## 商城接入流程

1. 登录管理后台，在 **支付配置** 中填写收款 UID、只读 API Key / Secret（OKX 与 Bitget 需填写 Passphrase），点击「核验并保存」开启通道。
2. 在 **商城接入** 页面获取网关地址、接口端点与 **BEpusdt API Token**：
   - 创建订单：`POST /api/v1/order/create-order`
   - 取消订单：`POST /api/v1/order/cancel-transaction`
3. 商城收到 `status = 2` 的异步回调后，按 BEpusdt 规范完成签名与金额校验、按 `order_id` 幂等发货，并返回 HTTP `200` 纯文本 `ok`。
4. 若订单关闭后仍收到买家入账，网关会自动挂起进入人工复核队列，详见 [运维手册](docs/operations.md#退款审计与冲突核对流程)。

---

## 文档

- [生产部署与运维手册](docs/operations.md)
- [小额真实付款验收清单](docs/acceptance-real-payment.md)
