// spec: UC-EXT-017
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { API_BASE } from '../lib/api';
import {
  SLOT_INIT_MESSAGE_TYPE,
  SLOT_MAX_HEIGHT,
  SLOT_MIN_HEIGHT,
  buildInitMessage,
  clampSlotHeight,
  fetchAdminSlots,
  isSlotExpired,
  isSlotMessage,
  slotExpiresAtMs,
  slotOrigin,
  type AdminSlot,
} from '../lib/slots';

interface FetchCall {
  url: string;
  init: RequestInit;
}

function stubFetch(handler: (call: FetchCall) => Response | Promise<Response>): { calls: FetchCall[]; restore: () => void } {
  const calls: FetchCall[] = [];
  const original = globalThis.fetch;
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    const call: FetchCall = { url: String(input), init: init ?? {} };
    calls.push(call);
    return handler(call);
  }) as typeof fetch;
  return {
    calls,
    restore: () => {
      globalThis.fetch = original;
    },
  };
}

interface FakeWindow {
  localStorage: {
    getItem(key: string): string | null;
    setItem(key: string, value: string): void;
    removeItem(key: string): void;
  };
  location: { href: string };
}

function installFakeWindow(initialToken: string | null = null): { win: FakeWindow; restore: () => void } {
  const store = new Map<string, string>();
  if (initialToken) store.set('niceshoply.admin_token', initialToken);
  const win: FakeWindow = {
    localStorage: {
      getItem: (key) => (store.has(key) ? (store.get(key) as string) : null),
      setItem: (key, value) => {
        store.set(key, value);
      },
      removeItem: (key) => {
        store.delete(key);
      },
    },
    location: { href: '/orders' },
  };
  const g = globalThis as unknown as { window?: unknown };
  const prev = g.window;
  g.window = win;
  return {
    win,
    restore: () => {
      if (prev === undefined) delete g.window;
      else g.window = prev;
    },
  };
}

function headersOf(call: FetchCall): Record<string, string> {
  return (call.init.headers ?? {}) as Record<string, string>;
}

const baseSlot: AdminSlot = {
  plugin_id: 'com.example.orders',
  slot: 'order.details.card',
  resource_id: '0b6f-order-1',
  entry_url: 'https://ext.example.com/admin/order-card',
  session_token: 'nsss_abcdef0123456789',
  expires_in: 300,
  expires_at: '2026-12-31T12:05:00Z',
};

test('slotOrigin 仅允许无 userinfo 的 https 绝对 URL', () => {
  assert.equal(slotOrigin('https://ext.example.com/admin/order-card'), 'https://ext.example.com');
  assert.equal(slotOrigin('https://ext.example.com:8443/card?x=1'), 'https://ext.example.com:8443');
  assert.equal(slotOrigin('http://ext.example.com/card'), null);
  assert.equal(slotOrigin('javascript:alert(1)'), null);
  assert.equal(slotOrigin('data:text/html,hi'), null);
  assert.equal(slotOrigin('/admin/card'), null);
  assert.equal(slotOrigin('https://user:pass@ext.example.com/card'), null);
  assert.equal(slotOrigin('https://user@ext.example.com/card'), null);
  assert.equal(slotOrigin(''), null);
  assert.equal(slotOrigin('   '), null);
  assert.equal(slotOrigin(null), null);
  assert.equal(slotOrigin(undefined), null);
  assert.equal(slotOrigin(12345), null);
  assert.equal(slotOrigin('not a url'), null);
});

test('buildInitMessage 只包含协议字段不携带 entry_url', () => {
  const msg = buildInitMessage(baseSlot);
  assert.equal(msg.type, SLOT_INIT_MESSAGE_TYPE);
  assert.deepEqual(msg, {
    type: 'niceshoply:slot:init',
    slot: 'order.details.card',
    resource_id: '0b6f-order-1',
    plugin_id: 'com.example.orders',
    session_token: 'nsss_abcdef0123456789',
    expires_in: 300,
    expires_at: '2026-12-31T12:05:00Z',
  });
  assert.equal(Object.prototype.hasOwnProperty.call(msg, 'entry_url'), false);
  assert.equal(JSON.stringify(msg).includes('ext.example.com'), false);
});

test('isSlotMessage 校验 ready 与 resize 消息结构', () => {
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:ready' }), true);
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:ready', height: 0 }), true);
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:ready', height: SLOT_MAX_HEIGHT }), true);
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:ready', height: -1 }), false);
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:ready', height: SLOT_MAX_HEIGHT + 1 }), false);
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:ready', height: '480' }), false);
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:ready', height: Number.NaN }), false);

  assert.equal(isSlotMessage({ type: 'niceshoply:slot:resize', height: 480 }), true);
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:resize', height: 0 }), true);
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:resize' }), false);
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:resize', height: -5 }), false);
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:resize', height: Infinity }), false);
  assert.equal(isSlotMessage({ type: 'niceshoply:slot:resize', height: '480' }), false);

  assert.equal(isSlotMessage({ type: 'niceshoply:slot:init', height: 100 }), false);
  assert.equal(isSlotMessage({ type: 'other' }), false);
  assert.equal(isSlotMessage(null), false);
  assert.equal(isSlotMessage(undefined), false);
  assert.equal(isSlotMessage('ready'), false);
  assert.equal(isSlotMessage([{ type: 'niceshoply:slot:ready' }]), false);
});

test('clampSlotHeight 将高度夹取到 80..2000 并处理非法输入', () => {
  assert.equal(SLOT_MIN_HEIGHT, 80);
  assert.equal(SLOT_MAX_HEIGHT, 2000);
  assert.equal(clampSlotHeight(40), 80);
  assert.equal(clampSlotHeight(500), 500);
  assert.equal(clampSlotHeight(9999), 2000);
  assert.equal(clampSlotHeight(123.6), 124);
  assert.equal(clampSlotHeight(Number.NaN, 320), 320);
  assert.equal(clampSlotHeight('480', 400), 400);
  assert.equal(clampSlotHeight(undefined, 10), 80);
  assert.equal(clampSlotHeight(100, Number.NaN), 100);
});

test('slotExpiresAtMs 与 isSlotExpired 判断 session token 过期', () => {
  assert.equal(slotExpiresAtMs(1_000, 300), 301_000);
  assert.equal(slotExpiresAtMs(1_000, -10), 1_000);
  assert.equal(slotExpiresAtMs(1_000, Number.NaN), 1_000);

  assert.equal(isSlotExpired(1_000, 300, 300_999), false);
  assert.equal(isSlotExpired(1_000, 300, 301_000), true);
  assert.equal(isSlotExpired(1_000, 300, 302_000), true);
  // expires_in 非法/为 0 时过期时间等于接收时间，绝不重发旧 token。
  assert.equal(isSlotExpired(1_000, 0, 1_000), true);
  assert.equal(isSlotExpired(1_000, -5, 1_000), true);
  assert.equal(isSlotExpired(1_000, -5, 999), false);
});

test('fetchAdminSlots 空 resourceId 不发请求', async () => {
  const stub = stubFetch(() => new Response('{}', { status: 200 }));
  try {
    const blank = await fetchAdminSlots('order.details.card', '');
    assert.equal(blank.status, 0);
    assert.deepEqual(blank.data, { items: [] });
    assert.equal(blank.error, '缺少 resource_id');

    const spaces = await fetchAdminSlots('settings.page', '   ');
    assert.equal(spaces.status, 0);
    assert.equal(spaces.error, '缺少 resource_id');
    assert.equal(stub.calls.length, 0);
  } finally {
    stub.restore();
  }
});

test('fetchAdminSlots 编码 slot 与 resource_id 并携带鉴权头', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(
    () => new Response(JSON.stringify({ items: [baseSlot] }), { status: 200, headers: { 'Content-Type': 'application/json' } }),
  );
  try {
    const r = await fetchAdminSlots('order.details.card', 'order 1/2?x=1&y=2');
    assert.equal(r.status, 200);
    assert.equal(r.data.items.length, 1);
    assert.equal(r.data.items[0].session_token, baseSlot.session_token);
    assert.equal(stub.calls.length, 1);
    const call = stub.calls[0];
    assert.equal(call.init.method, 'GET');
    assert.equal(headersOf(call)['Authorization'], 'Bearer admin-token');

    const raw = call.url.slice(`${API_BASE}/api/admin/v1/admin-slots?`.length);
    assert.notEqual(call.url, `${API_BASE}/api/admin/v1/admin-slots?`);
    // 原始串里不得出现未编码的第二个 x 参数或路径分隔符。
    assert.equal(raw.includes('order 1'), false);
    assert.equal(raw.includes('/2'), false);
    const parsed = new URL(call.url);
    assert.equal(parsed.pathname, '/api/admin/v1/admin-slots');
    assert.equal(parsed.searchParams.get('slot'), 'order.details.card');
    assert.equal(parsed.searchParams.get('resource_id'), 'order 1/2?x=1&y=2');
    assert.equal(parsed.searchParams.get('x'), null);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('fetchAdminSlots 遇到 401 清除本地管理员 token', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(
    () => new Response(JSON.stringify({ code: 'AUTH_UNAUTHENTICATED', message: 'unauthenticated' }), { status: 401 }),
  );
  try {
    const r = await fetchAdminSlots('settings.page', 'general');
    assert.equal(r.status, 401);
    assert.equal(r.error, 'unauthenticated');
    assert.equal(fakeWindow.win.localStorage.getItem('niceshoply.admin_token'), null);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('fetchAdminSlots 非 200 响应返回后端错误信息与状态码', async () => {
  const fakeWindow = installFakeWindow(null);
  const stub = stubFetch(
    () => new Response(JSON.stringify({ code: 'AUTH_FORBIDDEN', message: 'forbidden' }), { status: 403 }),
  );
  try {
    const r = await fetchAdminSlots('product.details.card', 'prod-42');
    assert.equal(r.status, 403);
    assert.equal(r.error, 'forbidden');
    assert.equal(stub.calls.length, 1);
    assert.equal(headersOf(stub.calls[0])['Authorization'], undefined);
    const parsed = new URL(stub.calls[0].url);
    assert.equal(parsed.searchParams.get('slot'), 'product.details.card');
    assert.equal(parsed.searchParams.get('resource_id'), 'prod-42');
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});
