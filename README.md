# LitePay — 交易所站内转账支付网关

LitePay 是自托管的站内转账支付网关。独角数卡等兼容 **BEpusdt v1** 的商城可以用它收取 **USDT 或 USDC**。网关通过 Binance、OKX、Bybit 或 Bitget 的只读 API 核对到账。

商城以 USD 下单。买家在收银台选择交易所和币种，按页面显示的金额向指定 UID 转账。LitePay 通过小数尾差区分同价订单，确认到账后向商城发送签名回调。

**请使用站内转账，按收银台显示的完整金额付款，保留所有小数位。** 如果页面显示 `10.03 USDT`，只转 `10 USDT` 可能无法匹配订单。

## 本地启动

网关和两个维护工具均为独立二进制，收银台和后台资源已嵌入网关。默认监听 `127.0.0.1:8080`，开发数据库位于 `./data/litepay-dev.db`。已有实例请先阅读下方迁移步骤。

### 从源码运行

在仓库根目录执行以下命令，需要 Go 1.26.11 或更高版本、Make 和 OpenSSL。

```bash
make local-init
# 编辑 config.yaml，设置 admin.password 后启动
make run
```

首次初始化会创建私有的 `master.key` 和 `config.yaml`。本地后台用户名默认为 `admin`，请设置至少 12 个字符的随机密码。**留空会禁用后台。** 后续可直接运行 `./bin/litepay -config config.yaml`，按 Ctrl+C 正常停机。请单独备份密钥。

### 使用 Linux 发布包

按主机选择 amd64 或 arm64。以下以工作区 amd64 包为例，在归档和校验文件所在目录执行。已解压的包可直接进入目录，从验证启动步骤开始。

```bash
name=litepay-worktree-linux-amd64
sha256sum -c "$name.tar.gz.sha256"
tar -xzf "$name.tar.gz"
cd "$name"
sh scripts/test_binary.sh bin
# 以下仅供全新本地测试，生产部署见下文
sh scripts/local_init.sh
# 编辑 config.yaml 后运行
./bin/litepay -config config.yaml
```

### 构建与测试

- `make build` 在 `bin/` 生成当前平台的 `litepay`、`litepay-db` 和 `litepay-cancel-sync`。构建时会校验前端资源。网关和工具使用纯 Go 构建，关闭未使用的 Gin MessagePack 支持。
- `make check` 运行静态检查和 Go 测试。`make smoke` 用临时数据库验证生产配置、健康检查、嵌入资源、优雅停机及备份恢复，依赖 curl 和 OpenSSL。
- `make release` 从当前工作区交叉编译两个 Linux 架构，输出到 `dist/`。正式发布可执行 `scripts/build-release amd64` 或 `scripts/build-release arm64`，仅打包当前 Git 提交并以提交号命名。相同目标不能并发发布。若进程被强制终止，请确认构建已停止并核对归档、校验文件及暂存目录中的备份，再清理提示的锁目录。

修改前端时使用 Node.js 22 或更高版本，执行 `npm --prefix ui ci` 和 `make ui`，再重新编译。运行 `npm --prefix ui test` 可检查 TypeScript 类型、重新构建并用本机 Chrome 测试模拟订单和接口。可用 `CHROME_PATH` 指定其他 Chromium 浏览器。提交前端时请一并提交 `internal/server/static/app/` 和 `ui/assets.sha256`，CI 会重新构建并比对文件。

### 确认启动状态

打开 [管理后台](http://localhost:8080/admin/login)。首次启动时可以按下表检查服务。

| 路径 | 预期结果 |
| --- | --- |
| `/admin/login` | 设置管理密码后显示登录页 |
| `/healthz` | 服务正常运行时返回 `200` |
| `/readyz` | 尚无可用收款通道时返回 `503`，网关就绪后返回 `200` |
| `/` | 未配置 `server.store_url` 时返回 `404` |

## 接入商城

### 1. 启用收款通道

登录后台，进入「支付配置」，填写收款 UID 和对应账户的只读 API Key、Secret。核验通过后启用通道。无需授予交易或提现权限。

| 交易所 | 凭据与账户要求 |
| --- | --- |
| Binance | 使用收款 UID 所属账户的 API 凭据 |
| OKX | 另填 Passphrase |
| Bybit | 使用主账号 |
| Bitget | 使用统一交易账户（UTA）主账号，开启 UTA 管理只读权限，另填 Passphrase |

更换收款 UID 前，请先核对旧账户仍在等待确认的流水。切换后，网关保留旧记录，只用当前账户的凭据补查该账户的待确认流水。

### 2. 配置 BEpusdt

在「商城接入」中获取网关地址和 **BEpusdt API Token**。商城使用这个 Token 签名和验签，交易所密钥只保存在网关端。

| 操作 | 请求 |
| --- | --- |
| 创建订单 | `POST /api/v1/order/create-order` |
| 取消订单 | `POST /api/v1/order/cancel-transaction` |

请让买家打开创建订单返回的 `payment_url`。下单时网关会保存当时的最低金额、精度、步长和最大尾差档位。买家选定交易所和币种后，收银台才会分配应付金额。下单响应中的 `network[].amount` 是商城原价，只有当前已选定的方式才返回 `actual_amount`。未选方式会省略该字段。请以收银台当前显示的金额为准。

商城原价须至少为 `0.0001` USD，按应付金额精度向上取整后须小于 `1000000`。例如精度为两位小数时，原价最高为 `999999.99` USD。超出范围的新订单会在下单时返回业务错误 `status_code = 400`。

使用独角数卡时，请同时调整支付渠道和站点设置。

| 设置项 | 填写值 | 原因 |
| --- | --- | --- |
| BEpusdt 订单模式 | 收银台（`cashier`） | 默认交易模式会调用网关未提供的 `create-transaction` 接口 |
| 渠道法币 | `USD` | 网关只接受美元订单 |
| 网站货币 | `USD` | 币种不一致会导致商城拒收回调 |

### 3. 验证回调并发货

收到 `status = 2` 的通知后，商城先按 BEpusdt 规范校验 `signature`，再用 `order_id` 查找订单，核对原始金额 `amount`。实际转账金额 `actual_amount` 可能包含尾差。

同一个 `order_id` 只发货一次。处理完成或确认已处理过该订单后，返回 HTTP `200` 和纯文本 `ok`。若未收到确认，网关会自动重试。

若网关停机时已发起投递，但未收到完整确认，订单详情会显示「投递中断」。商城可能已经收到请求。这次中断不占用重试次数，请按订单号核对发货记录，避免重复发货。

## 生产部署

### 安装 Linux 服务

以下命令以 root 身份在解压后的发布目录执行。宿主机需要 CA 证书和时区数据。示例服务使用上海时区，网关在本机回环地址接受反向代理请求。

```bash
# 首次安装
useradd --system --user-group --home-dir /var/lib/litepay --shell /usr/sbin/nologin litepay
install -d -m 0755 /opt/litepay
install -d -m 0750 -o root -g litepay /etc/litepay
install -d -m 0700 -o litepay -g litepay /var/lib/litepay
install -m 0755 bin/litepay bin/litepay-db /opt/litepay/
install -m 0644 scripts/litepay.service /etc/systemd/system/
install -m 0640 -o root -g litepay config.production.yaml /etc/litepay/config.yaml
```

**只有全新数据库才生成密钥。** 迁移时跳过下方生成命令，沿用原密钥。服务通过 `LITEPAY_MASTER_KEY_FILE` 读取 `/etc/litepay/master.key`。配置文件中的 `server.master_key_file` 优先级更高，使用默认服务时请留空。

```bash
(umask 077 && set -C && openssl rand -hex 32 > /etc/litepay/master.key) &&
  chown litepay:litepay /etc/litepay/master.key && chmod 0400 /etc/litepay/master.key
```

编辑 `/etc/litepay/config.yaml`，启动前检查以下各项。

- 将 `server.base_url` 设为公网 HTTPS 地址，在 `server.notify_hosts` 中逐个填写商城回调主机名。使用反向代理时，将可信代理的 IP 或网段写入 `server.trusted_proxies`。
- 启用后台时，`admin.password` 必须填写 bcrypt 哈希。可用 `htpasswd -nBC 12 admin` 生成，只复制 `admin:` 后的哈希，用 YAML 单引号包裹。修改配置密码并重启会将后台账号和密码重置为配置文件中的值。
- 管理入口和商城跳转地址默认读取 `admin.path` 和 `server.store_url`。在「支付配置 → 管理员与入口」保存入口配置后，数据库中的值优先，包括主动留空的商城地址。升级时保留旧数据库中已有的入口配置，如需更改可在同一页面更新。
- 通过 `server.master_key_file` 或 `LITEPAY_MASTER_KEY_FILE` 指定主密钥文件。使用 32 字节随机值的 64 位十六进制或 Base64 编码，文件权限设为 `0400` 或 `0600`，确保运行用户可读。
- 生产模板默认启用 `server.cancel_sync_required`。启用时需运行 `litepay-cancel-sync` 并持续上报心跳，心跳过期会使 `/readyz` 返回 `503`。

### 从旧实例迁移

1. 暂停接单，等在途请求结束，再停用原网关并关闭自动重启。保留原数据目录和配置。用原版 `litepay-db backup` 对实际数据库生成一致快照，同时复制同名 `.json` 清单。不要单独拷贝正在写入的 SQLite 主文件。
2. 将**原始主密钥**安装到 `/etc/litepay/master.key`，归属 `litepay:litepay`，权限 `0400`。若原先使用 `.env.litepay-local`，只提取 `LITEPAY_MASTER_KEY=` 后面的值，避免将密钥打印到终端或写入历史。保留原后台账号、代理和商城配置，核对监听地址及路径。
3. 按下节命令校验并恢复快照到新的空路径，将 `database.path` 指向恢复文件。生产默认路径为 `/var/lib/litepay/litepay.db`。启动前确认文件存在且服务用户可写，避免意外创建空库。商城侧同步程序继续使用原 `--state` 文件。
4. 只启动新实例。核对订单、回调状态、同步心跳和就绪探针后恢复流量。切勿让新旧实例同时接单或投递回调。

### 启动与检查

```bash
systemctl daemon-reload
systemctl enable --now litepay
systemctl status litepay
curl --noproxy '*' -fsS http://127.0.0.1:8080/healthz
curl --noproxy '*' -fsS http://127.0.0.1:8080/readyz
```

用 `journalctl -u litepay` 查看日志。新库还需在后台配置收款通道。商城端按 [同步服务示例](scripts/litepay-cancel-sync.service.example) 安装 `bin/litepay-cancel-sync` 到 `/opt/litepay-cancel-sync/`，修改实际数据库和网关地址后启用服务。

## 备份与异常处理

### SQLite 备份与恢复

本版数据库版本为 18。升级前请用原版本的 `litepay-db` 备份。首次启动时，尚未完成的旧订单会沿用升级时生效的金额规则，已经分配的金额保持不变。如需回退到旧程序，请使用升级前的备份，并先核对备份之后的交易记录。

下例假设已准备好仅服务用户可读写的 `/backups` 目录。备份可在线执行，备份和恢复的输出路径都必须是新文件。

```bash
sudo -u litepay /opt/litepay/litepay-db backup --database /var/lib/litepay/litepay.db --output /backups/snapshot.db
sudo -u litepay /opt/litepay/litepay-db check --database /backups/snapshot.db
sudo -u litepay /opt/litepay/litepay-db restore --database /backups/snapshot.db --output /var/lib/litepay/restored.db
```

请将备份文件 `snapshot.db` 和校验清单 `snapshot.db.json` 一起保存，主密钥另行保管。切换数据库时，先停服，再将 `database.path` 指向恢复出的文件，使用备份时的主密钥启动。

轮换主密钥前先备份并停服。将旧密钥保存在服务用户可读的 /etc/litepay/old.key，将新密钥安装到正常启动路径。以下命令假定配置中主密钥路径留空，成功后再启动服务。

```bash
sudo -u litepay env LITEPAY_MASTER_KEY_FILE=/etc/litepay/master.key \
  /opt/litepay/litepay -config /etc/litepay/config.yaml -rotate-master-key-from /etc/litepay/old.key
```

退出码 `0` 表示轮换及清理完成。退出码 `3` 表示新密钥已生效，但数据库清理尚未完成。请先处理日志中的占用或磁盘问题，再用新密钥正常启动，网关会自动重试清理。此时不要再次传入旧密钥，也不要回退到旧密钥。其他失败请先检查日志，确认原因后再处理。

### 到账后未发货

在「订单详情」中对照交易所流水和回调记录。缺少流水时可以补查历史记录，已确认入账但商城未收到通知时可以重发回调。

「收款概览」和「商城接入」中的待确认回调数包含等待自动投递和正在投递的任务。需要人工核对、已达重试上限或涉及取消退款的回调不计入此数，仍需单独检查。

如果平台对同一笔未核销流水先报失败，随后又报成功，网关会保留冲突记录并转入人工核对，不会自动核销或发货。若原订单已经退款，请核实是否另有到账。原退款凭证仍然保留，请勿对同一笔款重复退款。

Bybit 部分流水只提供整秒时间。如果这一秒跨过付款窗口的起点或终点，补查会保留记录并转入人工核对。平台提供的时间不足以证明转账在窗口内，网关不会自动核销或据此补单。

若订单取消后才到账，请在「已取消入账复核」中核实原始流水。需要退款时，由运营人员在交易所手动原路退款，并在订单详情中登记退款凭证号。

如果同一笔额外流水的记录相互矛盾，请先向平台核实。只有确认没有额外到账，或已在外部完成退款，才能在订单详情的「核对冲突流水」中记录结论、凭证号和依据。无法确认时请保留待核对状态。此操作保留原始流水，不会转账、核销、恢复发货或替代已确认款项的退款登记。「已确认无额外到账」只排除这笔流水，不能作为退款凭证。「已核实外部退款」会作为这笔流水的退款依据。其余款项全部核对完毕后，仍需在商城侧执行人工复核。恢复备份后，需刷新页面，逐笔核对原凭证后重新登记，切勿重复转账。

旧库中可能存在付款指令重叠的情况。如果首次看到的入账同时匹配多笔订单且没有既有归属，后台会列出候选订单，网关不会自动认领。请从「待人工复核」进入订单详情，一并核实所有候选订单。涉及取消时，同一平台、同一事件在同一恢复代际只登记一次核对结论，所有候选订单共用该记录。

### 商城取消同步

启用 `server.cancel_sync_required` 时，按 [systemd 示例](scripts/litepay-cancel-sync.service.example) 在商城一侧运行 `litepay-cancel-sync`，带上 `--report-health`。它只读商城数据库，另用 `--state` 指定的 SQLite 文件保存同步进度、网关回执和人工复核记录。systemd 看门狗只监测进程是否仍在工作，网关根据同步报告判断能否恢复接单。

同步程序会分批回查最近读过的时间区间，识别同一秒内较晚提交的取消记录和补填的付款凭证。回查进度也保存在 `--state` 文件中，重启后请沿用原文件。更早的历史回填或缺少时间戳的更新仍依靠按付款编号轮扫，数据量较大时可能延迟发现。

使用 PostgreSQL 时，在服务的 `[Service]` 段启用示例中的 `EnvironmentFile`，并用 `--database-url-env LITEPAY_MERCHANT_DB` 替换 `--database` 及其路径。将实际连接地址写入 `/etc/litepay-cancel-sync.env`，例如 `LITEPAY_MERCHANT_DB=postgresql://readonly@db.example.com/shop`。请使用只读账号，并将该文件设为 root 所有、权限 `0600`。修改单元后执行 `systemctl daemon-reload` 并重启同步服务。

`--gateway` 填写 HTTPS 域名，例如 `https://pay.example.com`。更改域名大小写或显式写出默认端口 `:443` 会沿用同一份记录。若旧文件中已有多组指向同一网关的记录，同步会停止。请先停掉同步进程、备份状态文件并逐笔核对，保留已完成的复核记录。

恢复备份后，若商城已记录关单后付款，但网关缺少这笔流水，同步会停在 `awaiting_funds`。在订单详情中为该已取消订单提交「历史到账补查」。恢复期间只会补查这笔订单对应的付款记录，接单、常规扫描和发货回调仍暂停。请核实实际到账与退款情况，登记退款凭证后再完成人工复核。

商城撤回或更改了原始付款凭证时，网关的退款记录无法单独解除冲突。请先核实商城与网关的原始记录是否一致，待同步重新识别凭证后，再用相同的数据源、状态文件和网关参数，加上 `--review-conflict 网关交易号 --reason "实际核对依据"` 完成人工复核。

商城更正交易号或订单号后，同步程序会保留旧编号的核对记录，并用新编号重新请求关单。对旧编号下尚未处理的已付款冲突，程序只查询退款状态。若商城未记载付款，新编号已关单且无到账，逐笔核实旧编号的退款后即可人工复核。请先对照新旧编号、商城付款凭证和网关流水，再用当前交易号复核。

恢复备份后，即使订单编号没有变化，只要同步日志中留有到账证据，也要在当前恢复代际重新核实退款。关单成功不能证明没有迟到入账。若网关缺少流水，请先补查到账记录，切勿重复退款。
