// spec: UC-ADMIN-002
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { API_BASE } from '../lib/api';
import {
  DEFAULT_MEDIA_MAX_BYTES,
  MEDIA_MAX_BYTES,
  deleteMediaAsset,
  formatBytes,
  getMediaAsset,
  listMediaAssets,
  mapUploadError,
  mediaErrorMessage,
  mergeMediaAssets,
  parseMediaMaxBytes,
  uploadMediaAsset,
  validateMediaFile,
  type MediaAsset,
} from '../lib/media';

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
    location: { href: '/media' },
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

function makeFile(name: string, type: string, size: number): File {
  const bytes = new Uint8Array(size);
  if (size > 0) bytes[0] = 0x89;
  return new File([bytes], name, { type });
}

const asset: MediaAsset = {
  id: 'asset-1',
  filename: 'logo.png',
  content_type: 'image/png',
  size_bytes: 2048,
  sha256: 'a'.repeat(64),
  width: 128,
  height: 64,
  url: 'http://localhost:8080/media/t/tenant/media/asset-1.png',
  created_at: '2026-12-31T00:00:00Z',
};

test('validateMediaFile 校验类型白名单、空文件与大小上限', () => {
  assert.equal(validateMediaFile({ name: 'a.jpg', type: 'image/jpeg', size: 10 }), null);
  assert.equal(validateMediaFile({ name: 'a.png', type: 'image/png', size: 10 }), null);
  assert.equal(validateMediaFile({ name: 'a.webp', type: 'image/webp', size: 10 }), null);
  assert.equal(validateMediaFile({ name: 'a.gif', type: 'image/gif', size: 10 }), null);
  assert.equal(validateMediaFile({ name: 'a.svg', type: 'image/svg+xml', size: 10 }), '仅支持 JPEG / PNG / WebP / GIF 图片');
  assert.equal(validateMediaFile({ name: 'a.txt', type: 'text/plain', size: 10 }), '仅支持 JPEG / PNG / WebP / GIF 图片');
  assert.equal(validateMediaFile({ name: 'empty.png', type: 'image/png', size: 0 }), '文件为空，请选择有效的图片文件');
  assert.equal(validateMediaFile({ name: 'max.png', type: 'image/png', size: MEDIA_MAX_BYTES }), null);
  assert.ok(validateMediaFile({ name: 'big.png', type: 'image/png', size: MEDIA_MAX_BYTES + 1 })?.includes('文件大小超过上限'));
  assert.ok(validateMediaFile({ name: 'big.png', type: 'image/png', size: 2048 }, { maxBytes: 1024 })?.includes('1.0 KB'));
});

test('formatBytes 格式化字节大小', () => {
  assert.equal(formatBytes(0), '0 B');
  assert.equal(formatBytes(512), '512 B');
  assert.equal(formatBytes(1536), '1.5 KB');
  assert.equal(formatBytes(MEDIA_MAX_BYTES), '10.00 MB');
  assert.equal(formatBytes(-1), '—');
});

test('parseMediaMaxBytes 解析 NEXT_PUBLIC_MEDIA_MAX_BYTES 并回退默认 10 MiB', () => {
  assert.equal(DEFAULT_MEDIA_MAX_BYTES, 10 * 1024 * 1024);
  assert.equal(parseMediaMaxBytes(undefined), DEFAULT_MEDIA_MAX_BYTES);
  assert.equal(parseMediaMaxBytes(null), DEFAULT_MEDIA_MAX_BYTES);
  assert.equal(parseMediaMaxBytes(''), DEFAULT_MEDIA_MAX_BYTES);
  assert.equal(parseMediaMaxBytes('   '), DEFAULT_MEDIA_MAX_BYTES);
  assert.equal(parseMediaMaxBytes('0'), DEFAULT_MEDIA_MAX_BYTES);
  assert.equal(parseMediaMaxBytes('-1'), DEFAULT_MEDIA_MAX_BYTES);
  assert.equal(parseMediaMaxBytes('abc'), DEFAULT_MEDIA_MAX_BYTES);
  assert.equal(parseMediaMaxBytes('1.5'), DEFAULT_MEDIA_MAX_BYTES);
  assert.equal(parseMediaMaxBytes('10 MiB'), DEFAULT_MEDIA_MAX_BYTES);
  assert.equal(parseMediaMaxBytes(-5), DEFAULT_MEDIA_MAX_BYTES);
  assert.equal(parseMediaMaxBytes('20971520'), 20971520);
  assert.equal(parseMediaMaxBytes(' 5242880 '), 5242880);
  assert.equal(parseMediaMaxBytes(1048576), 1048576);
  // 模块常量按当前环境变量解析；测试进程未设置环境变量时保持默认 10 MiB（向后兼容）。
  assert.equal(MEDIA_MAX_BYTES, parseMediaMaxBytes(process.env.NEXT_PUBLIC_MEDIA_MAX_BYTES));
  if (process.env.NEXT_PUBLIC_MEDIA_MAX_BYTES === undefined) {
    assert.equal(MEDIA_MAX_BYTES, DEFAULT_MEDIA_MAX_BYTES);
  }
  // 自定义上限参与前置校验：20 MiB 配置允许超过 10 MiB 的文件、拒绝超过 20 MiB 的文件并提示对应上限。
  const max = parseMediaMaxBytes('20971520');
  assert.equal(validateMediaFile({ name: 'a.png', type: 'image/png', size: 10 * 1024 * 1024 + 1 }, { maxBytes: max }), null);
  assert.ok(validateMediaFile({ name: 'a.png', type: 'image/png', size: max + 1 }, { maxBytes: max })?.includes('20.00 MB'));
});

test('NEXT_PUBLIC_MEDIA_MAX_BYTES 环境变量在模块加载时生效', () => {
  const modulePath = require.resolve('../lib/media');
  const prev = process.env.NEXT_PUBLIC_MEDIA_MAX_BYTES;
  try {
    process.env.NEXT_PUBLIC_MEDIA_MAX_BYTES = '20971520';
    delete require.cache[modulePath];
    const reloaded: typeof import('../lib/media') = require('../lib/media');
    assert.equal(reloaded.MEDIA_MAX_BYTES, 20971520);
    assert.ok(reloaded.validateMediaFile({ name: 'big.png', type: 'image/png', size: 15 * 1024 * 1024 }) === null);
    assert.ok(reloaded.validateMediaFile({ name: 'huge.png', type: 'image/png', size: 20971521 })?.includes('20.00 MB'));
    // 非法值回退默认 10 MiB。
    process.env.NEXT_PUBLIC_MEDIA_MAX_BYTES = 'not-a-number';
    delete require.cache[modulePath];
    const fallback: typeof import('../lib/media') = require('../lib/media');
    assert.equal(fallback.MEDIA_MAX_BYTES, DEFAULT_MEDIA_MAX_BYTES);
  } finally {
    if (prev === undefined) delete process.env.NEXT_PUBLIC_MEDIA_MAX_BYTES;
    else process.env.NEXT_PUBLIC_MEDIA_MAX_BYTES = prev;
    delete require.cache[modulePath];
  }
});

test('mergeMediaAssets 游标拼接按 id 去重', () => {
  const a1 = { ...asset, id: 'a-1' };
  const a2 = { ...asset, id: 'a-2', filename: 'two.png' };
  const a3 = { ...asset, id: 'a-3', filename: 'three.png' };
  const merged = mergeMediaAssets([a1, a2], [a2, a3]);
  assert.deepEqual(merged.map((a) => a.id), ['a-1', 'a-2', 'a-3']);
  assert.deepEqual(mergeMediaAssets([], [a1]), [a1]);
});

test('mapUploadError 将后端错误映射为中文提示', () => {
  assert.ok(
    mapUploadError(400, { code: 'VALIDATION_FAILED', message: 'file exceeds maximum size of 10485760 bytes' })?.includes('文件大小超过上限'),
  );
  assert.equal(mapUploadError(413), `文件大小超过上限（${formatBytes(MEDIA_MAX_BYTES)}）`);
  assert.equal(
    mapUploadError(400, { code: 'VALIDATION_FAILED', message: 'unsupported media type: allowed image/jpeg, image/png, image/webp, image/gif' }),
    '仅支持有效的 JPEG / PNG / WebP / GIF 图片（服务端按文件内容识别）',
  );
  assert.equal(mapUploadError(400, { code: 'VALIDATION_FAILED', message: 'invalid image data' }), '仅支持有效的 JPEG / PNG / WebP / GIF 图片（服务端按文件内容识别）');
  assert.equal(mapUploadError(400, { code: 'VALIDATION_REQUIRED_FIELD', message: 'file is required' }), '缺少文件字段或文件为空');
  assert.equal(mapUploadError(400, { code: 'VALIDATION_FAILED', message: 'other reason' }), '上传失败：other reason');
  assert.equal(mapUploadError(401), '登录已失效，请重新登录');
  assert.ok(mapUploadError(403)?.includes('media:write'));
  assert.equal(mapUploadError(500, { message: 'internal error' }), '上传失败：internal error');
  assert.equal(mapUploadError(502), '上传失败（502）');
});

test('uploadMediaAsset 发送 multipart FormData 且不手动设置 Content-Type', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(
    () => new Response(JSON.stringify(asset), { status: 201, headers: { 'Content-Type': 'application/json' } }),
  );
  try {
    const file = makeFile('logo.png', 'image/png', 2048);
    const r = await uploadMediaAsset(file);
    assert.equal(r.status, 201);
    assert.equal(r.data.url, asset.url);
    assert.equal(stub.calls.length, 1);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/media/assets`);
    assert.equal(call.init.method, 'POST');
    const headers = headersOf(call);
    assert.equal(headers['Authorization'], 'Bearer admin-token');
    assert.equal(headers['Content-Type'], undefined);
    assert.ok(call.init.body instanceof FormData);
    const form = call.init.body as FormData;
    const sent = form.get('file');
    assert.ok(sent instanceof File);
    assert.equal((sent as File).name, 'logo.png');
    assert.equal((sent as File).type, 'image/png');
    assert.equal((sent as File).size, 2048);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('uploadMediaAsset 客户端前置校验失败时不发请求', async () => {
  const stub = stubFetch(() => new Response('{}', { status: 201 }));
  try {
    const svg = await uploadMediaAsset(makeFile('evil.svg', 'image/svg+xml', 128));
    assert.equal(svg.status, 0);
    assert.equal(svg.error, '仅支持 JPEG / PNG / WebP / GIF 图片');
    const huge = await uploadMediaAsset(makeFile('huge.png', 'image/png', MEDIA_MAX_BYTES + 1));
    assert.equal(huge.status, 0);
    assert.ok(huge.error?.includes('文件大小超过上限'));
    const empty = await uploadMediaAsset(makeFile('empty.png', 'image/png', 0));
    assert.equal(empty.status, 0);
    assert.equal(empty.error, '文件为空，请选择有效的图片文件');
    assert.equal(stub.calls.length, 0);
  } finally {
    stub.restore();
  }
});

test('uploadMediaAsset 遇到 401 清除 token 并跳转 /login', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(
    () => new Response(JSON.stringify({ code: 'AUTH_UNAUTHENTICATED', message: 'unauthenticated' }), { status: 401 }),
  );
  try {
    const r = await uploadMediaAsset(makeFile('logo.png', 'image/png', 64));
    assert.equal(r.status, 401);
    assert.equal(r.error, '登录已失效，请重新登录');
    assert.equal(fakeWindow.win.localStorage.getItem('niceshoply.admin_token'), null);
    assert.equal(fakeWindow.win.location.href, '/login');
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('uploadMediaAsset 映射 400 服务端校验错误', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(
    () =>
      new Response(
        JSON.stringify({ code: 'VALIDATION_FAILED', message: 'unsupported media type: allowed image/jpeg, image/png, image/webp, image/gif' }),
        { status: 400 },
      ),
  );
  try {
    const r = await uploadMediaAsset(makeFile('fake.png', 'image/png', 64));
    assert.equal(r.status, 400);
    assert.equal(r.error, '仅支持有效的 JPEG / PNG / WebP / GIF 图片（服务端按文件内容识别）');
    // 上传请求已带鉴权头；未误触发 401 跳转。
    assert.equal(headersOf(stub.calls[0])['Authorization'], 'Bearer admin-token');
    assert.equal(fakeWindow.win.location.href, '/media');
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('listMediaAssets 携带游标与鉴权头并规范化响应', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(
    () => new Response(JSON.stringify({ items: [asset], next_cursor: 'next-1' }), { status: 200 }),
  );
  try {
    const r = await listMediaAssets({ limit: 24, cursor: 'cursor-0' });
    assert.equal(r.status, 200);
    assert.equal(r.data.items.length, 1);
    assert.equal(r.data.next_cursor, 'next-1');
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/media/assets?limit=24&cursor=cursor-0`);
    assert.equal(call.init.method, 'GET');
    assert.equal(headersOf(call)['Authorization'], 'Bearer admin-token');
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('deleteMediaAsset 发送 DELETE 并处理 204 空响应体', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => new Response(null, { status: 204 }));
  try {
    const r = await deleteMediaAsset('asset-1');
    assert.equal(r.status, 204);
    assert.deepEqual(r.data, {});
    assert.equal(r.error, undefined);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/media/assets/asset-1`);
    assert.equal(call.init.method, 'DELETE');
    const headers = headersOf(call);
    assert.equal(headers['Authorization'], 'Bearer admin-token');
    assert.ok(headers['Idempotency-Key']);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('mediaErrorMessage 映射权限错误并保留后端消息', () => {
  assert.ok(mediaErrorMessage({ status: 403, error: 'forbidden' }).includes('media:write'));
  assert.equal(mediaErrorMessage({ status: 404, error: 'asset not found' }), 'asset not found');
  assert.equal(mediaErrorMessage({ status: 401 }), '登录已失效，请重新登录');
  assert.equal(mediaErrorMessage({ status: 500 }, '删除媒体资产失败'), '删除媒体资产失败');
});

test('getMediaAsset 对路径参数做 URL 编码', async () => {
  const fakeWindow = installFakeWindow(null);
  const stub = stubFetch(() => new Response(JSON.stringify(asset), { status: 200 }));
  try {
    const r = await getMediaAsset('a/b');
    assert.equal(r.status, 200);
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/media/assets/a%2Fb`);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});
