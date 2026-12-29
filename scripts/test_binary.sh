#!/bin/sh
set -eu
umask 077
bin=${1:-bin}
tmp=$(mktemp -d)
cleanup() {
    if [ -n "${pid:-}" ]; then kill "$pid" 2>/dev/null || :; wait "$pid" || :; fi
    if [ "$1" -ne 0 ] && [ -f "$tmp/log" ]; then cat "$tmp/log" >&2; fi
    rm -rf "$tmp"
}
trap 'cleanup "$?"' EXIT
trap 'exit 1' HUP INT TERM
unset LITEPAY_MASTER_KEY LITEPAY_MASTER_KEY_FILE
"$bin/litepay-cancel-sync" --help >/dev/null 2>&1
"$bin/litepay-db" --help >/dev/null 2>&1
sed "s|/var/lib/litepay/litepay.db|$tmp/test.db|" config.production.yaml >"$tmp/empty.yaml"
if "$bin/litepay" -config "$tmp/empty.yaml" >"$tmp/log" 2>&1; then exit 1; fi
grep -q 'production 模式要求 HTTPS' "$tmp/log"
sed -e 's/127.0.0.1:8080/127.0.0.1:0/' -e 's|base_url: ""|base_url: "https://pay.example.com"|' \
    -e 's/notify_hosts: \[\]/notify_hosts: ["shop.example.com"]/' "$tmp/empty.yaml" >"$tmp/config.yaml"
openssl rand -hex 32 >"$tmp/master.key"
chmod 400 "$tmp/master.key"
LITEPAY_MASTER_KEY_FILE="$tmp/master.key" "$bin/litepay" -config "$tmp/config.yaml" >"$tmp/log" 2>&1 &
pid=$!
fetch() { curl --noproxy '*' --max-time 3 -fsS "http://$addr/$1"; }
i=0
while :; do
    kill -0 "$pid"
    addr=$(sed -n 's/.*addr=\(127\.0\.0\.1:[0-9]*\).*/\1/p' "$tmp/log" | head -1)
    if [ -n "$addr" ] && fetch healthz >"$tmp/health"; then break; fi
    i=$((i+1))
    [ "$i" -lt 150 ] || exit 1
    sleep .1
done
grep -q '"ok":true' "$tmp/health"
if command -v sha256sum >/dev/null; then set -- sha256sum; else set -- shasum -a 256; fi
for ext in css js; do
    hash=$(awk -v file="internal/server/static/app/app.$ext" '$2 == file {print $1}' ui/assets.sha256)
    fetch "assets/app/app-$(printf '%.20s' "$hash").$ext" >"$tmp/asset"
    [ "$("$@" "$tmp/asset" | cut -d' ' -f1)" = "$hash" ]
done
kill -TERM "$pid"
wait "$pid"
pid=
"$bin/litepay-db" backup --database "$tmp/test.db" --output "$tmp/backup.db"
"$bin/litepay-db" check --database "$tmp/backup.db"
"$bin/litepay-db" restore --database "$tmp/backup.db" --output "$tmp/restored.db"
echo 'PASS: production configuration, health, assets, shutdown, SQLite backup and restore'
