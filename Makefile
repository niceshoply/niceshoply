SHELL := /bin/bash
.DEFAULT_GOAL := help

.PHONY: help verify test-unit test-integration lint fmt contract-lock

help:
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*## "}{printf "  %-18s %s\n", $$1, $$2}'

test-unit: ## 单元测试
	cd api && go test ./...

test-integration: ## 集成测试（需要本地 PG/Redis：deploy/compose.yaml）
	cd api && go test -tags=integration ./...

lint: ## 静态检查
	cd api && go vet ./...

fmt: ## 格式检查
	cd api && test -z "$$(gofmt -l .)"

contract-lock: ## 校验 contracts.lock 与 contracts 版本一致
	cd .. && (cd tools/archcheck && go run . ../../)

verify: fmt lint test-unit test-integration contract-lock ## 本产品全量校验
	@echo "niceshoply verify: OK"
