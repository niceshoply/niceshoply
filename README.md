# niceshoply

NiceShoply 主商城（交易事实源与平台核心）：Go 模块化单体 API + Worker、Next.js 默认 Web 商城（storefront）与管理后台（admin）。
本仓库是独立产品仓库，目录为扁平布局；契约、SDK、检查工具与规划文档位于同工作区的共享仓库 `../niceshoply-shared`。

## 目录

- `api/` — Go 模块 `niceshoply/api`（`cmd/{api,worker,migrate,seed,sandbox-pay}`、`internal/<module>`、`migrations/`、`tests/integration/`）
- `admin/` — 管理后台（Next.js）
- `storefront/` — 默认 Web 商城 + 主题组件 registry 骨架（Next.js）
- `docs/spec/`、`docs/ai/` — 产品 UC 规格卡、traceability、flags 登记、AI 规则与技术债
- `deploy/compose.yaml` — 本产品单独开发时的依赖（PG/Redis/RustFS/Mailpit）
- `tests/`、`e2e/` — 契约/parity 夹具与浏览器 E2E 预留目录

## 常用命令

```bash
make test-unit            # cd api && go test ./...
make test-integration     # 需要本地 PG（见 deploy/compose.yaml 或 ../niceshoply-shared/deploy/compose.yaml）
make lint fmt             # go vet / gofmt
make arch traceability    # 调用 ../niceshoply-shared/tools（同工作区检出共享仓库时可用）
make gen                  # 从 ../niceshoply-shared/contracts 重新生成 api/internal/gen
make verify               # 本产品全量校验
pnpm install && make build-web   # 构建 admin 与 storefront
```

工作区布局（8 个独立仓库）：`niceshoply`、`niceshoply-shared`、`niceshoply-app`、`niceshoply-mini-program`、`niceshoply-market`、`niceshoply-network`、`niceshoply-plugin-kit`、`niceshoply-theme-kit`。
规划文档与 ADR 见 `../niceshoply-shared/docs/`。
