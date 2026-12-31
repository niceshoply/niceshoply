# Feature Flag 登记（ADR-016）

> 规则：代码中禁止散落硬编码字符串 key，必须引用 `internal/platform/flags` 常量清单；每个 flag 必须在本表登记；功能全量后 2 个发布周期内清理代码与登记。
> key 格式：`niceshoply.<domain>.<feature>`；默认安全；不得用于控制支付验签、金额/库存计算正确性、鉴权/权限校验。

| key | 用途 | 默认值 | client_visible | owner | 计划移除版本 | 状态 |
|---|---|---|---|---|---|---|
| `niceshoply.storefront.new_nav` | 店铺前台新版导航（`flags.StorefrontNewNav`） | `false` | `true` | storefront | 0.3.0 | 已启用（M1 登记，默认关闭） |
| `niceshoply.catalog.search_v2` | 商品搜索/列表 v2 排序语义（`flags.CatalogSearchV2`）：开启且**未显式传 `sort`** 时，先取最新一页（`newest`）再按本地化名称升序单页返回（`next_cursor` 为空）；显式传 `sort`（`newest`/`price_asc`/`price_desc`/`name_asc`，搜索另支持 `relevance`）时以 `sort` 为准并正常游标分页。同义词/中文分词未在本 flag 内实现（见 DEBT-M2-006/P-008）；测试覆盖 UC-SRCH-004（集成）与 UC-SRCH-002/006（参数解析） | `false` | `true` | catalog | 0.3.0 | 已启用（M1 登记，默认关闭；2026-12-31 明确语义，DEBT-M1-008 关闭） |
| `niceshoply.checkout.express` | 结算页快捷支付入口（`flags.CheckoutExpress`） | `false` | `true` | checkout | 0.3.0 | 已启用（M1 登记，默认关闭） |

## 运行时约定（M1）

- 存储：`platform.feature_flags`（全局）+ `platform.feature_flag_tenant_overrides`（租户覆盖，优先于全局）。
- 评估：`flags.Service.Evaluate` 进程内缓存 30 秒；管理员更新/租户覆盖后立即失效（`Invalidate`）；DB 读取失败回落代码默认值（关闭）；`expires_at` 过期强制关闭。
- 接口：`GET /api/v1/meta/flags`（匿名，仅 `client_visible=true`，只含 `enabled`/`variant`）；`GET /api/admin/v1/feature-flags`、`PUT /api/admin/v1/feature-flags/{key}`（`platform:flags.write`，必填 `reason`，写 `feature_flag.updated` 审计）。
- 测试：UC-FLAG-001～004（见 `docs/spec/uc/UC-FLAG-*.yaml`）。
