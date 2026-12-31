// spec: UC-ADMIN-003, UC-ADMIN-004
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { API_BASE, type ApiResult } from '../lib/api';
import {
  EXTENSION_PACKAGE_MAX_BYTES,
  authorizeExtensionOAuth,
  availableActions,
  base64UrlEncode,
  buildInstallRequest,
  buildOAuthAuthorizeRequest,
  buildPackageRequest,
  buildPublisherKeyRequest,
  buildRollbackRequest,
  createPublisherKey,
  disableExtension,
  emptyPackageDraft,
  emptyPublisherKeyDraft,
  enableExtension,
  extensionActionLabel,
  extensionErrorMessage,
  extensionResultError,
  extensionStatusBadgeClass,
  extensionStatusLabel,
  generateCodeVerifier,
  generateOAuthState,
  getExtension,
  installExtension,
  installExtensionPackage,
  listExtensionVersions,
  listExtensionWebhooks,
  listExtensions,
  listPublisherKeys,
  mergeExtensions,
  mergeExtensionVersions,
  mergePublisherKeys,
  parseCapabilityList,
  parseManifestText,
  pkceChallengeS256,
  revokePublisherKey,
  rollbackExtension,
  runtimeTypeLabel,
  signatureStatusLabel,
  uninstallExtension,
  upgradeExtension,
  uploadExtensionPackage,
  validateExtensionPackageFile,
  validateGrantedSelection,
  validateOAuthDraft,
  validatePackageDraft,
  validatePublisherKeyDraft,
  versionStatusLabel,
  type ExtensionInstallation,
  type ExtensionPackageResult,
  type ExtensionPublisherKey,
  type ExtensionVersion,
  type ExtensionWebhook,
  type OAuthAuthorizeRequest,
} from '../lib/extensions';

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
    location: { href: '/extensions' },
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

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

function parsedBody(call: FetchCall): unknown {
  assert.equal(typeof call.init.body, 'string');
  return JSON.parse(call.init.body as string);
}

const baseInstallation: ExtensionInstallation = {
  id: 'inst-1',
  plugin_id: 'com.example.orders',
  name: 'Orders Helper',
  version: '1.0.0',
  runtime_type: 'remote',
  status: 'installed',
  capabilities: ['orders:read', 'storage:kv'],
  granted_capabilities: ['orders:read', 'storage:kv'],
  data_disposition: 'retain',
  source: 'local',
  installed_at: '2026-12-31T00:00:00Z',
  updated_at: '2026-12-31T00:10:00Z',
  enabled_at: null,
  disabled_at: null,
  uninstalled_at: null,
};

const basePackageResult: ExtensionPackageResult = {
  installation: { ...baseInstallation, version: '1.1.0', status: 'enabled' },
  version: '1.1.0',
  checksum: `sha256:${'a'.repeat(64)}`,
  signature_status: 'verified',
  signature_key_id: 'key-1',
};

const baseVersion: ExtensionVersion = {
  id: 'ver-1',
  installation_id: 'inst-1',
  plugin_id: 'com.example.orders',
  version: '1.1.0',
  runtime_type: 'remote',
  checksum: `sha256:${'b'.repeat(64)}`,
  signature_status: 'verified',
  signature_key_id: 'key-1',
  source_type: 'registry',
  source_ref: 'com.example.orders@1.1.0',
  status: 'active',
  created_at: '2026-12-31T01:00:00Z',
};

const baseKey: ExtensionPublisherKey = {
  id: 'key-1',
  name: 'acme-release',
  algorithm: 'Ed25519',
  public_key_pem: '-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEA\n-----END PUBLIC KEY-----',
  fingerprint: 'f'.repeat(64),
  status: 'active',
  created_at: '2026-12-31T00:00:00Z',
  revoked_at: null,
};

const baseWebhook: ExtensionWebhook = {
  id: 'wh-1',
  plugin_id: 'com.example.orders',
  topics: ['order.paid'],
  url: 'https://ext.example.com/webhooks/order-paid',
  active: true,
  created_at: '2026-12-31T00:00:00Z',
  updated_at: '2026-12-31T00:05:00Z',
};

const validManifest = {
  schemaVersion: '1',
  id: 'com.example.demo',
  name: 'Demo',
  description: 'Demo plugin',
  vendor: 'Acme',
  version: '1.0.0',
  license: 'MIT',
  compatibility: { niceshoply: '^1.0.0', pluginApi: '1' },
  runtime: { type: 'remote', entry: 'https://ext.example.com' },
  capabilities: ['orders:read', 'storage:kv'],
};

const validPem = '-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEAexampleexampleexampleexampleexampleexample\n-----END PUBLIC KEY-----';

// ---------------------------------------------------------------------------
// 扩展列表 / 详情 / 生命周期
// ---------------------------------------------------------------------------

test('listExtensions 构造状态/游标查询串并规范化 next_cursor', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  let n = 0;
  const stub = stubFetch(() => {
    n += 1;
    if (n === 1) return jsonResponse({ items: [baseInstallation], next_cursor: 'cursor-2' });
    return jsonResponse({ items: [], next_cursor: '' });
  });
  try {
    const r = await listExtensions({ status: 'enabled', limit: 20, cursor: 'cursor-1' });
    assert.equal(r.status, 200);
    assert.equal(r.data.items.length, 1);
    assert.equal(r.data.items[0].plugin_id, 'com.example.orders');
    assert.equal(r.data.next_cursor, 'cursor-2');
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/extensions?status=enabled&limit=20&cursor=cursor-1`);
    assert.equal(call.init.method, 'GET');
    assert.equal(headersOf(call)['Authorization'], 'Bearer admin-token');

    const all = await listExtensions();
    assert.equal(all.data.next_cursor, null);
    assert.equal(stub.calls[1].url, `${API_BASE}/api/admin/v1/extensions?limit=20`);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('mergeExtensions 与 mergePublisherKeys 游标拼接按 id 去重并保持顺序', () => {
  const e1 = { ...baseInstallation, id: 'inst-1' };
  const e2 = { ...baseInstallation, id: 'inst-2', plugin_id: 'com.example.two' };
  const e3 = { ...baseInstallation, id: 'inst-3', plugin_id: 'com.example.three' };
  assert.deepEqual(
    mergeExtensions([e1, e2], [e2, e3]).map((e) => e.id),
    ['inst-1', 'inst-2', 'inst-3'],
  );
  assert.deepEqual(mergeExtensions([], [e1]), [e1]);

  const k1 = { ...baseKey, id: 'key-1' };
  const k2 = { ...baseKey, id: 'key-2', name: 'second' };
  assert.deepEqual(
    mergePublisherKeys([k1], [k1, k2]).map((k) => k.id),
    ['key-1', 'key-2'],
  );

  const v1 = { ...baseVersion, id: 'ver-1' };
  const v2 = { ...baseVersion, id: 'ver-2', version: '1.0.0', status: 'previous' as const };
  const v3 = { ...baseVersion, id: 'ver-3', version: '0.9.0', status: 'archived' as const };
  assert.deepEqual(
    mergeExtensionVersions([v1, v2], [v2, v3]).map((v) => v.id),
    ['ver-1', 'ver-2', 'ver-3'],
  );
});

test('installExtension 发送 manifest JSON、鉴权头与 Idempotency-Key', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => jsonResponse(baseInstallation, 201));
  try {
    const req = { manifest: validManifest, source: 'local', granted_capabilities: ['orders:read'] };
    const r = await installExtension(req);
    assert.equal(r.status, 201);
    assert.equal(r.data.id, 'inst-1');
    assert.equal(stub.calls.length, 1);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/extensions`);
    assert.equal(call.init.method, 'POST');
    const headers = headersOf(call);
    assert.equal(headers['Authorization'], 'Bearer admin-token');
    assert.equal(headers['Content-Type'], 'application/json');
    assert.ok(headers['Idempotency-Key']);
    assert.deepEqual(parsedBody(call), req);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('getExtension 对路径参数做 URL 编码', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => jsonResponse(baseInstallation));
  try {
    const r = await getExtension('a/b c');
    assert.equal(r.status, 200);
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/extensions/a%2Fb%20c`);
    assert.equal(stub.calls[0].init.method, 'GET');
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('enableExtension 与 disableExtension 发送 POST 幂等请求', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch((call) =>
    jsonResponse({ ...baseInstallation, status: call.url.endsWith('/enable') ? 'enabled' : 'disabled' }),
  );
  try {
    const enabled = await enableExtension('inst-1');
    assert.equal(enabled.status, 200);
    assert.equal(enabled.data.status, 'enabled');
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/extensions/inst-1/enable`);
    assert.equal(stub.calls[0].init.method, 'POST');
    assert.equal(stub.calls[0].init.body, undefined);
    assert.equal(headersOf(stub.calls[0])['Content-Type'], undefined);
    assert.ok(headersOf(stub.calls[0])['Idempotency-Key']);
    assert.equal(headersOf(stub.calls[0])['Authorization'], 'Bearer admin-token');

    const disabled = await disableExtension('inst-1');
    assert.equal(disabled.status, 200);
    assert.equal(disabled.data.status, 'disabled');
    assert.equal(stub.calls[1].url, `${API_BASE}/api/admin/v1/extensions/inst-1/disable`);
    assert.equal(stub.calls[1].init.method, 'POST');
    assert.ok(headersOf(stub.calls[1])['Idempotency-Key']);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('uninstallExtension 发送 DELETE 并兼容 200 与 204 响应', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  let n = 0;
  const stub = stubFetch(() => {
    n += 1;
    if (n === 1) return jsonResponse({ ...baseInstallation, status: 'uninstalled', uninstalled_at: '2026-12-31T02:00:00Z' });
    return new Response(null, { status: 204 });
  });
  try {
    const r1 = await uninstallExtension('inst-1');
    assert.equal(r1.status, 200);
    assert.equal(r1.data.status, 'uninstalled');
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/extensions/inst-1`);
    assert.equal(call.init.method, 'DELETE');
    assert.ok(headersOf(call)['Idempotency-Key']);
    assert.equal(headersOf(call)['Authorization'], 'Bearer admin-token');

    const r2 = await uninstallExtension('inst-2');
    assert.equal(r2.status, 204);
    assert.deepEqual(r2.data, {});
    assert.equal(r2.error, undefined);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('listExtensionWebhooks 返回摘要列表并调用 webhooks 子路径', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  let n = 0;
  const stub = stubFetch(() => {
    n += 1;
    if (n === 1) return jsonResponse({ items: [baseWebhook] });
    return jsonResponse({});
  });
  try {
    const r = await listExtensionWebhooks('inst-1');
    assert.equal(r.status, 200);
    assert.equal(r.data.items.length, 1);
    assert.deepEqual(r.data.items[0].topics, ['order.paid']);
    assert.equal(r.data.items[0].url, 'https://ext.example.com/webhooks/order-paid');
    assert.equal(r.data.items[0].active, true);
    assert.equal(Object.prototype.hasOwnProperty.call(r.data.items[0], 'secret'), false);
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/extensions/inst-1/webhooks`);
    assert.equal(stub.calls[0].init.method, 'GET');

    const empty = await listExtensionWebhooks('inst-2');
    assert.deepEqual(empty.data.items, []);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

// ---------------------------------------------------------------------------
// 包管理：请求体构造、校验、安装 / 上传 / 升级 / 回滚 / 版本
// ---------------------------------------------------------------------------

test('buildPackageRequest 仅包含当前来源允许的字段', () => {
  assert.deepEqual(
    buildPackageRequest({
      ...emptyPackageDraft('local_dir'),
      path: ' /srv/ext/demo ',
      url: 'https://ignored.example.com',
      ref: 'ignored',
      subdir: 'ignored',
      id: 'com.ignored.id',
      version: '9.9.9',
    }),
    { source_type: 'local_dir', path: '/srv/ext/demo' },
  );

  assert.deepEqual(
    buildPackageRequest({
      ...emptyPackageDraft('zip_file'),
      path: '/srv/pkg/demo.zip',
      signature: ' sig-json ',
      allowUnsigned: true,
      grantedCapabilities: 'orders:read, storage:kv',
    }),
    {
      source_type: 'zip_file',
      path: '/srv/pkg/demo.zip',
      allow_unsigned: true,
      signature: 'sig-json',
      granted_capabilities: ['orders:read', 'storage:kv'],
    },
  );

  assert.deepEqual(
    buildPackageRequest({
      ...emptyPackageDraft('git'),
      url: ' https://git.example.com/demo.git ',
      ref: 'main',
      subdir: 'packages/demo',
      path: '/ignored',
    }),
    { source_type: 'git', url: 'https://git.example.com/demo.git', ref: 'main', subdir: 'packages/demo' },
  );

  assert.deepEqual(
    buildPackageRequest({ ...emptyPackageDraft('git'), url: 'https://git.example.com/demo.git', ref: '  ', subdir: ' ' }),
    { source_type: 'git', url: 'https://git.example.com/demo.git' },
  );

  assert.deepEqual(
    buildPackageRequest({ ...emptyPackageDraft('registry'), id: ' com.example.demo ', version: ' 1.2.3 ' }),
    { source_type: 'registry', id: 'com.example.demo', version: '1.2.3' },
  );
  assert.deepEqual(buildPackageRequest({ ...emptyPackageDraft('registry'), id: 'com.example.demo' }), {
    source_type: 'registry',
    id: 'com.example.demo',
  });

  assert.throws(() => buildPackageRequest(emptyPackageDraft('upload')), /multipart/);
});

test('validatePackageDraft 校验来源必填项、ref、subdir 与 registry id', () => {
  assert.ok(validatePackageDraft(emptyPackageDraft('local_dir'))?.includes('绝对路径'));
  assert.ok(validatePackageDraft(emptyPackageDraft('zip_file'))?.includes('ZIP'));
  assert.equal(validatePackageDraft({ ...emptyPackageDraft('local_dir'), path: '/srv/ext/demo' }), null);
  assert.equal(validatePackageDraft({ ...emptyPackageDraft('zip_file'), path: '/srv/pkg/demo.zip' }), null);

  assert.ok(validatePackageDraft(emptyPackageDraft('git'))?.includes('Git'));
  assert.equal(validatePackageDraft({ ...emptyPackageDraft('git'), url: 'https://git.example.com/demo.git' }), null);
  assert.ok(validatePackageDraft({ ...emptyPackageDraft('git'), url: 'https://g/x.git', ref: '--upload-pack=evil' })?.includes('- 开头'));
  assert.ok(validatePackageDraft({ ...emptyPackageDraft('git'), url: 'https://g/x.git', subdir: '../etc' })?.includes('subdir'));
  assert.ok(validatePackageDraft({ ...emptyPackageDraft('git'), url: 'https://g/x.git', subdir: 'a\\b' })?.includes('subdir'));
  assert.ok(validatePackageDraft({ ...emptyPackageDraft('git'), url: 'https://g/x.git', subdir: '/abs' })?.includes('subdir'));
  assert.ok(validatePackageDraft({ ...emptyPackageDraft('git'), url: 'https://g/x.git', subdir: 'a//b' })?.includes('subdir'));

  assert.ok(validatePackageDraft(emptyPackageDraft('registry'))?.includes('id'));
  assert.ok(validatePackageDraft({ ...emptyPackageDraft('registry'), id: 'NotDom' })?.includes('反向域名'));
  assert.equal(validatePackageDraft({ ...emptyPackageDraft('registry'), id: 'com.example.demo' }), null);
  assert.ok(validatePackageDraft({ ...emptyPackageDraft('registry'), id: 'com.example.demo', version: 'latest' })?.includes('SemVer'));
  assert.equal(validatePackageDraft(emptyPackageDraft('upload')), null);
});

test('parseCapabilityList 拆分逗号空白并去重保序', () => {
  assert.deepEqual(parseCapabilityList('orders:read, storage:kv  orders:read，admin:slot'), [
    'orders:read',
    'storage:kv',
    'admin:slot',
  ]);
  assert.deepEqual(parseCapabilityList('a,b,c'), ['a', 'b', 'c']);
  assert.deepEqual(parseCapabilityList('   '), []);
  assert.deepEqual(parseCapabilityList(''), []);
});

test('installExtensionPackage 发送来源 JSON 与 Idempotency-Key', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => jsonResponse(basePackageResult, 201));
  try {
    const req = {
      source_type: 'local_dir' as const,
      path: '/srv/ext/demo',
      signature: 'sig',
      allow_unsigned: true,
      granted_capabilities: ['orders:read'],
    };
    const r = await installExtensionPackage(req);
    assert.equal(r.status, 201);
    assert.equal(r.data.version, '1.1.0');
    assert.equal(r.data.signature_status, 'verified');
    assert.equal(r.data.signature_key_id, 'key-1');
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/extension-packages`);
    assert.equal(call.init.method, 'POST');
    assert.equal(headersOf(call)['Content-Type'], 'application/json');
    assert.equal(headersOf(call)['Authorization'], 'Bearer admin-token');
    assert.ok(headersOf(call)['Idempotency-Key']);
    assert.deepEqual(parsedBody(call), req);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('uploadExtensionPackage 发送 multipart FormData 且不手动设置 Content-Type', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => jsonResponse(basePackageResult, 201));
  try {
    const file = new File([new Uint8Array(128)], 'demo-1.1.0.zip', { type: 'application/zip' });
    const r = await uploadExtensionPackage(file, {
      signature: '  {"algorithm":"Ed25519"}  ',
      allowUnsigned: true,
    });
    assert.equal(r.status, 201);
    assert.equal(r.data.version, '1.1.0');
    assert.equal(r.data.signature_status, 'verified');
    assert.equal(stub.calls.length, 1);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/extension-packages/upload`);
    assert.equal(call.init.method, 'POST');
    const headers = headersOf(call);
    assert.equal(headers['Authorization'], 'Bearer admin-token');
    assert.equal(headers['Content-Type'], undefined);
    assert.ok(headers['Idempotency-Key']);
    assert.ok(call.init.body instanceof FormData);
    const form = call.init.body as FormData;
    const sent = form.get('file');
    assert.ok(sent instanceof File);
    assert.equal((sent as File).name, 'demo-1.1.0.zip');
    assert.equal((sent as File).size, 128);
    assert.equal(form.get('signature'), '{"algorithm":"Ed25519"}');
    assert.equal(form.get('allow_unsigned'), 'true');
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('uploadExtensionPackage 缺省选项不发送 signature 与 allow_unsigned 字段', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => jsonResponse(basePackageResult, 201));
  try {
    const file = new File([new Uint8Array(64)], 'demo.zip', { type: 'application/zip' });
    const r = await uploadExtensionPackage(file);
    assert.equal(r.status, 201);
    const form = stub.calls[0].init.body as FormData;
    assert.equal(form.has('signature'), false);
    assert.equal(form.has('allow_unsigned'), false);
    assert.ok(form.get('file') instanceof File);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('uploadExtensionPackage 前置校验失败时不发请求', async () => {
  const stub = stubFetch(() => jsonResponse(basePackageResult, 201));
  try {
    const empty = await uploadExtensionPackage(new File([], 'empty.zip', { type: 'application/zip' }));
    assert.equal(empty.status, 0);
    assert.ok(empty.error?.includes('ZIP'));
    assert.equal(stub.calls.length, 0);

    assert.equal(validateExtensionPackageFile({ name: 'ok.zip', size: 1024 }), null);
    assert.ok(validateExtensionPackageFile({ name: 'big.zip', size: EXTENSION_PACKAGE_MAX_BYTES + 1 })?.includes('64'));
    assert.ok(validateExtensionPackageFile(null)?.includes('ZIP'));
    assert.ok(validateExtensionPackageFile({ name: 'zero.zip', size: 0 })?.includes('ZIP'));
  } finally {
    stub.restore();
  }
});

test('uploadExtensionPackage 遇到 401 清除 token 并跳转 /login', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => jsonResponse({ code: 'AUTH_UNAUTHENTICATED', message: 'unauthenticated' }, 401));
  try {
    const file = new File([new Uint8Array(64)], 'demo.zip', { type: 'application/zip' });
    const r = await uploadExtensionPackage(file);
    assert.equal(r.status, 401);
    assert.equal(r.error, '登录已失效，请重新登录：unauthenticated');
    assert.equal(fakeWindow.win.localStorage.getItem('niceshoply.admin_token'), null);
    assert.equal(fakeWindow.win.location.href, '/login');
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('uploadExtensionPackage 映射 422 签名错误为中文提示并保留后端 message', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => jsonResponse({ code: 'EXT_SIGNATURE_REQUIRED', message: 'package signature required' }, 422));
  try {
    const file = new File([new Uint8Array(64)], 'demo.zip', { type: 'application/zip' });
    const r = await uploadExtensionPackage(file);
    assert.equal(r.status, 422);
    assert.ok(r.error?.includes('必须提供有效签名'));
    assert.ok(r.error?.includes('package signature required'));
    assert.equal(fakeWindow.win.location.href, '/extensions');
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('upgradeExtension 发送 POST 请求体与幂等头到 upgrade 路径', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => jsonResponse(basePackageResult, 200));
  try {
    const req = { source_type: 'registry' as const, id: 'com.example.orders', version: '1.1.0' };
    const r = await upgradeExtension('inst-1', req);
    assert.equal(r.status, 200);
    assert.equal(r.data.installation.version, '1.1.0');
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/extensions/inst-1/upgrade`);
    assert.equal(call.init.method, 'POST');
    assert.equal(headersOf(call)['Authorization'], 'Bearer admin-token');
    assert.ok(headersOf(call)['Idempotency-Key']);
    assert.deepEqual(parsedBody(call), req);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('rollbackExtension 允许空 body 并支持 granted_capabilities', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => jsonResponse(basePackageResult, 200));
  try {
    const r1 = await rollbackExtension('inst-1');
    assert.equal(r1.status, 200);
    const call0 = stub.calls[0];
    assert.equal(call0.url, `${API_BASE}/api/admin/v1/extensions/inst-1/rollback`);
    assert.equal(call0.init.method, 'POST');
    assert.equal(call0.init.body, undefined);
    assert.equal(headersOf(call0)['Content-Type'], undefined);
    assert.ok(headersOf(call0)['Idempotency-Key']);
    assert.equal(headersOf(call0)['Authorization'], 'Bearer admin-token');

    // 显式空 granted_capabilities 数组同样不发送 body。
    const r2 = await rollbackExtension('inst-1', { granted_capabilities: [] });
    assert.equal(r2.status, 200);
    assert.equal(stub.calls[1].init.body, undefined);

    const req = buildRollbackRequest('orders:read, storage:kv');
    assert.deepEqual(req, { granted_capabilities: ['orders:read', 'storage:kv'] });
    const r3 = await rollbackExtension('inst-1', req);
    assert.equal(r3.status, 200);
    assert.deepEqual(parsedBody(stub.calls[2]), { granted_capabilities: ['orders:read', 'storage:kv'] });

    assert.equal(buildRollbackRequest(''), undefined);
    assert.equal(buildRollbackRequest('  ,  '), undefined);
    assert.equal(buildRollbackRequest(null), undefined);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('listExtensionVersions 构造游标分页查询串并规范化 next_cursor', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  let n = 0;
  const stub = stubFetch(() => {
    n += 1;
    if (n === 1) return jsonResponse({ items: [baseVersion], next_cursor: 'v-next' });
    return jsonResponse({ items: [], next_cursor: null });
  });
  try {
    const r = await listExtensionVersions('inst-1', { limit: 10, cursor: 'v-cur' });
    assert.equal(r.status, 200);
    assert.equal(r.data.items.length, 1);
    assert.equal(r.data.items[0].version, '1.1.0');
    assert.equal(r.data.items[0].status, 'active');
    assert.equal(r.data.next_cursor, 'v-next');
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/extensions/inst-1/versions?limit=10&cursor=v-cur`);
    assert.equal(stub.calls[0].init.method, 'GET');

    const first = await listExtensionVersions('inst-1');
    assert.equal(first.data.next_cursor, null);
    assert.equal(stub.calls[1].url, `${API_BASE}/api/admin/v1/extensions/inst-1/versions?limit=20`);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

// ---------------------------------------------------------------------------
// 发布者公钥
// ---------------------------------------------------------------------------

test('listPublisherKeys 构造游标分页并规范化 next_cursor', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() => jsonResponse({ items: [baseKey], next_cursor: 'k-next' }));
  try {
    const r = await listPublisherKeys({ limit: 20, cursor: 'k-cur' });
    assert.equal(r.status, 200);
    assert.equal(r.data.items.length, 1);
    assert.equal(r.data.items[0].fingerprint, baseKey.fingerprint);
    assert.equal(r.data.next_cursor, 'k-next');
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/extension-publisher-keys?limit=20&cursor=k-cur`);
    assert.equal(stub.calls[0].init.method, 'GET');
    assert.equal(headersOf(stub.calls[0])['Authorization'], 'Bearer admin-token');
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

test('createPublisherKey 与 revokePublisherKey 发送 POST/DELETE 幂等请求', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch((call) => {
    if (call.init.method === 'DELETE') {
      return jsonResponse({ ...baseKey, status: 'revoked', revoked_at: '2026-12-31T03:00:00Z' });
    }
    return jsonResponse(baseKey, 201);
  });
  try {
    const req = { name: 'acme-release', public_key_pem: validPem };
    const created = await createPublisherKey(req);
    assert.equal(created.status, 201);
    const call0 = stub.calls[0];
    assert.equal(call0.url, `${API_BASE}/api/admin/v1/extension-publisher-keys`);
    assert.equal(call0.init.method, 'POST');
    assert.equal(headersOf(call0)['Authorization'], 'Bearer admin-token');
    assert.ok(headersOf(call0)['Idempotency-Key']);
    assert.deepEqual(parsedBody(call0), req);

    const revoked = await revokePublisherKey('key/1');
    assert.equal(revoked.status, 200);
    assert.equal(revoked.data.status, 'revoked');
    const call1 = stub.calls[1];
    assert.equal(call1.url, `${API_BASE}/api/admin/v1/extension-publisher-keys/key%2F1`);
    assert.equal(call1.init.method, 'DELETE');
    assert.equal(call1.init.body, undefined);
    assert.ok(headersOf(call1)['Idempotency-Key']);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});

// ---------------------------------------------------------------------------
// 错误映射 / 状态机 / 表单校验
// ---------------------------------------------------------------------------

test('extensionErrorMessage 映射错误码为中文并保留后端 message', () => {
  assert.equal(
    extensionErrorMessage('EXT_SIGNATURE_REQUIRED', 'package signature required'),
    '该运行时类型必须提供有效签名（sidecar/wasm 默认要求签名）：package signature required',
  );
  assert.equal(extensionErrorMessage('EXT_SIGNATURE_INVALID', ''), '扩展包签名无效，或未找到匹配的启用发布者公钥');
  assert.equal(extensionErrorMessage('CONFLICT_NO_PREVIOUS_VERSION', null), '没有可回滚的上一版本');
  assert.equal(extensionErrorMessage('CONFLICT_STATE', 'CONFLICT_STATE'), '当前状态不允许该操作，请刷新列表后重试');
  assert.ok(extensionErrorMessage('EXT_PACKAGE_SOURCE_UNAVAILABLE', 'git unavailable')?.startsWith('扩展包来源暂不可用'));
  assert.ok(extensionErrorMessage('EXT_PACKAGE_SOURCE_UNAVAILABLE', 'git unavailable')?.includes('git unavailable'));
  assert.ok(extensionErrorMessage('EXT_UNSIGNED_NOT_ALLOWED', 'allow_unsigned=false')?.includes('未开启允许未签名安装'));
  assert.ok(extensionErrorMessage('CONFLICT_DUPLICATE', 'plugin already installed')?.includes('重复'));
  assert.ok(extensionErrorMessage('EXT_PACKAGE_INVALID', 'bad zip')?.includes('扩展包无效'));
  assert.ok(extensionErrorMessage('EXT_PACKAGE_SOURCE_INVALID', 'outside root')?.includes('来源不合法'));
  assert.ok(extensionErrorMessage('VALIDATION_FAILED', 'manifest invalid')?.includes('请求参数校验失败'));
  // 未知错误码：仅透出后端 message；都为空时返回 fallback。
  assert.equal(extensionErrorMessage('SOME_UNKNOWN', 'backend says no'), 'backend says no');
  assert.equal(extensionErrorMessage('', ''), '操作失败');
  assert.equal(extensionErrorMessage(undefined, undefined, '自定义失败'), '自定义失败');
});

test('extensionResultError 从错误响应体提取 code 与 message', () => {
  const conflict: ApiResult<unknown> = {
    status: 409,
    data: { code: 'CONFLICT_STATE', message: 'invalid transition', request_id: 'req-1' },
    error: 'invalid transition',
  };
  assert.equal(extensionResultError(conflict), '当前状态不允许该操作，请刷新列表后重试：invalid transition');

  const fallbackOnly: ApiResult<unknown> = { status: 500, data: {}, error: '' };
  assert.equal(extensionResultError(fallbackOnly, '加载扩展列表失败'), '加载扩展列表失败');

  const plain: ApiResult<unknown> = { status: 404, data: {}, error: 'not found' };
  assert.equal(extensionResultError(plain), 'not found');
});

test('availableActions 状态矩阵与标签映射', () => {
  assert.deepEqual(availableActions('installed'), ['enable', 'upgrade', 'rollback', 'uninstall']);
  assert.deepEqual(availableActions('disabled'), ['enable', 'upgrade', 'rollback', 'uninstall']);
  assert.deepEqual(availableActions('enabled'), ['disable', 'upgrade', 'rollback', 'uninstall']);
  assert.deepEqual(availableActions('discovered'), []);
  assert.deepEqual(availableActions('upgrading'), []);
  assert.deepEqual(availableActions('uninstalled'), []);
  assert.deepEqual(availableActions('unknown-status'), []);

  assert.equal(extensionActionLabel('enable'), '启用');
  assert.equal(extensionActionLabel('disable'), '禁用（Kill Switch）');
  assert.equal(extensionActionLabel('uninstall'), '卸载');

  assert.equal(extensionStatusLabel('enabled'), '已启用（enabled）');
  assert.equal(extensionStatusLabel('uninstalled'), '已卸载（uninstalled）');
  assert.equal(extensionStatusBadgeClass('enabled'), 'badge');
  assert.ok(extensionStatusBadgeClass('disabled').includes('badge-warn'));
  assert.ok(extensionStatusBadgeClass('uninstalled').includes('badge-muted'));
  assert.equal(runtimeTypeLabel('remote'), 'Remote');
  assert.equal(runtimeTypeLabel('wasm'), 'WASM');
  assert.equal(signatureStatusLabel('verified'), '已验证（verified）');
  assert.equal(signatureStatusLabel('unsigned'), '未签名（unsigned）');
  assert.equal(versionStatusLabel('previous'), '上一版本（previous）');
});

test('parseManifestText 解析合法 Manifest 并提取能力', () => {
  const res = parseManifestText(JSON.stringify(validManifest));
  assert.equal(res.ok, true);
  if (res.ok) {
    assert.equal(res.value.id, 'com.example.demo');
    assert.equal(res.value.name, 'Demo');
    assert.equal(res.value.version, '1.0.0');
    assert.equal(res.value.runtimeType, 'remote');
    assert.deepEqual(res.value.capabilities, ['orders:read', 'storage:kv']);
    assert.deepEqual(res.value.manifest, validManifest);
  }
  const dedup = parseManifestText(JSON.stringify({ ...validManifest, capabilities: ['orders:read', 'orders:read'] }));
  assert.equal(dedup.ok, true);
  if (dedup.ok) assert.deepEqual(dedup.value.capabilities, ['orders:read']);
});

test('parseManifestText 拒绝非法 JSON、缺失字段与非法 runtime', () => {
  const expectError = (input: string, includes: string) => {
    const res = parseManifestText(input);
    assert.equal(res.ok, false, `应拒绝：${input.slice(0, 60)}`);
    if (!res.ok) assert.ok(res.error.includes(includes), `期望错误含「${includes}」，实际：${res.error}`);
  };
  expectError('', '请粘贴');
  expectError('{', 'JSON 解析失败');
  expectError('[]', 'JSON 对象');
  expectError('null', 'JSON 对象');

  const without = (key: string, value?: unknown) => {
    const clone: Record<string, unknown> = { ...validManifest };
    if (value === undefined) delete clone[key];
    else clone[key] = value;
    return JSON.stringify(clone);
  };
  expectError(without('schemaVersion'), 'schemaVersion');
  expectError(without('schemaVersion', '2'), 'schemaVersion 必须为 "1"');
  expectError(without('id'), 'id');
  expectError(without('id', 'Bad_ID'), '反向域名');
  expectError(without('name'), 'name');
  expectError(without('version'), 'version');
  expectError(without('version', '1.0'), 'SemVer');
  expectError(without('runtime'), 'runtime');
  expectError(without('runtime', { type: 'docker', entry: 'x' }), 'runtime.type');
  expectError(without('runtime', { type: 'remote', entry: '  ' }), 'runtime.entry');
  expectError(without('capabilities'), 'capabilities');
  expectError(without('capabilities', []), 'capabilities');
  expectError(without('capabilities', ['orders:read', 1]), 'capabilities');
});

test('validateGrantedSelection 与 buildInstallRequest 处理全部/部分/空授权', () => {
  const parsed = { manifest: validManifest as Record<string, unknown>, capabilities: ['orders:read', 'storage:kv'] };

  // 全选（任意顺序）等价于省略 granted_capabilities。
  assert.deepEqual(buildInstallRequest(parsed, ['orders:read', 'storage:kv']), { manifest: validManifest });
  assert.deepEqual(buildInstallRequest(parsed, ['storage:kv', 'orders:read']), { manifest: validManifest });
  assert.deepEqual(buildInstallRequest(parsed, null), { manifest: validManifest });
  assert.equal('granted_capabilities' in buildInstallRequest(parsed, null), false);

  // 部分选择：显式提交子集（按 Manifest 能力顺序），并带上去空白的 source。
  assert.deepEqual(buildInstallRequest(parsed, ['storage:kv'], '  upload-src  '), {
    manifest: validManifest,
    source: 'upload-src',
    granted_capabilities: ['storage:kv'],
  });

  // 空选择不静默变成「全部授予」：提交空数组（后端会 400 拒绝）。
  const empty = buildInstallRequest(parsed, []);
  assert.deepEqual(empty.granted_capabilities, []);
  assert.ok(validateGrantedSelection(['orders:read'], [])?.includes('至少需要授予一项能力'));
  assert.equal(validateGrantedSelection(['orders:read', 'storage:kv'], ['orders:read']), null);
  assert.ok(validateGrantedSelection(['orders:read'], ['admin:slot'])?.includes('admin:slot'));
});

test('validatePublisherKeyDraft 与 buildPublisherKeyRequest 校验 PEM 并拒绝私钥', () => {
  assert.equal(validatePublisherKeyDraft({ name: 'acme', publicKeyPem: validPem }), null);
  assert.deepEqual(buildPublisherKeyRequest({ name: '  acme  ', publicKeyPem: `  ${validPem}  ` }), {
    name: 'acme',
    public_key_pem: validPem,
  });
  assert.deepEqual(emptyPublisherKeyDraft(), { name: '', publicKeyPem: '' });

  assert.ok(validatePublisherKeyDraft({ name: '', publicKeyPem: validPem })?.includes('名称'));
  assert.ok(validatePublisherKeyDraft({ name: 'x'.repeat(101), publicKeyPem: validPem })?.includes('100'));
  assert.ok(validatePublisherKeyDraft({ name: 'acme', publicKeyPem: '' })?.includes('PEM'));
  assert.ok(validatePublisherKeyDraft({ name: 'acme', publicKeyPem: 'not-a-pem' })?.includes('BEGIN PUBLIC KEY'));
  assert.ok(
    validatePublisherKeyDraft({
      name: 'acme',
      publicKeyPem: '-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----',
    })?.includes('私钥'),
  );
  assert.ok(validatePublisherKeyDraft({ name: 'acme', publicKeyPem: `${validPem}\n${validPem}` })?.includes('一个'));
});

test('validateOAuthDraft 校验 plugin_id、redirect_uri、scope 与 state', () => {
  const valid = {
    pluginId: 'com.example.orders',
    redirectUri: 'https://ext.example.com/callback',
    scope: 'orders:read  storage:kv orders:read',
    state: 'state-12345678',
  };
  assert.equal(validateOAuthDraft(valid), null);
  assert.equal(validateOAuthDraft({ ...valid, redirectUri: 'http://localhost:3000/cb' }), null);
  assert.equal(validateOAuthDraft({ ...valid, redirectUri: 'http://127.0.0.1:3000/cb' }), null);
  assert.ok(validateOAuthDraft({ ...valid, redirectUri: 'http://ext.example.com/cb' })?.includes('https'));
  assert.ok(validateOAuthDraft({ ...valid, redirectUri: '/relative/cb' })?.includes('绝对 URI'));
  assert.ok(validateOAuthDraft({ ...valid, pluginId: 'Bad' })?.includes('plugin_id'));
  assert.ok(validateOAuthDraft({ ...valid, scope: '   ' })?.includes('scope'));
  assert.ok(validateOAuthDraft({ ...valid, state: 'short' })?.includes('8..200'));
  assert.ok(validateOAuthDraft({ ...valid, state: 'x'.repeat(201) })?.includes('8..200'));
});

test('base64UrlEncode 与 PKCE S256 测试向量', async () => {
  assert.equal(base64UrlEncode(new Uint8Array([])), '');
  assert.equal(base64UrlEncode(new Uint8Array([0xfb, 0xff])), '-_8');
  assert.equal(base64UrlEncode(new TextEncoder().encode('hello')), 'aGVsbG8');
  assert.equal(base64UrlEncode(new Uint8Array([0x66, 0x6f, 0x6f])), 'Zm9v');

  // RFC 7636 附录 B 测试向量。
  const verifier = 'dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk';
  assert.equal(await pkceChallengeS256(verifier), 'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM');
});

test('generateCodeVerifier 与 generateOAuthState 生成合规随机值', () => {
  const v1 = generateCodeVerifier();
  const v2 = generateCodeVerifier();
  assert.match(v1, /^[A-Za-z0-9_-]{43}$/);
  assert.notEqual(v1, v2);
  const s = generateOAuthState();
  assert.match(s, /^[A-Za-z0-9_-]{22}$/);
});

test('buildOAuthAuthorizeRequest 规范化 scope 并固定 S256', () => {
  const req = buildOAuthAuthorizeRequest(
    {
      pluginId: ' com.example.orders ',
      redirectUri: ' https://ext.example.com/cb ',
      scope: 'orders:read  storage:kv orders:read',
      state: ' state-12345678 ',
    },
    'challenge-43-characters-xxxxxxxxxxxxxxxxxxxxxxx',
  );
  assert.deepEqual(req, {
    plugin_id: 'com.example.orders',
    redirect_uri: 'https://ext.example.com/cb',
    scope: 'orders:read storage:kv',
    state: 'state-12345678',
    code_challenge: 'challenge-43-characters-xxxxxxxxxxxxxxxxxxxxxxx',
    code_challenge_method: 'S256',
  });
});

test('authorizeExtensionOAuth 发送 POST JSON 与幂等头到 /api/ext/v1/oauth/authorize', async () => {
  const fakeWindow = installFakeWindow('admin-token');
  const stub = stubFetch(() =>
    jsonResponse(
      { code: 'nsec_abc', redirect_to: 'https://ext.example.com/cb?code=nsec_abc&state=state-12345678', expires_in: 300 },
      201,
    ),
  );
  try {
    const req: OAuthAuthorizeRequest = {
      plugin_id: 'com.example.orders',
      redirect_uri: 'https://ext.example.com/cb',
      scope: 'orders:read',
      state: 'state-12345678',
      code_challenge: 'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM',
      code_challenge_method: 'S256',
    };
    const r = await authorizeExtensionOAuth(req);
    assert.equal(r.status, 201);
    assert.equal(r.data.code, 'nsec_abc');
    assert.equal(r.data.expires_in, 300);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/ext/v1/oauth/authorize`);
    assert.equal(call.init.method, 'POST');
    const headers = headersOf(call);
    assert.equal(headers['Authorization'], 'Bearer admin-token');
    assert.equal(headers['Content-Type'], 'application/json');
    assert.ok(headers['Idempotency-Key']);
    assert.deepEqual(parsedBody(call), req);
  } finally {
    stub.restore();
    fakeWindow.restore();
  }
});
