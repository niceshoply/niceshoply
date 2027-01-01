# 功能规格：Storefront 受限 DSL 主题运行时 v0.2（Theme Renderer + 路由接入）

- 需求 ID：`REQ-NICESHOPLY-054`（主题运行时与生命周期）；Theme App Extension 沙箱边界引用 `REQ-NICESHOPLY-061`
- 所属系统/产品目录：`niceshoply` / `niceshoply/storefront`
- 状态：Ready（代码/测试/构建/冒烟已验证通过；待 lead 集成 traceability）
- 版本：v0.2（TASK-M2-02 切片 + W7 路由接入、主题资源路由与数据装配）
- 关联契约：`niceshoply-shared/contracts/manifests/component-registry.v1.json`（registryVersion 1，32 组件）、`theme.schema.json`、`theme-template.schema.json`、`theme-settings.schema.json`
- 关联文档/ADR：`niceshoply-shared/docs/01-产品与领域/05-主题模板DSL与主题包规范.md`、`ADR-014-主题受限DSL与白名单组件.md`

## 1. 背景与目标

NiceShoply storefront 初始版本为硬编码页面加 5 个骨架组件，无法承载“主题即数据包”的开源生态目标。v0.1 在不引入任意代码执行的前提下，把首页与 404 升级为 JSON 模板驱动；v0.2 进一步把剩余可用的公开页面路由接入默认主题运行时，并提供主题静态资源路由：

- 主题包（manifest、settings schema/data、11 个模板、locales、assets）可被加载、校验并渲染；
- 渲染组件全部来自 registry v1 白名单 32 个 React 实现；
- 商品/分类/搜索/页面/博客/购物车/订单公开路由由服务端装配公开 API 数据后交给 `ThemeRenderer`；
- 默认主题 `assets/` 通过 `/theme-assets/[...path]` 安全地作为静态资源提供；
- 设计 tokens 映射为与 `@niceshoply/ui` 同名的 `--ns-*` CSS 变量；
- 解析/渲染失败可观测并回退，不白屏；API 不可达/5xx 走错误态或空态降级，不 500 崩溃；
- 提供本地文件状态的预览/激活/回滚与版本不可变校验；
- 锁定交易/认证页不允许被主题覆盖；
- parity 夹具与 vitest 用例固化解析契约。

成功度量：`pnpm -C storefront typecheck` 通过；`pnpm -C storefront test` 全绿（12 个测试文件、86 个用例）；`pnpm -C storefront build` 成功；公开路由由 ThemeRenderer 输出；非法主题包被拒绝；损坏模板自动回退。

## 2. 非目标（v0.2 明确不做）

- 不做主题市场、在线主题编辑器、admin 主题管理 UI、主题上传 API 与多租户 DB/对象存储持久化。
- 不切换锁定交易/认证/后台路由：`/checkout`、`/payment*`、`/login`、`/register`、`/auth/**`、`/admin/**` 保持核心旧实现或被 Next 路由拒绝；`/orders` 订单列表暂无对应 v1 模板，保留旧实现。
- 不做订单列表模板、主题后台切换（多主题 active 资源目录）、HTTP 状态管理 API。
- 不做 Theme App Extension 的真实安装/计费/SDK 通信；`app-block` 仅定义“未授权不渲染 + 沙箱 iframe 容器”的安全占位。
- 不支持主题内自定义组件、自定义 JS/CSS、服务端模板表达式、A/B 灰度与定时发布。
- 不修改 API、契约、admin、共享仓库与 `traceability.yaml`。
- 不引入 Tailwind 或新的 CSS 框架；不新增运行时依赖。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 游客 | 浏览已激活主题渲染的公开页面（首页、商品列表/详情、分类、搜索、页面、博客、购物车、订单查询/状态）与主题静态资源 | 不能触发主题内脚本；不能访问锁定页主题模板 |
| 商家/运营（未来） | 选择/配置主题、预览、激活、回滚（v0.2 仅本地文件状态，无 UI/API） | 不能覆盖 checkout/payment/login/register/admin 等核心交易与账户页 |
| 主题开发者 | 产出符合 DSL 与资源规则的主题包 | 不能发布可执行代码、外链脚本、未净化 SVG 或越权 settings |
| 已安装 App（未来） | 在授权 scope 内通过 `app-block` 沙箱渲染 | 不能访问主站 cookie/storage、不能注入脚本到主文档 |

## 4. 用户流程与交互

1. 前置条件：`themes/default/` 存在且通过 `validateBundle`；服务端可读取主题目录。
2. 主题页面主流程：`app/<route>/page.tsx` 为 `dynamic = 'force-dynamic'` 服务端组件，`await params/searchParams`（Next 16 Promise 风格）→ 调用 `buildThemePageProps(template, { params, searchParams, data, routePath })`：
   - `lib/theme/page-props.ts` 内部 `loadDefaultTheme()` → `renderPage(bundle, template, { fallbackBundle: bundle, locale:'zh-CN', ctx })`；主题加载/渲染失败时回退 `minimalFallbackPage(template)`；
   - `lib/theme/routes.ts` 的 `buildRouteContext` 归一化 `params`/`searchParams` 并写入 `ctx.data.routePath`；
   - 纯 JSON `ResolvedPage`、locale、tokens、ctx 传给客户端 `<ThemeRenderer {...props} />`。
3. 数据装配：`lib/route-data.ts` 在服务端调用现有公开 API（不引入新的 API），经 `lib/theme/adapters.ts` 映射为组件视图 props 写入 `ctx.data`；`serverFetchJson` 3 秒超时、永不抛异常（网络错误返回 `status=0` / “无法连接 API”）。
4. 异常流程：主题缺失/模板损坏 → `renderPage` 记录错误并回退默认主题；默认主题也失败 → `minimalFallbackPage`；单个组件渲染异常由 React ErrorBoundary 局部兜底；API 404/400 由页面调用 `notFound()`；API 不可达/5xx 显示错误态或空态（HTTP 200），不 500 崩溃。
5. 路由接入现状（v0.2）：

| 路由 | 模板 | 数据来源/方式 | 状态 |
|---|---|---|---|
| `/` | `index` | `assembleHomeData`: `/api/v1/catalog/collections` + `/api/v1/catalog/products?limit=12` | 已切换 |
| `/products` | `collection` | `assembleProductsData`: `/api/v1/catalog/products`（collection/sort/min_price/max_price/attributes）；`?q=` 服务端 `redirect('/search?q=...')` | 已切换 |
| `/products/[id]` | `product` | 规范 URL 为 `/products/{handle}`（RFC-2027-011），同时接受 handle 与历史 UUID：handle 格式校验（1..120 小写字母/数字/连字符）→ `assembleProductDataByHandle`（`listProducts?handle={handle}&limit=1` 解析 id → `assembleProductData` 取详情 + `/recommendations?limit=4`；未命中查 `/api/v1/catalog/redirects?path=/products/{handle}`，合法 `/products/{新 handle}` 则 308，否则 404）；UUID → `assembleProductData` 命中后 308 重定向到 `/products/{handle}`；卡片链接 `productHref` 优先 handle、缺失回退 id | 已切换 |
| `/collections` | `collection` | `assembleCollectionsIndexData`: `/api/v1/catalog/collections` + `/api/v1/catalog/products` | 已切换（新增路由） |
| `/collections/[handle]` | `collection` | handle 格式校验；`assembleCollectionData`: `/api/v1/catalog/collections/{handle}` + `/api/v1/catalog/products?collection={handle}` | 已切换 |
| `/search` | `search` | `assembleSearchData`: `/api/v1/catalog/search?q=...`（空 q 不发请求） | 已切换 |
| `/pages/[slug]` | `page` | slug 校验；`assemblePageData`: `/api/v1/content/pages/{slug}` | 已切换 |
| `/blog` | `blog` | `assembleBlogData`: `/api/v1/content/blog/posts?limit=20` | 已切换 |
| `/blog/[slug]` | `article` | slug 校验；`assembleArticleData`: `/api/v1/content/blog/posts/{slug}` | 已切换 |
| `/cart` | `cart` | 服务端无数据；组件客户端调用 `/api/v1/cart` 并保存 `cart_token` | 已切换（保留既有交互） |
| `/orders/lookup` | `order-lookup` | 组件保持 `POST /api/v1/orders/lookup` `{order_number,email}` | 已切换 |
| `/orders/[id]` | `order-status` | 服务端校验 UUID + 渲染主题壳；客户端 `OrderStatusRoute` 用既有 Bearer token 调用 `/api/v1/orders/{id}`，经 `adaptOrder` 映射；支持支付/取消/确认收货动作 | 已切换（客户端适配层混合） |
| 404（`app/not-found.tsx`） | `404` | 无数据 | 已切换 |
| `/orders` | 无 | 我的订单列表暂无对应 v1 模板 | 仍 legacy |
| `/checkout`、`/login`、`/auth/callback` | 锁定 | 旧实现（`app/(legacy)`），主题渲染器不得接管 | 锁定页/仍 legacy |
| `/register`、`/payment*`、`/admin/**` | 锁定 | 无 legacy 路由文件；路由锁定规则拒绝主题接管（Next 404） | 锁定 |

6. 锁定页与安全边界：`routes.ts` 的 `isLockedRoute/decideRoute` 以锁定优先于主题路由；`lib/theme/state.ts` 的锁定模板列表与校验保持不变。`/orders/[id]` 的鉴权凭据逻辑保持旧页面相同（localStorage access token + cart headers），不降低鉴权。
7. 内容安全限制：公开 API 的 `body_html` 不进入 `dangerouslySetInnerHTML`；`adapters.htmlToText` 去除 `script/style`、块级标签转换行、剥除其余标签、解码有限实体，并中和 `**` / `](` 以避免触发受限 `RichTextView` 的粗体/链接语法；`PageContent` / `ArticleContent` 以受限 `RichTextView` 渲染纯文本（富文本格式与图片会丢失，仅保留文本语义）。
8. 预览/激活/回滚（v0.2 无 HTTP 入口）：通过 `lib/theme/state.ts` 编程调用，状态落在 `THEME_STATE_DIR`。
9. 空态：商品/购物车/搜索/订单/博客/页面组件在无数据或 API 失败时显示文案空态或错误态，不抛错。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源 |
|---|---|---|
| R-001 | 模板名仅限 11 个白名单：index/product/collection/search/cart/page/blog/article/404/order-lookup/order-status | DSL §5、registry |
| R-002 | checkout/payment/payment-result/payment-callback/login/register/admin 为锁定模板，出现即拒绝 | DSL §9、registry.lockedTemplates |
| R-003 | 每个模板必须包含 header 与 footer；announcement-bar 可选 | DSL §6 |
| R-004 | 顶层键仅 template/sections/order/version；`template` 必须等于文件名；order 恰好覆盖 sections 且不重复 | DSL §9.1 |
| R-005 | 每模板 ≤30 section、每 section ≤30 block、无嵌套 block；blockOrder 恰好覆盖 blocks | DSL §9.2 |
| R-006 | section/block `type` 必须在 registry；`blockOnly` 组件不得作为顶层 section；block 必须在父组件允许列表 | DSL §5/§9 |
| R-007 | settings 未知字段拒绝；值必须满足类型、枚举、范围、步长、pattern、required；字符串不得含 HTML 标签 | DSL §9.4/§9.5 |
| R-008 | `app-block.settings.appBlockId` 必填且匹配 `<plugin>.<prefix>:<id>`；未安装/未授权不渲染 | DSL §11、REQ-061 |
| R-009 | settings_schema 仅允许 text/textarea/boolean/number/range/select/color/image/url/richtext，`additionalProperties:false`，labelKey 必须存在于 en 语言包 | DSL §4/§9.7 |
| R-010 | settings_data 不得含未知 key；非法值不覆盖 schema 默认值并产生错误 | DSL §4 |
| R-011 | theme.json：schemaVersion "1"、反向域名 id、SemVer、compatibility.themeApi "1"、locales 必须含 en、tokens 键白名单与取值范围 | DSL §3/§9.8 |
| R-012 | 必须存在 `locales/en.default.json`；值为非空字符串；非默认语言缺键/多余键产生警告并在运行时回退 en | DSL §7 |
| R-013 | richtext 仅允许换行、`**粗体**`、`[文案](url)`；URL 仅允许相对路径（非 `//`）、https、mailto、tel | DSL §8/§9.6 |
| R-014 | 禁止扩展名 .js/.mjs/.cjs/.ts/.tsx/.jsx/.css/.html/.htm/.php/.py/.go/.sh/.wasm/.so；禁止符号链接、隐藏文件、`..`、node_modules | DSL §2/§9.10 |
| R-015 | assets 仅允许 png/jpg/jpeg/webp/avif/svg/woff2；图片 ≤2MB、SVG ≤100KB 且禁 `<script`/`<foreignObject`/事件属性/`javascript:`/外链 http 引用；woff2 ≤2MB；assets 总计 ≤10MB；整包 ≤15MB | DSL §2/§9.10 |
| R-016 | 已发布 `id@version` 内容不可变；checksum 不符（重复发布或落盘篡改）拒绝激活；回滚恢复上一版本指针与 settings_data 快照 | ADR-014 §5 |
| R-017 | 路由选择：`/orders/lookup` 先于 `/orders/[id]` 匹配；`/products` 使用 `collection` 模板；`/products?q=` 重定向 `/search?q=`；未登记路由（含 `/orders` 列表）保留 legacy；锁定路由优先返回 locked | `lib/theme/routes.ts` |
| R-018 | 锁定交易/认证/后台路由永不进入主题渲染；锁定模板列表与校验不变 | `lib/theme/routes.ts`、`lib/theme/state.ts` |
| R-019 | 主题静态资源路由 `/theme-assets/[...path]`：仅允许 `themes/<active>/assets/` 下白名单扩展名（svg/png/jpg/jpeg/webp/avif/woff2）的普通文件；任何 `%`、反斜杠、NUL/控制字符、空段、`.`/`..`、隐藏段、绝对路径、超长/超段路径返回 400；非白名单扩展名、未知文件、目录、符号链接或 realpath 逃逸返回 404；200 响应带正确 Content-Type/Content-Length/sha256 ETag/Cache-Control/nosniff/CSP `default-src 'none'; sandbox`，支持 `If-None-Match` → 304；错误为纯文本且 `no-store` | `lib/theme/assets.ts` |
| R-020 | 公开 API 的 HTML 内容（`body_html`）仅经 `htmlToText` 转为受限纯文本后交给 `RichTextView`，不得用 `dangerouslySetInnerHTML` 或注入任意 HTML/JS/CSS；原始 HTML 与脚本/样式内容被剥离 | `lib/theme/adapters.ts` |
| R-021 | 服务端数据装配 `serverFetchJson` 超时 3 秒且永不抛异常：网络不可达返回 `status=0/error=无法连接 API`；API 404/400 映射为 `notFound()` 或对应缺失标记；其余错误降级为空数组/错误态 flags（HTTP 200） | `lib/route-data.ts` |
| R-022 | 默认主题 `config/settings_schema.json` 与 `settings_data.json` 配置 `header_logo = /theme-assets/logo.svg`，经 `GLOBAL_SETTINGS_MAP.header.header_logo -> logo` 解析到 Header 组件，URL 位于允许的图片设置范围内且可被 assets 路由提供 | `themes/default/config/*`、`lib/theme/values.ts` |
| R-023 | 商品别名 URL（RFC-2027-011）：规范 URL `/products/{handle}`；`/products/[id]` 同时接受 handle 与 UUID——handle 格式非法（不满足 `^[a-z0-9]+(?:-[a-z0-9]+)*$` 或长度 >120）直接 `notFound()` 且不发请求；UUID 命中商品后 308 永久重定向到 `/products/{handle}`（缺失/非法 handle 或降级错误态保持 UUID 渲染）；旧 handle 经 `GET /api/v1/catalog/redirects?path=/products/{handle}` 解析，仅当目标严格匹配 `/products/{合法 handle}` 且不同于当前路径时 308 重定向，否则 `notFound()`（拒绝开放重定向：外部 URL、`//host`、查询串/片段、编码字符、路径穿越）；商品卡片（主题 v2 `ProductCard` 与 legacy `ProductCard`）链接优先 `handle`，缺失/非法时回退 `id` | RFC-2027-011 §4.3、`lib/route-data.ts`、`lib/theme/adapters.ts` |

settings 合并优先级：**registry 组件默认值 ← settings_data 经全局映射（`GLOBAL_SETTINGS_MAP`）的值 ← 模板显式 settings**。

## 6. 状态机与生命周期（本地存储）

状态目录默认 `<cwd>/.theme-state`，可用 `THEME_STATE_DIR` 覆盖：

```
active.json      当前激活版本指针（含 settingsData 快照）
previous.json    上一激活版本（回滚/再切换）
preview.json     预览指针（不影响 active）
versions.json    id@version -> checksum 登记
content/<id>/<version>/   版本文件树（checksum 与篡改检测）
preview-content/          预览文件树
```

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| 无 active | `activateTheme(bundle, dir, data?)` | active=v | 落盘版本树、登记 checksum、写 settings 快照 |
| active=v1 | 激活 v2 | previous=v1，active=v2 | v1 指针（含 settingsData）整体写入 previous |
| active=v2 | `rollbackTheme()` | active=v1 | 交换 active/previous，恢复 v1 settingsData；无 previous 抛 `ThemeStateError` |
| 任意 | `previewTheme(vNext)` | preview=vNext | 不修改 active/previous |
| 已登记同版本 | 内容 checksum 不同 | 拒绝 | 必须提升 SemVer |
| 落盘树哈希与指针不符 | `getActiveState()` | 抛错 | 提示可能被篡改，需重新发布/回滚 |
| 任意非法/锁定页/注入包 | `previewTheme` / `activateTheme` | 拒绝 | 先执行 `validateBundle`，失败抛 `ThemeStateError`，不写任何状态 |
| bundle.files 含非法路径 | `persistContent` | 拒绝 | 创建/清空目录前校验全部相对路径（禁止绝对路径、`..`、反斜杠与越界） |

边界：这是**单实例本地文件状态**，仅用于 v0.2 演示、测试与单机部署；不是 admin/API 的多租户持久化。后续由 API + PostgreSQL + 对象存储承接时，保留版本不可变、checksum、快照与回滚语义，仅替换存储适配器。版本历史与 `content/<id>/` 目录按不同 `id@version` 去重增长（同版本重复激活幂等、preview 仅保留单一 `preview-content/` 槽位）；v0.1 未设固定版本数上限，后续服务端化时按配额治理。

## 7. 数据模型

v0.2 无数据库变更、无迁移、无租户表。主题版本与 settings 快照以 JSON 文件存储（见第 6 节）。未来服务端化时预计需要：主题包实体（tenant 维度，官方主题 tenant 为空/平台级）、版本与 checksum、激活/预览/回滚记录、settings_data（Extension Data 或主题配置表），并遵循多租户 `tenant_id` 约束；本切片不落地。

## 8. 接口与事件

不新增/修改后端 HTTP API。新增一个 storefront Next Route Handler：`GET /theme-assets/[...path]`（只读主题资源）。组件与页面运行时复用既有公开端点（以现有 `lib/api.ts` 与 `niceshoply-public-v1.yaml` 为准）：

| 用途 | 方法/路径（现有） | 说明 |
|---|---|---|
| 首页精选分类/商品 | `GET /api/v1/catalog/collections`、`GET /api/v1/catalog/products?limit=12` | `assembleHomeData` 并行装配进 `ctx.data`；失败各自标记 `collectionsError`/`productsError` |
| 商品列表/筛选 | `GET /api/v1/catalog/products?limit&collection&sort&min_price&max_price&attributes&cursor` | `assembleProductsData`；`/products` 使用 `collection` 模板 |
| 分类列表/详情 | `GET /api/v1/catalog/collections`、`GET /api/v1/catalog/collections/{handle}` | `/collections` 列表页与 `/collections/[handle]`；404 时 `notFound()` |
| 搜索 | `GET /api/v1/catalog/search?q=&limit&sort&min_price&max_price&attributes&cursor` | `assembleSearchData`；空 q 不请求；sort 额外允许 `relevance` |
| 商品详情/推荐 | `GET /api/v1/catalog/products?handle={handle}&limit=1`（RFC-2027-011）、`GET /api/v1/catalog/products/{id}`、`GET /api/v1/catalog/products/{id}/recommendations?limit=4`、`GET /api/v1/catalog/redirects?path=/products/{handle}` | `assembleProductDataByHandle`（别名 URL：解析 handle → 详情 + 推荐；未命中查旧 handle 重定向；仅接受 `/products/{合法 handle}` 目标）与 `assembleProductData`（UUID：命中后 308 到规范别名；非 UUID 的非法 handle 直接 `notFound()`，API 404/400 → `notFound()`） |
| 页面 | `GET /api/v1/content/pages/{slug}` | `assemblePageData`；`body_html` 经 `htmlToText` 转纯文本 |
| 博客/文章 | `GET /api/v1/content/blog/posts?limit=20`、`GET /api/v1/content/blog/posts/{slug}` | `assembleBlogData`/`assembleArticleData`；组件按模板 `limit` 截断 |
| 购物车 | `GET/PATCH/DELETE /api/v1/cart...`、`POST /api/v1/cart/items` | 组件客户端调用；保存/复用 `cart_token`（游客首次 GET 可能创建购物车），`ns:cart-changed` 事件刷新数量 |
| 订单查询 | `POST /api/v1/orders/lookup` | `OrderLookupForm` 保持 `{order_number,email}` + 404 文案 |
| 订单状态/动作 | `GET /api/v1/orders/{id}`（Bearer）、`POST /orders/{id}/payments` `{provider:'sandbox'}`、`POST /orders/{id}/cancel` `{reason:'customer_cancelled'}`、`POST /orders/{id}/confirm` | 客户端 `OrderStatusRoute` 适配层保留旧凭据与鉴权；订单 token 仍由现有会话提供 |
| 主题静态资源 | `GET /theme-assets/[...path]` | Next Route Handler，经 `lib/theme/assets.ts` 读取默认主题 `assets/`；不暴露目录列表或主题其他文件 |

运行时新增纯函数适配/装配层：

- `lib/theme/adapters.ts`：公开 API JSON → 主题组件视图（金额/商品摘要/详情/分类/页面/博客/文章/订单/地址），并导出 `htmlToText`、UUID/handle/商品 handle（`isValidProductHandle`，1..120）/slug 校验、`productHref`（商品链接优先 handle、缺失回退 id）与 `selectFeaturedCollections`。
- `lib/route-data.ts`：`serverFetchJson`、`parseCatalogFilters`、`buildProductListPath`、`buildSearchPath`、`assembleHomeData`/`assembleProductsData`/`assembleCollectionsIndexData`/`assembleCollectionData`/`assembleSearchData`/`assembleProductData`/`assembleProductDataByHandle`/`assemblePageData`/`assembleBlogData`/`assembleArticleData`、`isSafeProductRedirectTarget`、`canonicalProductPath`、`adaptOrderForTheme`。
- `lib/theme/routes.ts`：`isLockedRoute`、`resolveRouteTemplate`、`decideRoute`、`firstParam`、`normalizeParams`、`normalizeSearchParams`、`buildRouteContext`。
- `lib/theme/page-props.ts`：`buildThemePageProps` 统一生成服务端传给 `ThemeRenderer` 的 props。
- `lib/theme/assets.ts` + `app/theme-assets/[...path]/route.ts`：主题资源解析、校验与响应。

`featured-collections` / `blog-posts` / `featured-products` 已接入上述真实端点：公共 API 的 `/catalog/collections` 不支持 `handles/limit` 参数，组件使用服务端 `ctx.data.collections` 后通过 `selectFeaturedCollections` 过滤/截断（无服务端数据时保留客户端兜底）；`blog-posts` 已从旧错误端点 `/api/v1/cms/posts` 修正为 `/api/v1/content/blog/posts?limit=`，文章链接为 `/blog/{slug}`。

## 9. 边界与失败处理

- **解析失败**：`resolveTemplate` 对缺模板、order 悬空引用、blockOrder 错误等抛错；`renderPage` 捕获并按 active → 默认主题 → 最小树降级，错误进入 `onError` 与进程内计数（`getRenderErrorCount/getRecentRenderErrors`）。
- **渲染失败**：未知组件在 `ThemeRenderer` 跳过并记录；React ErrorBoundary 提供局部兜底。
- **API 失败降级**：`serverFetchJson` 捕获网络错误/超时并返回结构化失败，不抛出；页面据此显示错误态/空态；API 404/400 才触发 `notFound()`（`/products/[id]`、`/collections/[handle]`、`/pages/[slug]`、`/blog/[slug]`）；参数格式非法（非 UUID 且非合法 handle、非法 handle/slug）在请求 API 前直接 `notFound()`，避免以 API 可达性决定路由语义。`/products/{handle}` 解析列表或 redirects 时网络/5xx 沿用 `productError` 降级，不误报 404。
- **商品别名重定向安全**：`/products/[id]` 的 308 目标只来自 `canonicalProductPath`（商品自身合法 handle）或 `isSafeProductRedirectTarget` 校验通过的 `/products/{合法 handle}`；拒绝外部 URL、`//host`、查询串/片段、编码字符、路径穿越、多段路径与指向当前路径的自循环，非法目标一律 `notFound()`。
- **安全**：不执行主题脚本；不使用 `dangerouslySetInnerHTML`；所有主题文本为 React 文本节点；richtext 由 token 流构造；链接协议白名单；SVG 净化；资源扩展名/体积/符号链接/路径穿越检查；主题资源路由原始 pathname 与 Next 解码 `params.path` 双重校验一致，lstat 逐段拒绝符号链接并 realpath 复核，响应带 nosniff 与沙箱 CSP。
- **锁定页**：校验器与 loader 双重拒绝 checkout/payment/payment-result/payment-callback/login/register/admin 等模板（内存 bundle 声明锁定模板键同样被 `validateBundle` 显式拒绝）；路由决策层优先识别锁定路径（含 `/payment-result`、`/payment-callback` 顶层路径）；这些路由继续由核心应用实现，主题渲染器不接管。
- **并发**：本地状态存储面向单实例；激活/回滚为同步文件写，v0.2 不提供多实例锁（已知限制）。
- **构建边界**：fs/node 模块（loader/state/assets/route-data）仅被服务端组件、Route Handler 与测试引用；client 组件图不包含 Node fs。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试 | 状态 |
|---|---|---|---|---|---|
| UC-THEME-001 | 非法/危险主题包 | 加载与校验 | 全部拒绝且错误可定位；默认主题通过 | `tests/validate.test.ts`、`tests/loader.test.ts` | passing |
| UC-THEME-002 | 合法/损坏模板与未授权 app-block | 解析、渲染、回退 | 顺序与合并正确、降级有记录、无 HTML 注入、app-block 为空 | `tests/render.test.ts`、`tests/renderer.test.tsx` | passing |
| UC-THEME-003 | 本地状态目录 | 预览/激活/回滚/篡改 | 指针与 settings 快照正确，不可变与篡改被拒 | `tests/state.test.ts` | passing |
| UC-THEME-004 | tokens/locales/schema/richtext | 转换与合并 | 变量名、回退、默认值、安全标记正确 | `tests/platform.test.ts`、`tests/renderer.test.tsx` | passing |
| UC-THEME-005 | 7 个 parity 夹具 | resolveTemplate 深比较 | 组件树与 expected.json 完全一致 | `tests/parity.test.ts` | passing |
| UC-THEME-006 | 32 组件与共享契约 | registry 测试 | 实现齐全且 vendored JSON 不漂移 | `tests/registry.test.ts` | passing |
| UC-THEME-007 | 剩余公开路由与公开 API 响应/失败 | 路由决策、适配器与 route-data 装配 | 模板映射/锁定/legacy 正确；字段映射与降级正确；API 404 → notFound；网络/5xx 不抛 500 | `tests/adapters.test.ts`、`tests/routes.test.ts`、`tests/route-data.test.ts` | passing |
| UC-THEME-008 | `/theme-assets/<path>` 合法资源/穿越变体/符号链接 | pathname 校验、文件解析与 Route Handler 处理 | 仅白名单 assets 普通文件 200+正确头，304 命中，穿越/编码变体/符号链接 400/404，默认 logo 可服务 | `tests/theme-assets.test.ts` | passing |
| UC-THEME-009 | Starter/默认主题 11 模板与 7 个锁定页模板/路径 | 校验、渲染、loader、路由决策 | 两主题通过校验，22 行覆盖矩阵全绿，锁定页模板与路径一律拒绝 | `tests/starter-theme.test.ts` | passing |
| UC-THEME-010 | 注入/危险 URL/未知组件/设置与结构超限/路径穿越 | storefront validate、SVG 校验与 loader | 全部拒绝并给出字段级可读错误 | `tests/security-rejection.test.ts` | passing |
| UC-THEME-011 | Starter 派生 v1/v2 主题与临时状态目录 | preview/activate/rollback/篡改/非法文件路径 | 非法包不改变状态，回滚恢复快照，篡改与越界路径被拒，版本/目录去重 | `tests/theme-lifecycle.test.ts` | passing |
| UC-THEME-012 | Starter 主题 11 模板确定性 ctx | resolveTemplate 与 renderPage 对比 expected | 11 个 parity 夹具完全一致且无降级 | `tests/starter-parity.test.ts` | passing |
| UC-THEME-019 | ActiveTheme API 响应/错误/超时/非法远程包/并发与 env 开关 | mapActiveThemeToBundle、resolveActiveThemeBundle、renderPage、buildThemePageProps | 合法包映射并通过 validateBundle 后生效；非法包拒绝；失败回退本地；缓存/去重/环境开关正确 | `tests/theme-remote.test.ts` | passing |
| UC-THEME-020 | active 远程主题 assets 清单与 /theme-assets 请求（含 304/穿越/API 失败） | handleThemeAssetRequestAsync | 清单内资产代理返回远程字节与 immutable 缓存头；命中 sha256 返回 304；非法路径 400/404；失败回退本地 | `tests/theme-remote-assets.test.ts` | passing |
| UC-THEME-024 | `/products/{handle}` 解析（命中/旧 handle/未知/非法格式/API 失败）与 redirects 目标 | `assembleProductDataByHandle`、`isSafeProductRedirectTarget`、`canonicalProductPath` | 命中返回详情 + 推荐；旧 handle 返回 `/products/{新 handle}`；未知/非法 handle/非法或循环目标 notFound；非法格式零请求；网络/5xx 降级 productError；UUID 命中生成规范别名路径 | `tests/route-data.test.ts` | passing |

## 11. 测试与证据

- 单元/组件测试：`storefront/tests/*.test.ts(x)`（vitest，node 环境），共 18 个测试文件、139 个用例。W7 时 12 文件 86 用例；M2-07 新增 4 文件 19 用例（`starter-theme.test.ts` 5、`security-rejection.test.ts` 6、`theme-lifecycle.test.ts` 6、`starter-parity.test.ts` 2），既有 86 用例全部保留通过；W23 新增 2 文件 29 用例（`theme-remote.test.ts` 21、`theme-remote-assets.test.ts` 8），既有 105 用例全部保留通过；W82（RFC-2027-011）在 `route-data.test.ts` 新增 4 个 `assembleProductDataByHandle` 用例（命中/旧 handle 重定向/非法 handle 零请求/API 失败降级与重定向目标安全校验）与 `adapters.test.ts` 新增 1 个 `isValidProductHandle`/`productHref` 用例（共 +5 → 139），既有断言未削弱。
- Parity 夹具：`niceshoply/tests/parity/fixtures/theme/<case>/{theme,data.json,expected.json}`，覆盖 index、product（多 SKU/属性/自由选项）、collection（筛选字典）、cart-empty、cart-non-empty、order-lookup、404 共 7 例；另新增 `starter-theme/theme/`（vendored Starter 主题副本）与 `starter-theme/cases/<template>/{data.json,expected.json}` 共 11 例，覆盖全部合法模板。
- 漂移测试：存在 `niceshoply-shared` 工作区时深比较 vendored registry；独立 checkout 自动跳过。
- 验证命令：

```powershell
pnpm -C storefront typecheck
pnpm -C storefront test
pnpm -C storefront build
# 或统一脚本：
& "<WS>\.agents\verify-web.ps1" -App storefront -Test -Build
```

> 实测（2026-12-31，Windows + PowerShell）：`verify-web.ps1 -App storefront -Test -Build` 输出 `typecheck OK` / `test OK`（vitest 3.2.7，12 个测试文件 86 个用例全部通过）/ `build OK`（Next 16.5.3，路由表含 `/products`、`/products/[id]`、`/collections`、`/collections/[handle]`、`/search`、`/pages/[slug]`、`/blog`、`/blog/[slug]`、`/cart`、`/orders/lookup`、`/orders/[id]`、`/theme-assets/[...path]` 等；静态生成 6/6）。`next start` 冒烟（端口 3100，API 未运行）：`/`、`/products`、`/products/<valid-uuid>`、`/collections`、`/collections/tops`、`/search?q=x`、`/pages/about`、`/pages/nonexistent`（API 不可达降级）、`/blog`、`/blog/hello`、`/cart`、`/orders/lookup`、`/orders/<valid-uuid>`、`/orders`、`/checkout`、`/login`、`/auth/callback` 均 200；`/products/nonexistent` 404（UUID 格式校验，无需 API）；`/theme-assets/logo.svg` 200（`image/svg+xml; charset=utf-8`、sha256 ETag、`public, max-age=3600, stale-while-revalidate=86400`、nosniff、CSP）；`/theme-assets/theme.json`、`--path-as-is` 的 `/theme-assets/../theme.json` 404；`/theme-assets/%6cogo.svg` 400；`/theme-assets/` 308（Next trailing slash 规范化，不返回目录内容；直接处理该 pathname 的校验结果为 404，见单测）。详见交付报告 `w7-theme-routes.md`。

## 12. 指标与告警

- 技术指标：主题渲染降级率（`renderPage` 的 `source=default/minimal`）、渲染错误计数、主题校验拒绝原因分布；v0.2 另可观测主题资源 400/404 计数与 API 装配失败 flags（`collectionsError`/`productsError`/`searchError`/`pageError` 等）。
- v0.2 仅提供进程内计数与 `onError` 注入，未接监控；后续服务端化时接入日志/指标。

## 13. 已知限制与未解决问题

1. 路由接入已完成公开可用模板，但 `/orders` 订单列表暂无对应 v1 模板，保留 legacy；锁定页（`/checkout`、`/login`、`/auth/callback` 旧实现；`/register`、`/payment*`、`/admin/**` 锁定规则拒绝主题接管且当前无页面文件）按约束不切主题。`/products` 无独立商品列表模板，复用 `collection` 模板；collection 筛选表单编辑 sort/min_price/max_price，`attributes` 仅支持 URL 透传。
2. `order-status` 采用服务端 UUID 校验 + 客户端 `OrderStatusRoute` 数据适配层（保留 localStorage Bearer token 与购物车头鉴权，以及支付/取消/确认收货动作）；订单状态查询在客户端发生，首屏为加载态。
3. 主题静态资源路由在本地/降级模式下仍只读取默认主题目录（`NS_DEFAULT_THEME_DIR` 或 `<cwd>/themes/default`，与 `loadDefaultTheme()` 一致），尚未读取 `lib/theme/state.ts` 的 active 内容目录；远程 active 主题（DEBT-M2-001 前端部分）已改为经 `GET /api/v1/theme/active` 消费，并按 active 主题 `assets` 清单经 `/theme-assets/[...path]` 代理远程资源，失败回退本地默认主题（见 §15）。多主题/多租户资源隔离依赖 API active 指针；默认主题 `header_logo` 已使用 `/theme-assets/logo.svg`。
4. 公开 API 的 `body_html`（页面/文章）为防注入被 `htmlToText` 扁平化为纯文本，失去标题/列表层级之外的富文本格式与图片；后续如需受限富文本，应商定白名单 AST/DSL 而非直接渲染 HTML。
5. `featured-collections` 依赖的 `/api/v1/catalog/collections` 无 `handles/limit` 参数，组件以服务端数据过滤并截断；博客列表端点取前 20 条由组件按模板 limit 截断。CMS 页面列表、评论等扩展端点仍无 API，保持空态/不接入。
6. 预览/激活/回滚仅有编程接口与本地文件状态，无 HTTP 入口、无 admin UI、无多实例/多租户能力；本地状态无文件锁与审计日志；容器多副本部署前必须替换为共享存储适配器。
7. `output: 'standalone'` 与 `outputFileTracingIncludes`（`themes/**`）仅在非 Windows 平台启用（Linux 生产镜像保持 standalone）；Windows 本地因受限环境无法创建 pnpm 符号链接，`next build` 跳过 standalone 产物复制，仅验证编译/类型/页面生成。镜像构建时仍需确认 `themes/**` 已进入 standalone 产物。

## 14. M2-07 补充：Starter 主题覆盖、安全拒绝、生命周期与 parity

### 14.1 覆盖矩阵

矩阵同时由 storefront 测试（`starter-theme.test.ts`）与 theme-kit 测试（`starter-theme.test.ts`）固化；默认主题另由 theme-kit CLI 校验一次（`theme-kit validate` 对 `storefront/themes/default` 返回 `ok: true`）。

| 模板 | Starter：theme-kit validate | Starter：storefront validate/loader | Starter：renderPage | Default：theme-kit validate | Default：storefront validate/loader | Default：renderPage |
|---|---|---|---|---|---|---|
| index | 通过（整包 11 模板，0 error） | 通过（11 模板齐备，fileErrors=[]） | active，0 error，无未知组件 | 通过（整包 11 模板，0 error） | 通过（11 模板齐备，fileErrors=[]） | active，0 error，无未知组件 |
| product | 通过 | 通过 | active，0 error | 通过 | 通过 | active，0 error |
| collection | 通过 | 通过 | active，0 error | 通过 | 通过 | active，0 error |
| search | 通过 | 通过 | active，0 error | 通过 | 通过 | active，0 error |
| cart | 通过 | 通过 | active，0 error | 通过 | 通过 | active，0 error |
| page | 通过 | 通过 | active，0 error | 通过 | 通过 | active，0 error |
| blog | 通过 | 通过 | active，0 error | 通过 | 通过 | active，0 error |
| article | 通过 | 通过 | active，0 error | 通过 | 通过 | active，0 error |
| 404 | 通过 | 通过 | active，0 error | 通过 | 通过 | active，0 error |
| order-lookup | 通过 | 通过 | active，0 error | 通过 | 通过 | active，0 error |
| order-status | 通过 | 通过 | active，0 error | 通过 | 通过 | active，0 error |

> 默认主题的 `config/settings_schema.json` 中 `header_logo` 字段类型由 `image` 调整为 `url`（默认值仍为 `/theme-assets/logo.svg`），使其同时满足共享 `theme-settings.schema.json` 与 storefront 资源路由；不改变 storefront 运行时设置值。

### 14.2 锁定页拒绝

- **模板级**：7 个锁定模板名 `checkout`、`payment`、`payment-result`、`payment-callback`、`login`、`register`、`admin`。theme-kit 校验对 `templates/<name>.json` 返回 `TEMPLATE_LOCKED`；storefront loader 记录 `fileErrors` 且不加载；storefront `validateBundle` 额外遍历 `bundle.templates` 的所有键，对内存 bundle 中声明锁定/未知模板也显式拒绝。
- **路由级**：`lib/theme/routes.ts` 的 `LOCKED_PATTERNS` 补充 `/payment-result` 与 `/payment-callback` 顶层路径前缀；`isLockedRoute` 为真、`resolveRouteTemplate` 为 null、`decideRoute` 返回 `kind: 'locked'` 且无模板。

### 14.3 非法主题安全边界与最小加固

| 类别 | storefront 处理 | theme-kit 处理 |
|---|---|---|
| 模板字符串 `<script>`、事件属性、内联 style、`<style>`、`<iframe>`、`<svg onload>` | `containsHtmlTag` 拒绝 | `containsHtml` → `SETTING_HTML` |
| locale HTML 注入 | `validateLocales` 新增 HTML 标签拒绝 | `LOCALE_VALUE_INVALID` |
| `javascript:` / `data:text/html` / `http://` / `//host` URL | `isAllowedUrl` + richtext 链接协议校验 | `isAllowedUrl` 收紧（拒绝 `//`）、新增 richtext markdown 链接协议校验 `SETTING_URL` |
| 未知组件/模板/非法版本/registry 不匹配/preview 路径 | 字段级错误 | `COMPONENT_UNKNOWN` / `TEMPLATE_SCHEMA` / `MANIFEST_COMPAT` / `MANIFEST_SCHEMA` |
| 未声明设置、缺失必填、非法默认值/数据类型 | `checkSettingValue` / `resolveSettings` 拒绝 | `SETTING_UNKNOWN` / `SETTING_REQUIRED` / `SETTINGS_DEFAULT_INVALID` / `SETTINGS_DATA_UNKNOWN_KEY` |
| JSON 深度/长度/组件数超限 | 字段类型/长度与 section/block ≤30 | `TEMPLATE_SCHEMA` / `SETTING_LENGTH` / `SECTION_LIMIT` / `BLOCK_LIMIT` |
| 路径穿越/符号链接/隐藏/禁用扩展名/不安全 SVG | loader `fileErrors`（SVG 新增 iframe/embed/object、`<style>`、外部 `url()`、`@import` 拒绝） | `FILE_*` / `SVG_UNSAFE`（新增 `<style>` 拒绝）/ zip-slip `FILE_PATH_TRAVERSAL` |

### 14.4 预览/激活/回滚生命周期

- `state.ts` 在 `previewTheme`/`activateTheme` 入口强制 `validateBundle`，非法、含锁定模板、含 `fileErrors` 的包均抛 `ThemeStateError`，不写 preview/active/versions。
- `persistContent` 在创建/清空目录前先校验全部相对路径（拒绝空、绝对路径、盘符、反斜杠、`.`/`..` 与越界），避免异常留下半成品目录；激活时若版本未登记或目录缺失会重写内容，已登记版本走不可变 checksum/落盘哈希校验。
- 生命周期测试覆盖：非法包拒绝、preview 单槽位替换且不改变 active/previous、v1↔v2 连续回滚/重做与 settings_data 快照、落盘目录篡改时重复激活与回滚均被拒、版本历史与内容目录按不同版本去重、非法文件路径不写越界文件。
- 说明：规格未定义固定版本数上限，本切片以“同版本去重 + 单 preview 槽位”保证不发生重复目录膨胀；正式多租户配额留待 API/对象存储阶段。

### 14.5 渲染 parity 夹具

- `starter-theme/theme/` 为 theme-kit Starter 主题的完整 vendored 副本（含 `preview.png`、11 模板、settings、locales、assets/logo.svg）。
- `starter-theme/cases/<template>/data.json` 提供确定性 `ctx`（locale=en、params/searchParams 与 Mock 数据形状：商品、分类、购物车、页面、博客、文章、订单查询/状态等）；`expected.json` 为 `resolveTemplate` 输出的完整渲染树。
- `starter-parity.test.ts` 校验 11 例齐全、组件类型均在 registry v1 内，并断言 `resolveTemplate` 与 `renderPage` 结果均与 expected 完全一致且无降级。

## 15. W23 补充：服务端主题 API 消费与回退（DEBT-M2-001 前端部分）

### 15.1 流程

新增服务端模块 `lib/theme/remote.ts`（仅被服务端组件 / Route Handler / 测试引用，导入链含 `node:fs`，不进入 client bundle）：

1. 发起 `GET ${API_BASE}/api/v1/theme/active`（`API_BASE` 依次取 `API_BASE_URL` → `NEXT_PUBLIC_API_BASE_URL` → `lib/api.ts` 的 `API_BASE` → `http://localhost:8080`；`Accept: application/json`、`cache: 'no-store'`、`AbortSignal.timeout(1500)`）；
2. 200：结构守卫 `isActiveThemePayload` → `mapActiveThemeToBundle` → `validateBundle` 门禁；通过返回 `{ bundle, source: 'api', info }`，`info = { themeKey, version, checksum, assetsUrlPrefix, assets[] }`；
3. 404 / 503 / 网络错误 / 超时 / 响应畸形 / 映射异常 / `validateBundle` 不通过：`console.warn`（含状态码或错误摘要）并回退 `loadDefaultTheme()`（`{ bundle, source: 'local' }`）；**绝不抛错、绝不渲染未校验远程包**；
4. `lib/theme/page-props.ts` 的 `buildThemePageProps` 改为 `async`（返回 `Promise<ThemePageProps>`）：`await resolveActiveThemeBundle()` 后用 active bundle 调 `renderPage(bundle, template, { fallbackBundle, locale, ctx })`；远程主题生效时 `fallbackBundle` 仍为本地默认主题（远程缺模板/解析失败时优雅降级），本地默认主题也无法加载时保持 `minimalFallbackPage`；
5. 13 个页面调用点（`app/page.tsx`、`app/not-found.tsx`、`app/products/page.tsx`、`app/products/[id]/page.tsx`、`app/collections/page.tsx`、`app/collections/[handle]/page.tsx`、`app/search/page.tsx`、`app/cart/page.tsx`、`app/pages/[slug]/page.tsx`、`app/blog/page.tsx`、`app/blog/[slug]/page.tsx`、`app/orders/lookup/page.tsx`、`app/orders/[id]/page.tsx`）全部改为 `await buildThemePageProps(...)`；`not-found.tsx`、`cart/page.tsx`、`orders/lookup/page.tsx` 改为 async 服务端组件；
6. Next 静态预渲染控制流：静态生成期间 Next 的 `fetch` 会抛出 `digest=DYNAMIC_SERVER_USAGE` 错误。`isNextDynamicServerError` 识别后由 `resolveActiveThemeBundle` / `buildThemePageProps` / 资源代理原样抛回给 Next（不写入 warn、不当作网络错误吞掉），路由按需标记为动态渲染，确保 `/_not-found` 与 404 在运行时使用 active 主题；`next build` 路由表全部为动态（`ƒ`）。

映射规则（`mapActiveThemeToBundle(active)`）：

- `manifest` ← `active.manifest`；`settingsSchema` ← `active.settings_schema`；
- `settingsData`：按 `settings.ts` 的 `resolveSettings` 语义与 schema 默认值合并（active 指针快照显式值覆盖默认值、缺省键回填默认值；未知 key / 非法值写入 `fileErrors`，由 `validateBundle` 拒绝整个远程包）；
- `templates` ← `active.templates`（保留全部键，锁定模板 `checkout` 等交给 `validateBundle` 显式拒绝，不静默丢弃）；
- `locales` 键归一化：`en.default.json` / `en.default` → `en`、`zh-CN.json` → `zh-CN`；
- `assets`：映射为 `{ path, size }`（契约 `size_bytes`）；远程资源额外执行与 loader 对等的安全校验（`assets/` 前缀、路径段/文件名字符集、禁止/白名单扩展名、`sha256` 64 位十六进制、`size_bytes` 非负整数），违规写入 `fileErrors`；
- `files` 留空；附加 `remoteInfo { themeKey, version, checksum, assetsUrlPrefix: '/api/v1/theme/active/assets' }`，不改变 `renderPage` 输出结构。

### 15.2 环境变量

| 变量 | 取值 | 默认 | 说明 |
|---|---|---|---|
| `THEME_SOURCE` | `auto` / `api` / `local` | `auto` | `local` 直接使用本地默认主题并跳过 API（离线/旧部署）；`api` 强制调用 API（失败仍回退本地并 warn，不抛错）；非法值按 `auto` 处理 |
| `THEME_API_REVALIDATE_SECONDS` | 非负数字（秒） | `30` | 远程成功结果缓存 TTL；`0` 禁用全部主题 API 缓存；非法值回退 30 |
| `API_BASE_URL` | URL | 未设置 | 服务端 API 基地址优先项；其次 `NEXT_PUBLIC_API_BASE_URL`、`lib/api.ts` 的 `API_BASE` |

### 15.3 缓存与并发

- 成功结果（`source: 'api'`）缓存 `THEME_API_REVALIDATE_SECONDS`（默认 30s）；失败/回退结果短缓存 5s（若配置的成功 TTL 小于 5s 则取配置值），避免 API 故障时每请求都回源；
- 并发请求复用同一个 in-flight promise（去重为单次 fetch）；
- 支持注入 `fetchImpl` / `now` / `timeoutMs` / `apiBase` 便于 vitest 测试；`resetThemeCacheForTests()` 清空 active 结果缓存与 in-flight 状态；远程资源字节缓存由 `resetThemeAssetCacheForTests()` 清空。

### 15.4 降级矩阵

| 场景 | 渲染结果 | 日志 | 缓存 |
|---|---|---|---|
| 200 且 `validateBundle` 通过 | 远程 active 主题 | — | 成功 TTL（默认 30s，可配） |
| 200 但含锁定模板/未知组件/禁止扩展名/非法 settings_data 等 | 本地默认主题 | `console.warn`（错误摘要） | 失败短缓存 5s |
| 404 `THEME_NOT_ACTIVE` | 本地默认主题 | warn（含 404 + code） | 失败短缓存 5s |
| 503 `THEME_STORAGE_UNAVAILABLE` | 本地默认主题 | warn（含 503 + code） | 失败短缓存 5s |
| 其他非 2xx / 网络错误 / 1500ms 超时 / JSON 畸形 | 本地默认主题 | warn | 失败短缓存 5s |
| `THEME_SOURCE=local` | 本地默认主题 | — | 不访问 API、不缓存 |
| 本地默认主题也加载失败 | `minimalFallbackPage` | warn | — |

### 15.5 远程主题资产代理（`/theme-assets/[...path]`）

- 保留既有同步 `handleThemeAssetRequest(request, rawSegments?, themeDir?)`（本地默认主题，UC-THEME-008 行为与 `tests/theme-assets.test.ts` 不变）；
- 新增 `handleThemeAssetRequestAsync(request, rawSegments?, opts?)`，`app/theme-assets/[...path]/route.ts` 改用异步入口：
  1. 先执行与同步版本相同的 `parseThemeAssetPathname` 与 `rawSegments` 一致性校验（穿越/编码变体/非白名单扩展名返回 400/404，且不接触主题 API）；
  2. `THEME_SOURCE !== 'local'` 且 `resolveActiveThemeBundle()` 返回 `source: 'api'` 时，仅当请求路径（去 `assets/` 前缀的 `relPath`）在 active 主题 `assets` 清单内才代理：`GET ${API_BASE}/api/v1/theme/active/assets/<relPath>`（带 `Accept`、1500ms 超时、`cache: 'no-store'`）；
  3. 客户端 `If-None-Match` 命中 active asset `sha256`（`"<sha256>"` 或 `*`）时直接返回 304，不再拉取资产字节；
  4. 成功响应带 `Content-Type`（复用 `ALLOWED_ASSET_CONTENT_TYPES`）、`Content-Length`、`ETag: "<sha256>"`、`Cache-Control: public, max-age=31536000, immutable`、`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`；并校验回源字节 sha256 与清单一致，不一致按失败处理；
  5. 远程资源字节进程内缓存 60s（键为 `sha256:relPath`，最多 64 项）；
  6. 资产不在清单、API 404/503/网络错误/超时/内容校验和不符：回退本地默认主题 `handleThemeAssetRequest`（本地也没有则 404）；`THEME_SOURCE=local` 时完全走原逻辑。

### 15.6 测试与证据

- `tests/theme-remote.test.ts`（21 例，`// spec: UC-THEME-019`）：ActiveTheme 映射字段、locale 键归一化、settings_data 合并与未知键拒绝、200 正常解析、404/503/网络错误/超时回退、锁定模板/未知组件/禁止扩展名被 `validateBundle` 拒绝并回退、TTL 缓存与过期重取、`THEME_API_REVALIDATE_SECONDS` 覆盖/0 禁用、失败短缓存、并发去重、`THEME_SOURCE=local` 不 fetch、`THEME_SOURCE=api` 强制回退、`resetThemeCacheForTests`、Next `DYNAMIC_SERVER_USAGE` 错误原样抛回、远程模板渲染与本地不同、`buildThemePageProps` 采用远程模板。
- `tests/theme-remote-assets.test.ts`（8 例，`// spec: UC-THEME-020`）：远程资产代理响应头与字节、If-None-Match 304、穿越/编码变体 400/404、API 失败（404/503/网络）回退本地、资产不在清单回退本地/404、`THEME_SOURCE=local` 走本地、60s 缓存、回源字节 sha256 不符回退。

## 16. 波次 7 补充：默认主题 Aurelle 视觉改版（2027-01-01）

> 仅视觉与版式改版，不改变主题 DSL、组件 registry、校验规则、设置键与锁定页边界（UC-THEME-001..023 行为不变）。

- **主题包**（`storefront/themes/default/`）：`theme.json` 的 `id` 保持 `com.niceshoply.default`、`name` 改为 `"Aurelle"`、`version` `"2.0.0"`；tokens 改为 ink `#211f1c` / linen `#f6f4f0` / line `#dedad4`、正文 `14px/1.5` 无衬线 + 衬线标题（`headingScale 1.25`）、零圆角、`layout.pageWidth 1680`。`config/settings_schema.json` 与 `settings_data.json` 保留旧默认主题全部 8 个设置键（`announcement_text`/`announcement_link`/`header_logo=/theme-assets/logo.svg`/`header_show_search`/`header_show_cart`/`header_sticky`/`footer_text`/`footer_show_payment_icons`），`locales/en.default.json` 与 `zh-CN.json` 键集不变（`labelKey` 仍存在）；`assets/logo.svg` 换为 Aurelle 字标，新增 `assets/images/{hero,knit,blazer,cashmere,dress,leather}.webp`（图片设置引用 `image` 资源，经 `/theme-assets/[...path]` 提供）。11 个模板全部重写且仍含 `announcement-bar` + `header` + `footer` 全局组件；首页 `templates.index.json` 的 `sections.hero` 仍为 `hero-banner`（`theme-remote.test.ts` 远程覆盖夹具继续有效，hero 默认文案为「秋日精选」）。
- **首屏与全局组件**：公告条（深色 `#211f1c`）、三栏页头（移动菜单按钮 + 品牌 logo + 7 项导航：首页/全部商品/分类/品牌故事 `/pages/about`/品牌杂志/我的订单/订单查询 + 搜索切换面板 `/search?q=` + 登录态/登录 + 购物车角标）、分栏页脚（品牌 + 文案 + 选购/客户服务/探索三组链接 + 版权/驱动/可选支付图标）。
- **内容组件（`components/theme/v2/*`）**：全部 32 个 registry v1 组件保留原有数据来源、交互与降级行为（API 失败/空态提示、服务端数据与客户端回退、加购/数量/删除/筛选/查询/退出等），仅重写 markup 与 className 为 `.au-*`；`ThemeRenderer` 不再包固定宽 `.ns-container`，由各 section 的 `.ns-section` CSS（`--au-gutter` / `--ns-layout-page-width`）控制宽度与留白，hero/story/newsletter 为全幅区块。`app/globals.css` 提供 `.theme-root` 下的完整 Aurelle 设计系统与 ≤1120px / ≤760px 响应式规则（含 `prefers-reduced-motion`）。
- **Legacy 锁定页**：`components/SiteHeader.tsx`、`components/theme/Footer.tsx`、`app/(legacy)/layout.tsx` 改用同一 Aurelle 页头/页脚样式，路由与功能不变。
- **验证**：`pnpm -C storefront typecheck`、`vitest` 134 用例（含 `starter-theme` 11 模板无降级、`theme-assets` logo 断言、`theme-remote` 21 用例）、`next build` 通过；预览栈 Playwright 桌面/移动走查见 `../niceshoply-shared/docs/ai/evidence/multiagent-wave7-2027-01-01.md`。
