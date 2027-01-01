# NiceShoply

NiceShoply 是一个**免费、开源的电商主商城**（Go 后端 + Next.js 前台/管理后台）：商品、购物车、下单、库存、沙箱支付、发货、退款、特性开关一应俱全。
代码全部在本仓库中，**部署只需要 Docker**，不需要安装 Go/Node，也不需要二次开发——`git clone`（或下载压缩包）后一条命令即可启动。

## 一键部署（Docker）

前置条件：已安装 Docker（包含 Docker Compose v2），建议 2 核 4G 内存以上。

```bash
git clone <本仓库地址> niceshoply
cd niceshoply

# 1. 生成部署配置，并按下面说明修改
cp deploy/.env.example deploy/.env

# 2. 启动（首次会自动构建镜像 → 建表迁移 → 初始化管理员与示例数据 → 启动 API/Worker/前台/后台）
docker compose -f deploy/compose.yaml --profile deps --profile app --profile web up -d --build
```

启动完成后：

| 入口 | 默认地址 | 说明 |
|---|---|---|
| 商城前台 | http://服务器IP:3000 | 顾客浏览/注册/加购/下单/查看订单 |
| 管理后台 | http://服务器IP:3001 | 商品/订单/发货/退款/特性开关；账号为 `.env` 中 `SEED_ADMIN_EMAIL` / `SEED_ADMIN_PASSWORD` |
| API | http://服务器IP:8080 | 前端/App/小程序调用的公开与管理接口；`/healthz`、`/readyz`、`/metrics` |

> 首次启动需要构建镜像和初始化数据，通常 2～5 分钟；可执行
> `docker compose -f deploy/compose.yaml --profile deps --profile app --profile web logs -f api` 观察进度。

### 必须修改的配置（`deploy/.env`）

若通过服务器 IP 或域名访问（而非只在本机使用），启动前请把以下项里的 `localhost` 改成实际地址，并修改所有密码/密钥：

| 变量 | 说明 | 示例 |
|---|---|---|
| `PUBLIC_API_URL` | 浏览器/手机能访问到的 API 地址（会内联进前端构建，改动后需重新 `--build`） | `http://192.168.1.10:8080` 或 `https://api.example.com` |
| `STOREFRONT_URL` / `ADMIN_URL` | 前台/后台对外地址 | `http://192.168.1.10:3000` / `http://192.168.1.10:3001` |
| `CORS_ALLOWED_ORIGINS` | 允许跨域的前端来源（逗号分隔，需与上面一致） | `http://192.168.1.10:3000,http://192.168.1.10:3001` |
| `SEED_OIDC_REDIRECT_URIS` | OIDC 登录回调地址（`STOREFRONT_URL` + `/auth/callback`，逗号分隔） | `http://192.168.1.10:3000/auth/callback` |
| `POSTGRES_PASSWORD` | 数据库密码（建议只用字母数字） | 随机强密码 |
| `JWT_SECRET` | 管理端令牌签名密钥 | `openssl rand -hex 32` 生成 |
| `PAYMENT_SANDBOX_SECRET` | 沙箱支付回调签名密钥 | `openssl rand -hex 32` 生成 |
| `SEED_ADMIN_EMAIL` / `SEED_ADMIN_PASSWORD` | 初始超级管理员（**仅首次初始化时写入**，请启动前设置好） | `admin@example.com` / 强密码 |

其它可选：`API_PORT`、`STOREFRONT_PORT`、`ADMIN_PORT`、`POSTGRES_PORT`、`REDIS_PORT`（默认 8080/3000/3001/5432/6379）；
`OTEL_EXPORTER_OTLP_ENDPOINT`（启用 `--profile otel` 时设为 `http://otel-collector:4318`）。

### 常用操作

```bash
# 仅部署后端 API（自有前端 / App / 小程序接入）：去掉 --profile web
docker compose -f deploy/compose.yaml --profile deps --profile app up -d --build

# 停止（保留数据）
docker compose -f deploy/compose.yaml --profile deps --profile app --profile web down

# 查看日志
docker compose -f deploy/compose.yaml --profile deps --profile app --profile web logs -f api worker

# 更新到新版本后重新部署（自动执行增量迁移与种子同步）
git pull && docker compose -f deploy/compose.yaml --profile deps --profile app --profile web up -d --build

# 备份数据库
docker compose -f deploy/compose.yaml --profile deps exec postgres pg_dump -U niceshoply niceshoply > backup-$(date +%F).sql

# 恢复数据库（先停止 api/worker）
docker compose -f deploy/compose.yaml --profile deps --profile app --profile web stop api worker
docker compose -f deploy/compose.yaml --profile deps exec -T postgres psql -U niceshoply -d niceshoply < backup-2026-01-01.sql
docker compose -f deploy/compose.yaml --profile deps --profile app --profile web start api worker

# 彻底卸载（含删除数据库/Redis 数据卷，谨慎）
docker compose -f deploy/compose.yaml --profile deps --profile app --profile web down -v
```

### 使用预构建镜像（免本机编译）

本仓库在推送 `v*` tag 时会通过 `.github/workflows/release.yml` 发布镜像到 GHCR（`ghcr.io/<owner>/niceshoply-api|niceshoply-storefront|niceshoply-admin`）。
在 `deploy/.env` 设置 `NICESHOPLY_IMAGE_PREFIX=ghcr.io/<owner>` 与 `NICESHOPLY_VERSION=<版本号>` 后：

```bash
docker compose -f deploy/compose.yaml -f deploy/compose.images.yaml \
  --profile deps --profile app --profile web up -d
```

低配服务器或不想在本机编译时使用；想审计源码/自行修改时用上面的默认源码构建方式即可。

### 常见问题

- **端口被占用**：修改 `deploy/.env` 的 `API_PORT` / `STOREFRONT_PORT` / `ADMIN_PORT` / `POSTGRES_PORT` / `REDIS_PORT` 后重新 `up -d`。
- **前台能打开但数据加载失败**：`PUBLIC_API_URL` 必须填浏览器实际能访问的 API 地址；修改后需要重新构建前端（`up -d --build`）。
- **OIDC（第三方登录）回调报错**：`SEED_OIDC_REDIRECT_URIS` 必须等于 `STOREFRONT_URL + /auth/callback`；修改后执行一次 `up -d`（`seed` 会同步回调地址）。
- **改了 `SEED_ADMIN_PASSWORD` 但登录密码没变**：种子只在首次初始化时创建管理员；如忘记密码，可在初始化前设置好 `.env`，或清空数据卷重新初始化（会丢失数据）。
- **公网部署安全建议**：使用 Nginx/Caddy 等反向代理提供 HTTPS；修改 `.env` 中全部默认密钥；PostgreSQL/Redis 默认只绑定 `127.0.0.1`，不要暴露到公网；定期备份数据库。
- **数据存储**：PostgreSQL 数据在 Docker 卷 `pgdata`、Redis 在 `redisdata`（`docker compose ... down` 不会删除卷）。

## 功能范围（0.1.0）

商品与 SKU、类型化属性、选项（含自由文本）、多语言、分类、内容页；游客/会员购物车与合并、服务端计价；幂等下单、订单快照、原子库存预占与防超卖、超时自动取消；沙箱支付与回调验签；后台发货、确认收货、未支付取消、全额/部分退款；租户字段预留；特性开关；管理后台。
当前支付为**沙箱网关**（不接真实支付渠道）；扩展宿主/包管理/主题生态 v0.1 已交付（见 `CHANGELOG.md` 与 `docs/spec/extensions/`、`docs/spec/features/theme-runtime.md`），真实支付网关在后续版本提供。
管理后台提供 **MCP 网关**（`POST /api/admin/v1/mcp`，JSON-RPC 2.0 无状态 Streamable HTTP，RFC-2027-012）：复用管理员 Bearer JWT 与既有 RBAC 权限点，暴露 12 个工具（6 只读 + 6 写；写工具必须 `confirm: true`，并复用既有应用服务、审计日志与幂等键），`GET`/`DELETE` 返回 405；详见 `docs/spec/features/admin-mcp.md` 与契约 `../niceshoply-shared/contracts/mcp/niceshoply-admin-mcp-v1.yaml`。

## 目录结构

```text
api/              Go 模块 niceshoply/api：cmd/{api,worker,migrate,seed,sandbox-pay}、internal/、migrations/、tests/
admin/            管理后台（Next.js，左侧固定侧栏导航 + 右侧满宽内容区）
storefront/       默认商城前台（Next.js，内置 Aurelle 默认主题 + 主题组件 registry 与 Theme Renderer）
deploy/           自托管部署：compose.yaml、compose.images.yaml、otel-collector.yaml、.env.example
docs/spec/        产品 UC 规格卡、traceability、特性开关登记；docs/ai/ 为 AI 开发规则与技术债
tests/            parity/契约夹具；e2e/ 为浏览器端 E2E 预留
```

## 开发

需要 Go 1.26+、Node 24+、pnpm 12+；本地集成测试需要 PostgreSQL（可用 `docker compose -f deploy/compose.yaml --profile deps up -d` 启动依赖）。

```bash
make test-unit            # Go 单元测试
make test-integration     # 集成测试（需要 PostgreSQL；默认连接 localhost:55433 可用 TEST_DATABASE_URL 覆盖）
make lint fmt             # go vet / gofmt
make build-web            # 构建 admin 与 storefront（先 pnpm install）
make verify               # 自包含校验：fmt + lint + test-unit + test-integration

pnpm --filter @niceshoply/admin dev      # 管理后台开发（:3001）
pnpm --filter @niceshoply/storefront dev # 前台开发（:3000）
```

契约生成（`make gen`）、架构检查（`make arch`）、规格追踪（`make traceability`）与 `make verify-full` 依赖同工作区的开发共享仓库 `../niceshoply-shared`（`contracts/`、`tools/`、规划文档），**部署与日常构建不需要它**。

## 可选集成与运维

主商城**不依赖** Market 与 Network 即可独立运行；两项集成都默认关闭/未配置，失败不影响交易：

| 集成 | 配置（`deploy/.env`） | 说明 |
|---|---|---|
| Market（插件/主题在线安装来源） | `MARKET_BASE_URL`（空=未配置；生产环境必须 `https://`，非生产允许 `http://`/`https://`）、`MARKET_MAX_ARTIFACT_BYTES`、`MARKET_HTTP_TIMEOUT_SECONDS`、`MARKET_DOWNLOAD_TIMEOUT_SECONDS`（默认 `max(30, MARKET_HTTP_TIMEOUT_SECONDS)`） | 配置后扩展包安装/升级支持 `source_type=market`、主题支持 `POST /api/admin/v1/themes/market`、管理 API 提供 `GET /api/admin/v1/market/listings` 只读浏览；管理后台新增「应用市场」页（`/market`：按类型/关键词浏览、主题市场安装、跳转扩展安装预填）与扩展页 `market` 来源、主题页「从市场安装主题」表单（见 `docs/spec/features/admin-market-network-ui.md`）；Market 不可用时返回 503 `MARKET_UNAVAILABLE`，本地/ZIP/Git/Registry 来源不受影响。见 `docs/spec/features/market-integration.md`。 |
| Network Connector（出站同步商品到开放连接网络） | `NETWORK_CONNECTOR_ENABLED=false`、`NETWORK_CONNECTOR_SECRET_KEY`（base64 32 字节）、`NETWORK_CONNECTOR_NETWORK_ADMIN_TOKEN`、`NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS`/`NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS`（默认 5/300）、`STOREFRONT_PUBLIC_URL` 等 | 默认关闭；启用后仍需管理员通过 `/api/admin/v1/network-connector/connect` 授权绑定才开始出站心跳/Feed/事件同步；管理后台新增「网络连接」页（`/network-connector`：状态查看、连接、立即同步、断开）。见 `docs/spec/features/network-connector.md`。 |
| 邮件通知（SMTP） | `SMTP_HOST`（空=不发送）、`SMTP_PORT`、`SMTP_USERNAME`、`SMTP_PASSWORD`、`SMTP_FROM`、`NOTIFICATION_RETENTION_DAYS`（默认 90，`<=0` 禁用清理） | 终态通知（sent/failed/skipped）写审计（不含邮箱/正文等 PII）；Worker 每轮分批清理超过保留期的终态通知（`pending` 永不删除，按租户过滤）。 |

对象存储：`S3_ENDPOINT` 与 `S3_BUCKET` 同时配置时，扩展对象、主题包与媒体库统一经 S3 兼容存储（未配置时分别回退本地目录/`MEDIA_ROOT`）；仅配置其一时 API/worker 启动校验失败并退出，避免半配置静默回退。媒体库前台上传上限由 `MEDIA_MAX_BYTES` 经 admin 构建参数 `NEXT_PUBLIC_MEDIA_MAX_BYTES` 注入（默认 10 MiB，修改后需重建 admin 镜像）。

运维资料：`deploy/observability/`（Prometheus 告警规则 + Grafana 看板，基于 API `/metrics`）、`docs/spec/runbook/`（备份恢复、发布回滚、Network 降级、Market 故障）。

## 许可证

本仓库以 [Apache License 2.0](LICENSE) 开源（Copyright 2026 NiceShoply）。

## 治理与发布

- 参与贡献：[CONTRIBUTING.md](CONTRIBUTING.md)
- 安全披露：[SECURITY.md](SECURITY.md)（请勿通过公开 Issue 提交安全漏洞）
- 行为准则：[CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md)
- 许可证：[Apache License 2.0](LICENSE)
- 发布：镜像与制品由推送 `v*` tag 的 [`.github/workflows/release.yml`](.github/workflows/release.yml) 发布（含 SBOM、`SHA256SUMS` 与 provenance attestation）；发布检查清单与 SBOM/校验和/签名工具位于共享仓库 `niceshoply-shared/tools/release/`（`RELEASE_CHECKLIST.md`、`sbom.sh`、`checksums.sh`）。
