# LitePay · 交易所站内转账支付网关

LitePay 为兼容 BEpusdt 收银台接口的商城提供交易所站内转账收款能力。商城以 USD 创建订单后，买家可在收银台选择已开通的平台，通过 Binance Pay、OKX、Bybit 或 Bitget 向商户收款 UID 转入 USDT 或 USDC。网关通过各交易所的只读 API 核对到账流水，确认后向商城发送付款通知。

## 商城接入流程

1. 在后台「支付设置」填入收款 UID、币种和只读 API 凭据。Bybit 与 Bitget 使用主账号凭据。
2. 在「商城接入」获取网关地址与 API Token。商城签名调用 `POST /api/v1/order/create-order` 后，将买家跳转至返回的 `payment_url`。
3. 网关核销后发送 `status=2` 的付款通知。商城验签并按 `order_id` 幂等处理后，返回 HTTP 2xx（正文为 `success` 或 `ok`）。买家在商城订单页查看交付进度。

订单未支付前，商城可签名调用 `POST /api/v1/order/cancel-transaction` 关闭订单。若关单后仍收到买家转账，管理员需在后台核对到账流水、商城交付状态和退款记录，具体步骤见[取消后到账的处理](docs/operations.md#退款审计与冲突核对流程)。

## 本地运行

运行环境需要本机 Docker Engine、Compose v2、Make、jq、OpenSSL 及已有的 LitePay 镜像（默认标签为 `litepay:local`，可通过 `LITEPAY_LOCAL_IMAGE` 覆盖）：

```sh
make up
curl -fsS http://127.0.0.1:8080/healthz
```

服务默认监听 `127.0.0.1:8080`，`/healthz` 检查数据库连接是否正常。示例配置默认关闭管理后台，首次配置收款平台前 `/readyz` 会返回 `503`。执行 `make down` 可停止容器并保留原数据卷。更多配置见[导入已有镜像](docs/operations.md#导入已有镜像)与[启用本地管理后台](docs/operations.md#启用本地管理后台)。

## 开发与运维指南

| 任务 | 参考文档 |
| --- | --- |
| 日常运行、SQLite 备份、密钥轮换与故障恢复 | [LitePay 运维手册](docs/operations.md) |
| 为独角数卡部署和监控取消同步守护进程 | [商城取消同步的部署与监控](docs/operations.md#商城取消同步的部署与监控) |
| 核对各平台真实小额付款、回调与商城交付 | [小额付款验收记录与步骤](docs/acceptance-real-payment.md) |

运行 `make help` 查看本地启动、UI 生成和检查入口。取消同步的 PostgreSQL 测试使用 `LITEPAY_TEST_POSTGRES_DSN` 指定专用测试库，测试账号需能创建和删除临时 schema。
