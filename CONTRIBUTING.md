# 参与贡献 NiceShoply（CONTRIBUTING）

感谢你关注 NiceShoply！本仓库（`niceshoply`，主商城：Go API + Next.js 前台/管理后台 + 自托管部署）以 Apache License 2.0 开源，欢迎缺陷修复、功能改进、文档完善与测试补充。

参与本项目即表示你同意遵守 [行为准则（CODE_OF_CONDUCT.md）](CODE_OF_CONDUCT.md)；**安全漏洞请勿通过公开 Issue/PR 提交**，请按 [安全披露（SECURITY.md）](SECURITY.md) 私下报告。

## 1. 本地开发环境

| 工具 | 要求 | 说明 |
|---|---|---|
| Go | 1.26+ | 以 `api/go.mod`（`go 1.26.0`）为准；CI 使用 `actions/setup-go` 读取 `api/go.mod` |
| Node.js | 24+ | CI 使用 Node 24；`pnpm -C admin` / `pnpm -C storefront` |
| pnpm | 与 `pnpm-lock.yaml` 兼容 | CI 通过 `corepack enable` 启用；本机验证使用 pnpm 12.x |
| Docker + Docker Compose v2 | 推荐 | 自托管部署与本地依赖服务（PostgreSQL / Redis）；仅做前端或纯函数改动可不装 |
| Git | 任意近期版本 | 提交必须带 DCO `Signed-off-by` |

> 说明：仓库根 `.tool-versions` 记录了 `golang 1.25.0 / nodejs 24.0.0 / pnpm 10.0.0 / rust 1.85.0` 的历史基线；如与 `api/go.mod`、`package.json` 或 CI 不一致，以 `api/go.mod` 和 `.github/workflows/niceshoply.yml` 为准，并在 Issue/PR 中指出。

### 初始化

```bash
git clone <本仓库地址> niceshoply
cd niceshoply

# 前端依赖（admin / storefront）
corepack enable
pnpm install --frozen-lockfile

# Go 依赖
cd api && go mod download && cd ..

# 本地依赖服务（PostgreSQL / Redis；集成测试需要）
cp deploy/.env.example deploy/.env   # 按需修改本地配置（勿提交 deploy/.env）
docker compose -f deploy/compose.yaml --profile deps up -d
```

部署与自托管完整步骤见 [README.md](README.md)（一条命令：`docker compose -f deploy/compose.yaml --profile deps --profile app --profile web up -d --build`）。

## 2. 构建与测试命令

| 目的 | 命令 |
|---|---|
| Go 单元测试 | `make test-unit`（`cd api && go test ./...`） |
| Go 集成测试（需要 PostgreSQL） | `make test-integration`（`cd api && go test -tags=integration ./...`；可用 `TEST_DATABASE_URL` 覆盖默认连接） |
| Go 格式 / 静态检查 | `make fmt`（`gofmt -l .` 必须无输出）、`make lint`（`go vet ./...`；CI 另跑 `golangci-lint`，本地可用 `golangci-lint run ./...`，需自行安装） |
| 前端类型检查 | `pnpm -C admin typecheck`、`pnpm -C storefront typecheck` |
| 前端构建 | `pnpm -C admin build`、`pnpm -C storefront build`（或 `make build-web`） |
| 前端测试 | `pnpm -C storefront test`（vitest）、`pnpm -C admin test`（`tsc` + `node --test`） |
| 自包含全量校验 | `make verify`（`fmt` + `lint` + `test-unit` + `test-integration`） |
| 完整门禁（需同级 `../niceshoply-shared`） | `make verify-full`（`verify` + `contract-lock` + `traceability`；另可用 `make arch`） |
| 契约生成（需共享仓库，勿手改生成物） | `make gen`（生成 `api/internal/gen/`；生成后不要手工修改） |

CI（[`.github/workflows/niceshoply.yml`](.github/workflows/niceshoply.yml)）在 PR 上执行：`go vet`、`golangci-lint`、`go test -race ./...`、`go test -tags=integration -race ./...`、`pnpm install --frozen-lockfile`、`pnpm -C admin typecheck && pnpm -C admin build`、`pnpm -C storefront typecheck && pnpm -C storefront build`，以及安全 job（gitleaks、govulncheck、trivy）。

## 3. 代码风格与工程约束

- **Go**：遵循 `gofmt` 与 `go vet`；遵守 `api/.golangci.yml`。模块化单体布局 `api/internal/<module>/{domain,app,http}`：禁止跨模块导入 `http`/`domain`；跨模块只允许导入 `app`/`events`（`server` 为组合根例外）。
- **多租户**：所有业务表、查询、缓存 key、事件、审计字段必须带 `tenant_id`（ADR-012，默认租户常量）；对外 API 不暴露 `tenant_id`。
- **领域约定**：金额使用最小单位整数 + 币种；时间使用 UTC；主键 UUIDv7；写操作必须幂等；库存使用原子条件更新；事务内不得同步调用外部 HTTP。
- **TypeScript / Next.js**：`tsc --noEmit` 必须通过；沿用 `admin/`、`storefront/` 现有组件与样式约定；主题相关改动遵循受限 DSL 规则（ADR-014，主题是数据不是代码）。
- **生成物与契约**：不得手改 `api/internal/gen/`、`contracts`（位于 `niceshoply-shared`）或测试夹具中的期望值来让测试变绿；架构、契约、安全边界变更须先走 RFC/ADR（见 §5）。
- **测试**：行为变更应有对应测试；不得删除/削弱既有断言或伪造测试结果；新增用例尽量映射到需求 ID/UC（`REQ-*` / `UC-*`）。
- **禁止提交**：密钥、Token、真实个人数据或未脱敏日志；本地 `.env`、构建产物（`node_modules/`、`.next/` 等）。配置模板使用 `.env.example`。

## 4. 提交规范（Conventional Commits + DCO）

### 4.1 提交信息

采用 [Conventional Commits](https://www.conventionalcommits.org/) 风格：

```text
<type>(<scope>): <简要说明>

<可选正文：为什么改、改了什么、注意事项>

Refs: #123
Signed-off-by: Your Real Name <you@example.com>
```

- `type`：`feat`、`fix`、`docs`、`test`、`refactor`、`perf`、`chore`、`ci`、`build`、`revert`。
- `scope` 建议：`api`、`admin`、`storefront`、`deploy`、`docs`、`ci`（可省略）。
- 破坏性变更使用 `!`（如 `feat(api)!: ...`）并在正文 footer 写明 `BREAKING CHANGE: ...` 与迁移方式。
- 关联 Issue/需求 ID 写在 footer（如 `Closes #42`、`Refs: REQ-NICESHOPLY-001`）。

### 4.2 DCO（Developer Certificate of Origin）

本项目采用 **DCO**（不要求签署独立 CLA）。每次提交都必须包含与提交者身份一致的 `Signed-off-by` 行：

```bash
git commit -s -m "fix(api): ..."
# 或对已有提交补签：
git commit --amend -s
git rebase --signoff <base>
```

`Signed-off-by` 表示你确认有权提交该贡献并同意 [Developer Certificate of Origin 1.1](https://developercertificate.org/)（贡献来源合法、许可证兼容）。请使用真实姓名与邮箱；缺少 `Signed-off-by` 的 PR 需补签后才能合并。

## 5. Pull Request 流程

1. **开 Issue 讨论**（或关联已有 Issue）：缺陷使用 Bug 模板，功能建议使用 Feature 模板；安全漏洞走私密渠道（`SECURITY.md`）。
2. **从 `main` 创建分支**开发，保持小而聚焦的 PR（避免混杂无关重构/格式化）。
3. **填写 PR 模板**（[`.github/PULL_REQUEST_TEMPLATE.md`](.github/PULL_REQUEST_TEMPLATE.md)）：变更摘要、关联 Issue/需求 ID、ADR/RFC、**测试证据**（实际执行的命令与输出或 CI 链接）、兼容影响、DCO 与许可证勾选。
4. **架构/契约/安全变更**：跨系统契约、架构约束、租户/权限/支付安全相关变更必须先有 ADR/RFC（RFC 模板位于共享仓库 `niceshoply-shared/docs/04-实施与验收/templates/RFC模板.md`、ADR 位于 `niceshoply-shared/docs/04-实施与验收/adr/`）。外部贡献者若无法访问共享仓库，可先在 Issue 中描述提案，由维护者协助走 RFC 流程。
5. **CI 必须全绿**（见 §2；PR 改动路径涉及 `api/**`、`admin/**`、`storefront/**`、`docs/**`、`deploy/**` 时触发 CI）。
6. **评审**：至少一名维护者批准；核心逻辑、安全、契约、部署变更需两名维护者批准。维护者可能要求拆分 PR、补测试或补文档。
7. **合并**：受保护的 `main` 分支禁止直接推送；PR 标题遵循 Conventional Commits；合并时保留 DCO `Signed-off-by`（squash 合并请保留签署信息）。

## 6. 许可证与版权声明

- 本仓库以 [Apache License 2.0](LICENSE) 开源（Copyright 2026 NiceShoply）。
- 根据 Apache License 2.0 第 5 条，你向本项目提交的任何贡献（包括 PR、补丁、代码、文档、素材）均视为按 **Apache-2.0** 授权，除非你在提交时明确另行声明且维护者书面接受。
- 你确认对所提交内容拥有版权或获得合法授权（DCO），不包含不兼容许可证（如 GPL/copyleft、来源不明代码/图片/字体/图标）的代码或资产；必要时应提供来源与许可证说明。
- 分发/派生需遵守 Apache-2.0 的保留版权与 NOTICE 要求；代码开源不代表可以随意使用 NiceShoply 名称、Logo、域名或官方认证标识（品牌与商标使用规则另行规定）。
- 闭源仓库（`niceshoply-shared` 等）的代码不得复制到本仓库，除非版权人同意并调整许可。

## 7. 其他

- 文档与注释使用中文；面向外部用户的 README 保持可读、及时更新。
- 提交即代表你同意项目的 [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md)。
- 有疑问？通过 Issue 模板提问或联系维护者（联系方式占位：维护者在仓库公开后补充）。
