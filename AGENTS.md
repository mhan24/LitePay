# LitePay 生产发布

用户要求部署且未另行指定目标时，直接使用 Hatoba 保存的 `ORACLE`（Linux arm64），无需再次询问主机。通过 `hatoba exec ORACLE` 和 `hatoba cp` 操作。凭据由 Hatoba 管理，禁止提交生产配置、密钥、数据库或备份。

1. 运行 `make check`、`make smoke` 和 `npm --prefix ui test`，核对本地提交与已推送的 `origin/main` 一致。用 `scripts/build-release arm64` 从提交打包。
2. 上传到独立临时目录，核验 SHA-256，解压后在发布目录运行 `sh scripts/test_binary.sh bin`。检查当前服务和数据库版本，用原版 `litepay-db backup` 在线备份，校验快照并保留旧二进制。
3. 使用同目录临时文件和原子重命名更新 `/opt/litepay/litepay` 和 `litepay-db`，重启 `litepay.service`。保留服务器现有 systemd 单元、监听及代理配置、密钥和数据库。商城侧关单同步工具独立部署。
4. 检查 `systemctl is-active litepay`、本机 `http://127.0.0.1:3101` 和配置中公网地址的 `/healthz`、`/readyz`，核对同步心跳、订单与回调。失败时按数据库兼容性回退，勿用快照直接覆盖新交易。
