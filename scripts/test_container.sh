#!/bin/sh
# Exercise the exact image startup chain with networking disabled and disposable data.
set -eu
image=$(docker image inspect --format '{{.Id}}' "${1:?请指定已加载的 LitePay 镜像}")
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
task_tmp=$(mktemp -d)
keys_volume=
cleanup() {
    for cidfile in "$task_tmp/default.cid" "$task_tmp/configured.cid"; do
        if [ -s "$cidfile" ]; then
            docker rm -fv "$(cat "$cidfile")" >/dev/null 2>&1 || true
        fi
    done
    if [ -n "$keys_volume" ]; then
        docker volume rm "$keys_volume" >/dev/null 2>&1 || true
    fi
    rm -rf "$task_tmp"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
# A release is built from one commit. Keep both fixtures on that revision
# even when the worktree has moved on during the image build.
for path in config.production.yaml ui/assets.sha256; do
    dest="$task_tmp/${path##*/}"
    if [ -n "${2:-}" ]; then
        git -C "$root" show "$2:$path" >"$dest"
    else
        cp "$root/$path" "$dest"
    fi
done
docker run -d --pull never --cidfile "$task_tmp/default.cid" --network none "$image" >/dev/null
default_cid=$(cat "$task_tmp/default.cid")
attempt=0
while [ "$attempt" -lt 15 ] && [ "$(docker inspect -f '{{.State.Running}}' "$default_cid")" = true ]; do
    attempt=$((attempt+1))
    sleep 1
done
if [ "$(docker inspect -f '{{.State.Running}}' "$default_cid")" = true ]; then
    echo 'unconfigured production image unexpectedly stayed running' >&2
    exit 1
fi
[ "$(docker inspect -f '{{.State.ExitCode}}' "$default_cid")" != 0 ]
docker logs "$default_cid" >"$task_tmp/default.log" 2>&1
grep -q 'production 模式要求 HTTPS' "$task_tmp/default.log"
sed -e 's/base_url: ""/base_url: "https:\/\/pay.example.com"/' -e 's/notify_hosts: \[\]/notify_hosts: ["shop.example.com"]/' "$task_tmp/config.production.yaml" >"$task_tmp/config.yaml"
# Stream the fixtures to the daemon. A macOS Docker VM may not share the host's temp directory.
keys_volume=$(docker volume create)
docker run --rm --pull never -i --network none --user 0:0 --entrypoint /bin/sh -v "$keys_volume:/keys" "$image" -ec '
    umask 077
    cat > /keys/config.yaml
    printf "%064d\n" 1 > /keys/master.key
    chown 10001:10001 /keys/config.yaml /keys/master.key
    chmod 400 /keys/config.yaml /keys/master.key
' <"$task_tmp/config.yaml"
# A host proxy must not intercept either loopback health check.
docker run -d --pull never --cidfile "$task_tmp/configured.cid" --network none --read-only --cap-drop ALL --security-opt no-new-privileges:true --tmpfs /tmp:size=16m,mode=1777 --tmpfs /app/data:uid=10001,gid=10001,mode=0700 \
    -e http_proxy=http://127.0.0.1:1 -e HTTP_PROXY=http://127.0.0.1:1 -e no_proxy= -e NO_PROXY= \
    -e LITEPAY_MASTER_KEY_FILE=/run/secrets/master.key -v "$keys_volume:/run/secrets:ro" "$image" -config /run/secrets/config.yaml >/dev/null
cid=$(cat "$task_tmp/configured.cid")
[ "$(docker exec "$cid" id -u)" = 10001 ]
[ "$(docker exec "$cid" id -g)" = 10001 ]
docker exec "$cid" /app/litepay-db --help >/dev/null 2>&1
docker exec "$cid" /app/litepay-cancel-sync --help >/dev/null 2>&1
# JSON preserves numeric values; default Go-template output may use units or scientific notation.
[ "$(docker inspect -f '{{json .Config.Healthcheck.Interval}}' "$cid")" = 30000000000 ]
[ "$(docker inspect -f '{{json .Config.Healthcheck.Timeout}}' "$cid")" = 3000000000 ]
[ "$(docker inspect -f '{{json .Config.Healthcheck.Retries}}' "$cid")" = 3 ]
docker inspect -f '{{json .Config.Healthcheck.Test}}' "$cid" >"$task_tmp/probe.json"
grep -q 'wget' "$task_tmp/probe.json"
grep -q 'http://127.0.0.1:8080/healthz' "$task_tmp/probe.json"
attempt=0
# The first image probe runs after 30 seconds; allow it to finish before asserting healthy.
while :; do
    if docker exec "$cid" wget -Y off -qO- http://127.0.0.1:8080/healthz >"$task_tmp/health.json"; then
        grep -q '"ok":true' "$task_tmp/health.json"
        if [ "$(docker inspect -f '{{.State.Health.Status}}' "$cid")" = healthy ]; then
            break
        fi
    fi
    attempt=$((attempt+1))
    if [ "$attempt" -ge 45 ]; then
        docker logs "$cid"
        exit 1
    fi
    sleep 1
done
for ext in css js; do
    hash=$(awk -v file="internal/server/static/app/app.$ext" '$2 == file {print $1}' "$task_tmp/assets.sha256")
    [ "${#hash}" -eq 64 ]
    asset="/assets/app/app-$(printf '%.20s' "$hash").$ext"
    docker exec "$cid" wget -Y off -qO- "http://127.0.0.1:8080$asset" >"$task_tmp/app.$ext"
    (cd "$task_tmp" && printf '%s  app.%s\n' "$hash" "$ext" | shasum -a 256 -c -)
done
echo 'PASS: default production fails closed; configured UID 10001 image starts, HEALTHCHECK becomes healthy and both embedded assets match'
