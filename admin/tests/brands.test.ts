// spec: UC-ADMIN-001
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { API_BASE } from '../lib/api';
import {
  brandErrorMessage,
  brandToDraft,
  buildBrandCreatePayload,
  buildBrandPatch,
  createBrand,
  deleteBrand,
  emptyBrandDraft,
  listBrands,
  mergeBrands,
  updateBrand,
  validateBrandDraft,
  type Brand,
  type BrandDraft,
} from '../lib/brands';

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
    location: { href: '/brands' },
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

const baseBrand: Brand = {
  id: 'b-1',
  handle: 'acme',
  name: 'Acme',
  description: '原描述',
  logo_url: 'https://cdn.example.test/logo.png',
  status: 'active',
  seo_title: 'Acme SEO',
  seo_description: 'Acme SEO 描述',
  created_at: '2026-12-31T00:00:00Z',
  updated_at: '2026-12-31T01:00:00Z',
};

test('listBrands 构造游标分页查询串并规范化 next_cursor', async () => {
  const stub = stubFetch(
    () =>
      new Response(
        JSON.stringify({
          items: [
            { ...baseBrand, id: 'b-1' },
            { ...baseBrand, id: 'b-2', handle: 'beta' },
          ],
          next_cursor: 'cursor-2',
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      ),
  );
  try {
    const r = await listBrands({ status: 'active', limit: 20, cursor: 'cursor-1' });
    assert.equal(r.status, 200);
    assert.equal(r.data.items.length, 2);
    assert.equal(r.data.next_cursor, 'cursor-2');
    assert.equal(stub.calls.length, 1);
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/brands?status=active&limit=20&cursor=cursor-1`);
    assert.equal(stub.calls[0].init.method, 'GET');
  } finally {
    stub.restore();
  }

  // 空 status/cursor 不参与查询串；空字符串 next_cursor 归一化为 null。
  const stub2 = stubFetch(
    () => new Response(JSON.stringify({ items: [], next_cursor: '' }), { status: 200 }),
  );
  try {
    const r = await listBrands({ status: '', limit: 5, cursor: null });
    assert.equal(r.status, 200);
    assert.equal(r.data.next_cursor, null);
    assert.equal(stub2.calls[0].url, `${API_BASE}/api/admin/v1/brands?limit=5`);
  } finally {
    stub2.restore();
  }
});

test('mergeBrands 游标拼接按 id 去重并保持顺序', () => {
  const first = [
    { ...baseBrand, id: 'b-1' },
    { ...baseBrand, id: 'b-2', handle: 'beta' },
  ];
  const second = [
    { ...baseBrand, id: 'b-2', handle: 'beta' },
    { ...baseBrand, id: 'b-3', handle: 'gamma' },
  ];
  const merged = mergeBrands(first, second);
  assert.deepEqual(merged.map((b) => b.id), ['b-1', 'b-2', 'b-3']);
  // 不修改入参
  assert.equal(first.length, 2);
  assert.equal(second.length, 2);
});

test('validateBrandDraft 校验 handle/name/logo_url 与长度上限', () => {
  assert.equal(validateBrandDraft(emptyBrandDraft()), '请输入 Handle');
  assert.ok(validateBrandDraft({ ...emptyBrandDraft(), handle: 'Acme', name: 'Acme' })?.includes('Handle 只能包含'));
  assert.equal(validateBrandDraft({ ...emptyBrandDraft(), handle: 'acme-2', name: '  ' }), '请输入品牌名称');
  assert.equal(validateBrandDraft({ ...emptyBrandDraft(), handle: 'acme', name: 'Acme', logo_url: 'ftp://x/logo.png' }), 'Logo 地址须以 http(s):// 或 / 开头');
  assert.equal(validateBrandDraft({ ...emptyBrandDraft(), handle: 'acme', name: 'Acme', description: 'a'.repeat(2001) }), '品牌描述不能超过 2000 个字符');
  assert.equal(validateBrandDraft({ ...emptyBrandDraft(), handle: 'acme', name: 'Acme', seo_title: 'a'.repeat(201) }), 'SEO 标题不能超过 200 个字符');
  assert.equal(validateBrandDraft({ ...emptyBrandDraft(), handle: 'acme', name: 'Acme', seo_description: 'a'.repeat(501) }), 'SEO 描述不能超过 500 个字符');
  // 合法输入：http(s)、站内相对路径与留空均通过。
  assert.equal(validateBrandDraft({ ...emptyBrandDraft(), handle: 'acme', name: 'Acme', logo_url: 'https://cdn.example.test/a.png' }), null);
  assert.equal(validateBrandDraft({ ...emptyBrandDraft(), handle: 'acme', name: 'Acme', logo_url: '/media/t/x.png' }), null);
  assert.equal(validateBrandDraft(brandToDraft(baseBrand)), null);
});

test('buildBrandCreatePayload 去空白并省略空可选字段', () => {
  const minimal = buildBrandCreatePayload({
    ...emptyBrandDraft(),
    handle: '  acme  ',
    name: '  Acme  ',
    description: '   ',
    logo_url: '',
    seo_title: '',
    seo_description: '',
  });
  assert.deepEqual(minimal, { handle: 'acme', name: 'Acme', status: 'active' });

  const full = buildBrandCreatePayload({
    ...emptyBrandDraft(),
    handle: 'acme',
    name: 'Acme',
    description: '  描述  ',
    logo_url: ' /media/a.png ',
    status: 'hidden',
    seo_title: '标题',
    seo_description: 'SEO 描述',
  });
  assert.deepEqual(full, {
    handle: 'acme',
    name: 'Acme',
    status: 'hidden',
    description: '描述',
    logo_url: '/media/a.png',
    seo_title: '标题',
    seo_description: 'SEO 描述',
  });
});

test('buildBrandPatch 仅提交变更字段并支持空字符串清空', () => {
  const draft = brandToDraft(baseBrand);
  assert.deepEqual(buildBrandPatch(baseBrand, draft), {});

  // 清空可选字段 -> 发送空字符串（契约约定后端存 NULL）；未变更字段不出现。
  const cleared = buildBrandPatch(baseBrand, { ...draft, description: '   ', seo_title: '' });
  assert.deepEqual(cleared, { description: '', seo_title: '' });

  // 修改必填/状态字段 -> 仅包含这些字段，不包含未改动字段。
  const changed = buildBrandPatch(baseBrand, { ...draft, handle: ' acme-new ', name: 'Acme New', status: 'hidden' });
  assert.deepEqual(changed, { handle: 'acme-new', name: 'Acme New', status: 'hidden' });

  // 原始可选字段缺失（undefined）与草稿空字符串视为未变化。
  const bare: Brand = { ...baseBrand, description: undefined, logo_url: undefined, seo_title: undefined, seo_description: undefined };
  const bareDraft: BrandDraft = { ...emptyBrandDraft(), handle: 'acme', name: 'Acme' };
  assert.deepEqual(buildBrandPatch(bare, bareDraft), {});
});

test('createBrand 发送 POST JSON 与 Idempotency-Key 鉴权头', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(
    () =>
      new Response(JSON.stringify({ ...baseBrand, id: 'b-new', handle: 'new-brand', name: 'New Brand' }), {
        status: 201,
        headers: { 'Content-Type': 'application/json' },
      }),
  );
  try {
    const payload = { handle: 'new-brand', name: 'New Brand', status: 'active' as const };
    const r = await createBrand(payload);
    assert.equal(r.status, 201);
    assert.equal(r.data.id, 'b-new');
    assert.equal(stub.calls.length, 1);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/brands`);
    assert.equal(call.init.method, 'POST');
    const headers = headersOf(call);
    assert.equal(headers['Authorization'], 'Bearer admin-token');
    assert.equal(headers['Content-Type'], 'application/json');
    assert.ok(headers['Idempotency-Key'] && headers['Idempotency-Key'].length > 0);
    assert.deepEqual(JSON.parse(String(call.init.body)), payload);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('updateBrand 发送 PATCH 到品牌详情路径并携带幂等键', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(
    () => new Response(JSON.stringify({ ...baseBrand, name: 'Acme 2' }), { status: 200 }),
  );
  try {
    const r = await updateBrand('b-1', { name: 'Acme 2', description: '' });
    assert.equal(r.status, 200);
    assert.equal(r.data.name, 'Acme 2');
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/brands/b-1`);
    assert.equal(call.init.method, 'PATCH');
    const headers = headersOf(call);
    assert.equal(headers['Authorization'], 'Bearer admin-token');
    assert.ok(headers['Idempotency-Key']);
    assert.deepEqual(JSON.parse(String(call.init.body)), { name: 'Acme 2', description: '' });
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('deleteBrand 处理 204 空响应体并携带幂等键', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => new Response(null, { status: 204 }));
  try {
    const r = await deleteBrand('b-1');
    assert.equal(r.status, 204);
    assert.deepEqual(r.data, {});
    assert.equal(r.error, undefined);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/brands/b-1`);
    assert.equal(call.init.method, 'DELETE');
    const headers = headersOf(call);
    assert.equal(headers['Authorization'], 'Bearer admin-token');
    assert.ok(headers['Idempotency-Key']);
    assert.equal(call.init.body, undefined);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('brandErrorMessage 保留后端业务错误并映射 401/403', () => {
  assert.equal(brandErrorMessage({ status: 409, error: 'handle 已存在' }), 'handle 已存在');
  assert.ok(brandErrorMessage({ status: 403, error: 'forbidden' }).includes('catalog:brand.write'));
  assert.equal(brandErrorMessage({ status: 401, error: 'unauthenticated' }), '登录已失效，请重新登录');
  assert.equal(brandErrorMessage({ status: 500 }, '加载品牌列表失败'), '加载品牌列表失败');
});

test('listBrands 遇到 401 清除本地管理员 token', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(
    () => new Response(JSON.stringify({ code: 'AUTH_UNAUTHENTICATED', message: 'unauthenticated' }), { status: 401 }),
  );
  try {
    const before = fakeWindow.win.localStorage.getItem('niceshoply.admin_token');
    assert.equal(before, 'admin-token');
    const r = await listBrands();
    assert.equal(r.status, 401);
    assert.equal(fakeWindow.win.localStorage.getItem('niceshoply.admin_token'), null);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});
