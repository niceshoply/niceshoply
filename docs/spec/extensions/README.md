# 扩展点规格（`docs/spec/extensions/`）

> 状态：M2 建立（当前目录仅本说明与模板；扩展宿主尚未实现，见任务清单 M2-01）。
> 关联：ADR-013（扩展三层模型与平台数据 API）、ADR-014（主题受限 DSL）、`../niceshoply-shared/contracts/manifests/plugin.schema.json`、`../niceshoply-shared/docs/01-产品与领域/04-插件与主题生态规划.md`、`docs/ai/INDEX.md`。

## 本目录用途

M2 起，每个扩展能力（扩展宿主、OAuth 安装授权、scoped API、Webhook、平台扩展数据 API KV/Records/对象存储、sidecar Supervisor、wasm host、Admin Slot / Storefront 扩展点）在此建立单独的规格文件：

- `<capability>.md` — 功能规格（按 `docs/spec/features/_TEMPLATE.md` 结构）。
- 对应的 UC 规格卡放在 `docs/spec/uc/UC-EXT-*.yaml`，并在 `docs/spec/traceability.yaml` 映射到自动化测试（ADR-017）。

## 已确定的硬边界（ADR-013，实施时不得违反）

1. **三层模型**：`remote`（首选：OAuth 安装授权 + scoped API + Webhook + iframe UI）、`sidecar`（平台监管本地隔离进程）、`wasm`（Rust→WASM 确定性函数，后置）。
2. **无独立数据库 schema**：插件数据只走平台扩展数据 API（KV / Records / 对象存储前缀 `t/{tenant_id}/extensions/{plugin_id}/`），不执行第三方 SQL 迁移，不在宿主进程内加载插件 `.so`。
3. **租户隔离**：所有扩展数据自动绑定 `tenant_id`，插件不可跨租户读写。
4. **Manifest 先行**：扩展包必须符合 `contracts/manifests/plugin.schema.json`，权限、运行时类型、校验和、兼容范围必填。
5. **契约变更走 RFC**：涉及 `contracts/` 的修改先走 `docs/03-AI开发规格包/06-跨仓库变更流程.md`，再更新本目录规格与 `niceshoply/api/internal/extension/` 实现。
6. **市场可选**：主商城支持本地/ZIP/Git/自建 Registry 安装扩展，不依赖 `niceshoply-market`（D-005、B-008）。

## 已交付规格文件

- `extension-host.md` — 扩展宿主 v0.1（Manifest / 生命周期 / OAuth 授权 / 扩展数据 API KV/Records），M2-01a。
- `extension-objects.md` — 扩展对象存储预签名（W11）。
- `sidecar-supervisor.md` — sidecar Supervisor（W12）。
- `extension-webhooks-slots.md` — 扩展 Webhook 订阅生命周期与 Admin Slot（`POST /api/ext/v1/slot-session`、`GET /api/admin/v1/admin-slots`、扩展 Webhook 摘要 API），M2-01b。
- `package-management.md` — 扩展包管理与本地 Registry v0.1（local_dir/ZIP/Git/Registry 来源、确定性打包、摘要与 Ed25519 签名、发布者信任公钥、升级/回滚/版本历史），M2-05（W14）。
- `example-extensions.md` — 可运行示例扩展 `remote-notify`（Remote App 通知渠道）与 `sidecar-fee`（Sidecar 费用函数）、示例测试矩阵与 M2-06 验收映射，W19。

## 相关任务（M2，按波次推进）

- M2-01 扩展宿主与安装/Manifest/扩展数据 API（第一波：remote + Manifest + 扩展数据 API；第二波：Admin Slot 与示例扩展；第三波：sidecar Supervisor；第四波：wasm 探针）。
- 详见 `../niceshoply-shared/docs/04-实施与验收/01-阶段任务清单.md`。
