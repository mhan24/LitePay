# LitePay 运维手册

## 本地启动

以下命令均在仓库根目录执行，依赖本机 Docker Engine、Compose v2、Make、jq 与 OpenSSL。执行前先用 `docker context ls` 确认当前 Docker 上下文包含目标镜像（这台 Mac 使用 `export DOCKER_CONTEXT=colima-litepay`）：

```sh
make up
curl --fail http://127.0.0.1:8080/healthz
```

`make up` 直接复用本机 `litepay:local` 镜像，也可用 `LITEPAY_LOCAL_IMAGE` 指定已有镜像标签。服务默认监听 `127.0.0.1:8080`：连接 SQLite 正常时 `/healthz` 返回 `{"ok":true}`；首次启动未配置收款平台前 `/readyz` 返回 `503`；示例配置中 `server.store_url` 为空，访问根路径会返回 `404`。

通过 `docker compose logs -f litepay` 查看日志，`make down` 停止容器并保留 `litepay-local_data` 数据卷。请妥善保管开发主密钥文件 `.env.litepay-local`：初始化脚本仅对全新或已确认清空的数据卷生成密钥；若卷内已有数据，必须恢复原密钥。采用 `server.master_key_file` 时，先挂载容器可读的原密钥再创建空的 `.env.litepay-local`；采用 `LITEPAY_MASTER_KEY_FILE` 时，还须同步恢复 env 文件记录的容器内路径。

### 导入已有镜像

将与本机架构一致的发布归档和 `.sha256` 校验文件放入 `dist/`，把 `archive` 设为实际文件名并在同一终端执行：

```sh
(cd dist && shasum -a 256 -c "${archive:?请先设置归档文件名}.sha256") &&
  docker image load -i "dist/$archive" &&
  LITEPAY_LOCAL_IMAGE=$(tar -xOzf "dist/$archive" manifest.json | jq -er '.[0].RepoTags[0] | strings | select(length > 0)') &&
  export LITEPAY_LOCAL_IMAGE &&
  make up
```

### 启用本地管理后台

示例配置中的 `admin.password` 为空，默认关闭后台。将示例配置复制到受限目录，并用 `htpasswd` 交互生成 bcrypt 哈希：

```sh
mkdir -p -m 700 data/local-config
chmod 700 data/local-config
cp -n config.example.yaml data/local-config/config.yaml
htpasswd -nBC 12 admin
```

将输出中 `admin:` 后的哈希用单引号括起，填入配置文件副本的 `admin.password`。宿主目录保持 `0700` 权限，配置文件则须允许容器内的 UID `10001` 读取：

```sh
chmod 644 data/local-config/config.yaml
export LITEPAY_LOCAL_CONFIG=./data/local-config/config.yaml
make up
```

使用用户名 `admin` 与刚设定的密码登录后台，在 `/admin/settings` 配置只读 API 凭据、收款 UID 与开放币种；再进入 `/admin/integration`（「商城接入」），点击「查看完整 Token」取得下单签名密钥（已登录会话配合 CSRF 校验即可直接保存设置或显隐 Token，当前密码二次验证仅用于修改管理员用户名或密码；轮换 Token、人工对账及登记退款凭证等高风险操作会通过确认弹窗再次确认）。之后切换终端重启时，继续沿用同一 `LITEPAY_LOCAL_CONFIG` 与镜像标签。

## 支付数据备份与恢复

LitePay 的 SQLite 数据库保存着订单记录、到账证据、平台只读凭据、补查任务、历史补扫记录、商户回调队列和重试审计日志。由于库内含敏感密钥，`litepay-db` 统一以 `0600` 权限生成备份库与清单文件。

> [!IMPORTANT]
> **安全与备份规范**：
> - 备份目录仅限服务管理员访问，并定期加密同步至独立异机存储；同盘副本无法防范整机或磁盘故障。
> - 备份工具只输出校验结果、版本号、摘要和行数，不打印敏感内容。

---

## 一致性备份和检查

### 环境与执行命令

`litepay-db` 为独立 Go 命令行工具（下文假定已从对应架构发布包安装至 `PATH`，网关镜像内路径为 `/app/litepay-db`）。运行期间通过 SQLite 原生 Backup API 获取一致性热备（包含 WAL 已提交事务），严禁在文件系统层面直接拷贝 `.db` 文件。

```sh
# 执行一致性热备份
litepay-db backup --database /path/to/litepay.db --output /secure/backup/litepay-20261122T120000Z.db

# 检查备份完整性
litepay-db check --database /secure/backup/litepay-20261122T120000Z.db

# 离线演练恢复与比对
litepay-db drill --database /path/to/litepay.db
```

### 检查与演练机制

- **路径与硬链接限制**：针对运行中的数据库操作时，必须传入网关实际使用的文件路径；容器内执行时应挂载整个数据目录，保证工具能读到同目录的 WAL 日志。在线备份与校验会拒绝存在多个硬链接的数据库或日志文件。
- **备份清单**：工具会写入记录校验结果、表行数、数据库版本和 SHA256 的 `.json` 清单。校验通过后先通过硬链接发布 `.json` 清单，再发布数据库文件（不覆盖已有同名文件）。恢复时须同时提供两份文件；若备份中断导致只剩清单，请更换输出文件名重试。
- **完整性校验**：`check` 命令核对 SQLite 结构完整性、外键、金额档位、确认任务与历史表结构，逐笔检查已支付订单的收款账户、币种、金额、付款时间和人工补单记录，并验证已登记退款均具备操作人、说明、凭证及对应恢复代际审计记录。检查带清单的备份时会将库复制到系统临时目录算 SHA256，需预留至少一倍数据库大小的临时空间。
- **离线恢复演练**：`drill` 全程在临时文件上运行，生成新的恢复代际标识，并逐行比对原库与恢复库的平台凭据、扫描游标和回调配额。
- **触发器与体积限制**：清单上限为 `1 MiB`。若 `gateway_recoveries` 表存在自定义触发器，恢复工具会主动中止以保护恢复代际与业务流水。
- **调度建议**：生产环境建议每小时自动热备一次，每日同步至异机加密存储，版本升级前额外执行即时备份与演练。管理员应监控备份退出码与最新成功时间戳，并每月做一次隔离环境冷启动验证。

---

## 单实例与恢复

### 排他锁保护

LitePay 对规范化后的数据库路径持有进程级 `.lock` 排他锁；已有实例运行时，第二个实例会直接拒绝启动。服务退出时会先完整关闭 `*sql.DB` 再释放锁；维护工具共用同一把文件锁。

> [!CAUTION]
> 严禁手工删除 `.lock` 文件绕过互斥检查！升级或重建容器前，必须先彻底停止旧容器并确认无残留进程占用，再启动新实例。

### 恢复操作步骤

恢复必须写入**全新的数据库路径**，严禁覆盖正在使用的库，也不要把旧 `.wal` / `.shm` 文件拷入恢复目录。网关和维护工具遇到同名 `.json` 备份清单会拒绝打开该路径，请先保留清单并执行 `litepay-db restore` 生成恢复库：

```sh
# 恢复至新路径
litepay-db restore --database /secure/backup/litepay-20261122T120000Z.db --output /secure/recovered/litepay.db

# 检查恢复库的数据完整性
litepay-db check --database /secure/recovered/litepay.db
```

1. **停机与取证**：停止商户接单并关停网关进程，保留原数据库一致性快照与配置文件，手工记录停机期间的新增订单与平台入账（快照时点后的数据无法从旧备份恢复）。
2. **调整权限**：将备份恢复到全新目录，把文件属主改为网关运行 UID/GID，数据库文件设为 `0600`、目录设为 `0700`。
3. **网络隔离验库**：用当前版本二进制和恢复库在无网环境启动（如 Docker 加 `--network none`），仅检查容器内 `/healthz` 和后台界面。**严禁将生产库副本接入真实交易所或商户端**，以免发出重复通知。
4. **核对账务状态**：登录后台核查已支付订单、到账证据归属、补查任务、扫描游标、回调次数和重入队记录，确认状态与快照一致。商户端须严格按 `order_id` 幂等发货；独立取消同步日志按新的恢复代际重新对齐。
5. **代际核对后放行**：人工对照备份后交易所的真实入账和商城发货记录，补齐缺失流水证据（严禁仅凭转账截图标记已付款）。切换主服务到恢复库并启动唯一实例，保持 `server.cancel_sync_required: true`，在取消同步完成代际核对前维持暂停新接单、付款选择、自动扫描与商户通知，核对通过后再全面恢复业务。

---

## 发布和回滚

### 升级与迁移机制

- **加法迁移**：支持的表结构加法升级以 `internal/store/store.go` 中的 `Open` 为准，`litepay-db` 同步校验相应版本。升级完整保留历史付款尝试、密钥版本、人工补单审计及历史补扫任务。
- **选择状态还原**：迁移保留当前选定付款方式；已有确认任务的历史选择按关联证据恢复，已被覆盖且无确认任务的孤立历史选择不再猜测其收款账户与窗口。
- **版本兼容**：旧版二进制可能会拒绝读取新版数据库。升级前务必完成热备，严禁篡改版本号强行降级。

### 在本机构建生产镜像

仅在项目负责人明确要求「推送和部署」时执行发布；日常修复与审计一律留在本地工作区。发布时先将选定提交推送到 GitHub 并确认 CI 通过，再在本机构建发布镜像，服务器只拉取本地导出的归档。

以下示例在本机仓库根目录以 Colima 和 ORACLE 的 Linux ARM64 架构为例。先核对当前上下文的 socket 路径、`Driver: docker` 以及唯一节点 `Endpoint` 均指向本机 LitePay 实例：

```sh
export DOCKER_CONTEXT=colima-litepay
docker context inspect "$DOCKER_CONTEXT" --format '{{.Endpoints.docker.Host}}'
docker buildx inspect "$DOCKER_CONTEXT"
```

若 `dist/` 下已存在该提交校验通过的归档，可直接跳到服务器部署；首次为该提交打包时，在同一终端用 Bash 执行（源码取自 `git archive`，随后即刻执行容器自测）：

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

完成后 `litepay:local` 会指向本机所用架构的新镜像。如果 RN 主机与 ORACLE 架构不同，另按 RN 架构修改 `arch`、将 `tag` 改为 `litepay:release-$rev-$arch` 重新构建归档，并跳过最后一行打标 `litepay:local`。

### 发布 Go 运维工具

网关镜像已包含 `/app/litepay-db` 和 `/app/litepay-cancel-sync`，RN 直接复用镜像内二进制即可。若备份定时器运行在宿主机，可从同一提交导出独立可执行文件（`arch` 按目标宿主机填写：`aarch64` 对应 `arm64`，`x86_64` 对应 `amd64`）：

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

宿主机部署前先校验 `SHA256SUMS`，并保持原有数据库路径、备份目录、命名和权限不变；更新工具后手动跑一次 `litepay-db backup` 并用 `litepay-db drill` 验证可用性。

### 在服务器上部署已构建的镜像

1. 将归档与 `.sha256` 文件上传至服务器同一发布目录，设置 `archive` 为归档文件名、`tag` 为完整镜像标签，校验导入并核对源码提交及架构标签：

```sh
sha256sum -c "$archive.sha256" &&
  docker image load -i "$archive" &&
  docker image inspect "$tag" --format '{{index .Config.Labels "org.opencontainers.image.revision"}} {{.Os}}/{{.Architecture}}'
```

2. 记录当前运行中的镜像标签、Compose 项目名和配置文件。先对生产数据库执行热备并做恢复演练，再用新镜像以 `--network none` 启动隔离副本，确认迁移后的库能兼容上一版本镜像（或保留升级前一致性快照以备回滚）。
3. 在现有生产 Compose 文件中将 `image` 更新为新标签，设置 `pull_policy: never` 并去掉 `build`，其余项目名、网络、端口、配置、主密钥和数据卷全部沿用。ORACLE 网关容器名为 `litepay`，执行以下命令平滑切换：

```sh
project=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project"}}' litepay) &&
  docker compose -p "$project" -f /opt/litepay/docker-compose.yml -f /opt/litepay/volume.yml \
    up -d --no-deps --no-build --pull never --wait litepay
```

4. 核对运行容器的镜像 ID 与本次导入标签一致，检查 `/healthz`、`/readyz` 及各平台探针，并确认 RN 取消同步心跳与备份定时器均恢复正常。如需回滚，切回原 Compose 配置并用当前数据卷启动已验证兼容的旧镜像，避免丢失切换期间的新到账。

### 容器安全与生产配置

- **内置默认配置**：官方镜像内置 `config.production.yaml`（默认 `production: true`、`cancel_sync_required: true`，刻意留空站点域名和回调白名单）。未挂载有效生产配置时容器会拒绝启动。
- **挂载规范**：将生产配置以只读方式挂载到 `/app/config.yaml`（须允许 UID `10001` 读取），数据目录挂载到 `/app/data`，数据库路径使用 `/app/data/litepay.db`。`config.example.yaml` 仅用于本地开发。
- **HTTPS 与回调白名单**：生产模式强制 `server.base_url` 使用 HTTPS，且 `server.notify_hosts` 必须精确列出商户域名（例如 `["shop.example.com"]`）。下单与回调阶段均严格拦截非 HTTPS 443 端口、通配符、30x 重定向以及内网 SSRF 地址。
- **回滚底线**：应用回滚只能使用兼容当前数据库结构的已验证镜像；如遇数据库损坏，必须走标准恢复流程，严禁运行时直接覆盖主库。

---

## 平台扫描与新付款指令

### 平台流水识别与金额精度

网关优先提取平台事件 ID 做同平台去重，同时在后台保留「查询参考号」方便对账。系统仅核销已最终确认的站内入账，且平台、收款 UID、币种、完整金额与转账时间须全部匹配单笔订单保存的付款指令（Bybit 与 Bitget 必须使用主账号只读凭据）。

| 平台 | 事件 ID 与查询参考号 | 可核销入账条件 |
| --- | --- | --- |
| Binance Pay | `transactionId` 和 `orderId`（缺参考号时回退事件 ID） | `PAY` 或 `C2C` 正向收款，`receiverInfo.binanceId` 与收款 UID 一致；总额与单条资产明细吻合，多条资产明细留待人工核对 |
| OKX | `depId` 和 `fromWdId` | `state=2` 且带有站内转账参考号 `fromWdId`，按 `ts` 核对发生时间 |
| Bybit | `id` 和 `txID`（缺参考号时回退事件 ID） | `type=1` 且 `status=2`，按 `createdTime` 核对发生时间；`complianceStatus` 须为空、`0` 或 `3` |
| Bitget | 事件 ID 取 `orderId`（为空取 `id`）；参考号依次取 `tradeId`、`txId`、事件 ID | `dest`（或 `recordType`）为 `internal_transfer` 或 `internal` 且 `status=success`；若返回 `type` 须为 `deposit`，跳过链上充值 |

USDT 和 USDC 均按最小精度 `0.000001`（整数微单位）比对：`1.00000100` 等同于 `1.000001`，而 `1.00000101` 因超出精度会被扫描器保留原始文本与原因留待人工核对，绝不四舍五入。创建订单和档位分配的金额均限制在 `[0.0001, 1000000)` 之间。若交易所响应缺少必要列表或无法确定分页边界，本轮扫描立即报错并保持游标不动。

### 平台就绪判定条件

配置保存成功并不意味着该平台可立即接客。每次进程重启，或平台账户、凭据、接口地址变更后，必须重新核对收款账户身份并跑通当前进程的首次成功扫描，持久化在数据库里的旧游标不能替代首次实测。

- **暂停接单**：最新扫描报错、距上次成功扫描过久，或历史覆盖落后过多时，系统自动暂停该平台的新付款选择（时限参数见 `internal/worker/readiness.go` 的 `ScanFreshness` 与 `ScanCoverageFreshness`）。
- **部分降级与探针**：
  - 创建订单只需至少一个满足商户币种要求的平台就绪；买家在收银台点选具体方式时再实时复核该平台状态。
  - 数据库正常、取消同步健康且至少一个平台就绪时，`/readyz` 返回 `200`（未认证请求仅返回 `ready`；已登录管理员或持有效只读探针令牌可查看各平台明细及 `degraded: true` 标记）。
  - 单平台探针 `/readyz/providers/binance`、`/readyz/providers/okx`、`/readyz/providers/bybit`、`/readyz/providers/bitget` 独立反映各渠道状态，异常平台返回 `503`。
- **存量指令处理**：平台暂停接新单后，此前已发出的付款指令依然有效，能否自动核销取决于后续扫描能否按时抓到合法流水；平台就绪与商户回调队列互不阻塞，开启取消同步保护时另行检查同步状态。

---

## 超时确认和通知恢复

### 回调队列与并发控制

- **并发工作池**：商户回调由有界并发池处理，并发度由 `server.callback_workers` 控制（默认 `8`，上限 `32`）。资金归属在库内串行落盘，HTTP 请求在工作池并发发出，每笔订单各自持有数据库租约、尝试序号与签名密钥版本。进程优雅退出时会主动归还租约，不消耗重试次数。
- **商户契约**：商城须按 `order_id` 幂等处理通知，并返回 HTTP 2xx 且正文为 `success` 或 `ok`。该响应只代表商城收悉通知，是否实际发货须核查商城交付记录。
- **状态监控**：「收款概览」汇总待确认通知、待补查任务和待结算复核数量；存在在途任务时，「任务与同步状态」展示在途通知数、最早等待时长及待补查流水的时间跨度。

### 补查任务与重试策略

- **持久补查窗口**：未及时确认的到账会生成持久补查任务——唯一匹配候选订单的记录追踪至订单 `expires_at + 48 小时`，无主证据追踪至原到账时间后 `48 小时`，超期转入 `manual_review` 并停止自动认领。
- **空闲对账**：无待付款订单时，后台仍每分钟巡检一次，完整记录订单取消后才到账的流水证据（不会自动认领，也不会触发成功回调）。
- **重试耗尽处理**：回调重试次数耗尽后，在订单详情「商户通知」核查失败原因，确认商城可履约且尚未发货后，填写「重发原因」并点击「申请重发商户通知」（系统记录操作人、原因与尝试序号）。若订单存在未核对的取消后到账流水，系统会隐藏手动重发入口以防误发货。

---

## 付款重选、迟到首次可见和历史补扫

### 付款重选机制

每次切换「平台 + 币种 + 收款 UID」组合都会生成一条 `PaymentAttempt` 记录；买家若切回之前选过的组合，系统复用原有应付金额与付款窗口。

- **多指令并行**：新旧指令的收款监听均保留至原付款窗口截止，流水先匹配对应指令再原子核销。
- **多笔入账隔离**：首笔唯一匹配的流水完成核销并用于商户回调；同一订单后续再到的重复付款记为 `additional_payment`（若存在重放冲突或参考号重复则标记 `Ambiguous`，仍保留原 `AttemptID` 关联），留作人工退款核对，网关绝不二次发送成功回调。原金额档位也不会因重选而提前释放。

### 48 小时迟到结算期

交易所接口短暂返回空列表并不代表流水已完全落地，因此系统在订单过期后额外保留 `48 小时` 迟到首次可见结算期（仅作网关防御缓冲，不代表交易所 SLA）。

- **自然过期门槛**：已生成付款指令的订单（`READY`）分批复扫各付款窗口，只有当全部指令结算期均已结束、扫描游标与最终复扫覆盖达标且无在途待确认任务时才会自然过期；未选付款方式的订单（`PENDING`）则在有效期加宽限时间后直接过期。结算期结束后才首次出现的流水即使订单仍为 `READY` 也需转人工核对。
- **人工补扫**：只要订单已生成付款指令，管理员即可在订单详情「补查平台流水」填写原因发起补扫，按各指令保存的平台、UID 和窗口补拉流水（已关闭订单维持原状态）。
- **人工补单核销**：当订单处于已选付款方式或已自然过期状态，且商城确认尚未发货并同意接收时，管理员可选中「已最终确认、未认领且唯一匹配原指令」的流水填因补单。已取消订单、参考号重复或存在歧义的流水、已进入取消核对的流水，以及超出商城验签容差的金额均禁止补单。

---

## 金额容量和重选限制

### 金额档位分配

- **分配逻辑**：优先使用配置的基础金额步长；粗档位占满后，系统在相同金额上限内自动下探至 `6` 位小数空档，因此买家必须一字不差地按收银台小数位转账。
- **理论容量**：以默认 `10` USDT 订单为例，`10.00` 至 `10.99` 区间理论上包含 `990,001` 个微单位档位。这是所有并发订单共享的有限空间，不等同于真实吞吐承诺。

### 频率与防刷限制

- **重选上限**：重选次数持久化存储在订单表中，服务重启不重置（阈值定义在 `internal/store/allocation.go` 的 `MaxPaymentAttempts`、`MaxSelectionChanges` 和 `SelectionInterval`）。
- **接口限流**：切换付款方式接口按「单 IP + 单订单」（自动裁剪 `trade_no` 首尾空白）实施分钟级限流，超限返回 HTTP `429` 与 `Retry-After`；配置反向代理时须与 `server.trusted_proxies` 严格匹配。
- **分批过期扫描**：过期检查依托 `next_expiry_check_at` 索引分批推进，未到期的订单不逐笔扫描（参数见 `internal/store/expiry.go`）。

---

## 密钥版本与独立调度

### 数据库凭据与主密钥轮换

数据库采用 AES-256-GCM 加密平台 API 凭据、商城 API Token 及历史签名密钥。生产环境必须配置 32 字节随机主密钥（64 位十六进制或 Base64 编码），按 `server.master_key_file` → `LITEPAY_MASTER_KEY_FILE` → `LITEPAY_MASTER_KEY` 顺序读取；密钥文件权限须为 `0400` 或 `0600`，且允许容器服务用户（默认 UID `10001`）读取。

1. 停止网关，完成并校验数据库热备，记下所用主密钥版本。在受限目录以新文件名生成新密钥，例如 `(set -C && umask 077 && openssl rand -hex 32 > master.key)`，并与数据库备份分开保存。
2. 用当前镜像启动 `--network none` 的一次性维护容器：读写挂载数据卷，只读挂载配置与新旧密钥（新密钥放回配置指定路径，旧密钥单独挂载到 `/run/secrets/old.key`），在容器内执行：

   ```sh
   /app/litepay -config /app/config.yaml -rotate-master-key-from /run/secrets/old.key
   ```

3. 工具在单个事务内完成全库重加密，提交后截断 WAL 并执行 `VACUUM`。事务提交前报错可继续用旧密钥；若提示轮换已提交但清理失败，请换用**新密钥**重启以完成清理。

恢复旧备份必须使用当时对应版本的主密钥，确认所有仍需留存的备份都可解密后再注销旧密钥。首次启用新版加密时，网关会自动把历史明文和 `enc:v1:` 密文迁移为绑定字段名的 `enc:v2:`（旧备份不会自动迁移，若曾存有明文须严格管控权限并轮换其中的交易所凭据）。

### API Token 轮换策略

- **生产开关保护**：生产环境默认禁止轮换 API Token，仅当商户端完成多版本验签联调后，方可在启动配置中启用 `server.merchant_key_versions: true`（管理后台无法绕过该限制）。
- **版本固化**：下单时即固化订单的签名密钥版本，后续回调与重发通知严格沿用该版本。Token 轮换后，旧 Token 立即停止受理新订单，历史订单回调仍由原版本签名，因此商城端必须保留旧版本验签能力。

### 平台独立调度与优先级

Binance、OKX、Bybit 与 Bitget 各自拥有独立的调度协程和互斥锁，单平台超时不影响其余平台。

- **平台内串行**：同一平台内的日常轮询与人工补扫串行执行，避免触发交易所频控。
- **有界优先级队列**：按 `[最终、最终、最终、人工、最终、最终、最终、日常]` 节拍轮转调度，即便最终复核任务持续产生，人工补扫每 `8` 次调度也至少获得 `1` 次执行机会。

---

## 商城取消与真实转账的异步窗口

### 异步冲突说明

商城关单与交易所站内转账分属两个独立系统，无法纳入同一数据库事务。即便缩短轮询间隔，仍可能出现「买家在关单同步到网关前已完成转账」或「网关刚核销并发出回调，商城随即取消订单」的竞态窗口。

- **商户侧兜底**：商城处理发货事务时必须二次核验订单当前的取消状态，严禁向已取消订单自动发货。
- **网关侧隔离**：网关一旦同步到取消事件，立即停止该单的新入账自动认领；若订单此前已 `PAID`，则保留核销记录、暂停后续商户通知，并为每笔已确认流水生成「取消后到账核对」待办任务。

### 退款审计与冲突核对流程

1. **线下退款**：管理员在「收款概览 → 任务与同步状态」点开待核对订单，对照原始流水、金额、币种和商城发货状态；核实交易所流水里的付款方原账户后，从交易所手工原路退回（严禁仅凭买家聊天截图退款）。
2. **登记凭证**：实际转出退款后，在订单详情「取消订单的退款核对」填写平台退款凭证编号与核对结论，点击「登记退款凭证」（该操作只作审计备案，网关不直接划转资金）。
3. **核销同步冲突**：若 RN 守护进程日志报出 `paid_conflict`，务必先在网关登记退款凭证，再于 RN 容器执行以下命令消除冲突（将 `trade_id` 与 `reason` 替换为实际网关订单号与结论；PostgreSQL 商城沿用守护进程的 `--database-url-env` 参数）：

   ```sh
   docker compose -f compose.rn.yaml exec -T cancel-sync /app/litepay-cancel-sync \
     --database "/merchant/$RN_MERCHANT_DB" --state "/state/$RN_STATE_DB" \
     --gateway "$RN_GATEWAY" --review-conflict "$trade_id" --reason "$reason"
   ```

   守护进程会复核商城取消状态及网关退款审计记录，校验通过后将该条目标记为 `reviewed_conflict`。严禁直接删除状态库或日志文件来掩盖告警。

---

## 商城取消同步的部署与监控

### 部署架构

RN 通过 Docker 运行镜像内的 `/app/litepay-cancel-sync`。部署时先校验导入本地构建的镜像，以 [SQLite 商城的 Compose 示例](../scripts/compose.rn.example.yaml) 为模版保存为 `compose.rn.yaml` 并填入 `RN_*` 变量：只读挂载商城数据库所在目录，独立挂载可写的原同步状态目录，并以有权访问这两个目录的非 root UID/GID 运行。

从宿主机进程迁移至容器时，先停掉旧守护并备份配置与状态库，确认容器挂载指向同一份既有状态库后再启动唯一实例（原 systemd 配置可对照[旧宿主单元](../scripts/litepay-cancel-sync.service.example)核实路径与参数）。容器退出交由 Docker 自动重启，进程卡死由网关的心跳超时保护兜底暂停接单；若原宿主机配了额外 watchdog 告警需单独复测。上线后立即核对签名心跳、重播进度和两条同步队列。

- **数据库模式**：
  - **SQLite**：用 `--database` 指向商城实际库文件，同时确保守护进程可见同目录的 WAL（只读打开）。
  - **PostgreSQL**：将示例中的 `--database` 及其路径替换为 `--database-url-env` 和 `DUJIAO_DATABASE_URL`，移除 `/merchant` 挂载；通过 `0600` 权限的 `env_file` 注入只读账号 DSN 并加入商城所在网络，保留 `/state` 挂载。
- **状态库隔离**：取消扫描游标、待确认任务与重试队列全部独立存储在同步状态 SQLite 库中。

### 巡检与健康心跳

- **签名心跳**：开启 `--report-health` 后，守护进程每轮向网关上报带签名的心跳、积压数量及已支付冲突数。开启取消同步保护的网关若超过 `45 秒` 未收到有效心跳，`/readyz` 立即转为 `503` 并暂停新接单与商户通知。
- **历史回溯**：守护进程定期分批复查历史订单，补捞倒填取消时间或备份恢复遗漏的记录。
- **缺失复核（`missing_gateway`）**：同步任务连续 `3` 次遭遇 `record not found` 会标记为 `missing_gateway`。若因网关恢复导致缺失，先等 RN 在新代际下重新核对该单；拿到当前代际缺失回执且确认单据确实不存在后，执行 `--review-missing <网关订单号> --reason '<说明>'`。若商城事后录入了该笔到账，须先核实退款并在网关登记凭证，再按上文执行 `--review-conflict` 同时复核到账与原缺失记录。

---

## 网关恢复与独立取消日志

数据库自带独立的恢复代际标识：通过 `litepay-db restore` 恢复出的库会自动生成新代际并锁定对外放行。

- **冷复制提示**：若通过直接拷贝文件方式恢复数据库，首次启动必须显式追加一次性参数 `-recover-reason '<恢复来源与核对说明>'`，启动完成即移除该参数（`-recover-reason` 与 `-rotate-master-key-from` 互斥，不可同时传入）。
- **代际重放**：取消同步守护进程检测到网关恢复代际变更后，会按主键分批从源库重新复核全部取消记录，确认无未决冲突后才请求网关放行新代际。
- **前台限流**：公开收银台及订单查询接口设有独立的内存防刷限制，参数详见 `internal/server/read_limit.go`。
