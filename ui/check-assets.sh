#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
if command -v sha256sum >/dev/null 2>&1; then
    set -- sha256sum
else
    set -- shasum -a 256
fi

# Check the complete path list first. A truncated manifest or a duplicated
# entry can otherwise silently omit one of the inputs or the bundle itself.
export LC_ALL=C
sources=$(find ui/src -type f \( -name '*.ts' -o -name '*.tsx' -o -name '*.css' \) -print)
expected=$(printf '%s\n' ui/build.ts ui/package.json ui/package-lock.json ui/tsconfig.json \
    "$sources" internal/server/static/app/app.js internal/server/static/app/app.css | sort)
if [ ! -f ui/assets.sha256 ] || [ "$(cut -c 67- ui/assets.sha256 | sort)" != "$expected" ] ||
    ! "$@" -c ui/assets.sha256 >/dev/null; then
    echo '前端源码和嵌入资源不一致，请运行 make ui 并提交构建产物和 ui/assets.sha256。' >&2
    exit 1
fi
