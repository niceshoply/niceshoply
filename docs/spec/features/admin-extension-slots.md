# 功能规格：Admin 后台扩展 Slot iframe 宿主（ExtensionSlotHost）

- 需求 ID：`REQ-NICESHOPLY-053`（扩展宿主与插件生态）
- 所属系统/产品目录：`niceshoply` / `niceshoply/admin`
- 状态：已实现（`typecheck` / `build` 通过；vitest 单测因沙箱安装权限受限待补，见 §9）
- 版本：W16（M2-01b 消费端）
- 关联契约：`niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml`（`GET /api/admin/v1/admin-slots`、`AdminSlot`、`AdminSlotList`）
- 关联文档：`niceshoply/docs/spec/extensions/extension-webhooks-slots.md`（W13 领域/接口规范，只读）；本文件补充 Admin 宿主实现约定，不修改上述规范。

## 1. 背景与目标

W13 已交付 `GET /api/admin/v1/admin-slots?slot=<slot>&resource_id=<id>`：管理员 Bearer JWT + `extensions:manage` 权限下，返回当前租户已启用、声明该 slot 且已授予 `admin:slot` 的扩展条目：

```json
{
  "items": [
    {
      "plugin_id": "com.example.orders",
      "slot": "order.details.card",
      "resource_id": "0b6f...",
      "entry_url": "https://ext.example.com/admin/order-card",
      "session_token": "nsss_...",
      "expires_in": 300,
      "expires_at": "2026-12-31T12:00:00Z"
    }
  ]
}
```

后台需要一个统一宿主，把扩展的 HTTPS iframe 入口嵌入订单、商品、设置页面，并在不共享后台 Cookie/Storage 的前提下，把短期 `admin:slot` session token 通过 `postMessage` 交给扩展。

目标：

- 纯函数层 `admin/lib/slots.ts` 可独立单测：类型、拉取、origin 校验、init 消息构造、iframe 消息校验、高度夹取与 token 过期判断；
- 客户端组件 `admin/components/ExtensionSlotHost.tsx` 承载 iframe 渲染、postMessage 握手、resize 与错误/空态降级；
- 最小改动接入现有订单页、商品流程，并新增设置页与导航入口；
- 扩展未安装、无权限或 API 异常时不破坏后台页面可用性。

## 2. 支持槽位与页面接入

| slot | 接入页面 | resource_id | 说明 |
|---|---|---|---|
| `order.details.card` | `admin/app/orders/[id]/page.tsx` 底部 | 订单 id（`useParams`） | 仅在订单加载成功后渲染 |
| `orders.index.bulk` | `admin/app/orders/page.tsx` 底部 | 固定 `orders` | 列表批量操作扩展；后续如接入批量选择上下文再调整 |
| `product.details.card` | 新增最小 `admin/app/products/[id]/page.tsx` | 商品 id（`useParams`） | 商品列表商品名链接到详情页；不破坏列表现有上下架/编辑交互 |
| `settings.page` | 新增 `admin/app/settings/page.tsx` | 固定 `general` | `AdminHeader` 新增「设置」`/settings` 导航 |

说明：W16 不实现扩展安装/启停/Webhook 管理 UI；`/extensions` 管理页面留给后续任务。

## 3. 拉取与错误处理

- `fetchAdminSlots(slot, resourceId)` 使用 `admin/lib/api.ts` 的 `api()` 客户端（GET，自动附带管理员 `Authorization: Bearer`），通过 `URLSearchParams` 编码 `slot` 与 `resource_id`。
- `resourceId` 为空/纯空白时不发请求，本地返回 `{ status: 0, data: { items: [] }, error: '缺少 resource_id' }`。
- 组件挂载/参数变化/单次重载时调用 `fetchAdminSlots`：
  - `401`：跳转 `/login`，不渲染；
  - `403` / `404`：静默不渲染（仅 `console.warn`，不打扰管理员）；
  - 其他非 200、响应体格式异常或网络异常：显示轻量提示 `扩展暂时无法加载：<原因>`；
  - `200` 且 `items` 为空：保持空态不渲染任何容器；
  - `200` 中 `entry_url` 非法（非 https、含 userinfo、无法解析）：跳过该条并 warn，其余条目正常渲染。

## 4. 宿主 ↔ iframe postMessage 协议

### 4.1 iframe → 宿主

- `{ "type": "niceshoply:slot:ready" }`（可选 `height`，有限数字 `0..2000`）
- `{ "type": "niceshoply:slot:resize", "height": 480 }`（`height` 必须为有限数字 `0..2000`）

宿主校验（缺一不可）：

1. `event.source === iframe.contentWindow`；
2. `event.origin === slotOrigin(entry_url)`；
3. `isSlotMessage(event.data)` 通过（对象非 null、非数组，`type` 为上述两种之一，`height` 为有限数字且 `0..2000`）。

### 4.2 宿主 → iframe

- 收到合法 `ready` 后，宿主向该 iframe 发送：

```json
{
  "type": "niceshoply:slot:init",
  "slot": "order.details.card",
  "resource_id": "<订单 id>",
  "plugin_id": "com.example.orders",
  "session_token": "nsss_...",
  "expires_in": 300,
  "expires_at": "2026-12-31T12:00:00Z"
}
```

- 只复制上述协议字段（`buildInitMessage` 不携带 `entry_url` 等额外字段）；
- `postMessage(initMsg, origin)` 的目标 origin 固定为 `slotOrigin(entry_url)`，禁止使用 `'*'`；
- `ready` 带 `height` 或收到 `resize` 时更新 iframe 高度，夹取到 `80..2000`（默认初始 320）。

### 4.3 token 过期策略

- 宿主记录每个条目拉取时的本地接收时间 `receivedAtMs`；
- 收到 `ready` 时若 `now >= receivedAtMs + expires_in * 1000`：**不重发旧 `session_token`**；
- 同一 `(slot, resourceId)` 组合最多自动重新调用 `fetchAdminSlots` 一次（`reloadNonce`），获取新 token 后重新渲染 iframe；若再次过期不再循环刷新（需要管理员刷新页面）。

## 5. sandbox 与安全约束

- iframe 固定属性：
  - `sandbox="allow-scripts allow-forms allow-popups"`（**不含 `allow-same-origin`**，不共享后台 Cookie、localStorage、sessionStorage、DOM）；
  - `referrerPolicy="no-referrer"`；
  - `src` 仅使用通过 `slotOrigin` 校验的 HTTPS `entry_url`。
- `session_token` 绝不进入 URL query/片段、DOM 属性、`data-*`、HTML 注释或浏览器历史；仅通过上述 `postMessage` 发往精确 origin。
- 宿主监听 `window.message` 仅注册一次，组件卸载时 `removeEventListener`；`postMessage` 不做 `'*'` 广播。
- `slotOrigin` 拒绝 `http:`、`javascript:`、`data:`、相对路径、带 `username/password` 的 URL，无法解析返回 `null`。

## 6. UI 与样式

- 每个 slot 按条目渲染 `.card.slot-card`，顶部 muted 小标题显示 `plugin_id`（`.slot-plugin`）；
- 可选传入 `title`（如「扩展应用」「扩展批量操作」「扩展设置」）作为整个宿主的标题；
- iframe 使用 `.slot-frame`，宽度 100%、无边框、圆角继承现有卡片风格；
- 样式仅少量追加于 `admin/app/globals.css`（`.slot-host`/`.slot-title`/`.slot-card`/`.slot-plugin`/`.slot-frame`/`.slot-error`），不引入新 CSS 框架；
- 空态/隐藏态不占位；错误态显示一行 muted 文本并带 `role="status"`。

## 7. 组件接口

```ts
interface ExtensionSlotHostProps {
  slot: AdminSlotId;      // 'order.details.card' | 'product.details.card' | 'orders.index.bulk' | 'settings.page'
  resourceId: string;
  title?: string;
  height?: number;        // 默认 320，夹取 80..2000
}
```

`admin/lib/slots.ts` 导出：`ADMIN_SLOT_IDS`、`AdminSlotId`、`AdminSlot`、`AdminSlotList`、`fetchAdminSlots`、`slotOrigin`、`buildInitMessage`、`isSlotMessage`、`clampSlotHeight`、`slotExpiresAtMs`、`isSlotExpired` 及消息类型常量。

## 8. 构建配置说明

`admin/next.config.ts` 参照 storefront 既有约定：`output: 'standalone'` 与 `outputFileTracingRoot` 仅在非 Windows 平台启用。Windows 本地无法为 pnpm 依赖创建符号链接时的 `next build` 曾出现 `EBADF: bad file descriptor, symlink`；Linux 生产镜像保持 standalone 不变，Windows 本地仅验证编译、类型与页面生成。

## 9. 测试与验证状态

- 必跑验证（已通过）：

```powershell
& "<WS>\.agents\verify-web.ps1" -App admin -Build
# typecheck OK；next build 编译/TypeScript/静态生成 8/8 通过；build OK
# 路由表包含 /orders、/orders/[id]、/products、/products/[id]、/settings
```

- 单测状态（未完成，按任务方案 b 记录）：尝试在 workspace 根执行 `pnpm --filter @niceshoply/admin add -D vitest` 时，pnpm 需在用户目录打开 store operation lock；在沙箱内报 `ERR_PNPM_STORE_DIR_OPEN_OPERATION_LOCK`（拒绝访问），申请沙箱外权限未获批准，因此未安装 vitest、未写测试脚本与 `admin/tests/slots.test.ts`、未创建声称 `passing` 的 `UC-EXT-017.yaml`。待有权限的环境安装 vitest 后，应补充 `admin/vitest.config.ts`（`@` alias 指向 admin 根、node 环境）、至少 8 个用例（origin 解析、init 消息构造、message 校验、fetch 参数编码/空 resourceId 不发请求、高度夹取、token 过期）并再创建 UC 卡。

## 10. 限制与已知风险

1. **sandbox 与精确 origin 校验的浏览器语义冲突（重要）**：iframe 不启用 `allow-same-origin` 时其文档为 opaque origin，部分浏览器中该 iframe 发往父窗口的 `MessageEvent.origin` 可能序列化为 `"null"`，且父窗口向该 iframe 以 `https://...` 作为 `targetOrigin` 的 `postMessage` 可能因 origin 不匹配被丢弃。当前实现严格按 W16 要求执行「无 `allow-same-origin` + `event.origin === slotOrigin(entry_url)` + 精确 origin postMessage」，若真实浏览器联调发现消息不通，需要 W13/安全负责人重新评估协议（例如允许受控的 origin 策略或调整 sandbox 属性），不能在宿主单方面放开 `'*'` 或 `allow-same-origin`。
2. `fetchAdminSlots` 空 `resourceId` 使用 `status: 0` 作为本地短路标记；组件在调用前已先判空并进入隐藏态。
3. `orders.index.bulk` 暂以固定 `resource_id=orders` 接入，未与订单列表勾选行上下文联动；无批量选择状态。
4. 商品扩展卡片采用新增最小 `/products/[id]` 详情页方案；详情页目前不加载商品管理详情数据，仅显示商品 id 与 slot 宿主；商品列表名称链接到该页。
5. token 过期仅在同一 `(slot, resourceId)` 首次过期的 `ready` 时自动重拉一次；重拉后的 iframe 若仍失败/过期不会自动重试，依赖管理员刷新。
6. 403/404 静默处理使管理员看不到扩展被禁用/无权限原因（仅 console.warn），符合「不打扰管理员」要求但不利排障。
7. 未实现扩展管理页面、未对扩展后端校验 `admin:slot` token 的 API 做对接（均属其他任务范围）。
8. 未新增自动化单测与 UC-EXT-017 卡（原因见 §9），需后续补齐。
