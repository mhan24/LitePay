BINARY=litepay
CONFIG=config.yaml

.PHONY: build run test tidy clean linux local-init up down

build:
	go build -o $(BINARY) .

run: build
	./$(BINARY) -config $(CONFIG)

test:
	go test ./...

tidy:
	go mod tidy

linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "-s -w" -o dist/$(BINARY)-linux-amd64 .

local-init: .env.litepay-local

# Publish a complete key file once, including when two local starts overlap.
.env.litepay-local:
	@set -eu; umask 077; tmp=$$(mktemp .env.litepay-local.XXXXXX); \
	trap 'rm -f "$$tmp"' EXIT; \
	key=$$(openssl rand -hex 32); \
	printf 'LITEPAY_MASTER_KEY=%s\n' "$$key" > "$$tmp"; \
	ln "$$tmp" "$@" || test -f "$@"

up: local-init
	docker compose up --build -d --wait

down:
	docker compose down

clean:
	rm -f "$(BINARY)" "dist/$(BINARY)-linux-amd64"
