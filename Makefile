.PHONY: help build run local-init test ui check smoke release clean

help:
	@printf '%s\n' \
		'make build       构建当前平台的网关和两个维护工具到 bin/' \
		'make local-init  首次初始化本地配置和主密钥' \
		'make run         构建并前台运行，按 Ctrl+C 停止' \
		'make ui          重建前端资源' \
		'make test        运行 Go 测试' \
		'make check       校验前端资源、Go 静态检查及测试' \
		'make smoke       使用临时数据库验证二进制和内嵌资源' \
		'make release     打包当前工作区的 Linux amd64 和 arm64 二进制'

build:
	sh ui/check-assets.sh
	mkdir -p bin
	CGO_ENABLED=0 go build -tags=nomsgpack -mod=readonly -trimpath -ldflags="-s -w" -o bin/ . ./cmd/litepay-db ./cmd/litepay-cancel-sync

local-init:
	sh scripts/local_init.sh

run: build
	./bin/litepay -config config.yaml

test:
	go test -tags=nomsgpack ./...

ui:
	@test -x ui/node_modules/.bin/tsx || npm ci --prefix ui --ignore-scripts --no-audit --no-fund
	npm --prefix ui run build

check:
	sh ui/check-assets.sh
	go vet -tags=nomsgpack ./...
	go test -tags=nomsgpack ./...

smoke: build
	sh scripts/test_binary.sh bin

release:
	scripts/build-release --worktree amd64
	scripts/build-release --worktree arm64

clean:
	rm -f bin/litepay bin/litepay-db bin/litepay-cancel-sync
