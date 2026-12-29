#!/bin/sh
# Initialize only a new local checkout. Never replace existing credentials.
set -eu
umask 077
fail() { echo "$*" >&2; exit 1; }
exists() { [ -e "$1" ] || [ -L "$1" ]; }
tmp=$(mktemp -d ./.litepay-init.XXXXXX)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
if ! exists master.key; then
    if exists config.yaml || exists data || exists .env.litepay-local || [ -n "${LITEPAY_MASTER_KEY:-}${LITEPAY_MASTER_KEY_FILE:-}" ]; then
        exists master.key || fail "发现已有配置、数据或密钥来源，请核对并恢复原主密钥。"
    else
        openssl rand -hex 32 >"$tmp/key"
        link "$tmp/key" master.key 2>/dev/null || exists master.key || fail "无法创建 master.key。"
    fi
fi
private_file() {
    [ -f "$1" ] && [ ! -L "$1" ] && [ -s "$1" ] &&
        [ -n "$(find "$1" -prune \( -perm 0400 -o -perm 0600 \) -print)" ]
}
private_file ./master.key || fail "请恢复非空且权限为 0400 或 0600 的 master.key 普通文件。"
if ! exists config.yaml; then
    cat config.example.yaml >"$tmp/config"
    link "$tmp/config" config.yaml 2>/dev/null || exists config.yaml || fail "无法创建 config.yaml。"
fi
private_file ./config.yaml || fail "请检查 config.yaml 文件及权限（0400 或 0600）。"
