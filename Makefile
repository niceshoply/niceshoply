SHELL := /bin/bash
.DEFAULT_GOAL := help

# 本仓库为独立产品仓库 niceshoply（扁平布局：api/ admin/ storefront/ ...）。
# 部署（普通用户）：docker compose -f deploy/compose.yaml --profile deps --profile app --profile web up -d --build
# 开发：verify 自包含（fmt/lint/test-unit/test-integration）；verify-full 额外调用同工作区的共享仓库
#（默认 ../niceshoply-shared，可用 SHARED 覆盖）执行 archcheck / spec-gate / 生成物漂移检查。
SHARED ?= $(abspath ../niceshoply-shared)
COMPOSE := docker compose -f deploy/compose.yaml --env-file deploy/.env

.PHONY: help up up-images down logs verify verify-full test-unit test-integration lint fmt build-web arch traceability contract-lock gen

help:
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*## "}{printf "  %-18s %s\n", $$1, $$2}'

up: ## 部署/更新完整栈（deps + app + web，源码构建；需先 cp deploy/.env.example deploy/.env）
	$(COMPOSE) --profile deps --profile app --profile web up -d --build

up-images: ## 部署/更新完整栈（使用预构建镜像，需设置 NICESHOPLY_IMAGE_PREFIX / NICESHOPLY_VERSION）
	docker compose -f deploy/compose.yaml -f deploy/compose.images.yaml --env-file deploy/.env --profile deps --profile app --profile web up -d

down: ## 停止并移除容器（保留数据卷）
	docker compose -f deploy/compose.yaml --env-file deploy/.env --profile deps --profile app --profile web --profile otel --profile extras down

logs: ## 查看 API/Worker 日志
	docker compose -f deploy/compose.yaml --env-file deploy/.env logs -f api worker

test-unit: ## 单元测试
	cd api && go test ./...

test-integration: ## 集成测试（需要本地 PG：compose deps 或 deploy/compose.yaml 的 postgres）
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

verify: fmt lint test-unit test-integration ## 本产品全量校验（自包含，不需要共享仓库）
	@echo "niceshoply verify: OK"

verify-full: verify contract-lock traceability ## 完整门禁（需共享仓库同级检出）
	@echo "niceshoply verify-full: OK"
