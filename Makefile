BINARY=litepay

.PHONY: help run test ui check tidy clean local-init up down

help:
	@printf '%s\n' \
		'make up           启动已有 Docker 镜像' \
		'make run          在前台运行已有镜像' \
		'make down         停止本地容器' \
		'make ui           从 ui/templates 生成 Go 模板和 CSS' \
		'make test         运行 Go 测试' \
		'make check        运行 go vet 和 go test'

test:
	go test ./...

ui:
	@test -x ui/node_modules/.bin/tsx || npm ci --prefix ui --ignore-scripts --offline --no-audit --no-fund
	npm --prefix ui run build

check:
	go vet ./...
	go test ./...

tidy:
	go mod tidy

local-init:
	@sh scripts/local_init.sh

up: local-init
	docker compose up --no-build --pull never -d --wait

run: local-init
	docker compose up --no-build --pull never

down:
	docker compose down

clean:
	rm -f "$(BINARY)" "dist/$(BINARY)-linux-amd64"
