# LitePay 运维手册

## 本地启动

在仓库根目录运行以下命令。需要本机 Docker Engine、Compose v2、Make、jq 和 OpenSSL。用 `docker context ls` 确认当前引擎存有镜像。这台 Mac 使用 `export DOCKER_CONTEXT=colima-litepay`。

```sh
make up
curl --fail http://127.0.0.1:8080/healthz
```

`make up` 复用本机的 `litepay:local` 镜像，也可用 `LITEPAY_LOCAL_IMAGE` 指定已有标签。服务绑定 `127.0.0.1:8080`。网关能连接 SQLite 时，`/healthz` 返回 `{"ok":true}`。首次启动尚未配置收款平台，`/readyz` 返回 503。示例配置的 `server.store_url` 为空，访问根路径返回 404。

用 `docker compose logs -f litepay` 查看运行日志，`make down` 停止服务。下次启动会复用 `litepay-local_data` 数据卷。单独保管开发主密钥文件 `.env.litepay-local`。初始化脚本只为新卷或已确认的空卷生成密钥。有数据时须恢复原密钥。使用 `server.master_key_file` 时，先恢复容器可读的原密钥挂载，再创建空的 `.env.litepay-local`。使用 `LITEPAY_MASTER_KEY_FILE` 时，还要恢复 env 文件中记录的容器内路径。

### 导入已有镜像

将与本机架构相符的发布归档及其 `.sha256` 文件放在 `dist/`。把 `archive` 设为实际文件名后，在同一终端执行以下命令。校验通过后读取归档内的镜像标签并启动。

```sh
(cd dist && shasum -a 256 -c "${archive:?请先设置归档文件名}.sha256") &&
  docker image load -i "dist/$archive" &&
  LITEPAY_LOCAL_IMAGE=$(tar -xOzf "dist/$archive" manifest.json | jq -er '.[0].RepoTags[0] | strings | select(length > 0)') &&
  export LITEPAY_LOCAL_IMAGE &&
  make up
```

### 启用本地管理后台

示例配置的 `admin.password` 为空，后台默认关闭。将配置复制到私有目录，用 `htpasswd` 交互生成 bcrypt 哈希。

```sh
mkdir -p -m 700 data/local-config
chmod 700 data/local-config
cp -n config.example.yaml data/local-config/config.yaml
htpasswd -nBC 12 admin
```

将输出中 `admin:` 后的哈希用单引号括起，写入副本的 `admin.password`。保持宿主目录权限为 `0700`，单独挂载的配置文件需允许容器内的 UID 10001 读取。

```sh
chmod 644 data/local-config/config.yaml
export LITEPAY_LOCAL_CONFIG=./data/local-config/config.yaml
make up
```

用用户名 `admin` 和生成哈希时输入的密码登录。在默认路径 `/admin/settings` 配置平台的只读 API 凭据、收款 UID 和开放币种。打开 `/admin/integration` 的「商城接入」，输入当前密码并点「查看完整 Token」，取得商城下单所需的签名密钥。以后换终端启动时，继续使用同一 `LITEPAY_LOCAL_CONFIG` 和镜像标签。

## 支付数据备份与恢复

LitePay 的 SQLite 数据库包含订单、资金归属证据、平台只读 API 凭据、补查任务、历史补扫记录、商户回调队列及重试审计日志。备份文件包含敏感密钥，`litepay-db` 以 `0600` 权限创建备份数据库和清单。

> [!IMPORTANT]
> **安全与备份规范**：
> - 备份目录应由服务管理员严格控制，并定期同步至独立异机加密存储；仅在同一物理磁盘保留副本无法防御整机故障。
> - 备份命令的输出仅包含校验结果、版本、摘要和行数等信息。

---

## 一致性备份和检查

### 环境与执行命令

`litepay-db` 是独立的 Go 命令。以下示例假定已将本机发布包里的对应架构工具安装到 `PATH`；镜像内的路径为 `/app/litepay-db`。在服务正常运行期间，系统使用 SQLite 原生 Backup API 获取一致性快照（完整包含 WAL 日志中已提交的数据），严禁直接在文件系统层面复制 `.db` 文件。

```sh
# 执行一致性热备份
litepay-db backup --database /path/to/litepay.db --output /secure/backup/litepay-20261122T120000Z.db

# 检查备份完整性
litepay-db check --database /secure/backup/litepay-20261122T120000Z.db

# 离线演练恢复与比对
litepay-db drill --database /path/to/litepay.db
```

### 检查机制与演练策略

- 读取运行中的数据库时，请提供网关实际使用的数据库路径。在容器中执行备份时，挂载整个数据目录，让工具能读到同目录中已提交的 WAL。在线检查和备份会拒绝有多个硬链接的数据库或日志文件。
- **备份清单**记录完整性校验结果、表行数、数据库版本和 SHA256。工具在目标文件系统完成校验，通过硬链接先发布 `.json` 清单，再发布数据库，保留已有同名文件。恢复时需要两个文件。若备份中断后仅有清单，请用新的输出文件名重试。
- **备份校验**会核对 SQLite 完整性、外键、金额档位、确认任务和历史版本表结构，并逐笔核对已支付订单的收款账户、币种、金额、付款时间及人工补单记录。已登记的退款必须有操作人、说明、凭证和对应恢复代际的审计记录。对带清单的备份执行 `check` 时，工具会复制数据库到系统临时目录并核对 SHA256，请预留至少一份数据库大小的临时空间。
- **离线演练**逐行比对备份和恢复库的业务数据，包括平台凭据、扫描游标与回调配额。恢复库生成新的恢复代际标识，整个演练只操作临时文件。
- 清单大小上限为 1 MiB。恢复时如果 `gateway_recoveries` 表带有自定义触发器，工具会中止，以保护恢复标识和业务记录。
- **运维调度建议**：生产环境建议至少每小时执行一次自动热备，每天向异机加密存储同步，并在版本更新前执行即时备份与恢复演练。管理员应持续监控备份任务的退出码与最新成功时间戳，每月执行一次隔离环境冷启动验证。

---

## 单实例与恢复

### 排他锁保护

LitePay 对规范化后的数据库路径持有专属 `.lock` 进程级排他锁；若存在其他运行中的进程，第二个 LitePay 实例将直接拒绝启动。服务退出时先完整关闭 `*sql.DB` 再释放文件锁。恢复工具亦使用同一把文件锁。

> [!CAUTION]
> 严禁通过手工删除 `.lock` 文件绕过互斥检查！更换服务版本或部署新容器时，必须先完全停止旧容器，确认无残留进程占用后再启动新实例。

### 恢复操作步骤

数据恢复必须始终写入**全新的数据库路径**，严禁直接覆盖正在使用的数据库，亦不要将旧的 `.wal` / `.shm` 文件复制到恢复目录。网关启动和维护命令遇到同名 `.json` 备份清单会拒绝打开该路径。请保留清单，运行 `litepay-db restore` 后使用恢复库。

```sh
# 恢复至新路径
litepay-db restore --database /secure/backup/litepay-20261122T120000Z.db --output /secure/recovered/litepay.db

# 检查恢复库的数据完整性
litepay-db check --database /secure/recovered/litepay.db
```

1. **停机与保护**：停止商户接单并停止网关进程，保留当前数据库的一致性快照及配置文件。人工记录停机期间产生的订单与平台到账（快照时间点后产生的数据无法通过旧快照找回）。
2. **重置权限**：将备份恢复至全新目录，修正文件所有权（归属服务运行 UID/GID），设置数据库文件权限为 `0600`、目录权限为 `0700`。
3. **网络隔离验证**：使用当前版本二进制与恢复后的数据库，在网络隔离环境中启动验证（如 Docker 使用 `--network none`），仅访问容器内部的 `/healthz` 探针及后台页面。**严禁将生产数据副本直接连接至真实交易所或商户端**，避免产生重复通知。
4. **状态核对**：登录后台核对已支付订单、资金证据归属、补查任务、扫描游标、回调尝试次数与重新入队记录。各项任务状态与游标必须与恢复快照一致。商户端必须基于原始 `order_id` 实施幂等发货；独立的取消同步日志必须按全新的恢复代际重新核对。
5. **代际确认与放行**：人工核对备份时点之后交易所的真实到账及商户交付状态，补齐遗漏流水证据（严禁仅凭转账截图标记付款）。将主服务切换至恢复库并启动唯一实例，保持 `server.cancel_sync_required: true`，待取消同步服务完成代际核对后方全面恢复业务。在代际核对完成前，新接单、付款选择、自动扫描与商户通知保持暂停。

---

## 发布和回滚

### 升级与迁移机制

- **加法升级规则**：系统数据库支持的加法升级范围以 `internal/store/store.go` 中的 `Open` 为准，备份工具同步校验相应结构。迁移过程完整保留历史付款尝试、密钥版本、人工补单审计记录与历史补扫任务。
- **选择状态恢复**：迁移保留当前选定的付款方式；存在确认任务的历史选择按关联证据恢复；已覆盖且无任何确认任务的孤立历史选择不强行猜测收款账户与窗口。
- **版本约束**：旧版二进制可能拒绝新数据库结构。升级发布前必须执行一致性备份，严禁擅自修改版本号强制降级。

### 在本机构建生产镜像

只有项目负责人明确要求“推送和部署”才开始发布。日常审计、修复和清理在本地进行。发布时将选定的提交推送到 GitHub，确认该提交的 CI 检查通过，再在本机构建镜像。服务器只接收并部署构建好的归档。

在本机仓库根目录执行。以下示例使用这台 Mac 的 Colima 和 ORACLE 的 Linux ARM64 架构。检查输出中的 socket 路径属于本机 LitePay 实例，构建器的 `Driver` 应为 `docker`，唯一节点的 `Endpoint` 应为同名本机 context。

```sh
export DOCKER_CONTEXT=colima-litepay
docker context inspect "$DOCKER_CONTEXT" --format '{{.Endpoints.docker.Host}}'
docker buildx inspect "$DOCKER_CONTEXT"
```

若 `dist/` 中已有该提交校验通过的发布归档，可直接进入服务器部署步骤。首次发布该提交时，在同一终端用 Bash 执行下列命令。源码取自已推送提交的 Git 归档，容器测试使用刚构建的镜像。

```bash
(
  set -euo pipefail
  test "$(docker context inspect "$DOCKER_CONTEXT" --format '{{.Endpoints.docker.Host}}')" = "unix://$HOME/.colima/litepay/docker.sock"
  commit=$(git rev-parse HEAD)
  test -z "$(git status --porcelain)"
  test "$(git ls-remote --exit-code origin refs/heads/main | cut -f1)" = "$commit"
  rev=$(git rev-parse --short=12 "$commit")
  arch=arm64
  tag="litepay:release-$rev"
  archive="litepay-$rev-linux-$arch.image.tar.gz"
  mkdir -p dist
  test ! -e "dist/$archive"
  test ! -e "dist/$archive.sha256"
  staging=$(mktemp -d dist/.litepay-release.XXXXXX)
  trap 'rm -rf "$staging"' EXIT
  git archive --format=tar "$commit" |
    docker buildx build --builder "$DOCKER_CONTEXT" --platform "linux/$arch" \
      --label "org.opencontainers.image.revision=$commit" --load -t "$tag" -
  sh scripts/test_container.sh "$tag"
  docker image save "$tag" | gzip -1 > "$staging/$archive"
  (cd "$staging" && shasum -a 256 "$archive" > "$archive.sha256")
  mv "$staging/$archive" "$staging/$archive.sha256" dist/
  docker image tag "$tag" litepay:local
)
```

测试和归档成功后，`litepay:local` 指向本机使用的架构。若 RN 与 ORACLE 架构不同，发布时在本机按 RN 的架构另做一份归档，将 `arch` 改为对应值、`tag` 改为 `litepay:release-$rev-$arch`，跳过最后的 `litepay:local` 打标。RN 导入这份归档。

### 发布 Go 运维工具

网关镜像包含 `/app/litepay-db` 和 `/app/litepay-cancel-sync`。RN 直接运行镜像内的守护程序。对已有宿主机备份定时器，可从同一提交在本机导出独立工具，`arch` 按定时器主机填写，`aarch64` 对应 `arm64`，`x86_64` 对应 `amd64`。

```bash
(
  set -euo pipefail
  commit=$(git rev-parse HEAD)
  arch=arm64
  out="dist/litepay-tools-${commit:0:12}-linux-$arch"
  test ! -e "$out"
  git archive --format=tar "$commit" |
    docker buildx build --builder "$DOCKER_CONTEXT" --platform "linux/$arch" \
      --target tools --output "type=local,dest=$out" -
  (cd "$out" && shasum -a 256 litepay-db litepay-cancel-sync > SHA256SUMS)
)
```

使用独立工具的主机先校验 `SHA256SUMS`。备份定时器调用 `litepay-db backup`，沿用原数据库、备份目录、命名规则和权限，运行一次并用 `litepay-db drill` 验证新备份。

### 在服务器上部署已构建的镜像

1. 把归档和 `.sha256` 校验文件传到服务器的同一发布目录。进入该目录，将 `archive` 设置为上传的归档文件名，`tag` 设置为本次发布的完整镜像标签。以下命令先校验再导入。核对输出中的源码提交和目标架构。

```sh
sha256sum -c "$archive.sha256" &&
  docker image load -i "$archive" &&
  docker image inspect "$tag" --format '{{index .Config.Labels "org.opencontainers.image.revision"}} {{.Os}}/{{.Architecture}}'
```

2. 记录正在运行的镜像标签、Compose 项目名和配置文件。先备份生产数据库并演练恢复，再用新镜像启动隔离副本，验证迁移后的数据库也能用上一版本镜像启动。演练容器使用 `--network none`。保留旧镜像、Compose 配置及切换前的一致性快照供回滚。
3. 在现有生产 Compose 文件中将 `image` 设为新发布标签，使用 `pull_policy: never`，省略 `build`。沿用原来的项目名、网络、端口、配置、主密钥和数据卷。ORACLE 的网关容器名是 `litepay`，用以下命令切换。

```sh
project=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project"}}' litepay) &&
  docker compose -p "$project" -f /opt/litepay/docker-compose.yml -f /opt/litepay/volume.yml \
    up -d --no-deps --no-build --pull never --wait litepay
```

4. 核对运行容器的镜像 ID 与导入的标签一致，检查 `/healthz`、`/readyz` 和各平台探针，确认 RN 的关单同步心跳已恢复、备份定时器已启用。若需回滚，恢复原 Compose 配置，使用同一项目和当前数据卷启动已验证的旧镜像。这样可以保留切换后收到的付款。

### 容器安全与生产配置

- **容器权限与路径**：官方镜像内置 `config.production.yaml`（默认 `production: true` 且 `cancel_sync_required: true`，故意留空站点域名与回调白名单）。未挂载有效生产配置的镜像将拒绝启动。
- **挂载规范**：将填写完毕的生产配置以只读方式挂载至 `/app/config.yaml`（允许容器 UID 10001 读取），持久化数据目录挂载至 `/app/data`，实际数据库路径使用 `/app/data/litepay.db`。`config.example.yaml` 仅限本地开发测试使用。
- **安全约束**：生产模式强制要求 `server.base_url` 采用 HTTPS 协议，且 `server.notify_hosts` 必须列出商户主机的精确域名（如 `["shop.example.com"]`）。系统在创建订单及发送回调时均严格执行此策略，只允许 HTTPS 443 端口，不支持通配符，不跟随 30x 重定向，SSRF 与公网防护策略持续生效。
- **版本回滚**：应用回滚仅可使用兼容当前数据库结构的已验证二进制。若遭遇数据库损坏，必须走上述标准恢复流程，严禁在服务运行中直接用旧快照覆盖主库。

---

## 平台扫描与新付款指令

### 平台流水识别与金额精度

核对到账时先找平台事件 ID。同一平台按事件 ID 去重，后台的「查询参考号」供对照交易所账单。网关只核销已确认的站内入账，须与单笔订单保存的付款指令匹配，包括平台、收款 UID、币种、完整金额及转账时间。Bybit 和 Bitget 要求主账号的只读凭据。

| 平台 | 事件 ID 与查询参考号 | 可核销的入账记录 |
| --- | --- | --- |
| Binance Pay | `transactionId` 和 `orderId`，缺少参考号时用事件 ID | `PAY` 或 `C2C` 的正向收款，`receiverInfo.binanceId` 与收款 UID 相符。总额与单条资产明细须一致，多条资产明细留待核对。 |
| OKX | `depId` 和 `fromWdId` | `state=2` 且有站内转账参考号 `fromWdId`，以 `ts` 核对发生时间。 |
| Bybit | `id` 和 `txID`，缺少参考号时用事件 ID | `type=1`、`status=2`，以 `createdTime` 核对发生时间。`complianceStatus` 为空、`0` 或 `3` 时才可核销。 |
| Bitget | 事件 ID 用 `orderId`，为空时用 `id`。参考号依次取 `tradeId`、`txId`、事件 ID | `dest`（或 `recordType`）为 `internal_transfer` 或 `internal` 且 `status=success`。若返回 `type`，须为 `deposit`。链上充值跳过。 |

USDT 和 USDC 均按整数微单位核对，最小单位为 `0.000001`。`1.00000100` 与 `1.000001` 相等。`1.00000101` 无法精确表示，扫描器保留原始金额及原因，供后台核对。核销时不四舍五入。商城下单和档位分配均要求金额大于等于 `0.0001` 且小于 `1000000`。如果平台响应缺少必要列表或无法确定分页边界，本轮扫描报错并保留原游标。

### 平台就绪判定条件

平台配置完成并不代表立即可接收新付款。在进程每次启动、或该平台的账户/凭据/接口端点发生变更后，系统必须重新核验收款账户身份并完成首次成功扫描；数据库中持久化的旧游标不能替代当前进程的首次成功。

- **暂停接单情形**：若最新扫描报错、最后成功扫描时间过旧、或历史覆盖落后过多，该平台的新付款指令将自动暂停。具体判定时限详见 `internal/worker/readiness.go` 中的 `ScanFreshness` 与 `ScanCoverageFreshness`。
- **全局与部分降级**：
  - 创建订单仅要求至少有一个满足商户币种约束的平台处于就绪状态；收银台选择付款方式时再核验具体平台。
  - 取消同步检查通过、数据库正常且至少一个平台就绪时，`/readyz` 返回 200。公开响应只含 `ready`。登录管理员或携带有效只读探针令牌可以看到各平台详情。此时若其他已配置平台尚未就绪，详情包含 `degraded: true`。
  - 各平台细分探针 `/readyz/providers/binance`、`/readyz/providers/okx`、`/readyz/providers/bybit`、`/readyz/providers/bitget` 分别反馈各平台只读扫描状态，故障平台返回 503。
- **已生成的付款信息**。平台暂停接受新选择后，网关仍保留原付款指令。能否核销取决于后续扫描能否取得可核对的流水、付款时间及结算期限。平台就绪检查与商户通知分别处理。启用了取消同步保护时，另需检查同步状态。

---

## 超时确认和通知恢复

### 回调队列与并发控制

- **工作池控制**：商户回调采用有上限的并发工作池处理，并发数由 `server.callback_workers` 控制（默认 8，最大 32）。每个订单保留独立的数据库租约、尝试序号及签名密钥版本；资金归属在数据库内串行提交，HTTP 回调请求在工作池内并行执行。进程退出取消上下文时会自动归还租约，不消耗回调重试次数。
- **商户端契约**。商城按商户订单号 `order_id` 幂等处理通知，返回 HTTP 2xx，正文为 `success` 或 `ok`。此响应确认商城接收了通知。核对发货情况时须查看商城的交付记录。
- **运维指标**：「收款概览」列出待确认通知数、待补查任务数和待结算复核数。有任务时，「任务与同步状态」显示正在发送的通知数、最早一笔的等待时间及待查询流水的时间范围。

### 补查任务与重试策略

- **持久化到账补查**：未确认到账设立持久补查任务；唯一匹配候选订单的记录保留至订单 `expires_at + 48 小时`，未关联订单的证据保留至原到账时间后 48 小时。超期后转入 `manual_review` 状态，停止自动认领。
- **空闲周期对账**：无待付款订单的空闲期，后台每分钟对账一次，订单取消后到账的流水仍会被完整记录为证据（但已取消订单不会被自动认领，亦不发送成功回调）。
- **回调重试耗尽处理**：若回调重试次数耗尽，在订单详情的「商户通知」核对记录。确认商城仍可履约且尚未交付后，填写「重发原因」并点击「申请重发商户通知」。系统记录历史尝试、操作人及重发原因。若订单存在未核对的取消后到账记录，系统会隐藏手动重试通知入口，防止误触发发货。

---

## 付款重选、迟到首次可见和历史补扫

### 付款重选机制

每个新的收款平台、币种与收款 UID 组合均生成独立的 `PaymentAttempt` 记录；若买家切回旧组合，系统复用原金额与付款窗口。

- **多指令并行保护**：新旧付款方式的收款责任均保留至原付款窗口结束。到账流水先匹配历史指令，再原子核销订单。
- **多笔到账处理**：第一笔唯一匹配流水核销订单并将对应方式用于回调；后续到达的重复付款标记为 `additional_payment`（若重放时存在冲突或重复参考号转为 `Ambiguous`，仍保留原 `AttemptID` 关联），供人工核对退款，网关不会为这笔额外到账再次发送支付成功通知。原金额档位不会因重选而被提前释放。

### 48 小时迟到结算期

接口返回空列表不能视作平台数据已绝对稳定。系统在订单有效期结束后，保留独立的 48 小时迟到首次可见结算期（此期限为防御性设计，不代表交易所 SLA）。

- **结算期复扫**。已生成付款信息的订单（`READY`）会分批复扫各次付款窗口。各指令结算期已结束、游标和最终复扫均覆盖要求、且没有仍在期限内的待确认任务时，网关才将该单自然过期。未选择付款方式的订单（`PENDING`）在有效期和宽限时间结束后即可过期。结算期结束后才首次取得的匹配流水需人工核对，即使订单仍是 `READY`。
- **历史补扫任务**。已有付款指令时，管理员可在订单详情的「补查平台流水」填写原因并提交申请。网关按订单保存的每份指令补查对应平台、收款 UID 和付款时段。已关闭的订单保留原状态。
- **补单核销流程**。订单已生成付款信息或已自然过期，且商城确认尚未发货并同意接收时，管理员可选择平台已最终确认、尚未认领且唯一匹配原指令的流水，填写原因后补单。已取消的订单、参考号重复或有歧义的流水、已用于取消后到账核对的流水，以及超出商城验签区间的金额均不可补单。

---

## 金额容量和重选限制

### 金额档位分配

- **档位计算**：金额分配优先使用配置的基础步长；粗档位用尽后，系统在相同金额上限内细分至 6 位小数空档。付款人必须按照收银台显示的全部小数位完整转账。
- **容量理论上限**：以默认 10 USDT 订单为例，可选区间为 10.00 至 10.99，理论包含 990,001 个微单位金额。这是共享的有限空间，不可视作真实并发吞吐承诺。

### 频率与防刷限制

- **重选限制**：订单重选次数持久化在订单记录中，重启不会重置（参数见 `internal/store/allocation.go` 中的 `MaxPaymentAttempts`、`MaxSelectionChanges` 与 `SelectionInterval`）。
- **接口限流**：收银台付款方式切换接口对单个 IP、单个订单（自动去除 `trade_no` 首尾空白）实施分钟级限流保护，超限返回 HTTP 429 与 `Retry-After`。反向代理配置必须与 `server.trusted_proxies` 严格对应。
- **分批过期扫描**：过期检查基于 `next_expiry_check_at` 索引分批执行，未到结算截止期的订单不逐笔扫描。参数见 `internal/store/expiry.go`。

---

## 密钥版本与独立调度

### 数据库凭据与主密钥轮换

数据库使用 AES-256-GCM 保护平台 API 凭据、商城 API Token 和历史签名密钥。生产环境必须提供主密钥。读取顺序为 `server.master_key_file`、`LITEPAY_MASTER_KEY_FILE`、`LITEPAY_MASTER_KEY`。密钥取随机 32 字节，使用 64 个十六进制字符或 Base64 编码。生产密钥文件权限使用 `0400` 或 `0600`，容器内的服务用户（默认 UID 10001）须能读取。

1. 停止网关，保存并校验数据库备份，记录它使用的主密钥版本。在受限目录的新文件名下生成新密钥，例如 `(set -C && umask 077 && openssl rand -hex 32 > master.key)`。分别保管数据库备份与密钥。
2. 用当前镜像启动一次性维护容器，指定 `--network none`，以读写方式挂载原数据卷，以只读方式挂载配置和新旧密钥。将新密钥挂载到正常配置指定的路径。将旧密钥单独挂载到 `/run/secrets/old.key`，在容器内执行以下命令。

   ```sh
   /app/litepay -config /app/config.yaml -rotate-master-key-from /run/secrets/old.key
   ```

3. 命令在一个事务内重新加密凭据，提交后截断 WAL 并执行 `VACUUM`。成功后用新密钥启动网关。事务提交前失败仍使用旧密钥。若报错提示轮换已提交但清理失败，使用**新密钥**重启以重试清理。

恢复旧备份须使用备份时的主密钥。所有仍需保留的备份都能解密后，方可退役对应的旧密钥。首次启用新版加密时，网关将旧明文和 `enc:v1:` 密文迁移为绑定字段名的 `enc:v2:`。旧备份不会随当前数据库迁移。曾保存明文的备份须限制访问，并轮换其中的交易所 API 凭据。

### API Token 轮换策略

- **生产开关防护**：生产环境默认禁止 Token 轮换。只有当商户端完成对历史密钥兼容性的联动验收后，方可在启动配置中开启 `server.merchant_key_versions: true`；该开关严禁从管理后台直接绕过。
- **密钥版本固化**：订单创建时固化当前签名的密钥版本，回调任务与重发通知严格沿用该版本。Token 轮换后，旧 Token 不再接受新订单创建，历史回调仍使用原版本验签。商城端必须具备多版本密钥验签能力。

### 平台独立调度与优先级

Binance、OKX、Bybit 与 Bitget 拥有完全独立的调度循环与互斥锁；单个平台超时不阻断其他平台运行。

- **平台内串行**：平台内部常规扫描与管理员历史补扫串行推进，保护 API 调用配额。
- **优先级队列**：历史任务采用有界优先级轮转调度，每个平台按照 `[最终、最终、最终、人工、最终、最终、最终、日常]` 循环执行。当最终复核任务持续产生时，人工补扫任务每 8 次调度至少保证获得 1 次执行机会。

---

## 商城取消与真实转账的异步窗口

### 异步冲突说明

商城订单取消与交易所站内转账分属不同系统，无法纳入同一个数据库事务。即使提高轮询频率，依然存在买家在取消尚未同步到网关前完成转账、或网关刚好核销并发出回调的边界窗口。

- **商户端防护**：商城端在处理发货事务时，必须再次复核订单自身的取消状态，拒绝为已取消订单自动发货。
- **网关防误领**：网关一旦同步到取消状态，立即停止新到账的自动认领；若订单已处于 `PAID` 状态，系统保留原核销记录，暂停该订单后续商户通知，并为每笔已确认的资金流水生成「取消后到账核对」待办任务。

### 退款审计与冲突核对流程

1. **线下退款**：管理员在「收款概览」的「任务与同步状态」打开待核对订单，核对原始流水、金额、币种与商城发货记录；在平台流水中严格核实付款方原账户，通过交易所向原账户转账退款（严禁仅凭买家聊天截图退款）。
2. **凭证登记**：完成实际转账后，在订单详情的「取消订单的退款核对」填写平台退款凭证编号及核对结果，再点「登记退款凭证」。此操作记录已完成的外部退款，网关不发起转账。
3. RN 守护日志出现 `paid_conflict` 时，先登记退款凭证，再在 RN 将 `trade_id` 和 `reason` 分别设为网关订单号和核对结论。以下命令以 SQLite 商城为例，使用 PostgreSQL 的商城沿用守护进程的 `--database-url-env` 参数。
   ```sh
   docker compose -f compose.rn.yaml exec -T cancel-sync /app/litepay-cancel-sync \
     --database "/merchant/$RN_MERCHANT_DB" --state "/state/$RN_STATE_DB" \
     --gateway "$RN_GATEWAY" --review-conflict "$trade_id" --reason "$reason"
   ```
   守护程序将重新校验商户取消状态及网关的退款审计记录，通过后将该项标为 `reviewed_conflict`。严禁通过直接删除日志文件来消除告警。

---

## 商城取消同步的部署与监控

### 部署架构

RN 在 Docker 中运行 `/app/litepay-cancel-sync`。发布时校验并导入本机构建的镜像，将 [SQLite 商城的 Compose 示例](../scripts/compose.rn.example.yaml) 保存为 `compose.rn.yaml`，按原服务配置填写其中的 `RN_*` 变量。挂载商城整个数据库目录为只读，单独挂载可写的原同步日志目录。使用有权访问这两个目录的非 root UID/GID。

从宿主进程切换时，先停旧守护、保存配置及日志库的一致性副本，核对新旧挂载指向同一份同步日志，再启动唯一实例。原服务若由 systemd 管理，可对照[旧宿主单元](../scripts/litepay-cancel-sync.service.example)核实数据路径和监控设置。容器退出由 Docker 重启，进程卡住时由网关的心跳过期保护暂停收款；已有宿主 watchdog 的重启告警应单独验证。发布后核对签名心跳、重播进度和两条队列。

- **数据库模式**：
  - **SQLite** 使用 `--database` 指定商城实际使用的数据库路径，并让 RN 守护进程可见同目录的 WAL。守护进程以只读方式打开数据库。
  - **PostgreSQL**：将示例中 `--database` 和路径两项替换为 `--database-url-env` 和 `DUJIAO_DATABASE_URL`，移除 `/merchant` 挂载。通过权限为 `0600` 的 `env_file` 向容器注入只读角色的 DSN，沿用实际商城网络，并保留原 `/state` 挂载。
- **日志库隔离**：取消发现游标、待处理订单与重试队列均保存在独立的 SQLite 日志库中。

### 巡检与健康心跳

- 守护进程启用 `--report-health` 后，每轮向网关发送签名心跳，报告积压和已支付冲突数。要求取消同步的网关在超过 45 秒未收到心跳后，`/readyz` 返回 503，并暂停新接单与商户通知。
- 守护进程分批复查历史记录，补查倒填取消时间或从备份恢复的订单。
- 同步任务连续 3 次返回 `record not found` 后会记为 **`missing_gateway`**。网关恢复后，先等 RN 在新代际中重新核对该单。取得当前代际的缺失回执并核实订单仍缺失后，使用 `--review-missing <网关订单号> --reason '<说明>'`。如果商城后来记录了这笔到账，请先核实退款并在网关登记凭证，再执行上面的 `--review-conflict`，同时复核到账和原缺失记录。

---

## 网关恢复与独立取消日志

数据库包含独立的恢复代际标识。通过 `litepay-db restore` 恢复的数据库会自动生成新代际标识并暂停对外放行。

- **冷复制提示**：若运维通过手工复制数据库等方式恢复，必须在首次启动时显式附加一次性参数 `-recover-reason '<恢复来源与核对说明>'`，随后移除该参数（`-recover-reason` 与 `-rotate-master-key-from` 互斥，不可同时传入）。
- **代际重放**：关单守护检测到恢复代际变更后，会从源数据库按主键分批重新复核所有取消记录，确认无未决异常后方请求放行新代际。
- **前台限流**：公开收银台与订单查询接口具备独立的内存防刷限制，参数见 `internal/server/read_limit.go`。
