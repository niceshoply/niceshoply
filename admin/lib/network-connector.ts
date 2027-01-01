// Network Connector 管理纯函数与 API 封装（/api/admin/v1/network-connector*，权限 network-connector:manage）。
// spec: UC-ADMIN-007
//   GET  /api/admin/v1/network-connector            状态（全部字段显式输出，未连接字段为 null）
//   POST /api/admin/v1/network-connector/connect    绑定连接（body {network_base_url, binding_code, node_name, official_domain?}）
//   POST /api/admin/v1/network-connector/disconnect 断开连接（空 body 允许；本地始终断开，远端撤销尽力而为）
//   POST /api/admin/v1/network-connector/sync       触发全量同步（202 {queued:true}；空 body 允许）
// 写操作 Idempotency-Key 必填（16..255）：调用方可显式传入（失败重试时复用同一键），缺省时用 ./api 的 idemKey() 生成。
// 本模块不依赖 React/DOM，可在 Node 单测中直接调用。
import { api, API_BASE, getAdminToken, idemKey, type ApiResult } from './api';
import { redirectToLogin } from './media';
import { formatThemeErrorDetails } from './themes';

// ---------------------------------------------------------------------------
// 类型（与 niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml 对齐）
// ---------------------------------------------------------------------------

export const NETWORK_CONNECTOR_STATES = ['disabled', 'disconnected', 'connected', 'error'] as const;
export type NetworkConnectorState = (typeof NETWORK_CONNECTOR_STATES)[number];

// 契约 NetworkConnectorStatus：全部字段都会出现在响应中（未连接时显式 null）。
export interface NetworkConnectorStatus {
  enabled: boolean;
  state: NetworkConnectorState | string;
  node_id: string | null;
  node_name: string | null;
  network_base_url: string | null;
  connected_at: string | null;
  last_heartbeat_at: string | null;
  last_sync_at: string | null;
  pending_outbox: number;
  last_error: string | null;
  full_sync_generation: number | null;
}

// 契约 NetworkConnectorConnectRequest（additionalProperties:false；official_domain 可省略）。
export interface NetworkConnectorConnectRequest {
  network_base_url: string;
  binding_code: string;
  node_name: string;
  official_domain?: string;
}

// 契约 NetworkConnectorSyncAccepted（queued 固定为 true）。
export interface NetworkConnectorSyncAccepted {
  queued: boolean;
}

export interface ConnectorWriteOptions {
  // 调用方显式传入的 Idempotency-Key（16..255）；缺省/空串时自动生成。
  idempotencyKey?: string | null;
  // 测试或特殊场景可显式覆盖 Bearer token（undefined = 读取本地 localStorage）。
  token?: string | null;
}

// 与后端 domain.ValidateConnectInput / 契约 NetworkConnectorConnectRequest 对齐的限额。
export const CONNECT_BASE_URL_MAX_LENGTH = 2048;
export const CONNECT_BINDING_CODE_MAX_LENGTH = 128;
export const CONNECT_NODE_NAME_MAX_LENGTH = 120;
export const CONNECT_OFFICIAL_DOMAIN_MAX_LENGTH = 253;
export const CONNECT_OFFICIAL_DOMAIN_PATTERN =
  /^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$/;
export const IDEMPOTENCY_KEY_MIN_LENGTH = 16;
export const IDEMPOTENCY_KEY_MAX_LENGTH = 255;

// ---------------------------------------------------------------------------
// 状态规范化与展示
// ---------------------------------------------------------------------------

function textOrNull(value: unknown): string | null {
  return typeof value === 'string' && value.length > 0 ? value : null;
}

/**
 * 规范化 GET /connect /disconnect 返回的 NetworkConnectorStatus：
 * - enabled 缺省 false；state 缺失时按 enabled 回退为 disconnected / disabled；
 * - 可空字段（node_id、node_name、network_base_url、connected_at、last_heartbeat_at、last_sync_at、
 *   last_error、full_sync_generation）统一为 null；
 * - pending_outbox 缺失/负数/非数值归 0。
 */
export function normalizeNetworkConnectorStatus(
  raw: Partial<NetworkConnectorStatus> | null | undefined,
): NetworkConnectorStatus {
  const r = raw ?? {};
  const enabled = r.enabled === true;
  const state =
    typeof r.state === 'string' && r.state.trim() !== ''
      ? r.state
      : enabled
        ? 'disconnected'
        : 'disabled';
  const pendingRaw = r.pending_outbox;
  const pendingOutbox =
    typeof pendingRaw === 'number' && Number.isFinite(pendingRaw) && pendingRaw > 0 ? Math.floor(pendingRaw) : 0;
  const genRaw = r.full_sync_generation;
  const generation =
    typeof genRaw === 'number' && Number.isFinite(genRaw) && genRaw >= 1 ? Math.floor(genRaw) : null;
  return {
    enabled,
    state,
    node_id: textOrNull(r.node_id),
    node_name: textOrNull(r.node_name),
    network_base_url: textOrNull(r.network_base_url),
    connected_at: textOrNull(r.connected_at),
    last_heartbeat_at: textOrNull(r.last_heartbeat_at),
    last_sync_at: textOrNull(r.last_sync_at),
    pending_outbox: pendingOutbox,
    last_error: textOrNull(r.last_error),
    full_sync_generation: generation,
  };
}

export function connectorStateLabel(state: string): string {
  switch (state) {
    case 'disabled':
      return '未启用（disabled）';
    case 'disconnected':
      return '未连接（disconnected）';
    case 'connected':
      return '已连接（connected）';
    case 'error':
      return '异常（error）';
    default:
      return state;
  }
}

export function connectorStateBadgeClass(state: string): string {
  switch (state) {
    case 'connected':
      return 'badge';
    case 'disconnected':
      return 'badge badge-info';
    case 'error':
      return 'badge badge-warn';
    case 'disabled':
    default:
      return 'badge badge-muted';
  }
}

type StateLike = Pick<NetworkConnectorStatus, 'enabled' | 'state'> | null | undefined;

// 仅启用且未连接（disconnected）时可 connect（error 状态需先 disconnect 清除异常连接行）。
export function canConnect(status: StateLike): boolean {
  return Boolean(status && status.enabled && status.state === 'disconnected');
}

// 仅启用且已连接（connected）时可触发全量同步（未连接/异常/未启用后端返回 409 CONFLICT_STATE）。
export function canSync(status: StateLike): boolean {
  return Boolean(status && status.enabled && status.state === 'connected');
}

// 已连接（connected）或异常（error）时可断开（未连接/未启用时断开为幂等 200，无实际动作）。
export function canDisconnect(status: StateLike): boolean {
  return Boolean(status && status.enabled && (status.state === 'connected' || status.state === 'error'));
}

// ---------------------------------------------------------------------------
// connect 表单：草稿、校验与请求体构造
// ---------------------------------------------------------------------------

// 表单初始草稿（字段名与契约请求体一致，提交前由 buildConnectRequest 去空白）。
export function emptyConnectForm(): NetworkConnectorConnectRequest {
  return { network_base_url: '', binding_code: '', node_name: '', official_domain: '' };
}

function charLength(value: string): number {
  // 与后端 utf8.RuneCountInString 对齐：按 Unicode 码点计数。
  return Array.from(value).length;
}

/**
 * connect 表单前置校验（与后端 domain.ValidateConnectInput 规则对齐的轻量版本），返回 null 表示通过：
 * - network_base_url：必填、≤2048、合法 URL、仅 https、无 userinfo/query/fragment、不能有路径（仅协议+主机）；
 * - binding_code：必填、≤128 字符；
 * - node_name：必填、≤120 字符；
 * - official_domain：可选；填写时必须是小写域名（不含协议与路径，≤253）。
 */
export function validateConnectForm(input: NetworkConnectorConnectRequest): string | null {
  const base = (input?.network_base_url ?? '').trim();
  if (!base) return '请填写 Network 基址（network_base_url）';
  if (base.length > CONNECT_BASE_URL_MAX_LENGTH) {
    return `network_base_url 不能超过 ${CONNECT_BASE_URL_MAX_LENGTH} 个字符`;
  }
  let parsed: URL;
  try {
    parsed = new URL(base);
  } catch {
    return 'network_base_url 必须是合法的 https URL（如 https://network.example.com）';
  }
  if (parsed.protocol !== 'https:') {
    return 'network_base_url 必须使用 https://（不允许 http 或其它协议）';
  }
  if (!parsed.hostname) {
    return 'network_base_url 必须是合法的 https URL（如 https://network.example.com）';
  }
  if (parsed.username || parsed.password) {
    return 'network_base_url 不能包含用户名或密码（userinfo）';
  }
  if (parsed.search || parsed.hash) {
    return 'network_base_url 不能包含查询串（?）或片段（#）';
  }
  if (parsed.pathname !== '' && parsed.pathname !== '/') {
    return 'network_base_url 不能包含路径（仅填写协议与主机，如 https://network.example.com）';
  }

  const code = (input?.binding_code ?? '').trim();
  if (!code) return '请填写 Network 管理端签发的一次性绑定码（binding_code）';
  if (charLength(code) > CONNECT_BINDING_CODE_MAX_LENGTH) {
    return `binding_code 不能超过 ${CONNECT_BINDING_CODE_MAX_LENGTH} 个字符`;
  }

  const name = (input?.node_name ?? '').trim();
  if (!name) return '请填写节点名称（node_name）';
  if (charLength(name) > CONNECT_NODE_NAME_MAX_LENGTH) {
    return `node_name 不能超过 ${CONNECT_NODE_NAME_MAX_LENGTH} 个字符`;
  }

  const domain = typeof input?.official_domain === 'string' ? input.official_domain.trim().toLowerCase() : '';
  if (domain) {
    if (domain.length > CONNECT_OFFICIAL_DOMAIN_MAX_LENGTH) {
      return `official_domain 不能超过 ${CONNECT_OFFICIAL_DOMAIN_MAX_LENGTH} 个字符`;
    }
    if (!CONNECT_OFFICIAL_DOMAIN_PATTERN.test(domain)) {
      return 'official_domain 必须是小写域名（不含协议与路径，如 shop.example.com）；留空由服务端按站点配置推导';
    }
  }
  return null;
}

/**
 * 构造 connect 请求体：去空白、base URL 去尾部 `/`、official_domain 小写并在留空时省略该字段
 * （契约 additionalProperties:false，省略时由服务端按 STOREFRONT_PUBLIC_URL 推导）。
 */
export function buildConnectRequest(input: NetworkConnectorConnectRequest): NetworkConnectorConnectRequest {
  const req: NetworkConnectorConnectRequest = {
    network_base_url: (input?.network_base_url ?? '').trim().replace(/\/+$/, ''),
    binding_code: (input?.binding_code ?? '').trim(),
    node_name: (input?.node_name ?? '').trim(),
  };
  const domain = typeof input?.official_domain === 'string' ? input.official_domain.trim().toLowerCase() : '';
  if (domain) req.official_domain = domain;
  return req;
}

// ---------------------------------------------------------------------------
// 错误码 → 中文提示（保留后端 message；VALIDATION_FAILED 把 details 拼成字段清单）
// ---------------------------------------------------------------------------

const CONNECTOR_ERROR_HINTS: Record<string, string> = {
  VALIDATION_FAILED: '请求参数校验失败',
  VALIDATION_REQUIRED_FIELD: '缺少必填字段',
  VALIDATION_INVALID_FORMAT: '参数格式不正确',
  VALIDATION_OUT_OF_RANGE: '参数超出允许范围',
  CONFLICT_STATE: '当前连接状态不允许该操作（已连接/未连接/未启用），请刷新状态后重试',
  CONFLICT_IDEMPOTENCY: '重复请求与首次请求不一致，请刷新后重试',
  NETWORK_CONNECTOR_DISABLED: 'Network Connector 未启用（部署配置 NETWORK_CONNECTOR_ENABLED=false）',
  NETWORK_UNAVAILABLE: '无法连接 Network 服务（不可达或超时），未保存任何连接信息，请稍后重试',
  RATE_LIMITED: '请求过于频繁，请稍后重试',
  INTERNAL_ERROR: '服务器内部错误（请检查 NETWORK_CONNECTOR_SECRET_KEY 等服务端配置）',
  NOT_FOUND: '资源不存在或已被删除',
  AUTH_UNAUTHENTICATED: '登录已失效，请重新登录',
  AUTH_TOKEN_EXPIRED: '登录已失效，请重新登录',
  AUTH_FORBIDDEN: '当前账号没有 Network Connector 管理权限（需要 network-connector:manage）',
};

/**
 * 把 Network Connector 错误码映射为中文提示，并保留后端 message 与 details：
 * - 命中错误码：`中文提示（details 字段清单）：后端 message`（无 details 则无括号段；
 *   message 为空或与提示/错误码相同时只返回中文提示段）；
 * - 未命中错误码：后端 message，其次 details 字段清单，最后 fallback；
 * - 默认 fallback 为「操作失败」。
 */
export function connectorErrorMessage(
  code: string | null | undefined,
  message?: string | null,
  details?: unknown,
  fallback = '操作失败',
): string {
  const key = typeof code === 'string' ? code.trim() : '';
  const hint = key ? CONNECTOR_ERROR_HINTS[key] : undefined;
  const msg = typeof message === 'string' ? message.trim() : '';
  const fieldLines = formatThemeErrorDetails(details);
  const detailText = fieldLines.length > 0 ? `（${fieldLines.join('；')}）` : '';
  if (hint) {
    const head = `${hint}${detailText}`;
    if (msg && msg !== hint && msg !== key) return `${head}：${msg}`;
    return head;
  }
  if (msg) return msg;
  if (fieldLines.length > 0) return fieldLines.join('；');
  return fallback;
}

// 从 ApiResult 取出 code/message/details 并映射为中文提示（页面统一入口）。
export function connectorResultError<T>(r: ApiResult<T>, fallback = '操作失败'): string {
  const data =
    r && typeof r.data === 'object' && r.data !== null
      ? (r.data as { code?: unknown; message?: unknown; details?: unknown })
      : {};
  const code = typeof data.code === 'string' ? data.code : '';
  const msg = typeof data.message === 'string' ? data.message : r?.error ?? '';
  return connectorErrorMessage(code, msg, data.details, fallback);
}

// ---------------------------------------------------------------------------
// 写请求封装：POST + Idempotency-Key（调用方可传键复用；缺省由 idemKey() 生成）
// ---------------------------------------------------------------------------

// Idempotency-Key 长度校验（契约 16..255）；返回 null 表示通过。
export function validateIdempotencyKey(key: string): string | null {
  const k = typeof key === 'string' ? key.trim() : '';
  if (k.length < IDEMPOTENCY_KEY_MIN_LENGTH || k.length > IDEMPOTENCY_KEY_MAX_LENGTH) {
    return `Idempotency-Key 长度必须在 ${IDEMPOTENCY_KEY_MIN_LENGTH}..${IDEMPOTENCY_KEY_MAX_LENGTH} 个字符之间`;
  }
  return null;
}

// 内部：POST JSON 或空 body；始终携带 Authorization（有 token 时）与 Idempotency-Key；401 清除 token 并跳转 /login。
async function connectorWrite<T>(
  path: string,
  body: unknown,
  opts: ConnectorWriteOptions = {},
): Promise<ApiResult<T>> {
  let key: string;
  const provided = typeof opts.idempotencyKey === 'string' ? opts.idempotencyKey.trim() : '';
  if (provided) {
    const keyErr = validateIdempotencyKey(provided);
    if (keyErr) return { status: 0, data: {} as T, error: keyErr };
    key = provided;
  } else {
    key = idemKey();
  }

  const headers: Record<string, string> = { Accept: 'application/json' };
  const token = opts.token === undefined ? getAdminToken() : opts.token;
  if (token) headers['Authorization'] = `Bearer ${token}`;
  headers['Idempotency-Key'] = key;

  const init: RequestInit = { method: 'POST', headers, cache: 'no-store' };
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body);
  }

  let res: Response;
  try {
    res = await fetch(`${API_BASE}${path}`, init);
  } catch {
    return { status: 0, data: {} as T, error: '无法连接 API' };
  }
  const text = await res.text();
  let parsed: unknown = {};
  try {
    parsed = text ? JSON.parse(text) : {};
  } catch {
    parsed = { message: text };
  }
  const errBody = (parsed ?? {}) as { code?: string; message?: string; details?: unknown };
  if (!res.ok) {
    if (res.status === 401) redirectToLogin();
    // 失败时把错误响应体保留在 data 中，页面可继续通过 connectorResultError 读取 code/message/details。
    return {
      status: res.status,
      data: parsed as T,
      error: connectorErrorMessage(errBody.code, errBody.message, errBody.details),
    };
  }
  return { status: res.status, data: parsed as T };
}

// ---------------------------------------------------------------------------
// API 封装
// ---------------------------------------------------------------------------

// 状态：GET /api/admin/v1/network-connector（200 NetworkConnectorStatus）。
export async function getNetworkConnectorStatus(): Promise<ApiResult<NetworkConnectorStatus>> {
  const r = await api<NetworkConnectorStatus>('/api/admin/v1/network-connector');
  if (r.status === 200) {
    return { ...r, data: normalizeNetworkConnectorStatus(r.data) };
  }
  return r;
}

/**
 * 绑定连接 Network：POST /api/admin/v1/network-connector/connect（200 NetworkConnectorStatus）。
 * 表单先经 validateConnectForm 本地校验（不通过不发请求）；请求体经 buildConnectRequest 规范化。
 */
export async function connectNetworkConnector(
  input: NetworkConnectorConnectRequest,
  opts: ConnectorWriteOptions = {},
): Promise<ApiResult<NetworkConnectorStatus>> {
  const pre = validateConnectForm(input);
  if (pre) return { status: 0, data: {} as NetworkConnectorStatus, error: pre };
  const r = await connectorWrite<NetworkConnectorStatus>(
    '/api/admin/v1/network-connector/connect',
    buildConnectRequest(input),
    opts,
  );
  if (r.status === 200) {
    return { ...r, data: normalizeNetworkConnectorStatus(r.data) };
  }
  return r;
}

// 断开连接：POST /api/admin/v1/network-connector/disconnect（空 body，不发送 Content-Type；200 NetworkConnectorStatus）。
export async function disconnectNetworkConnector(
  opts: ConnectorWriteOptions = {},
): Promise<ApiResult<NetworkConnectorStatus>> {
  const r = await connectorWrite<NetworkConnectorStatus>('/api/admin/v1/network-connector/disconnect', undefined, opts);
  if (r.status === 200) {
    return { ...r, data: normalizeNetworkConnectorStatus(r.data) };
  }
  return r;
}

// 触发全量同步：POST /api/admin/v1/network-connector/sync（空 body，不发送 Content-Type；202 {queued:true}）。
export async function syncNetworkConnector(
  opts: ConnectorWriteOptions = {},
): Promise<ApiResult<NetworkConnectorSyncAccepted>> {
  return connectorWrite<NetworkConnectorSyncAccepted>('/api/admin/v1/network-connector/sync', undefined, opts);
}
