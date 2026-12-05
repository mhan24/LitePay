# LitePay 运维手册

## 本地启动

以下命令均在仓库根目录执行，依赖本机 Docker Engine、Compose v2、Make、jq 与 OpenSSL。执行前先用 `docker context ls` 确认当前 Docker 上下文包含目标镜像（这台 Mac 使用 `export DOCKER_CONTEXT=colima-litepay`）：

```sh
make up
curl --fail http://127.0.0.1:8080/healthz
```

通过 `LITEPAY_LOCAL_IMAGE` 可指定已有镜像标签。首次启动未配置收款通道时，`/readyz` 返回 `503`。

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

以 `admin` 和新设的密码登录。按[商城接入流程](../README.md#商城接入流程)配置通道与签名密钥。切换终端重启时，沿用同一 `LITEPAY_LOCAL_CONFIG` 与镜像标签。

## 支付数据备份与恢复

备份目录仅限服务管理员访问。网关镜像内的工具路径为 `/app/litepay-db`。运行期间使用一致性热备，避免直接拷贝 `.db` 文件丢失 WAL 中的事务。

```sh
# 执行一致性热备份
litepay-db backup --database /path/to/litepay.db --output /secure/backup/litepay-20261122T120000Z.db

# 检查备份完整性
litepay-db check --database /secure/backup/litepay-20261122T120000Z.db

# 离线演练恢复与比对
litepay-db drill --database /path/to/litepay.db
```

备份容器挂载整个数据库目录，使用网关实际打开的库路径。保留数据库与同名清单，预留至少一份数据库大小的校验空间。生产建议每小时热备、每日异机加密同步，升级前额外备份并演练。

### 恢复操作步骤

先彻底停止旧实例并确认库文件已释放。保留 `.lock` 和备份清单，使用 `litepay-db restore` 写入**全新的数据库路径**。恢复目录只放恢复工具生成的文件。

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

升级前完成热备与恢复演练。回滚镜像须兼容当前数据库结构。

### 在本机构建生产镜像

项目负责人授权发布后，确认 GitHub CI 已通过，再在本机仓库打包。

```sh
scripts/build-release image-local arm64
```

脚本使用本机 LitePay Colima 引擎，输出镜像标签、归档及 SHA-256 校验文件。用 `image amd64` 为另一种架构打包并保留当前 `litepay:local` 标签。若当前提交已有校验通过的归档，可使用该归档部署。

### 发布 Go 运维工具

容器直接使用镜像内的 `/app/litepay-db` 与 `/app/litepay-cancel-sync`。对于宿主机定时器，按目标架构执行 `scripts/build-release tools arm64` 或 `scripts/build-release tools amd64`。解包前校验 `SHA256SUMS`，更新后用原有路径、权限运行一次 `litepay-db backup` 与 `litepay-db drill`。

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
- **HTTPS 与回调白名单**：将 `server.base_url` 设为 HTTPS，`server.notify_hosts` 填写商户的确切域名（例如 `["shop.example.com"]`）。
- **回滚底线**：应用回滚只能使用兼容当前数据库结构的已验证镜像；如遇数据库损坏，必须走标准恢复流程，严禁运行时直接覆盖主库。

---

## 通道与商户通知巡检

- 使用后台「支付设置」检查通道，再查 `/readyz`、各通道的 `/readyz/providers/<平台>` 及「收款概览 → 任务与同步状态」。整体就绪时仍可能存在单通道故障。平台暂停接单后，继续核查此前已发出的付款指令。
- 对回调失败的订单，先核对失败原因、商城履约能力和交付记录。确认符合条件后，在「商户通知」填写原因，再点「申请重发商户通知」。商城按 `order_id` 幂等处理，返回 HTTP 2xx 且正文为 `success` 或 `ok` 只确认通知送达。
- 已生成付款指令的订单可在详情页填写原因发起「补查平台流水」。出现迟到流水时按网关状态和真实平台证据核对；网关额外结算窗口不构成平台时效承诺。补单前确认商城尚未发货且同意接收，再选择最终确认、未认领且唯一匹配原指令的流水。
- 通道累计限流或频繁返回空结果时，先核实凭据、UID 与平台记录，再处理在途订单。买家转账须保留收银台显示的每位小数；理论金额档位数无法用于承诺实际吞吐。

## 密钥轮换

### 数据库凭据与主密钥轮换

主密钥为 32 字节随机值，使用十六进制或 Base64 编码。密钥文件设为 `0400` 或 `0600`，并允许容器服务用户读取。

1. 停止网关，完成并校验数据库热备，记下所用主密钥版本。在受限目录以新文件名生成新密钥，例如 `(set -C && umask 077 && openssl rand -hex 32 > master.key)`，并与数据库备份分开保存。
2. 用当前镜像启动 `--network none` 的一次性维护容器：读写挂载数据卷，只读挂载配置与新旧密钥（新密钥放回配置指定路径，旧密钥单独挂载到 `/run/secrets/old.key`），在容器内执行：

   ```sh
   /app/litepay -config /app/config.yaml -rotate-master-key-from /run/secrets/old.key
   ```

3. 若在事务提交前报错，继续用旧密钥。若提示轮换已提交但清理失败，用**新密钥**重启完成清理。

恢复旧备份必须使用当时对应版本的主密钥，确认所有仍需留存的备份都可解密后再注销旧密钥。首次启用新版加密时，网关会自动把历史明文和 `enc:v1:` 密文迁移为绑定字段名的 `enc:v2:`（旧备份不会自动迁移，若曾存有明文须严格管控权限并轮换其中的交易所凭据）。

### API Token 轮换策略

- **生产开关保护**：生产环境默认禁止轮换 API Token，仅当商户端完成多版本验签联调后，方可在启动配置中启用 `server.merchant_key_versions: true`（管理后台无法绕过该限制）。
- 轮换后使用新 Token 下单。商城保留历史签名版本，供旧订单回调及重发验签。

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
