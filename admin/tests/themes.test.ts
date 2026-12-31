// spec: UC-ADMIN-005
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { API_BASE, type ApiResult } from '../lib/api';
import {
  THEME_PACKAGE_MAX_BYTES,
  activateTheme,
  buildThemeRollbackRequest,
  buildThemeVersionRequest,
  canRollback,
  formatSettingsData,
  formatThemeErrorDetails,
  getTheme,
  getThemeState,
  listThemes,
  mergeThemes,
  normalizePointers,
  parseSettingsDataInput,
  pointerBadge,
  previewTheme,
  publishResultMessage,
  publishTheme,
  rollbackTheme,
  shortChecksum,
  sortThemeVersions,
  themeErrorMessage,
  themeResultError,
  themeSlotBadgeClass,
  themeSlotLabel,
  validateThemePackageFile,
  versionSlotMarks,
  type ThemePointers,
  type ThemePointer,
  type ThemeSummary,
  type ThemeVersion,
} from '../lib/themes';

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
    location: { href: '/themes' },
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

const themeId = '11111111-1111-4111-8111-111111111111';

const baseSummary: ThemeSummary = {
  id: themeId,
  theme_key: 'com.niceshoply.starter',
  name: 'Starter',
  vendor: 'NiceShoply',
  active_version: '1.2.0',
  previous_version: '1.1.0',
  preview_version: null,
  version_count: 3,
  updated_at: '2026-12-31T02:00:00Z',
};

const baseVersion: ThemeVersion = {
  id: '22222222-2222-4222-8222-222222222222',
  theme_id: themeId,
  theme_key: baseSummary.theme_key,
  version: '1.2.0',
  checksum: `sha256:${'a'.repeat(64)}`,
  file_count: 12,
  size_bytes: 20480,
  created_at: '2026-12-31T01:00:00Z',
  created_by: null,
};

const activePointer: ThemePointer = {
  theme_id: themeId,
  theme_key: baseSummary.theme_key,
  version: '1.2.0',
  version_id: baseVersion.id,
  checksum: baseVersion.checksum,
  settings_data: { logo: '/media/logo.png' },
  updated_at: '2026-12-31T02:00:00Z',
  updated_by: '33333333-3333-4333-8333-333333333333',
};

const previousPointer: ThemePointer = {
  ...activePointer,
  version: '1.1.0',
  version_id: '44444444-4444-4444-8444-444444444444',
  checksum: `sha256:${'b'.repeat(64)}`,
  settings_data: {},
  updated_at: '2026-12-30T02:00:00Z',
};

const basePointers: ThemePointers = {
  active: activePointer,
  previous: previousPointer,
  preview: null,
};

// ---------------------------------------------------------------------------
// API 封装
// ---------------------------------------------------------------------------

test('listThemes 构造 limit/cursor 查询串并规范化 next_cursor', async () => {
  const stub = stubFetch(() => jsonResponse({ items: [baseSummary], next_cursor: '' }));
  try {
    const r = await listThemes({ limit: 10, cursor: 'cursor-1' });
    assert.equal(r.status, 200);
    assert.equal(stub.calls.length, 1);
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/themes?limit=10&cursor=cursor-1`);
    assert.equal(stub.calls[0].init.method, 'GET');
    assert.equal(r.data.next_cursor, null);
    assert.equal(r.data.items.length, 1);
    assert.equal(r.data.items[0].theme_key, baseSummary.theme_key);

    const stub2 = stubFetch(() => jsonResponse({ items: [], next_cursor: 'next-page' }));
    try {
      const r2 = await listThemes();
      assert.equal(stub2.calls[0].url, `${API_BASE}/api/admin/v1/themes?limit=20`);
      assert.equal(r2.data.next_cursor, 'next-page');
      assert.deepEqual(r2.data.items, []);
    } finally {
      stub2.restore();
    }
  } finally {
    stub.restore();
  }
});

test('mergeThemes 游标拼接按 id 去重并保持顺序', () => {
  const a: ThemeSummary = { ...baseSummary, id: 'theme-a', theme_key: 'theme.a' };
  const b: ThemeSummary = { ...baseSummary, id: 'theme-b', theme_key: 'theme.b' };
  const c: ThemeSummary = { ...baseSummary, id: 'theme-c', theme_key: 'theme.c' };
  const merged = mergeThemes([a, b], [b, c]);
  assert.deepEqual(merged.map((t) => t.id), ['theme-a', 'theme-b', 'theme-c']);
  assert.deepEqual(mergeThemes([], [a]), [a]);
  assert.deepEqual(mergeThemes([a], []), [a]);
});

test('getTheme 与 getThemeState 请求正确路径并规范化空槽位', async () => {
  const stub = stubFetch((call) => {
    if (call.url.endsWith('/themes/state')) {
      return jsonResponse({ active: activePointer, previous: null });
    }
    return jsonResponse({ theme: baseSummary, versions: [baseVersion], pointers: basePointers });
  });
  try {
    const state = await getThemeState();
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/themes/state`);
    assert.equal(stub.calls[0].init.method, 'GET');
    assert.equal(state.status, 200);
    assert.deepEqual(state.data.active, activePointer);
    assert.equal(state.data.previous, null);
    assert.equal(state.data.preview, null);

    const detail = await getTheme('id with/slash');
    assert.equal(stub.calls[1].url, `${API_BASE}/api/admin/v1/themes/id%20with%2Fslash`);
    assert.equal(detail.status, 200);
    assert.equal(detail.data.theme.theme_key, baseSummary.theme_key);
    assert.equal(detail.data.versions.length, 1);
    assert.equal(detail.data.pointers.active?.version, '1.2.0');
  } finally {
    stub.restore();
  }
});

test('publishTheme 发送 multipart 字段 file、Bearer 与 Idempotency-Key 且不手动设置 Content-Type', async () => {
  const win = installFakeWindow('tok-theme');
  const stub = stubFetch(() => jsonResponse(baseVersion, 201));
  try {
    const file = new File([new Uint8Array(128)], 'starter-1.2.0.zip', { type: 'application/zip' });
    const r = await publishTheme(file);
    assert.equal(r.status, 201);
    assert.equal(r.data.version, '1.2.0');
    assert.equal(stub.calls.length, 1);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/themes`);
    assert.equal(call.init.method, 'POST');
    assert.equal(headerValue(call, 'Accept'), 'application/json');
    assert.equal(headerValue(call, 'Authorization'), 'Bearer tok-theme');
    const idem = headerValue(call, 'Idempotency-Key');
    assert.ok(typeof idem === 'string' && idem.length > 0, '应生成非空 Idempotency-Key');
    assert.equal(headerValue(call, 'Content-Type'), undefined, '不得手动设置 Content-Type');

    assert.ok(call.init.body instanceof FormData);
    const form = call.init.body as FormData;
    assert.deepEqual([...form.keys()], ['file']);
    const sent = form.get('file');
    assert.ok(sent instanceof File);
    assert.equal(sent.name, 'starter-1.2.0.zip');
    assert.equal(sent.size, 128);
  } finally {
    stub.restore();
    win.restore();
  }
});

test('publishTheme 前置校验拒绝非 ZIP 与超过 15 MiB 文件且不发请求', async () => {
  const stub = stubFetch(() => jsonResponse(baseVersion, 201));
  try {
    const empty = await publishTheme(new File([], 'empty.zip', { type: 'application/zip' }));
    assert.equal(empty.status, 0);
    assert.match(empty.error ?? '', /文件不能为空/);

    const notZip = await publishTheme(new File([new Uint8Array(32)], 'theme.tar.gz', { type: 'application/gzip' }));
    assert.equal(notZip.status, 0);
    assert.match(notZip.error ?? '', /仅支持 \.zip/);

    const tooBig = await publishTheme(
      new File([new Uint8Array(THEME_PACKAGE_MAX_BYTES + 1)], 'big.zip', { type: 'application/zip' }),
    );
    assert.equal(tooBig.status, 0);
    assert.match(tooBig.error ?? '', /超过上限/);

    assert.equal(stub.calls.length, 0, '前置校验失败不应发起请求');
  } finally {
    stub.restore();
  }
});

test('publishTheme 区分 201 新发布与 200 幂等返回并映射 400 details', async () => {
  const stub = stubFetch((call) => {
    void call;
    return jsonResponse(baseVersion, 201);
  });
  try {
    const created = await publishTheme(new File([new Uint8Array(16)], 'starter-1.2.0.zip'), { token: 't' });
    assert.equal(created.status, 201);
    assert.equal(publishResultMessage(created.status, created.data), '已发布 com.niceshoply.starter@1.2.0');
    assert.equal(headerValue(stub.calls[0], 'Authorization'), 'Bearer t');
  } finally {
    stub.restore();
  }

  const stubExisting = stubFetch(() => jsonResponse(baseVersion, 200));
  try {
    const existing = await publishTheme(new File([new Uint8Array(16)], 'starter-1.2.0.zip'));
    assert.equal(existing.status, 200);
    assert.equal(publishResultMessage(existing.status, existing.data), '版本已存在（幂等）：com.niceshoply.starter@1.2.0');
  } finally {
    stubExisting.restore();
  }

  const stubBad = stubFetch(() =>
    jsonResponse(
      {
        code: 'VALIDATION_FAILED',
        message: 'theme package validation failed',
        details: [
          { field: 'theme.json', reason: 'templates.checkout is locked' },
          { field: 'file', reason: 'uploaded theme package too large' },
        ],
      },
      400,
    ),
  );
  try {
    const bad = await publishTheme(new File([new Uint8Array(16)], 'bad.zip'));
    assert.equal(bad.status, 400);
    assert.equal(
      bad.error,
      '请求参数校验失败（theme.json: templates.checkout is locked；file: uploaded theme package too large）：theme package validation failed',
    );
    // data 保留错误响应体，页面可继续用 themeResultError 解析 details
    assert.equal(themeResultError(bad, '发布失败'), bad.error);
  } finally {
    stubBad.restore();
  }
});

test('previewTheme 与 activateTheme 发送版本请求体与幂等头到子路径', async () => {
  const stub = stubFetch(() => jsonResponse(basePointers));
  try {
    const p = await previewTheme('theme-1', { version: '1.2.0', settings_data: { logo: '/x.png' } });
    assert.equal(p.status, 200);
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/themes/theme-1/preview`);
    assert.equal(stub.calls[0].init.method, 'POST');
    assert.equal(headerValue(stub.calls[0], 'Content-Type'), 'application/json');
    assert.ok((headerValue(stub.calls[0], 'Idempotency-Key') ?? '').length > 0);
    assert.deepEqual(parsedBody(stub.calls[0]), { version: '1.2.0', settings_data: { logo: '/x.png' } });
    assert.equal(p.data.preview, null);

    const a = await activateTheme('theme/1', { version: '1.1.0' });
    assert.equal(a.status, 200);
    assert.equal(stub.calls[1].url, `${API_BASE}/api/admin/v1/themes/theme%2F1/activate`);
    assert.equal(stub.calls[1].init.method, 'POST');
    assert.equal(headerValue(stub.calls[1], 'Content-Type'), 'application/json');
    assert.ok((headerValue(stub.calls[1], 'Idempotency-Key') ?? '').length > 0);
    assert.deepEqual(parsedBody(stub.calls[1]), { version: '1.1.0' });
    assert.equal(a.data.active?.version, '1.2.0');
  } finally {
    stub.restore();
  }
});

test('rollbackTheme 空 body 不发送 Content-Type 且提供 settings_data 时发送 JSON', async () => {
  const stub = stubFetch(() => jsonResponse(basePointers));
  try {
    const r1 = await rollbackTheme();
    assert.equal(r1.status, 200);
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/themes/rollback`);
    assert.equal(stub.calls[0].init.method, 'POST');
    assert.equal(stub.calls[0].init.body, undefined);
    assert.equal(headerValue(stub.calls[0], 'Content-Type'), undefined);
    assert.ok((headerValue(stub.calls[0], 'Idempotency-Key') ?? '').length > 0);

    const r2 = await rollbackTheme({ settings_data: { logo: '/r.png' } });
    assert.equal(r2.status, 200);
    assert.equal(stub.calls[1].init.body, JSON.stringify({ settings_data: { logo: '/r.png' } }));
    assert.equal(headerValue(stub.calls[1], 'Content-Type'), 'application/json');
    assert.ok((headerValue(stub.calls[1], 'Idempotency-Key') ?? '').length > 0);

    // 空对象（未提供 settings_data）同样走空 body，不发送 Content-Type
    const r3 = await rollbackTheme({});
    assert.equal(r3.status, 200);
    assert.equal(stub.calls[2].init.body, undefined);
    assert.equal(headerValue(stub.calls[2], 'Content-Type'), undefined);
  } finally {
    stub.restore();
  }
});

test('主题 API 遇到 401 清除 token 并（上传发布）跳转 /login', async () => {
  const win = installFakeWindow('tok-401');
  const stub = stubFetch(() => jsonResponse({ code: 'AUTH_UNAUTHENTICATED', message: 'token expired' }, 401));
  try {
    const listed = await listThemes();
    assert.equal(listed.status, 401);
    assert.equal(win.win.localStorage.getItem('niceshoply.admin_token'), null);
    assert.equal(win.win.location.href, '/themes', 'JSON 接口由页面统一处理 /login 跳转');

    win.win.localStorage.setItem('niceshoply.admin_token', 'tok-401-again');
    const published = await publishTheme(new File([new Uint8Array(16)], 'starter.zip'));
    assert.equal(published.status, 401);
    assert.match(published.error ?? '', /登录已失效/);
    assert.equal(win.win.localStorage.getItem('niceshoply.admin_token'), null);
    assert.equal(win.win.location.href, '/login');
  } finally {
    stub.restore();
    win.restore();
  }
});

// ---------------------------------------------------------------------------
// 纯函数
// ---------------------------------------------------------------------------

test('parseSettingsDataInput 空串返回 undefined，合法对象解析成功', () => {
  assert.deepEqual(parseSettingsDataInput(''), { ok: true, value: undefined });
  assert.deepEqual(parseSettingsDataInput('   \n\t '), { ok: true, value: undefined });
  const parsed = parseSettingsDataInput('{"logo":"/media/logo.png","columns":3}');
  assert.deepEqual(parsed, { ok: true, value: { logo: '/media/logo.png', columns: 3 } });
  const emptyObj = parseSettingsDataInput('{}');
  assert.deepEqual(emptyObj, { ok: true, value: {} });
});

test('parseSettingsDataInput 拒绝非法 JSON、数组、null 与标量', () => {
  const invalidJson = parseSettingsDataInput('{bad');
  assert.equal(invalidJson.ok, false);
  if (!invalidJson.ok) assert.match(invalidJson.error, /不是合法的 JSON/);

  for (const text of ['[1,2]', 'null', '"text"', '123', 'true']) {
    const r = parseSettingsDataInput(text);
    assert.equal(r.ok, false, `输入 ${text} 应被拒绝`);
    if (!r.ok) assert.match(r.error, /必须是 JSON 对象/);
  }
});

test('themeErrorMessage 映射主题错误码为中文并保留后端 message', () => {
  assert.equal(
    themeErrorMessage('CONFLICT_DUPLICATE', 'theme version already exists with a different checksum'),
    '同一主题版本已存在但内容不同（checksum 不一致），请提升版本号后重新发布：theme version already exists with a different checksum',
  );
  assert.equal(
    themeErrorMessage('CONFLICT_NO_PREVIOUS_VERSION', ''),
    '没有可回滚的上一版本（previous 槽位为空）',
  );
  assert.equal(
    themeErrorMessage('CONFLICT_IDEMPOTENCY', 'reused key'),
    '重复请求与首次请求不一致，请刷新后重试：reused key',
  );
  assert.equal(
    themeErrorMessage('THEME_CHECKSUM_MISMATCH', 'stored file mismatch'),
    '主题版本文件校验和不一致（对象存储内容缺失或被篡改），已取消操作：stored file mismatch',
  );
  assert.equal(themeErrorMessage('THEME_STORAGE_UNAVAILABLE'), '主题存储暂不可用，请稍后重试');
  assert.equal(
    themeErrorMessage('NOT_FOUND', 'theme not found'),
    '主题或版本不存在（可能已删除或不属于当前租户）：theme not found',
  );
  assert.equal(
    themeErrorMessage('AUTH_FORBIDDEN', ''),
    '当前账号没有主题管理权限（需要 themes:manage）',
  );
  assert.equal(themeErrorMessage('AUTH_UNAUTHENTICATED', ''), '登录已失效，请重新登录');
  // 未命中错误码：透出后端 message；都为空时返回 fallback
  assert.equal(themeErrorMessage('SOME_UNKNOWN_CODE', 'raw backend message'), 'raw backend message');
  assert.equal(themeErrorMessage('', ''), '操作失败');
  assert.equal(themeErrorMessage('', '', undefined, '加载主题列表失败'), '加载主题列表失败');
});

test('themeErrorMessage 在 VALIDATION_FAILED 时把 details 拼成字段清单', () => {
  const details = [
    { field: 'theme.json', reason: 'templates.checkout is locked' },
    { field: 'file', reason: 'uploaded theme package too large' },
    { reason: 'zip contains unsafe path' },
    'plain detail message',
    { field: 'ignored-empty-reason' },
  ];
  assert.deepEqual(formatThemeErrorDetails(details), [
    'theme.json: templates.checkout is locked',
    'file: uploaded theme package too large',
    'zip contains unsafe path',
    'plain detail message',
    'ignored-empty-reason',
  ]);
  assert.equal(
    themeErrorMessage('VALIDATION_FAILED', 'theme package validation failed', details),
    '请求参数校验失败（theme.json: templates.checkout is locked；file: uploaded theme package too large；zip contains unsafe path；plain detail message；ignored-empty-reason）：theme package validation failed',
  );
  // 无 details 时不带括号段
  assert.equal(
    themeErrorMessage('VALIDATION_FAILED', 'theme package validation failed', []),
    '请求参数校验失败：theme package validation failed',
  );
  // message 等于中文提示时只返回提示段（仍附带 details）
  assert.equal(
    themeErrorMessage('VALIDATION_FAILED', '请求参数校验失败', [{ field: 'file', reason: 'required' }]),
    '请求参数校验失败（file: required）',
  );
  // 未命中错误码但有 details：输出字段清单
  assert.equal(
    themeErrorMessage('WEIRD_CODE', '', [{ field: 'body', reason: 'malformed JSON' }]),
    'body: malformed JSON',
  );
  assert.deepEqual(formatThemeErrorDetails(undefined), []);
});

test('themeResultError 从错误响应体提取 code/message/details', () => {
  const r: ApiResult<ThemeVersion> = {
    status: 409,
    data: { code: 'THEME_CHECKSUM_MISMATCH', message: 'stored file mismatch', details: [] } as unknown as ThemeVersion,
    error: 'stored file mismatch',
  };
  assert.equal(
    themeResultError(r),
    '主题版本文件校验和不一致（对象存储内容缺失或被篡改），已取消操作：stored file mismatch',
  );

  const withDetails: ApiResult<ThemePointers> = {
    status: 400,
    data: {
      code: 'VALIDATION_FAILED',
      message: 'request validation failed',
      details: [{ field: 'settings_data', reason: 'must be a JSON object' }],
    } as unknown as ThemePointers,
    error: 'request validation failed',
  };
  assert.equal(
    themeResultError(withDetails, '激活失败'),
    '请求参数校验失败（settings_data: must be a JSON object）：request validation failed',
  );

  const network: ApiResult<ThemePointers> = { status: 0, data: {} as ThemePointers, error: '无法连接 API' };
  assert.equal(themeResultError(network, '回滚失败'), '无法连接 API');

  const empty: ApiResult<ThemePointers> = { status: 500, data: {} as ThemePointers, error: '' };
  assert.equal(themeResultError(empty, '回滚失败'), '回滚失败');
});

test('canRollback 与 pointerBadge 依据 previous 槽位判断可回滚性', () => {
  assert.equal(canRollback(basePointers), true);
  assert.equal(canRollback({ active: activePointer, previous: null, preview: activePointer }), false);
  assert.equal(canRollback({ active: null, previous: null, preview: null }), false);
  assert.equal(canRollback(null), false);
  assert.equal(canRollback(undefined), false);

  assert.equal(pointerBadge(activePointer), 'com.niceshoply.starter@1.2.0');
  assert.equal(pointerBadge(previousPointer), 'com.niceshoply.starter@1.1.0');
  assert.equal(pointerBadge(null), '未设置');
  assert.equal(pointerBadge(undefined), '未设置');

  assert.deepEqual(normalizePointers({ active: activePointer }), {
    active: activePointer,
    previous: null,
    preview: null,
  });
});

test('versionSlotMarks 与槽位文案/徽标类标记 active/previous/preview', () => {
  const v11: ThemeVersion = { ...baseVersion, id: 'ver-11', version: '1.1.0' };
  const v13: ThemeVersion = { ...baseVersion, id: 'ver-13', version: '1.3.0' };
  const otherTheme: ThemeVersion = { ...baseVersion, id: 'ver-other', theme_id: 'other-theme', version: '1.2.0' };
  const pointers: ThemePointers = {
    active: activePointer,
    previous: previousPointer,
    preview: { ...activePointer, version: '1.3.0', version_id: v13.id },
  };
  assert.deepEqual(versionSlotMarks(baseVersion, pointers), ['active']);
  assert.deepEqual(versionSlotMarks(v11, pointers), ['previous']);
  assert.deepEqual(versionSlotMarks(v13, pointers), ['preview']);
  assert.deepEqual(versionSlotMarks(otherTheme, pointers), [], '不同 theme_id 的同版本号不应误标');
  assert.deepEqual(versionSlotMarks({ ...baseVersion, version: '2.0.0' }, pointers), []);
  // 同一版本可同时命中多个槽位（例如 active 与 preview 指向同一版本）
  const both: ThemePointers = { ...pointers, preview: { ...activePointer } };
  assert.deepEqual(versionSlotMarks(baseVersion, both), ['active', 'preview']);
  assert.deepEqual(versionSlotMarks(baseVersion, { active: null, previous: null, preview: null }), []);
  assert.deepEqual(versionSlotMarks(baseVersion, null), []);

  assert.equal(themeSlotLabel('active'), '当前生效（active）');
  assert.equal(themeSlotLabel('previous'), '上一版本（previous）');
  assert.equal(themeSlotLabel('preview'), '预览中（preview）');
  assert.equal(themeSlotBadgeClass('active'), 'badge');
  assert.equal(themeSlotBadgeClass('previous'), 'badge badge-info');
  assert.equal(themeSlotBadgeClass('preview'), 'badge badge-warn');
});

test('sortThemeVersions 按 created_at 与 id 倒序排列且不修改入参', () => {
  const v1: ThemeVersion = { ...baseVersion, id: 'v1', version: '1.0.0', created_at: '2026-12-30T01:00:00Z' };
  const v2: ThemeVersion = { ...baseVersion, id: 'v2', version: '1.1.0', created_at: '2026-12-31T01:00:00Z' };
  const v3: ThemeVersion = { ...baseVersion, id: 'v3', version: '1.0.1', created_at: '2026-12-30T01:00:00Z' };
  const input = [v1, v2, v3];
  const sorted = sortThemeVersions(input);
  assert.deepEqual(sorted.map((v) => v.id), ['v2', 'v3', 'v1']);
  assert.deepEqual(input.map((v) => v.id), ['v1', 'v2', 'v3'], '不应修改入参数组');
  assert.notEqual(sorted, input);
});

test('shortChecksum 与 formatSettingsData 生成展示文本', () => {
  assert.equal(shortChecksum(`sha256:${'a'.repeat(64)}`), `sha256:${'a'.repeat(12)}…`);
  assert.equal(shortChecksum(`sha256:${'a'.repeat(12)}`), `sha256:${'a'.repeat(12)}`);
  assert.equal(shortChecksum(`sha256:${'a'.repeat(64)}`, 8), `sha256:${'a'.repeat(8)}…`);
  assert.equal(shortChecksum('abcdef1234567890'), 'abcdef123456…');
  assert.equal(shortChecksum('abcdef'), 'abcdef');
  assert.equal(shortChecksum(''), '—');
  assert.equal(shortChecksum(null), '—');
  assert.equal(shortChecksum(undefined), '—');

  const settings = { logo: '/media/logo.png', nested: { columns: 3 } };
  assert.equal(formatSettingsData(settings), JSON.stringify(settings, null, 2));
  assert.equal(formatSettingsData({}), '{}');
  assert.equal(formatSettingsData(undefined), '{}');
  assert.equal(formatSettingsData(null), '{}');
  assert.equal(formatSettingsData([1, 2]), '{}');
});

test('validateThemePackageFile 校验空文件、扩展名与 15 MiB 上限', () => {
  assert.equal(THEME_PACKAGE_MAX_BYTES, 15 * 1024 * 1024);
  assert.equal(validateThemePackageFile(null), '请选择要上传的主题 ZIP 包（文件不能为空）');
  assert.match(validateThemePackageFile({ name: 'empty.zip', size: 0 }) ?? '', /文件不能为空/);
  assert.match(validateThemePackageFile({ name: 'theme.tar.gz', size: 100 }) ?? '', /仅支持 \.zip/);
  assert.equal(validateThemePackageFile({ name: 'THEME.ZIP', size: 100 }), null);
  assert.equal(validateThemePackageFile({ name: 'theme.zip', size: THEME_PACKAGE_MAX_BYTES }), null);
  assert.match(
    validateThemePackageFile({ name: 'theme.zip', size: THEME_PACKAGE_MAX_BYTES + 1 }) ?? '',
    /超过上限/,
  );
});

test('publishResultMessage、buildThemeVersionRequest 与 buildThemeRollbackRequest 构造展示与请求体', () => {
  assert.equal(
    publishResultMessage(201, { theme_key: 'com.niceshoply.starter', version: '1.2.0' }),
    '已发布 com.niceshoply.starter@1.2.0',
  );
  assert.equal(
    publishResultMessage(200, { theme_key: 'com.niceshoply.starter', version: '1.2.0' }),
    '版本已存在（幂等）：com.niceshoply.starter@1.2.0',
  );

  assert.deepEqual(buildThemeVersionRequest(' 1.2.0 ', undefined), { version: '1.2.0' });
  assert.deepEqual(buildThemeVersionRequest('1.2.0', { logo: '/x.png' }), {
    version: '1.2.0',
    settings_data: { logo: '/x.png' },
  });

  assert.equal(buildThemeRollbackRequest(undefined), undefined);
  assert.deepEqual(buildThemeRollbackRequest({ logo: '/y.png' }), { settings_data: { logo: '/y.png' } });
  assert.deepEqual(buildThemeRollbackRequest({}), { settings_data: {} });
});
