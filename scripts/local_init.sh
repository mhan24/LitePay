#!/bin/sh
# Prepare the local Docker environment without compiling or pulling an image.
set -eu
umask 077
key_file=.env.litepay-local
check_key_file() {
    if [ ! -f "$key_file" ]; then
        echo "请修复 $key_file 的文件路径。" >&2
        exit 1
    fi
    writable=$(find -L "./$key_file" -prune \( -perm -020 -o -perm -002 \) -print)
    if [ -n "$writable" ]; then
        echo "$key_file 可被其他用户修改，请核对密钥内容并将权限设为 0600 后再启动。" >&2
        exit 1
    fi
    if [ -n "$(find -L "./$key_file" -prune -size +0c \( -perm -040 -o -perm -004 \) -print)" ]; then
        echo "$key_file 可被其他用户读取，建议将密钥文件权限设为 0600。" >&2
    fi
}
if [ -e "$key_file" ] || [ -L "$key_file" ]; then
    check_key_file
    exit 0
fi

model=$(docker compose config --no-env-resolution --format json)
volume=$(printf '%s' "$model" | jq -er '
    .services.litepay.volumes[] as $v
    | select($v.target == "/app/data" and $v.type == "volume")
    | .volumes[$v.source].name | strings | select(length > 0)')
image=$(printf '%s' "$model" | jq -er '.services.litepay.image | strings | select(length > 0)')
volumes=$(docker volume ls --filter "name=$volume" --quiet)
if printf '%s\n' "$volumes" | grep -Fxq -- "$volume"; then
    if ! docker run --rm --pull never --network none --read-only --cap-drop ALL \
        --security-opt no-new-privileges:true \
        --mount "type=volume,src=$volume,dst=/app/data,readonly,volume-nocopy" \
        --entrypoint /bin/sh "$image" -ec \
        'first=$(find /app/data -mindepth 1 -maxdepth 1 -print -quit) && [ -z "$first" ]'; then
        if [ -f "$key_file" ]; then
            check_key_file
            exit 0
        fi
        echo "已有数据卷 $volume 包含文件或暂时无法读取，请恢复 $key_file 或原文件密钥挂载。" >&2
        exit 1
    fi
fi

# Publish a complete private key once, including when two local starts overlap.
tmp=$(mktemp "./$key_file.XXXXXX")
trap 'rm -f "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
printf 'LITEPAY_MASTER_KEY=' > "$tmp"
openssl rand -hex 32 >> "$tmp"
link "$tmp" "$key_file" 2>/dev/null || check_key_file
# Persist the new key before Compose can create a database encrypted with it.
sync
