BINARY=litepay

.PHONY: help run test tidy clean local-init up down

help:
	@printf '%s\n' 'make up    启动已有 Docker 镜像' 'make run   在前台运行已有镜像' 'make down  停止本地容器'

test:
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
