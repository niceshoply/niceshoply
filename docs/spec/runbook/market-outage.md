# Runbook：Market 不可用与市场集成降级

> 关联功能：`niceshoply/docs/spec/features/market-integration.md`（W37 / RFC-2027-008）、`niceshoply-market/docs/spec/features/*`（M5-01/02）；关联端点：`GET /api/admin/v1/market/listings`、`POST /api/admin/v1/themes/market`、`POST /api/admin/v1/extension-packages`（`source_type=market`）；关联任务：TASK-M5-03 / TASK-M4-06。

## 1. 现象与影响

- Market 不可达/超时/5xx/未配置：NiceShoply 的市场代理与市场来源安装返回 **503 `MARKET_UNAVAILABLE`**；Market 返回 404（条目或版本不存在）映射 **404 `MARKET_LISTING_NOT_FOUND`**；checksum 不一致拒绝安装（不产生本地状态变更）。
- **不影响交易与本地安装**：本地 `zip_file` / 上传扩展包、主题 ZIP 上传（`POST /api/admin/v1/themes`）、交易链路均不依赖 Market（Market 为可选上游）。Market 自身不可用只影响浏览/从市场安装/更新。
- 安装失败不会留下半成品：下载与校验在事务外完成，校验通过后才写安装记录/主题版本；失败时幂等占位随事务回滚。

## 2. 诊断步骤

1. 查看 NiceShoply 配置：`MARKET_BASE_URL` 是否配置（为空时市场端点直接 503）；`MARKET_MAX_ARTIFACT_BYTES`（默认 16 MiB）、`MARKET_HTTP_TIMEOUT_SECONDS`（默认 5s）。
2. 探测 Market：`curl -sS {MARKET_BASE_URL}/healthz`、`/readyz`；容器状态 `docker compose -f <market compose> ps`。
3. 调用 `GET /api/admin/v1/market/listings?type=plugin&limit=10`（管理员 JWT）确认错误码与 message；查看 api 日志中的 upstream 超时/连接错误与审计/幂等记录。
4. 安装失败定位：响应错误码（400 checksum/manifest 校验失败、404 条目/版本不存在、503 上游不可用）；必要时在 Market 侧核对条目状态（published）与版本号（SemVer）。
5. 检查制品大小与摘要：与 Market 下载响应头 `X-Market-Checksum`（`sha256:<hex>`）和 ETag 对照；超限会被本地拦截。

## 3. 缓解与恢复

- **Market 短暂故障**：等待恢复；期间请管理员改用本地安装：
  - 扩展：`POST /api/admin/v1/extension-packages` 使用 `source_type=zip_file` 或上传（按既有签名/允许未签名策略）；
  - 主题：`POST /api/admin/v1/themes` 上传主题 ZIP；
  - 已安装的扩展/主题继续运行，更新检查失败不影响运行实例。
- **恢复后**：重新在 Market 浏览并安装；对失败时已被拒绝的请求可直接重试（未写入幂等失败响应）。
- **Market 维护停用**：清空 `MARKET_BASE_URL` 并重启 api（或让上游不可达）→ 市场端点稳定返回 503 `MARKET_UNAVAILABLE`，不会阻塞其它管理操作；前端展示"市场暂不可用，请使用本地安装"。
- **条目/版本异常**（404）：在 Market 运营后台确认条目为 `published`、版本已通过审核；必要时平台管理员下架重新发布。

## 4. 回滚 / Kill Switch

- **Kill Switch**：`MARKET_BASE_URL=""`（未配置）即完全停用市场集成，无需改代码；本地安装路径不受影响。
- **回滚已安装的扩展/主题**：扩展走既有卸载/版本回退接口；主题使用 `POST /api/admin/v1/themes/rollback`（上一版本）或激活指定版本。
- **数据修复**：Market 集成不新增独立表（复用 extension/theme 既有表）；如需清理失败安装记录，按既有扩展安装管理接口处理并留审计。

## 5. 事后复盘与改进

- 记录故障上游、持续时间、受影响操作与是否触发本地回退。
- 改进项候选：admin UI 市场浏览页（当前为 API + 契约，见 `docs/ai/debt.md` 中 Market 集成债务）、Market 可用性指标导出（DEBT-X-001）、制品缓存/CDN 与断点续传。
