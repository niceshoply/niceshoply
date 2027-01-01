# 功能规格：catalog 搜索与筛选（SearchPort + FTS + 价格/属性筛选/排序）

- 需求 ID：`REQ-NICESHOPLY-016`
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：In Progress（实现完成、验证通过，待 lead 审查与 traceability 集成后置 Verified）
- 版本：v0.1
- 负责人/评审人：W2（实现）/ lead（评审）
- 关联契约：`niceshoply-public-v1`（`npm:niceshoply-public-v1` / `niceshoply-public-v1.yaml`）的 `listProducts`（`GET /api/v1/catalog/products`）与 `searchProducts`（`GET /api/v1/catalog/search`）
- 关联 ADR/RFC/TASK：RFC-2027-001、RFC-2027-011（`listProducts` 新增 `handle` 别名过滤）、DEBT-M1-008、ADR-012、ADR-021、P-008

## 1. 背景与目标

- 用户/业务问题：DEBT-M1-008 记录公开商品列表/搜索仅有 `query`/`q` 的 `ILIKE '%q%'` 名称匹配与 `collection` 分类过滤，缺价格区间、属性/选项筛选、排序、PostgreSQL FTS 与 `SearchPort` 抽象，大数据量下 `ILIKE` 全表扫描。
- 本功能目标：
  1. 在 `catalog` 模块内抽象 `SearchPort`（`app/search_port.go`）并提供 PostgreSQL 实现（`app/search_pg.go`），HTTP 层只做参数解析。
  2. 公开列表/搜索支持 `min_price`/`max_price`、`attributes`（精确值/数值区间、同 key OR/跨 key AND、选项含自由文本）、`sort`（`newest`/`price_asc`/`price_desc`/`name_asc`；搜索另有 `relevance`）、游标分页。
  3. 迁移 `20270101000013_catalog_search.sql` 增加 FTS 生成列 + GIN 索引与 SKU 价格索引；`simple` 配置 + 名称 `ILIKE` 回退，保证中文/子串关键词不回归（P-008 未拍板）。
  4. 明确 `catalog.search_v2` 开关语义（未传 `sort` 的搜索按本地化名称单页排序；显式 `sort` 优先并正常分页）。
  5. 全部非法参数返回 400（`apperr` 既有错误码）。
- 成功度量（可观察）：`verify-api.ps1 -Database niceshoply_w2 -Integration` 通过（`UNIT_OK` + `INTEGRATION_OK`）；新增 `TestCatalogSearch*` 6 个集成测试与 9 个单测通过；既有 `catalog_test.go`/`tenant_test.go`/`flags_test.go` 断言不改且通过；`verify-arch.ps1` 通过。

## 2. 非目标

- 不引入外部搜索引擎，不实现中文分词/同义词/拼写纠错（P-008 待拍板；`SearchPort` 预留替换点）。
- 不做多币种换算（`min_price`/`max_price` 直接与 `skus.price_minor` 比较）。
- 不改管理端 API、Extension API、其他模块（orders/cart/payment/…）、storefront/admin。
- 不新增权限点或错误码；不修改既有游标格式（默认 `newest` 仍用旧格式）。
- 不实现租户级选项字典（选项名仍由各商品 `product_options.name` 自由定义）。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 游客/会员 | 调用 `GET /api/v1/catalog/products`、`GET /api/v1/catalog/search`，仅见 `published` 商品，按租户隔离 | 不能查看草稿/下架商品、不能跨租户 |
| 管理员 | 通过既有管理端 API 维护属性定义、分类、商品与选项（本功能不改管理端） | — |
| 开发者 | 通过 `SearchPort` 接口扩展/替换检索实现 | — |
| 节点/插件/主题 | 不适用（公开 HTTP API 消费） | — |

权限点/scope：沿用公开目录端点（无新增 scope）。

## 4. 用户流程与交互

1. 前置条件：租户已创建商品（含多 SKU、多语言翻译、属性值、选项定义）并上架（`status = published`）；分类 `is_published = true`。
2. 主流程：客户端请求 `GET /api/v1/catalog/search?q=<关键词>&min_price=&max_price=&attributes=<key>:<value>&sort=<sort>&limit=&cursor=`（或列表接口 `query` 代替 `q`）→ HTTP 层解析校验 → 应用层结合属性定义解析 `attributes` → `SearchPort.Search` 返回有序商品 ID 与下一页游标 → 逐条加载商品（本地化）→ 返回 `ProductList`。
3. 分支/异常流程：
   - 非法参数 → 400（错误码见 §8）；
   - 游标与 `sort` 不一致 / 畸形 → 400 `VALIDATION_INVALID_FORMAT`；
   - 检索与加载之间商品被下架/删除 → 跳过该商品，不报错；
   - `searchProducts` 缺 `q` 或空白 → 400 `VALIDATION_REQUIRED_FIELD`。
4. 空态/错误态：无命中返回 `items: []`、`next_cursor` 为空；前端错误态呈现 400 的 `details[].field`。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | 仅返回 `status = 'published'` 商品；全部查询带 `tenant_id` 过滤与关联 | REQ-NICESHOPLY-016 / ADR-012 / UC-SRCH-005 |
| R-002 | `min_price`/`max_price`：非负整数（最小货币单位，与 `Money.amount_minor` 一致），闭区间；商品任一 SKU 的 `price_minor ∈ [min_price, max_price]` 即命中；`min_price > max_price` → 400 | RFC-2027-001 §4.1 / UC-SRCH-002 |
| R-003 | `attributes` 项语法 `<key>:<value>` 或 `<key>:<min>..<max>`（区间任一侧可省略，`..` 两侧不得同时为空）；区间仅适用于 `number` 类型属性定义 | RFC-2027-001 §4.1 / UC-SRCH-003、UC-SRCH-006 |
| R-004 | `attributes` 的 key 不区分大小写：优先匹配属性定义 `code`（精确匹配 `product_attributes.value`；number 属性做 `value::numeric` 闭区间）；否则按商品选项名匹配 SKU `option_values` 快照（select 与自由文本 `input` 统一）；未知 key 命中为空不报错 | RFC-2027-001 §4.1、§4.3 |
| R-005 | `attributes` 的精确值区分大小写；同 key 多值 OR；不同 key 之间 AND；同 key 不得混用精确值与区间、不得重复区间；最多 50 项、单项 3..200 字符 | RFC-2027-001 §4.1 / UC-SRCH-003 |
| R-006 | `sort` 取值：列表接口 `newest`（默认）/`price_asc`/`price_desc`/`name_asc`；搜索接口另可 `relevance`；其他值（含列表传 `relevance`）→ 400 | RFC-2027-001 §4.1 / UC-SRCH-004、UC-SRCH-006 |
| R-007 | `newest` = `created_at DESC, id DESC`（与原实现一致，默认）；`price_asc`/`price_desc` 以商品最低 SKU `price_minor` 为键（无 SKU 记 0），同价 `price_asc` 按 `id ASC`、`price_desc` 按 `id DESC`；`name_asc` 按当前 `Accept-Language` 本地化名称升序（回退链同 `domain.PickTranslation`）同名称 `id ASC`；`relevance` 按各语言翻译 `ts_rank` 最大值降序（名称 A > 描述 B > SEO 标题 C），同分按 `created_at DESC, id DESC` | RFC-2027-001 §4.1、§4.3 / UC-SRCH-004 |
| R-008 | 游标分页：默认 `newest` 继续使用旧格式游标 `base64url(RFC3339Nano|uuid)`（完全兼容旧游标）；其他排序使用 `v2.<base64url(JSON{s,k,t,id})>` 并以严格行值比较保证同键值无重复/无遗漏；游标内排序必须与当前请求排序一致，否则 400 `VALIDATION_INVALID_FORMAT`；旧格式游标用于非 `newest` 排序同样 400 | RFC-2027-001 §4.3 / UC-SRCH-004、UC-SRCH-006 |
| R-009 | 关键词：`q`/`query` 命中条件为 `product_translations.search_vector @@ plainto_tsquery('simple', kw) OR name ILIKE '%<escaped kw>%' ESCAPE '\'`（任一语言翻译命中）；`%`、`_`、`\` 转义；关键词按多词 AND 处理（`plainto_tsquery`）；中文整串/子串由 `ILIKE` 名称回退命中 | RFC-2027-001 §4.2、§4.3 / UC-SRCH-001 |
| R-010 | `catalog.search_v2`（`flags.CatalogSearchV2`，默认 `false`）：开启且 `searchProducts` **未显式传 `sort`** 时，按 `newest` 取 `limit` 条后在应用层按当前本地化名称升序返回且 `next_cursor` 为空（单页）；显式传 `sort`（含 `sort=newest`）时以显式排序为准并正常分页；`listProducts` 不受开关影响 | RFC-2027-001 §4.3 / UC-SRCH-004（既有 `UC-FLAG-004`） |
| R-011 | 列表接口 `collection` 过滤保持原语义：商品归属分类 `handle` 匹配且分类 `is_published = true` | 既有行为 / `TestCatalogSearchPriceRangeFilter` |
| R-012 | 列表接口可选 `handle` 参数（别名 URL，RFC-2027-011）：按 `catalog.products.handle` 精确过滤（`p.handle = $n` 参数化绑定），与 `tenant_id`、`status = 'published'` 及 `query`/`collection`/价格/属性等条件 AND 组合；命中 0 或 1 条，未知/草稿/下架/他租户 handle 返回空列表（`items: []`、`next_cursor` 为空，不泄露存在性）；空值不过滤；非空但不满足 `^[a-z0-9]+(?:-[a-z0-9]+)*$` 或长度 >120（含首尾空格）→ 400 `VALIDATION_FAILED`（字段 `handle`）；`searchProducts` 不读取该参数 | RFC-2027-011 §4.1–§4.2 / UC-SRCH-007 |

## 6. 状态机与生命周期

不适用（只读检索，无状态变更）。

## 7. 数据模型

- 新增/修改实体与字段（所有表含 `tenant_id UUID NOT NULL`，唯一约束首列 `tenant_id`，ADR-012；本迁移不新增表）：
  - `catalog.product_translations.search_vector tsvector GENERATED ALWAYS AS (setweight(to_tsvector('simple', coalesce(name,'')),'A') || setweight(to_tsvector('simple', coalesce(description,'')),'B') || setweight(to_tsvector('simple', coalesce(seo_title,'')),'C')) STORED` + GIN 索引 `product_translations_search_idx`（迁移 `20270101000013_catalog_search.sql`）。
  - `catalog.skus` 索引 `skus_tenant_product_price_idx (tenant_id, product_id, price_minor)`。
- 数据所有权/模块归属：仅 `catalog` schema（迁移头 `-- owner: catalog`）。
- 迁移/兼容要求：`api/migrations/20270101000013_catalog_search.sql`（goose，`-- +goose Up` 纯 expand：`ADD COLUMN IF NOT EXISTS`、`CREATE INDEX IF NOT EXISTS`；`Down` 可逆删除索引与列）；既有数据由 PostgreSQL 在 `ALTER TABLE` 时自动回填生成列，无需回填脚本。
- 审计/保留/隐私要求：只读检索，不写审计/Outbox，不涉及 PII。
- 扩展数据：不涉及（不走 Extension Data API）。
- Feature Flag：`niceshoply.catalog.search_v2`（`flags.CatalogSearchV2`，默认 `false`，owner `catalog`）已在 `docs/spec/flags.md` 登记；本功能细化其语义（见 R-010），未新增 flag，未改 `flags.md`（其现有描述「开启后公开搜索按本地化名称排序」仍成立）。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `listProducts` `GET /api/v1/catalog/products` | `niceshoply-public-v1` | 新增可选 `min_price`、`max_price`、`attributes`（form explode，数组）、`sort`（`newest`/`price_asc`/`price_desc`/`name_asc`）、`handle`（商品别名精确过滤，RFC-2027-011）；`query`/`collection`/`limit`/`cursor` 不变 |
| API | `searchProducts` `GET /api/v1/catalog/search` | `niceshoply-public-v1` | 新增可选 `min_price`、`max_price`、`attributes`、`sort`（另可 `relevance`，默认 `newest`）；`q` 必填不变 |
| Event | — | — | 无新增/变更事件 |
| Webhook | — | — | 无 |

错误码（均为 `apperr` 既有码，HTTP 400）：
- `VALIDATION_FAILED`：负价格/溢出、`min_price > max_price`、非法 `sort`、畸形 `attributes`、非法 `handle`（字段 `handle`）；
- `VALIDATION_INVALID_FORMAT`：非整数价格（`abc`/`10.5`）、非法 `cursor` 或 `cursor` 与 `sort` 不一致；
- `VALIDATION_REQUIRED_FIELD`：`searchProducts` 缺 `q`；
- `NOT_FOUND`（404）：既有单商品接口不变。

## 9. 边界与失败处理

- 幂等/并发：只读、可重复调用；无写事务。检索期间商品下架/删除会被跳过（不返回 404）。
- 超时/重试/补偿：无外部依赖；单次 SQL + 逐条 `loadProduct`（同既有实现）。
- 降级：`SearchPort` 为空时返回 `INTERNAL_ERROR`（仅装配错误）；无外部搜索服务可降级。
- 安全/越权/输入校验：全部参数化绑定；`ILIKE` 转义 `%`/`_`/`\`；`numeric` 转换前 `pg_input_is_valid` 保护；`attributes` 数量/长度上限；`limit` 上限 100；`tenant_id` 过滤全部 SQL。
- 依赖系统故障：PostgreSQL 不可用返回 500 `INTERNAL_ERROR`（既有错误处理）。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态（known_failure/passing） |
|---|---|---|---|---|---|
| UC-SRCH-001 | 已上架多语言商品（名称/描述含关键词，另有仅描述命中、中文名、无关商品） | 调用 `searchProducts`（`q` 为英文词、多词、中文子串、英文子串）或 `listProducts`（`query`） | FTS 命中名称与描述；中文/子串关键词由名称 ILIKE 回退命中；默认按最新排序；无命中返回空 | `niceshoply/api/tests/integration/catalog_search_test.go#TestCatalogSearchKeywordFTSAndSubstringFallback`（+ 单测 `search_port_test.go#TestEscapeLike`） | passing |
| UC-SRCH-002 | 同分类/跨分类多商品、多 SKU 不同价格 | 传 `min_price`/`max_price` 组合（含边界、精确值、单侧、超界）与 `sort=price_asc/price_desc`；传负价格/非整数/`min>max` | 任一 SKU 在闭区间即命中；边界含等号；`min>max`/负值/非整数返回 400（`VALIDATION_FAILED`/`VALIDATION_INVALID_FORMAT`） | `niceshoply/api/tests/integration/catalog_search_test.go#TestCatalogSearchPriceRangeFilter`（+ 单测 `search_port_test.go#TestParsePriceBoundValidation`） | passing |
| UC-SRCH-003 | 商品带 select/number 属性值、select/自由文本选项与多 SKU 快照 | 传 `attributes=<key>:<value>`、同 key 多值、跨 key 组合、`<key>:<min>..<max>`（开/闭边界）、自由文本选项、大小写变体、未知 key | 精确值命中属性值；同 key OR、跨 key AND；number 区间闭区间任一侧可省略；选项按 SKU 快照匹配（未使用的选项值不命中）；key 不区分大小写、value 区分；未知 key 命中为空不报错；区间用于非 number 或选项返回 400 | `niceshoply/api/tests/integration/catalog_search_test.go#TestCatalogSearchAttributeAndOptionFilters`（+ 单测 `search_port_test.go#TestParseAttributeFiltersExactValues`/`TestParseAttributeFiltersRanges`/`TestParseAttributeFiltersMalformed`） | passing |
| UC-SRCH-004 | 5 个商品名称/价格/创建顺序互不对应；`catalog.search_v2` 默认关闭；另有关键词相关度样本 | 分别以默认/显式 `sort` 列表与搜索，`limit=2` 逐页翻页；复用旧游标；切换 `sort` 复用 v2 游标；开启 `search_v2` 后不传 `sort` 与显式传 `sort` | `newest`（默认）按最新；`price_asc/desc` 按最低 SKU 价；`name_asc` 按本地化名；`relevance` 名称命中 > 描述命中、同分按最新；各排序游标分页无重复无遗漏；旧游标可用于 `newest` 但不能用于其他排序；v2 游标与排序绑定；`search_v2` 开启且未传 `sort` 时按名称单页无游标，显式 `sort` 优先并正常分页；非法 `sort`（含列表传 `relevance`）400 | `niceshoply/api/tests/integration/catalog_search_test.go#TestCatalogSearchSortAndCursorStability`（+ 单测 `search_port_test.go#TestParseSearchSortValidation`/`TestSearchCursorV2RoundTripAndLegacyCompat`；既有 `flags_test.go#TestSearchV2FlagSortsResultsByName`） | passing |
| UC-SRCH-005 | 默认租户有已上架与草稿商品（同关键词/价格/属性/分类）；另有一租户 B 的同关键词/同价格/同选项值已上架商品 | 以默认租户前台检索（列表/搜索/价格/属性/排序），下架再上架；以租户 B 上下文经应用层 `SearchPublicProductsFiltered`/`ListPublicProductsFiltered` 检索；默认租户应用层检索反向验证 | 仅 `published` 可见（草稿/下架均不出现）；默认租户结果不含租户 B 商品（含关键词/价格/属性/排序维度），租户 B 只见自己的商品 | `niceshoply/api/tests/integration/catalog_search_test.go#TestCatalogSearchPublishedOnlyAndTenantIsolation` | passing |
| UC-SRCH-006 | 合法商品存在；number 属性定义已建 | 传畸形 `attributes`（缺冒号、空值、空 key、`..` 无边界、非数值区间、区间 `min>max`、畸形多段、重复区间、区间与精确值混用、超过 50 项）、非法 `sort`、负价格、非整数价格、`min>max`、缺 `q`、空白 `q`；随后做一次合法查询 | 全部返回 400 对应错误码（`VALIDATION_FAILED`/`VALIDATION_INVALID_FORMAT`/`VALIDATION_REQUIRED_FIELD`）；畸形 attributes 在列表与搜索接口均 400；之后合法查询仍正常 | `niceshoply/api/tests/integration/catalog_search_test.go#TestCatalogSearchRejectsInvalidParams`（+ 单测 `search_port_test.go#TestParsePriceBoundValidation`/`TestParseSearchSortValidation`；`http/search_params_test.go#TestSearchParamsFromRequestRejectsInvalidValues`） | passing |
| UC-SRCH-007 | 已上架商品（目标分类 + 另一分类）、同分类同关键词同价格的对照商品、草稿商品；storefront 主题 `ProductCard` 数据 | `listProducts?handle=...`（单独、limit=1、与 `collection`/`min_price`/`max_price`/`query`/`sort` 组合）、未知/草稿 handle、大小写/下划线/超长/首尾空格非法 handle、`searchProducts?q=...&handle=...`；调用 `productHref`/`isValidProductHandle` | 精确命中 1 条且 `next_cursor` 为空；未知/草稿 handle 返回 `items: []` 且 `next_cursor` 为空；组合条件 AND；非法 handle 返回 400 `VALIDATION_FAILED`；`searchProducts` 忽略 `handle`；Storefront 卡片链接优先 `/products/{handle}`、缺失/非法回退 `/products/{id}` | `niceshoply/api/tests/integration/catalog_search_test.go#TestCatalogListProductsHandleFilter`（+ 单测 `api/internal/catalog/http/search_params_test.go#TestParseHandleFilter`；`storefront/tests/adapters.test.ts` `validates product handles and builds product links preferring handle with id fallback`） | passing |

## 11. 测试与证据

- 单元测试：
  - `api/internal/catalog/app/search_port_test.go`：`TestParseAttributeFiltersExactValues`、`TestParseAttributeFiltersRanges`、`TestParseAttributeFiltersMalformed`、`TestParseSearchSortValidation`、`TestParsePriceBoundValidation`、`TestSearchCursorV2RoundTripAndLegacyCompat`、`TestEscapeLike`。
  - `api/internal/catalog/http/search_params_test.go`：`TestSearchParamsFromRequestParsesFilters`、`TestSearchParamsFromRequestRejectsInvalidValues`、`TestParseHandleFilter`（RFC-2027-011：空值、合法、大小写/下划线/超长/首尾空格非法）。
- 集成/契约/E2E：`api/tests/integration/catalog_search_test.go`（`//go:build integration`，`// spec: UC-SRCH-001, UC-SRCH-002, UC-SRCH-003, UC-SRCH-004, UC-SRCH-005, UC-SRCH-006, UC-SRCH-007`）6 个顶层 `TestCatalogSearch*` + 1 个 `TestCatalogListProductsHandleFilter`；复用 `harness_test.go` 的 `api`/`createProduct`/`adminAuth` 等 helper；通过管理端 API 创建属性定义、分类、多 SKU/选项/属性商品。
- 契约生成：`run-gen.ps1` 重新生成 `api/internal/gen/contracts/publicapi/server.gen.go`（`ListProductsParams`/`SearchProductsParams` 含 `MinPrice`/`MaxPrice`/`Attributes`/`Sort`）、`packages/sdk-go/public/client.gen.go`、`packages/sdk-ts/src/public-v1.d.ts`。
- 架构检查：`verify-arch.ps1`（archcheck：迁移仅操作 `catalog` schema、catalog 模块无跨模块导入等）。
- 手动验证：无（全部由自动化测试覆盖）。
- 命令：
  - `& "E:\projects\niceshoply\niceshoply.com\niceshoply\.agents\verify-api.ps1" -Database niceshoply_w2 -Integration`
  - `& "E:\projects\niceshoply\niceshoply.com\niceshoply\.agents\verify-arch.ps1"`
  - `docker run --rm -v "E:\projects\niceshoply\niceshoply.com\niceshoply\niceshoply\api:/src" -w /src golang:1.26-bookworm sh -c "gofmt -l ."`（输出为空）

## 12. 指标与告警

- 业务指标：搜索/列表请求量、零结果率、筛选组合使用率（后续由 API 指标/日志聚合，本期不新增埋点）。
- 技术指标：检索 SQL 延迟（PostgreSQL `pg_stat_statements`，后续接入）、400 比例（参数错误率）。
- 审计日志：无（只读公开检索）。
- 告警条件：检索接口 5xx 比例升高；慢查询（>`product_translations_search_idx` 未命中导致顺序扫描）。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| P-008 中文分词方案（`simple` 下中文整句为单 token，描述级中文关键词仅整串命中，依赖名称 `ILIKE` 回退） | lead / 架构 | 0.3.0 前 |
| 多币种价格筛选（当前直接比较 `price_minor`，无汇率折算） | lead | 多币种需求立项时 |
| 选项 key 无租户级字典（未知 key 命中为空而非 400） | lead | 视业务需要 |
| `attributes` 精确值区分大小写是否需改为不敏感 | lead | 视使用反馈 |
| 既有集成测试 harness（`api/tests/integration/harness_test.go`）未把 `notification` schema 列入每轮 DROP 列表，导致重复运行 `verify-api -Integration` 时在迁移 `20270101000012_notification_init.sql` 报 `relation "notifications" already exists`（非本功能引入；W2 未修改既有测试文件） | lead / W1 | 集成前 |
