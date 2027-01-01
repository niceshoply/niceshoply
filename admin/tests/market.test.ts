// spec: UC-ADMIN-006
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { API_BASE, type ApiResult } from '../lib/api';
import {
  MARKET_LISTINGS_MAX_LIMIT,
  buildExtensionMarketLink,
  buildMarketPackageRequest,
  buildThemeMarketInstallRequest,
  installThemeFromMarket,
  isMarketListingType,
  isSemVer,
  isUuid,
  listMarketListings,
  marketErrorMessage,
  marketListingTypeBadgeClass,
  marketListingTypeLabel,
  marketResultError,
  mergeMarketListings,
  parseMarketInstallQuery,
  themeMarketInstallMessage,
  validateMarketListLimit,
  validateMarketSearchText,
  validateThemeMarketInstall,
  type MarketListing,
  type MarketListingList,
} from '../lib/market';
import { buildPackageRequest, emptyPackageDraft, validatePackageDraft } from '../lib/extensions';
import type { ThemeVersion } from '../lib/themes';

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
    location: { href: '/market' },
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

function headerValue(call: FetchCall, name: string): string | undefined {
  const target = name.toLowerCase();
  for (const [key, value] of Object.entries(headersOf(call))) {
    if (key.toLowerCase() === target) return value;
  }
  return undefined;
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

function parsedBody(call: FetchCall): unknown {
  assert.equal(typeof call.init.body, 'string');
  return JSON.parse(call.init.body as string);
}

const listingId = '0195f0c4-7c1a-7e3b-9a55-1f2e3d4c5b6a';

const pluginListing: MarketListing = {
  id: listingId,
  type: 'plugin',
  identifier: 'com.w37.pay',
  name: 'W37 Pay',
  summary: '示例支付插件',
  category: 'payments',
  developer: { id: '0195f0c4-0000-7000-8000-000000000001', name: 'W37 Studio' },
  latest_version: '1.2.0',
  compat_range: '>=1.0.0 <2.0.0',
  license: 'Apache-2.0',
  updated_at: '2026-12-31T08:00:00Z',
};

const themeListing: MarketListing = {
  id: '0195f0c4-7c1a-7e3b-9a55-1f2e3d4c5b6b',
  type: 'theme',
  identifier: 'com.w37.theme',
  name: 'W37 Theme',
  summary: '示例主题',
  category: 'theme',
  developer: { id: '0195f0c4-0000-7000-8000-000000000002', name: 'W37 Studio' },
  latest_version: null,
  compat_range: '>=1.0.0',
  license: 'MIT',
  updated_at: '2026-12-31T09:00:00Z',
};

function themeVersionFixture(overrides: Partial<ThemeVersion> = {}): ThemeVersion {
  return {
    id: '22222222-2222-4222-8222-222222222222',
    theme_id: '33333333-3333-4333-8333-333333333333',
    theme_key: 'com.w37.theme',
    version: '1.0.0',
    checksum: `sha256:${'a'.repeat(64)}`,
    file_count: 8,
    size_bytes: 4096,
    created_at: '2026-12-31T10:00:00Z',
    created_by: '44444444-4444-4444-8444-444444444444',
    ...overrides,
  };
}

// ---------------------------------------------------------------------------
// 纯函数：类型判定、轻量校验与展示标签
// ---------------------------------------------------------------------------

test('isMarketListingType 判定 plugin 与 theme 并拒绝其它值', () => {
  assert.equal(isMarketListingType('plugin'), true);
  assert.equal(isMarketListingType('theme'), true);
  assert.equal(isMarketListingType('extension'), false);
  assert.equal(isMarketListingType('PLUGIN'), false);
  assert.equal(isMarketListingType(''), false);
  assert.equal(isMarketListingType(null), false);
  assert.equal(isMarketListingType(undefined), false);
  assert.equal(isMarketListingType(1), false);
});

test('isUuid 与 isSemVer 轻量校验合法与非法输入', () => {
  assert.equal(isUuid(listingId), true);
  assert.equal(isUuid(` ${listingId} `), true);
  assert.equal(isUuid(listingId.toUpperCase()), true);
  assert.equal(isUuid('0195f0c4-7c1a-7e3b-9a55-1f2e3d4c5b6'), false, '长度不足');
  assert.equal(isUuid('not-a-uuid'), false);
  assert.equal(isUuid(''), false);
  assert.equal(isUuid(null), false);

  assert.equal(isSemVer('1.0.0'), true);
  assert.equal(isSemVer('1.2.3-beta.1+build.5'), true);
  assert.equal(isSemVer(' 10.20.30 '), true);
  assert.equal(isSemVer('v1.0.0'), false);
  assert.equal(isSemVer('1.0'), false);
  assert.equal(isSemVer('01.0.0'), false);
  assert.equal(isSemVer('latest'), false);
  assert.equal(isSemVer(''), false);
  assert.equal(isSemVer(undefined), false);
});

test('marketListingTypeLabel 与 marketListingTypeBadgeClass 标注条目类型', () => {
  assert.equal(marketListingTypeLabel('plugin'), '插件（plugin）');
  assert.equal(marketListingTypeLabel('theme'), '主题（theme）');
  assert.equal(marketListingTypeLabel('other'), 'other');
  assert.equal(marketListingTypeBadgeClass('plugin'), 'badge badge-info');
  assert.equal(marketListingTypeBadgeClass('theme'), 'badge badge-warn');
  assert.equal(marketListingTypeBadgeClass('other'), 'badge badge-muted');
});

test('validateMarketSearchText 与 validateMarketListLimit 校验关键词长度与 limit 上限', () => {
  assert.equal(MARKET_LISTINGS_MAX_LIMIT, 50);
  assert.equal(validateMarketSearchText(''), null);
  assert.equal(validateMarketSearchText('PAY'), null);
  assert.equal(validateMarketSearchText('a'.repeat(200)), null);
  assert.ok(validateMarketSearchText('a'.repeat(201))?.includes('200'));
  assert.ok(validateMarketSearchText('测'.repeat(201))?.includes('200'), '按字符数而非字节数计数');

  assert.equal(validateMarketListLimit(1), null);
  assert.equal(validateMarketListLimit(20), null);
  assert.equal(validateMarketListLimit(50), null);
  assert.ok(validateMarketListLimit(0)?.includes('1..50'));
  assert.ok(validateMarketListLimit(51)?.includes('1..50'));
  assert.ok(validateMarketListLimit(100)?.includes('1..50'));
  assert.ok(validateMarketListLimit(20.5)?.includes('1..50'));
});

// ---------------------------------------------------------------------------
// 列表 API：查询串、规范化、去重与错误映射
// ---------------------------------------------------------------------------

test('listMarketListings 构造 type/q/limit/cursor 查询串并规范化 next_cursor', async () => {
  const stub = stubFetch(() => jsonResponse({ items: [pluginListing], next_cursor: '' }));
  try {
    const r = await listMarketListings({ type: 'plugin', q: '  PAY  ', limit: 20, cursor: 'c-1' });
    assert.equal(r.status, 200);
    assert.equal(stub.calls.length, 1);
    assert.equal(
      stub.calls[0].url,
      `${API_BASE}/api/admin/v1/market/listings?type=plugin&q=PAY&limit=20&cursor=c-1`,
    );
    assert.equal(stub.calls[0].init.method, 'GET');
    assert.equal(r.data.items.length, 1);
    assert.equal(r.data.items[0].id, listingId);
    assert.equal(r.data.items[0].developer.name, 'W37 Studio');
    assert.equal(r.data.next_cursor, null, '空串 next_cursor 归一为 null');

    // 省略筛选：空 type / 空白 q / 空 cursor 不参与编码，limit 默认 20
    const stub2 = stubFetch(() => jsonResponse({ items: [], next_cursor: 'next-page' }));
    try {
      const r2 = await listMarketListings({ type: '', q: '   ', cursor: null });
      assert.equal(stub2.calls[0].url, `${API_BASE}/api/admin/v1/market/listings?limit=20`);
      assert.deepEqual(r2.data.items, []);
      assert.equal(r2.data.next_cursor, 'next-page');
    } finally {
      stub2.restore();
    }

    // 关键词含空格按 application/x-www-form-urlencoded 编码；非法 type 不发送
    const stub3 = stubFetch(() => jsonResponse({ items: [themeListing] }));
    try {
      const r3 = await listMarketListings({ type: 'theme', q: 'W37 Pay' });
      assert.equal(stub3.calls[0].url, `${API_BASE}/api/admin/v1/market/listings?type=theme&q=W37+Pay&limit=20`);
      assert.equal(r3.status, 200);
      assert.equal(r3.data.next_cursor, null);
    } finally {
      stub3.restore();
    }
  } finally {
    stub.restore();
  }
});

test('mergeMarketListings 游标拼接按 id 去重并保持顺序', () => {
  const a: MarketListing = { ...pluginListing, id: 'listing-a' };
  const b: MarketListing = { ...pluginListing, id: 'listing-b' };
  const c: MarketListing = { ...pluginListing, id: 'listing-c' };
  const merged = mergeMarketListings([a, b], [b, c]);
  assert.deepEqual(merged.map((item) => item.id), ['listing-a', 'listing-b', 'listing-c']);
  assert.deepEqual(mergeMarketListings([], [a, a]), [a]);
  assert.deepEqual(mergeMarketListings([a], []), [a]);
});

test('listMarketListings 映射 MARKET_UNAVAILABLE、RATE_LIMITED 与 VALIDATION_FAILED 错误', async () => {
  const stubUnavailable = stubFetch(() =>
    jsonResponse({ code: 'MARKET_UNAVAILABLE', message: 'market is not configured (MARKET_BASE_URL)' }, 503),
  );
  try {
    const r = await listMarketListings();
    assert.equal(r.status, 503);
    const msg = marketResultError(r, '加载应用市场条目失败');
    assert.ok(msg.startsWith('应用市场暂不可用'), msg);
    assert.ok(msg.includes('MARKET_BASE_URL'), msg);
  } finally {
    stubUnavailable.restore();
  }

  const stubRateLimited = stubFetch(() =>
    jsonResponse({ code: 'RATE_LIMITED', message: 'market rate limited the request' }, 429),
  );
  try {
    const r = await listMarketListings({ type: 'plugin' });
    assert.equal(r.status, 429);
    const msg = marketResultError(r, '加载应用市场条目失败');
    assert.ok(msg.startsWith('请求过于频繁（Market 限流），请稍后重试'), msg);
    assert.ok(msg.includes('market rate limited the request'), msg);
  } finally {
    stubRateLimited.restore();
  }

  const stubValidation = stubFetch(() =>
    jsonResponse(
      {
        code: 'VALIDATION_FAILED',
        message: 'request validation failed',
        details: [{ field: 'limit', reason: 'must be between 1 and 100' }],
      },
      400,
    ),
  );
  try {
    const r = await listMarketListings({ limit: 80 });
    assert.equal(r.status, 400);
    assert.equal(
      marketResultError(r, '加载应用市场条目失败'),
      '请求参数校验失败（limit: must be between 1 and 100）：request validation failed',
    );
  } finally {
    stubValidation.restore();
  }
});

test('listMarketListings 遇到 401 清除本地管理员 token', async () => {
  const win = installFakeWindow('tok-market');
  const stub = stubFetch(() => jsonResponse({ code: 'AUTH_UNAUTHENTICATED', message: 'missing bearer token' }, 401));
  try {
    const r = await listMarketListings();
    assert.equal(r.status, 401);
    assert.equal(headerValue(stub.calls[0], 'Authorization'), 'Bearer tok-market');
    assert.equal(win.win.localStorage.getItem('niceshoply.admin_token'), null, '401 应清除本地 token');
  } finally {
    stub.restore();
    win.restore();
  }
});

// ---------------------------------------------------------------------------
// 请求体构造与校验
// ---------------------------------------------------------------------------

test('buildMarketPackageRequest 构造 source_type=market 请求体并省略空版本', () => {
  assert.deepEqual(buildMarketPackageRequest(` ${listingId} `, '   '), {
    source_type: 'market',
    market_listing_id: listingId,
  });
  assert.deepEqual(buildMarketPackageRequest(listingId), {
    source_type: 'market',
    market_listing_id: listingId,
  });
  assert.deepEqual(buildMarketPackageRequest(listingId, ' 1.2.3 '), {
    source_type: 'market',
    market_listing_id: listingId,
    market_version: '1.2.3',
  });
});

test('validateThemeMarketInstall 与 buildThemeMarketInstallRequest 校验 listing id 与版本', () => {
  assert.ok(validateThemeMarketInstall('', '1.0.0')?.includes('market_listing_id'));
  assert.ok(validateThemeMarketInstall('not-a-uuid', '1.0.0')?.includes('UUID'));
  assert.ok(validateThemeMarketInstall(listingId, '')?.includes('version'));
  assert.ok(validateThemeMarketInstall(listingId, 'v1.0')?.includes('SemVer'));
  assert.equal(validateThemeMarketInstall(` ${listingId} `, ' 1.0.0 '), null);
  assert.equal(validateThemeMarketInstall(listingId, '1.0.0-beta.1'), null);

  // 契约 ThemeMarketInstallRequest 仅含 market_listing_id 与必填 version（无 market_version / activate 字段）。
  assert.deepEqual(buildThemeMarketInstallRequest(` ${listingId} `, ' 1.0.0 '), {
    market_listing_id: listingId,
    version: '1.0.0',
  });
});

test('ExtensionPackageForm 的 market 来源经 buildPackageRequest 与 validatePackageDraft 校验', () => {
  assert.ok(validatePackageDraft(emptyPackageDraft('market'))?.includes('market_listing_id'));
  assert.ok(
    validatePackageDraft({ ...emptyPackageDraft('market'), marketListingId: 'not-a-uuid' })?.includes('UUID'),
  );
  assert.ok(
    validatePackageDraft({ ...emptyPackageDraft('market'), marketListingId: listingId, marketVersion: 'latest' })?.includes(
      'SemVer',
    ),
  );
  assert.equal(validatePackageDraft({ ...emptyPackageDraft('market'), marketListingId: listingId }), null);
  assert.equal(
    validatePackageDraft({ ...emptyPackageDraft('market'), marketListingId: listingId, marketVersion: '1.2.3' }),
    null,
  );

  assert.deepEqual(buildPackageRequest({ ...emptyPackageDraft('market'), marketListingId: listingId }), {
    source_type: 'market',
    market_listing_id: listingId,
  });
  assert.deepEqual(
    buildPackageRequest({
      ...emptyPackageDraft('market'),
      marketListingId: ` ${listingId} `,
      marketVersion: ' 1.2.3 ',
      signature: ' sig-json ',
      allowUnsigned: true,
      grantedCapabilities: 'orders:read, storage:kv',
    }),
    {
      source_type: 'market',
      market_listing_id: listingId,
      market_version: '1.2.3',
      allow_unsigned: true,
      signature: 'sig-json',
      granted_capabilities: ['orders:read', 'storage:kv'],
    },
  );
  // 其它来源不得携带 market 字段（契约 additionalProperties:false）
  assert.deepEqual(buildPackageRequest({ ...emptyPackageDraft('registry'), id: 'com.example.demo', marketListingId: listingId, marketVersion: '1.0.0' }), {
    source_type: 'registry',
    id: 'com.example.demo',
  });
});

// ---------------------------------------------------------------------------
// 主题市场安装 API
// ---------------------------------------------------------------------------

test('installThemeFromMarket 发送 POST JSON、Bearer 与幂等头到 themes/market', async () => {
  const win = installFakeWindow('tok-theme');
  const version = themeVersionFixture();
  const stub = stubFetch(() => jsonResponse(version, 201));
  try {
    const r = await installThemeFromMarket(listingId, '1.0.0');
    assert.equal(r.status, 201);
    assert.equal(r.data.theme_key, 'com.w37.theme');
    assert.equal(r.data.version, '1.0.0');
    assert.equal(stub.calls.length, 1);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/themes/market`);
    assert.equal(call.init.method, 'POST');
    assert.equal(headerValue(call, 'Accept'), 'application/json');
    assert.equal(headerValue(call, 'Authorization'), 'Bearer tok-theme');
    assert.equal(headerValue(call, 'Content-Type'), 'application/json');
    const idem = headerValue(call, 'Idempotency-Key');
    assert.ok(typeof idem === 'string' && idem.length >= 16 && idem.length <= 255, 'Idempotency-Key 长度须在 16..255');
    const body = parsedBody(call) as Record<string, unknown>;
    assert.deepEqual(body, { market_listing_id: listingId, version: '1.0.0' });
    assert.deepEqual(Object.keys(body).sort(), ['market_listing_id', 'version']);
    assert.equal(themeMarketInstallMessage(r.status, r.data), '已从应用市场安装主题 com.w37.theme@1.0.0（未自动激活，请到「主题」页预览或激活）');
  } finally {
    stub.restore();
    win.restore();
  }
});

test('installThemeFromMarket 本地校验失败时不发请求', async () => {
  const stub = stubFetch(() => jsonResponse(themeVersionFixture(), 201));
  try {
    const badId = await installThemeFromMarket('not-a-uuid', '1.0.0');
    assert.equal(badId.status, 0);
    assert.ok((badId.error ?? '').includes('UUID'));

    const badVersion = await installThemeFromMarket(listingId, 'latest');
    assert.equal(badVersion.status, 0);
    assert.ok((badVersion.error ?? '').includes('SemVer'));

    const emptyVersion = await installThemeFromMarket(listingId, '  ');
    assert.equal(emptyVersion.status, 0);
    assert.ok((emptyVersion.error ?? '').includes('version'));

    assert.equal(stub.calls.length, 0, '前置校验失败不应发起请求');
  } finally {
    stub.restore();
  }
});

test('installThemeFromMarket 区分 201 新安装与 200 幂等返回并映射错误响应', async () => {
  const stubExisting = stubFetch(() => jsonResponse(themeVersionFixture(), 200));
  try {
    const r = await installThemeFromMarket(listingId, '1.0.0');
    assert.equal(r.status, 200);
    assert.equal(
      themeMarketInstallMessage(r.status, r.data),
      '主题版本已存在（幂等）：com.w37.theme@1.0.0（未自动激活，请到「主题」页预览或激活）',
    );
  } finally {
    stubExisting.restore();
  }

  const stubNotFound = stubFetch(() =>
    jsonResponse({ code: 'MARKET_LISTING_NOT_FOUND', message: 'market listing or version not found' }, 404),
  );
  try {
    const r = await installThemeFromMarket(listingId, '9.9.9');
    assert.equal(r.status, 404);
    const msg = marketResultError(r, '从应用市场安装主题失败');
    assert.ok(msg.startsWith('Market 中未找到该条目或版本'), msg);
    assert.ok(msg.includes('market listing or version not found'), msg);
  } finally {
    stubNotFound.restore();
  }

  const stubChecksum = stubFetch(() =>
    jsonResponse({ code: 'THEME_CHECKSUM_MISMATCH', message: 'artifact checksum mismatch' }, 409),
  );
  try {
    const r = await installThemeFromMarket(listingId, '1.0.0');
    assert.equal(r.status, 409);
    const msg = marketResultError(r, '从应用市场安装主题失败');
    assert.ok(msg.startsWith('主题包校验和不一致'), msg);
  } finally {
    stubChecksum.restore();
  }
});

test('themeMarketInstallMessage 区分 201 新安装与 200 幂等返回', () => {
  const v = { theme_key: 'com.w37.theme', version: '1.0.0' };
  assert.equal(
    themeMarketInstallMessage(201, v),
    '已从应用市场安装主题 com.w37.theme@1.0.0（未自动激活，请到「主题」页预览或激活）',
  );
  assert.equal(
    themeMarketInstallMessage(200, v),
    '主题版本已存在（幂等）：com.w37.theme@1.0.0（未自动激活，请到「主题」页预览或激活）',
  );
  assert.ok(themeMarketInstallMessage(202, v).includes('HTTP 202'));
});

// ---------------------------------------------------------------------------
// 错误码映射与 URL 预填
// ---------------------------------------------------------------------------

test('marketErrorMessage 映射 Market 错误码为中文并保留后端 message 与 details', () => {
  assert.equal(
    marketErrorMessage('MARKET_UNAVAILABLE'),
    '应用市场暂不可用（Market 未配置 MARKET_BASE_URL、不可达或超时）；不影响本地扩展包/主题上传安装与交易',
  );
  assert.equal(
    marketErrorMessage('MARKET_LISTING_NOT_FOUND', 'listing not found'),
    'Market 中未找到该条目或版本（可能不存在、未发布、已下架或类型不符）：listing not found',
  );
  assert.ok(marketErrorMessage('RATE_LIMITED', 'market rate limited the request').startsWith('请求过于频繁（Market 限流），请稍后重试：'));
  assert.ok(marketErrorMessage('CONFLICT_DUPLICATE').startsWith('同一版本已存在但内容不同（checksum 不一致）'));
  assert.equal(
    marketErrorMessage('CONFLICT_IDEMPOTENCY', 'CONFLICT_IDEMPOTENCY'),
    '重复请求与首次请求不一致，请刷新后重试',
    'message 与 code 相同时只返回中文提示',
  );
  assert.ok(marketErrorMessage('THEME_CHECKSUM_MISMATCH', 'bad checksum').startsWith('主题包校验和不一致'));
  assert.ok(marketErrorMessage('THEME_STORAGE_UNAVAILABLE').includes('主题存储暂不可用'));
  assert.ok(marketErrorMessage('EXT_PACKAGE_CHECKSUM_MISMATCH').startsWith('扩展包校验和'));
  assert.ok(marketErrorMessage('EXT_PACKAGE_INVALID').startsWith('扩展包无效'));
  assert.ok(marketErrorMessage('EXT_SIGNATURE_REQUIRED').startsWith('该运行时类型必须提供有效签名'));
  assert.ok(marketErrorMessage('EXT_SIGNATURE_INVALID').startsWith('扩展包签名无效'));
  assert.ok(marketErrorMessage('AUTH_FORBIDDEN').startsWith('当前账号没有对应权限'));

  assert.equal(
    marketErrorMessage('VALIDATION_FAILED', 'request validation failed', [
      { field: 'file', reason: 'uploaded theme package too large' },
    ]),
    '请求参数校验失败（file: uploaded theme package too large）：request validation failed',
  );
  assert.equal(
    marketErrorMessage('VALIDATION_FAILED', 'request validation failed', [{ field: 'file', reason: 'too large' }], 'x'),
    '请求参数校验失败（file: too large）：request validation failed',
  );
  assert.equal(marketErrorMessage('SOMETHING_ELSE', 'backend message'), 'backend message');
  assert.equal(marketErrorMessage('SOMETHING_ELSE', '', [{ field: 'caption', reason: 'required' }]), 'caption: required');
  assert.equal(marketErrorMessage('SOMETHING_ELSE', '', undefined, '加载失败'), '加载失败');
  assert.equal(marketErrorMessage('', '', undefined, '加载失败'), '加载失败');
});

test('marketResultError 从错误响应体提取 code、message 与 details', () => {
  const unavailable: ApiResult<MarketListingList> = {
    status: 503,
    data: { code: 'MARKET_UNAVAILABLE', message: 'market is unavailable' } as unknown as MarketListingList,
    error: 'market is unavailable',
  };
  const msg = marketResultError(unavailable, '加载应用市场条目失败');
  assert.ok(msg.startsWith('应用市场暂不可用'), msg);
  assert.ok(msg.includes('market is unavailable'), msg);

  const withDetails: ApiResult<ThemeVersion> = {
    status: 400,
    data: {
      code: 'VALIDATION_FAILED',
      message: 'request validation failed',
      details: [{ field: 'market_listing_id', reason: 'must be a UUID' }],
    } as unknown as ThemeVersion,
    error: 'request validation failed',
  };
  assert.equal(
    marketResultError(withDetails, '从应用市场安装主题失败'),
    '请求参数校验失败（market_listing_id: must be a UUID）：request validation failed',
  );

  const noBody: ApiResult<ThemeVersion> = {
    status: 0,
    data: {} as ThemeVersion,
    error: '请填写 Market 条目 ID（market_listing_id）',
  };
  assert.equal(marketResultError(noBody, '从应用市场安装主题失败'), '请填写 Market 条目 ID（market_listing_id）');
  assert.equal(marketResultError({ status: 500, data: {} as ThemeVersion }, '加载失败'), '加载失败');
});

test('buildExtensionMarketLink 与 parseMarketInstallQuery 生成并解析扩展预填参数', () => {
  assert.equal(
    buildExtensionMarketLink(listingId, '1.2.3'),
    `/extensions?market_listing_id=${listingId}&market_version=1.2.3`,
  );
  assert.equal(buildExtensionMarketLink(` ${listingId} `, '  '), `/extensions?market_listing_id=${listingId}`);

  const link = buildExtensionMarketLink(listingId, '1.2.0');
  const parsed = parseMarketInstallQuery(new URLSearchParams(link.split('?')[1] ?? ''));
  assert.deepEqual(parsed, { listingId, version: '1.2.0' });

  assert.deepEqual(parseMarketInstallQuery(new URLSearchParams('foo=bar')), { listingId: '', version: '' });
  assert.deepEqual(parseMarketInstallQuery(new URLSearchParams('market_listing_id=%20abc%20&market_version=2.0.0')), {
    listingId: 'abc',
    version: '2.0.0',
  });
});
