// spec: UC-EXT-017
// Admin 扩展 Slot 宿主纯函数：契约类型、拉取、origin 校验、postMessage 协议。
// 本模块不依赖 React/DOM，可在 Node 单测中直接调用。
import { api, type ApiResult } from './api';

export const ADMIN_SLOT_IDS = [
  'order.details.card',
  'product.details.card',
  'orders.index.bulk',
  'settings.page',
] as const;

export type AdminSlotId = (typeof ADMIN_SLOT_IDS)[number];

/** 与 niceshoply-admin-v1.yaml 的 AdminSlot schema 字段一致。 */
export interface AdminSlot {
  plugin_id: string;
  slot: AdminSlotId;
  resource_id: string;
  entry_url: string;
  session_token: string;
  expires_in: number;
  expires_at: string;
}

export interface AdminSlotList {
  items: AdminSlot[];
}

export const SLOT_INIT_MESSAGE_TYPE = 'niceshoply:slot:init' as const;
export const SLOT_READY_MESSAGE_TYPE = 'niceshoply:slot:ready' as const;
export const SLOT_RESIZE_MESSAGE_TYPE = 'niceshoply:slot:resize' as const;

export interface SlotInitMessage {
  type: typeof SLOT_INIT_MESSAGE_TYPE;
  slot: AdminSlotId;
  resource_id: string;
  plugin_id: string;
  session_token: string;
  expires_in: number;
  expires_at: string;
}

export interface SlotReadyMessage {
  type: typeof SLOT_READY_MESSAGE_TYPE;
  height?: number;
}

export interface SlotResizeMessage {
  type: typeof SLOT_RESIZE_MESSAGE_TYPE;
  height: number;
}

export type SlotMessage = SlotReadyMessage | SlotResizeMessage;

export const SLOT_MIN_HEIGHT = 80;
export const SLOT_MAX_HEIGHT = 2000;

/**
 * 拉取某个 slot + resource 的扩展列表。
 * - 使用现有管理端 api() 客户端（自动携带管理员 Bearer token）；
 * - resource_id 为空/纯空白时不发请求，返回 status=0 的本地空结果；
 * - slot/resource_id 通过 URLSearchParams 编码，避免注入额外 query 参数。
 */
export function fetchAdminSlots(slot: AdminSlotId, resourceId: string): Promise<ApiResult<AdminSlotList>> {
  if (typeof resourceId !== 'string' || resourceId.trim() === '') {
    return Promise.resolve({
      status: 0,
      data: { items: [] },
      error: '缺少 resource_id',
    });
  }
  const query = new URLSearchParams();
  query.set('slot', slot);
  query.set('resource_id', resourceId);
  return api<AdminSlotList>(`/api/admin/v1/admin-slots?${query.toString()}`, { method: 'GET' });
}

/**
 * 解析扩展 iframe 入口的 origin。
 * 仅允许 https: 且不带 userinfo 的绝对 URL；非法/不安全返回 null（宿主不渲染 iframe）。
 */
export function slotOrigin(entryUrl: unknown): string | null {
  if (typeof entryUrl !== 'string' || entryUrl.trim() === '') return null;
  try {
    const parsed = new URL(entryUrl);
    if (parsed.protocol !== 'https:') return null;
    if (!parsed.hostname) return null;
    if (parsed.username || parsed.password) return null;
    return parsed.origin;
  } catch {
    return null;
  }
}

/** 构造发给 iframe 的初始化消息；仅包含协议字段，绝不带 entry_url。 */
export function buildInitMessage(slot: AdminSlot): SlotInitMessage {
  return {
    type: SLOT_INIT_MESSAGE_TYPE,
    slot: slot.slot,
    resource_id: slot.resource_id,
    plugin_id: slot.plugin_id,
    session_token: slot.session_token,
    expires_in: slot.expires_in,
    expires_at: slot.expires_at,
  };
}

function isValidHeight(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 && value <= SLOT_MAX_HEIGHT;
}

/**
 * iframe -> 宿主消息的最小校验：
 * - ready：可带可选 height（若提供必须在 0..2000）；
 * - resize：必须带有限数字 height（0..2000）。
 */
export function isSlotMessage(data: unknown): data is SlotMessage {
  if (data === null || typeof data !== 'object' || Array.isArray(data)) return false;
  const msg = data as Record<string, unknown>;
  if (msg.type === SLOT_READY_MESSAGE_TYPE) {
    return msg.height === undefined || isValidHeight(msg.height);
  }
  if (msg.type === SLOT_RESIZE_MESSAGE_TYPE) {
    return isValidHeight(msg.height);
  }
  return false;
}

/** 把 iframe 上报/初始高度夹取到安全范围，非法输入回退 fallback。 */
export function clampSlotHeight(value: unknown, fallback = 320): number {
  const base =
    typeof fallback === 'number' && Number.isFinite(fallback) ? fallback : 320;
  const n = typeof value === 'number' && Number.isFinite(value) ? Math.round(value) : Math.round(base);
  return Math.min(SLOT_MAX_HEIGHT, Math.max(SLOT_MIN_HEIGHT, n));
}

/** 按本地接收时间 + expires_in 计算 session token 截止时间戳（毫秒）。 */
export function slotExpiresAtMs(receivedAtMs: number, expiresIn: number): number {
  const seconds = typeof expiresIn === 'number' && Number.isFinite(expiresIn) && expiresIn > 0 ? expiresIn : 0;
  return receivedAtMs + seconds * 1000;
}

/** 判断 session token 是否已过期（过期后不再重发旧 token）。 */
export function isSlotExpired(receivedAtMs: number, expiresIn: number, nowMs = Date.now()): boolean {
  return nowMs >= slotExpiresAtMs(receivedAtMs, expiresIn);
}
