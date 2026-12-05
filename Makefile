BINARY=litepay

.PHONY: help run test ui check-ui check-copywriting check-visual check tidy clean local-init up down

help:
	@printf '%s\n' \
		'make up           启动已有 Docker 镜像' \
		'make run          在前台运行已有镜像' \
		'make down         停止本地容器' \
		'make ui           从 ui/templates 生成 Go 模板和 CSS' \
		'make check        检查生成物、文案和 Go 代码' \
		'make check-visual 运行浏览器验收并截图（Chrome 或 CHROME_BIN）'

test:
	go test ./...

ui:
	@test -x ui/node_modules/.bin/tsx || npm ci --prefix ui --ignore-scripts --offline --no-audit --no-fund
	npm --prefix ui run build

check-ui:
	@test -x ui/node_modules/.bin/tsx || npm ci --prefix ui --ignore-scripts --offline --no-audit --no-fund
	npm --prefix ui run check

check-copywriting:
	python3 -m unittest discover -s scripts -p 'test_copywriting.py'
	./scripts/check-copywriting

check-visual: check-ui
	./scripts/check-visual

check: check-ui check-copywriting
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
