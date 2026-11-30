# LitePay · 交易所站内转账支付网关

LitePay 为使用 BEpusdt 收银台接口的商城收款。商城以 USD 创建订单，买家选择已开通的平台，通过 Binance Pay、OKX、Bybit 或 Bitget 向商户的收款 UID 转入 USDT 或 USDC。网关通过交易所的只读 API 核对到账流水，再通知商城。

## 商城接入

1. 在管理后台的「支付设置」配置收款 UID、开放币种和交易所 API 凭据。凭据仅授予查询权限。Bybit 和 Bitget 需要主账号凭据。
2. 在「商城接入」取得网关地址和 API Token。商城签名调用 `POST /api/v1/order/create-order`，将买家引导到响应里的 `payment_url`。收银台显示本次应付金额和收款 UID，转账时需保留全部小数位。
3. 网关核销后向商城发送 `status=2` 的付款通知。商城验签，按商户订单号 `order_id` 幂等处理，再返回 HTTP 2xx，响应正文为 `success` 或 `ok`。买家在商城订单中查看商品交付进度。

商城可以签名调用 `POST /api/v1/order/cancel-transaction` 关闭尚未支付的订单。关闭后若发现转账，请在后台核对到账流水、商城交付情况及退款记录。[取消后到账的处理](docs/operations.md#退款审计与冲突核对流程)

## 本地运行

本机需要 Docker Engine、Compose v2、Make、jq、OpenSSL 和已有的 LitePay 镜像。默认镜像为 `litepay:local`，可用 `LITEPAY_LOCAL_IMAGE` 指定其他已有标签。

```sh
make up
curl -fsS http://127.0.0.1:8080/healthz
```

服务监听 `127.0.0.1:8080`。`/healthz` 检查数据库连接。示例配置默认关闭后台，首次配置收款平台前，`/readyz` 返回 503。使用 `make down` 停止容器，数据保存在原卷中。[导入已有镜像](docs/operations.md#导入已有镜像) · [启用本地管理后台](docs/operations.md#启用本地管理后台)

## 开发与运维

| 任务 | 入口 |
| --- | --- |
| 运行网关、备份 SQLite、轮换密钥或恢复数据 | [LitePay 运维手册](docs/operations.md) |
| 为独角数卡同步已取消的订单 | [商城取消同步的部署与监控](docs/operations.md#商城取消同步的部署与监控) |
| 核对各平台的真实付款与商城通知 | [小额付款验收记录与步骤](docs/acceptance-real-payment.md) |
| 修改收银台或管理后台 | [界面规范](DESIGN.md) · [组件构建](ui/README.md) · [文案规范](COPYWRITING.md) · [浏览器验收](docs/design/visual-review.md) |

网关、取消同步服务和数据库维护工具共用一个 Go 模块。使用 [go.mod](go.mod) 指定的 Go 版本，在仓库根目录运行 `go test ./...` 和 `go vet ./...`。取消同步的 PostgreSQL 测试可通过 `LITEPAY_TEST_POSTGRES_DSN` 连接本机测试库，测试账户需具备创建和删除临时 schema 的权限。
