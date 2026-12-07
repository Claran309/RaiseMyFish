SHELL := /bin/bash
BINARY := fishd
CTL := fishctl
VERSION ?= dev
GOFLAGS := -trimpath
LDFLAGS := -X main.version=$(VERSION)
COMPOSE := docker compose -f deployment/docker-compose.yml

ifeq ($(OS),Windows_NT)
EXE := .exe
else
EXE :=
endif

.PHONY: help build dist run test test-race vet fmt lint migrate-up dev-status clean docker-up docker-down docker-logs docker-migrate

help: ## 显示所有命令
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'

build: ## 构建 fishd 与 fishctl
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o bin/$(BINARY)$(EXE) ./cmd/fishd
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o bin/$(CTL)$(EXE) ./cmd/fishctl

dist: ## 打包 Windows 稳定版（VERSION=v2.0.3-rc.1）
	powershell -NoProfile -ExecutionPolicy Bypass -File scripts/build-dist.ps1 -Version $(VERSION)

run: ## 本地运行
	go run ./cmd/fishd -config config/fishd.toml run

test: ## 全部测试
	go test -timeout 20m ./...

test-race: ## 核心/运行时 race
	go test -timeout 20m -race ./internal/core/... ./internal/runtime/...

vet: ## go vet
	go vet ./...

fmt: ## 格式化
	gofmt -w cmd internal

lint: ## golangci-lint（若已安装）
	golangci-lint run ./...

migrate-up: ## baseline 迁移（需 FISH_REFACTOR_DSN）
	go run ./cmd/fishd -config config/fishd.toml migrate

dev-status: ## 控制面状态
	go run ./cmd/fishctl -config config/fishd.toml status

clean: ## 清理构建产物
	rm -rf bin/

docker-up: ## 构建并启动（首次自动迁移）
	$(COMPOSE) up -d --build

docker-down: ## 停止服务（保留数据卷）
	$(COMPOSE) down

docker-logs: ## 跟随日志
	$(COMPOSE) logs -f fishd

docker-migrate: ## 手动迁移
	$(COMPOSE) run --rm migrate
