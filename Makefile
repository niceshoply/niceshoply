SHELL := /bin/bash
.DEFAULT_GOAL := help

# 本仓库为独立产品仓库 niceshoply（扁平布局：api/ admin/ storefront/ ...）。
# 契约生成、架构检查（archcheck）、规格追踪（spec-gate）由同工作区的共享仓库提供，
# 默认路径 ../niceshoply-shared，可用 SHARED 覆盖：
#   make verify SHARED=/path/to/niceshoply-shared
SHARED ?= $(abspath ../niceshoply-shared)

.PHONY: help verify test-unit test-integration lint fmt build-web arch traceability contract-lock gen

help:
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*## "}{printf "  %-18s %s\n", $$1, $$2}'

test-unit: ## 单元测试
	cd api && go test ./...

test-integration: ## 集成测试（需要本地 PG：docker compose -f deploy/compose.yaml up -d 或工作区共享 deploy/compose.yaml）
	cd api && go test -tags=integration ./...

lint: ## 静态检查
	cd api && go vet ./...

fmt: ## 格式检查
	cd api && test -z "$$(gofmt -l .)"

build-web: ## 构建 admin 与 storefront（需先 pnpm install）
	pnpm -C admin build && pnpm -C storefront build

arch: ## 架构约束检查（调用共享仓库 tools/archcheck）
	@test -d "$(SHARED)/tools/archcheck" || { echo "未找到共享仓库 $(SHARED)（可用 SHARED=... 指定）" >&2; exit 1; }
	cd "$(SHARED)/tools/archcheck" && go run . ../..

traceability: ## 规格追踪门禁（调用共享仓库 tools/spec-gate）
	@test -d "$(SHARED)/tools/spec-gate" || { echo "未找到共享仓库 $(SHARED)（可用 SHARED=... 指定）" >&2; exit 1; }
	cd "$(SHARED)/tools/spec-gate" && go run . ../..

contract-lock: arch ## 校验 contracts.lock 与共享契约版本一致

gen: ## 从共享仓库 contracts 重新生成 api/internal/gen（写入本仓库）
	@test -d "$(SHARED)/tools/gen" || { echo "未找到共享仓库 $(SHARED)（可用 SHARED=... 指定）" >&2; exit 1; }
	bash "$(SHARED)/tools/gen/gen.sh"

verify: fmt lint test-unit test-integration contract-lock traceability ## 本产品全量校验（需共享仓库同级检出）
	@echo "niceshoply verify: OK"
