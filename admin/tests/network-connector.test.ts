// spec: UC-ADMIN-007
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { API_BASE, type ApiResult } from '../lib/api';
import {
  CONNECT_BASE_URL_MAX_LENGTH,
  buildConnectRequest,
  canConnect,
  canDisconnect,
  canSync,
  connectNetworkConnector,
  connectorErrorMessage,
  connectorResultError,
  connectorStateBadgeClass,
  connectorStateLabel,
  disconnectNetworkConnector,
  emptyConnectForm,
  getNetworkConnectorStatus,
  normalizeNetworkConnectorStatus,
  syncNetworkConnector,
  validateConnectForm,
  validateIdempotencyKey,
  type NetworkConnectorConnectRequest,
  type NetworkConnectorStatus,
  type NetworkConnectorSyncAccepted,
} from '../lib/network-connector';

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
    location: { href: '/network-connector' },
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

const nodeId = '0195f0c4-0000-7000-8000-0000000000aa';

const connectedStatus: NetworkConnectorStatus = {
  enabled: true,
  state: 'connected',
  node_id: nodeId,
  node_name: '示例商城',
  network_base_url: 'https://network.example.com',
  connected_at: '2026-12-31T08:00:00Z',
  last_heartbeat_at: '2026-12-31T08:05:00Z',
  last_sync_at: '2026-12-31T08:01:00Z',
  pending_outbox: 3,
  last_error: null,
  full_sync_generation: 2,
};

const disconnectedStatus: NetworkConnectorStatus = {
  enabled: true,
  state: 'disconnected',
  node_id: null,
  node_name: null,
  network_base_url: null,
  connected_at: null,
  last_heartbeat_at: null,
  last_sync_at: null,
  pending_outbox: 0,
  last_error: null,
  full_sync_generation: null,
};

const validConnectInput: NetworkConnectorConnectRequest = {
  network_base_url: 'https://network.example.com',
  binding_code: 'binding-code-123',
  node_name: '示例商城',
};

// ---------------------------------------------------------------------------
// 状态查询与规范化
// ---------------------------------------------------------------------------

test('getNetworkConnectorStatus 请求 GET 并按契约规范化显式 null 字段', async () => {
  const win = installFakeWindow('tok-conn');
  const stub = stubFetch(() => jsonResponse(connectedStatus));
  try {
    const r = await getNetworkConnectorStatus();
    assert.equal(r.status, 200);
    assert.equal(stub.calls.length, 1);
    assert.equal(stub.calls[0].url, `${API_BASE}/api/admin/v1/network-connector`);
    assert.equal(stub.calls[0].init.method, 'GET');
    assert.equal(headerValue(stub.calls[0], 'Authorization'), 'Bearer tok-conn');
    assert.deepEqual(r.data, connectedStatus);
  } finally {
    stub.restore();
    win.restore();
  }

  // 未连接/未启用：可空字段显式为 null
  const stubNull = stubFetch(() =>
    jsonResponse({
      enabled: true,
      state: 'disconnected',
      node_id: null,
      node_name: null,
      network_base_url: null,
      connected_at: null,
      last_heartbeat_at: null,
      last_sync_at: null,
      pending_outbox: 0,
      last_error: null,
      full_sync_generation: null,
    }),
  );
  try {
    const r = await getNetworkConnectorStatus();
    assert.equal(r.status, 200);
    assert.deepEqual(r.data, disconnectedStatus);
  } finally {
    stubNull.restore();
  }
});

test('normalizeNetworkConnectorStatus 规范化缺失字段与负的 pending_outbox', () => {
  assert.deepEqual(normalizeNetworkConnectorStatus(null), {
    enabled: false,
    state: 'disabled',
    node_id: null,
    node_name: null,
    network_base_url: null,
    connected_at: null,
    last_heartbeat_at: null,
    last_sync_at: null,
    pending_outbox: 0,
    last_error: null,
    full_sync_generation: null,
  });

  const enabledNoState = normalizeNetworkConnectorStatus({ enabled: true, pending_outbox: -5 });
  assert.equal(enabledNoState.enabled, true);
  assert.equal(enabledNoState.state, 'disconnected', 'enabled=true 且 state 缺失时回退 disconnected');
  assert.equal(enabledNoState.pending_outbox, 0, '负的 pending_outbox 归 0');
  assert.equal(enabledNoState.full_sync_generation, null);

  const disabled = normalizeNetworkConnectorStatus({ enabled: false, state: '', pending_outbox: 0 });
  assert.equal(disabled.enabled, false);
  assert.equal(disabled.state, 'disabled', 'enabled=false 且 state 缺失时回退 disabled');

  const odd = normalizeNetworkConnectorStatus({
    enabled: true,
    state: 'connected',
    pending_outbox: 2.9,
    full_sync_generation: 0,
    node_id: '',
    node_name: '节点',
  });
  assert.equal(odd.pending_outbox, 2);
  assert.equal(odd.full_sync_generation, null, 'full_sync_generation 小于 1 归 null');
  assert.equal(odd.node_id, null, '空串节点 ID 归一为 null');
  assert.equal(odd.node_name, '节点');
  assert.equal(odd.state, 'connected');

  assert.deepEqual(normalizeNetworkConnectorStatus(connectedStatus), connectedStatus);
});

test('getNetworkConnectorStatus 遇到 401 清除本地管理员 token', async () => {
  const win = installFakeWindow('tok-expired');
  const stub = stubFetch(() => jsonResponse({ code: 'AUTH_UNAUTHENTICATED', message: 'missing bearer token' }, 401));
  try {
    const r = await getNetworkConnectorStatus();
    assert.equal(r.status, 401);
    assert.equal(headerValue(stub.calls[0], 'Authorization'), 'Bearer tok-expired');
    assert.equal(win.win.localStorage.getItem('niceshoply.admin_token'), null, '401 应清除本地 token');
  } finally {
    stub.restore();
    win.restore();
  }
});

// ---------------------------------------------------------------------------
// connect 表单：校验与请求体构造
// ---------------------------------------------------------------------------

test('validateConnectForm 校验 https network_base_url、binding_code、node_name 与 official_domain', () => {
  assert.equal(validateConnectForm(validConnectInput), null);
  assert.equal(validateConnectForm({ ...validConnectInput, network_base_url: 'https://network.example.com/' }), null);
  assert.equal(validateConnectForm({ ...validConnectInput, official_domain: 'shop.example.com' }), null);
  assert.equal(validateConnectForm({ ...validConnectInput, official_domain: ' Shop.Example.COM ' }), null);
  assert.equal(validateConnectForm({ ...validConnectInput, official_domain: '' }), null);

  assert.ok(validateConnectForm({ ...validConnectInput, network_base_url: '' })?.includes('network_base_url'));
  assert.ok(validateConnectForm({ ...validConnectInput, network_base_url: 'http://network.example.com' })?.includes('https'));
  assert.ok(validateConnectForm({ ...validConnectInput, network_base_url: 'network.example.com' })?.includes('https URL'));
  assert.ok(
    validateConnectForm({ ...validConnectInput, network_base_url: 'https://user:pass@network.example.com' })?.includes(
      'userinfo',
    ),
  );
  assert.ok(
    validateConnectForm({ ...validConnectInput, network_base_url: 'https://network.example.com/api' })?.includes('路径'),
  );
  assert.ok(
    validateConnectForm({ ...validConnectInput, network_base_url: 'https://network.example.com?x=1' })?.includes(
      '查询串',
    ),
  );
  assert.ok(
    validateConnectForm({ ...validConnectInput, network_base_url: 'https://network.example.com#frag' })?.includes(
      '查询串',
    ),
  );
  assert.ok(
    validateConnectForm({
      ...validConnectInput,
      network_base_url: `https://${'a'.repeat(CONNECT_BASE_URL_MAX_LENGTH + 10)}.example.com`,
    })?.includes(String(CONNECT_BASE_URL_MAX_LENGTH)),
  );

  assert.ok(validateConnectForm({ ...validConnectInput, binding_code: '  ' })?.includes('binding_code'));
  assert.ok(validateConnectForm({ ...validConnectInput, binding_code: 'x'.repeat(129) })?.includes('128'));
  assert.equal(validateConnectForm({ ...validConnectInput, binding_code: 'x'.repeat(128) }), null);

  assert.ok(validateConnectForm({ ...validConnectInput, node_name: '' })?.includes('node_name'));
  assert.ok(validateConnectForm({ ...validConnectInput, node_name: '名'.repeat(121) })?.includes('120'));
  assert.equal(validateConnectForm({ ...validConnectInput, node_name: '名'.repeat(120) }), null);

  assert.ok(
    validateConnectForm({ ...validConnectInput, official_domain: 'https://shop.example.com' })?.includes('official_domain'),
  );
  assert.ok(validateConnectForm({ ...validConnectInput, official_domain: 'shop' })?.includes('official_domain'));
  assert.ok(validateConnectForm({ ...validConnectInput, official_domain: 'shop..example.com' })?.includes('official_domain'));
  assert.ok(
    validateConnectForm({ ...validConnectInput, official_domain: `${'a'.repeat(250)}.example.com` })?.includes('253'),
  );
});

test('buildConnectRequest 去空白、去尾部斜杠并省略空 official_domain', () => {
  assert.deepEqual(
    buildConnectRequest({
      network_base_url: ' https://network.example.com/ ',
      binding_code: ' code-123 ',
      node_name: ' 示例商城 ',
      official_domain: ' Shop.Example.com ',
    }),
    {
      network_base_url: 'https://network.example.com',
      binding_code: 'code-123',
      node_name: '示例商城',
      official_domain: 'shop.example.com',
    },
  );

  const noDomain = buildConnectRequest({
    network_base_url: 'https://network.example.com//',
    binding_code: 'code-123',
    node_name: '示例商城',
    official_domain: '   ',
  });
  assert.deepEqual(noDomain, {
    network_base_url: 'https://network.example.com',
    binding_code: 'code-123',
    node_name: '示例商城',
  });
  assert.equal('official_domain' in noDomain, false, '空 official_domain 应省略（服务端按 STOREFRONT_PUBLIC_URL 推导）');

  assert.deepEqual(emptyConnectForm(), {
    network_base_url: '',
    binding_code: '',
    node_name: '',
    official_domain: '',
  });
});

// ---------------------------------------------------------------------------
// 写操作：connect / disconnect / sync
// ---------------------------------------------------------------------------

test('connectNetworkConnector 发送 POST JSON、Bearer 与 Idempotency-Key 到 connect 路径', async () => {
  const win = installFakeWindow('tok-conn');
  const stub = stubFetch(() => jsonResponse(connectedStatus));
  try {
    const r = await connectNetworkConnector({
      network_base_url: ' https://network.example.com/ ',
      binding_code: ' binding-code-123 ',
      node_name: ' 示例商城 ',
      official_domain: '',
    });
    assert.equal(r.status, 200);
    assert.deepEqual(r.data, connectedStatus);
    assert.equal(stub.calls.length, 1);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/network-connector/connect`);
    assert.equal(call.init.method, 'POST');
    assert.equal(headerValue(call, 'Accept'), 'application/json');
    assert.equal(headerValue(call, 'Authorization'), 'Bearer tok-conn');
    assert.equal(headerValue(call, 'Content-Type'), 'application/json');
    const idem = headerValue(call, 'Idempotency-Key');
    assert.ok(typeof idem === 'string' && idem.length >= 16 && idem.length <= 255, 'Idempotency-Key 长度须在 16..255');
    const body = parsedBody(call) as Record<string, unknown>;
    assert.deepEqual(body, {
      network_base_url: 'https://network.example.com',
      binding_code: 'binding-code-123',
      node_name: '示例商城',
    });
    assert.equal('official_domain' in body, false);
  } finally {
    stub.restore();
    win.restore();
  }

  const stubDomain = stubFetch(() => jsonResponse(connectedStatus));
  try {
    await connectNetworkConnector({ ...validConnectInput, official_domain: 'Shop.Example.com' }, { token: 't' });
    const body = parsedBody(stubDomain.calls[0]) as Record<string, unknown>;
    assert.equal(body.official_domain, 'shop.example.com');
    assert.equal(headerValue(stubDomain.calls[0], 'Authorization'), 'Bearer t');
  } finally {
    stubDomain.restore();
  }
});

test('connectNetworkConnector 表单校验失败时不发请求', async () => {
  const stub = stubFetch(() => jsonResponse(connectedStatus));
  try {
    const badUrl = await connectNetworkConnector({ ...validConnectInput, network_base_url: 'http://network.example.com' });
    assert.equal(badUrl.status, 0);
    assert.ok((badUrl.error ?? '').includes('https'));

    const empty = await connectNetworkConnector(emptyConnectForm());
    assert.equal(empty.status, 0);
    assert.ok((empty.error ?? '').includes('network_base_url'));

    const badDomain = await connectNetworkConnector({ ...validConnectInput, official_domain: 'https://shop.example.com' });
    assert.equal(badDomain.status, 0);
    assert.ok((badDomain.error ?? '').includes('official_domain'));

    assert.equal(stub.calls.length, 0, '前置校验失败不应发起请求');
  } finally {
    stub.restore();
  }
});

test('connectNetworkConnector 复用调用方 Idempotency-Key 并拒绝长度非法的键', async () => {
  const stub = stubFetch(() => jsonResponse(connectedStatus));
  try {
    const key = 'idem-key-0123456789abcdef';
    const r = await connectNetworkConnector(validConnectInput, { idempotencyKey: ` ${key} `, token: 't' });
    assert.equal(r.status, 200);
    assert.equal(headerValue(stub.calls[0], 'Idempotency-Key'), key, '应复用调用方提供的幂等键（去空白）');
    assert.equal(stub.calls.length, 1);

    const tooShort = await connectNetworkConnector(validConnectInput, { idempotencyKey: 'short', token: 't' });
    assert.equal(tooShort.status, 0);
    assert.ok((tooShort.error ?? '').includes('16..255'));
    assert.equal(stub.calls.length, 1, '非法幂等键不应发起请求');

    const tooLong = await connectNetworkConnector(validConnectInput, { idempotencyKey: 'k'.repeat(256), token: 't' });
    assert.equal(tooLong.status, 0);
    assert.ok((tooLong.error ?? '').includes('16..255'));
    assert.equal(stub.calls.length, 1);

    assert.equal(validateIdempotencyKey(key), null);
    assert.equal(validateIdempotencyKey('k'.repeat(255)), null);
    assert.ok(validateIdempotencyKey('k'.repeat(15))?.includes('16..255'));
    assert.ok(validateIdempotencyKey('k'.repeat(256))?.includes('16..255'));
    assert.ok(validateIdempotencyKey('')?.includes('16..255'));
  } finally {
    stub.restore();
  }
});

test('disconnectNetworkConnector 发送空 body POST 且不设置 Content-Type', async () => {
  const win = installFakeWindow('tok-conn');
  const stub = stubFetch(() => jsonResponse(disconnectedStatus));
  try {
    const r = await disconnectNetworkConnector();
    assert.equal(r.status, 200);
    assert.deepEqual(r.data, disconnectedStatus);
    assert.equal(stub.calls.length, 1);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/network-connector/disconnect`);
    assert.equal(call.init.method, 'POST');
    assert.equal(headerValue(call, 'Accept'), 'application/json');
    assert.equal(headerValue(call, 'Authorization'), 'Bearer tok-conn');
    assert.equal(call.init.body, undefined, 'disconnect 允许空 body');
    assert.equal(headerValue(call, 'Content-Type'), undefined, '空 body 不应发送 Content-Type');
    const idem = headerValue(call, 'Idempotency-Key');
    assert.ok(typeof idem === 'string' && idem.length >= 16 && idem.length <= 255);
  } finally {
    stub.restore();
    win.restore();
  }

  const stubKeyed = stubFetch(() => jsonResponse(disconnectedStatus));
  try {
    await disconnectNetworkConnector({ idempotencyKey: 'disconnect-key-1234567890' });
    assert.equal(headerValue(stubKeyed.calls[0], 'Idempotency-Key'), 'disconnect-key-1234567890');
  } finally {
    stubKeyed.restore();
  }
});

test('syncNetworkConnector 发送空 body POST 并接受 202 queued=true', async () => {
  const win = installFakeWindow('tok-conn');
  const stub = stubFetch(() => jsonResponse({ queued: true }, 202));
  try {
    const r = await syncNetworkConnector();
    assert.equal(r.status, 202);
    assert.equal(r.data.queued, true);
    assert.equal(stub.calls.length, 1);
    const call = stub.calls[0];
    assert.equal(call.url, `${API_BASE}/api/admin/v1/network-connector/sync`);
    assert.equal(call.init.method, 'POST');
    assert.equal(headerValue(call, 'Authorization'), 'Bearer tok-conn');
    assert.equal(call.init.body, undefined);
    assert.equal(headerValue(call, 'Content-Type'), undefined);
    const idem = headerValue(call, 'Idempotency-Key');
    assert.ok(typeof idem === 'string' && idem.length >= 16 && idem.length <= 255);
  } finally {
    stub.restore();
    win.restore();
  }

  const stubConflict = stubFetch(() =>
    jsonResponse({ code: 'CONFLICT_STATE', message: 'network connector is not connected' }, 409),
  );
  try {
    const r = await syncNetworkConnector({ token: 't' });
    assert.equal(r.status, 409);
    const msg = connectorResultError(r, '触发全量同步失败');
    assert.ok(msg.startsWith('当前连接状态不允许该操作'), msg);
    assert.ok(msg.includes('network connector is not connected'), msg);
  } finally {
    stubConflict.restore();
  }
});

test('连接器写操作遇到 401 清除 token 并跳转 /login', async () => {
  const win = installFakeWindow('tok-old');
  const stub = stubFetch(() => jsonResponse({ code: 'AUTH_UNAUTHENTICATED', message: 'missing bearer token' }, 401));
  try {
    const r = await connectNetworkConnector(validConnectInput);
    assert.equal(r.status, 401);
    assert.equal(win.win.localStorage.getItem('niceshoply.admin_token'), null, '401 应清除本地 token');
    assert.equal(win.win.location.href, '/login', '401 应跳转 /login');

    // 再次带 token 调 sync：同样清除并跳转（location 已被置为 /login）
    win.win.localStorage.setItem('niceshoply.admin_token', 'tok-second');
    win.win.location.href = '/network-connector';
    const r2 = await syncNetworkConnector();
    assert.equal(r2.status, 401);
    assert.equal(win.win.localStorage.getItem('niceshoply.admin_token'), null);
    assert.equal(win.win.location.href, '/login');

    win.win.localStorage.setItem('niceshoply.admin_token', 'tok-third');
    win.win.location.href = '/network-connector';
    const r3 = await disconnectNetworkConnector();
    assert.equal(r3.status, 401);
    assert.equal(win.win.localStorage.getItem('niceshoply.admin_token'), null);
    assert.equal(win.win.location.href, '/login');
    assert.equal(stub.calls.length, 3);
  } finally {
    stub.restore();
    win.restore();
  }
});

// ---------------------------------------------------------------------------
// 错误码映射与状态文案
// ---------------------------------------------------------------------------

test('connectorErrorMessage 映射 Network Connector 错误码为中文并保留后端 message 与 details', () => {
  assert.ok(
    connectorErrorMessage('NETWORK_CONNECTOR_DISABLED', 'network connector is disabled').startsWith(
      'Network Connector 未启用（部署配置 NETWORK_CONNECTOR_ENABLED=false）：',
    ),
  );
  assert.ok(
    connectorErrorMessage('NETWORK_UNAVAILABLE', 'network register failed').startsWith(
      '无法连接 Network 服务（不可达或超时），未保存任何连接信息，请稍后重试：',
    ),
  );
  assert.equal(
    connectorErrorMessage('CONFLICT_STATE'),
    '当前连接状态不允许该操作（已连接/未连接/未启用），请刷新状态后重试',
  );
  assert.equal(
    connectorErrorMessage('CONFLICT_IDEMPOTENCY', 'CONFLICT_IDEMPOTENCY'),
    '重复请求与首次请求不一致，请刷新后重试',
    'message 与 code 相同时只返回中文提示',
  );
  assert.ok(connectorErrorMessage('INTERNAL_ERROR', 'NETWORK_CONNECTOR_SECRET_KEY is not configured').startsWith('服务器内部错误'));
  assert.ok(connectorErrorMessage('AUTH_FORBIDDEN').startsWith('当前账号没有 Network Connector 管理权限（需要 network-connector:manage）'));
  assert.ok(connectorErrorMessage('AUTH_UNAUTHENTICATED').includes('登录已失效'));
  assert.ok(connectorErrorMessage('RATE_LIMITED').includes('请求过于频繁'));

  assert.equal(
    connectorErrorMessage('VALIDATION_FAILED', 'request validation failed', [
      { field: 'network_base_url', reason: 'must be an https URL without userinfo/query/fragment' },
    ]),
    '请求参数校验失败（network_base_url: must be an https URL without userinfo/query/fragment）：request validation failed',
  );
  assert.equal(
    connectorErrorMessage('VALIDATION_FAILED', 'request validation failed', [{ field: 'binding_code', reason: 'required' }]),
    '请求参数校验失败（binding_code: required）：request validation failed',
  );
  assert.equal(connectorErrorMessage('SOMETHING_ELSE', 'backend message'), 'backend message');
  assert.equal(connectorErrorMessage('SOMETHING_ELSE', '', undefined, '加载 Network Connector 状态失败'), '加载 Network Connector 状态失败');
});

test('connectorResultError 从错误响应体提取 code、message 与 details', () => {
  const unavailable: ApiResult<NetworkConnectorStatus> = {
    status: 503,
    data: { code: 'NETWORK_UNAVAILABLE', message: 'network register failed' } as unknown as NetworkConnectorStatus,
    error: 'network register failed',
  };
  const msg = connectorResultError(unavailable, '连接 Network 失败');
  assert.ok(msg.startsWith('无法连接 Network 服务'), msg);
  assert.ok(msg.includes('network register failed'), msg);

  const withDetails: ApiResult<NetworkConnectorStatus> = {
    status: 400,
    data: {
      code: 'VALIDATION_FAILED',
      message: 'request validation failed',
      details: [{ field: 'binding_code', reason: 'invalid or expired' }],
    } as unknown as NetworkConnectorStatus,
    error: 'request validation failed',
  };
  assert.equal(
    connectorResultError(withDetails, '连接 Network 失败'),
    '请求参数校验失败（binding_code: invalid or expired）：request validation failed',
  );

  const localError: ApiResult<NetworkConnectorStatus> = {
    status: 0,
    data: {} as NetworkConnectorStatus,
    error: '无法连接 API',
  };
  assert.equal(connectorResultError(localError, '连接 Network 失败'), '无法连接 API');
  assert.equal(
    connectorResultError({ status: 500, data: {} as NetworkConnectorStatus }, '加载 Network Connector 状态失败'),
    '加载 Network Connector 状态失败',
  );
});

test('connectorStateLabel 与 connectorStateBadgeClass 标注 disabled、disconnected、connected 与 error', () => {
  assert.equal(connectorStateLabel('disabled'), '未启用（disabled）');
  assert.equal(connectorStateLabel('disconnected'), '未连接（disconnected）');
  assert.equal(connectorStateLabel('connected'), '已连接（connected）');
  assert.equal(connectorStateLabel('error'), '异常（error）');
  assert.equal(connectorStateLabel('weird'), 'weird');

  assert.equal(connectorStateBadgeClass('disabled'), 'badge badge-muted');
  assert.equal(connectorStateBadgeClass('disconnected'), 'badge badge-info');
  assert.equal(connectorStateBadgeClass('connected'), 'badge');
  assert.equal(connectorStateBadgeClass('error'), 'badge badge-warn');
  assert.equal(connectorStateBadgeClass('weird'), 'badge badge-muted');
});

test('canConnect、canSync 与 canDisconnect 依据 enabled 与状态判定可执行动作', () => {
  const connected: Pick<NetworkConnectorStatus, 'enabled' | 'state'> = { enabled: true, state: 'connected' };
  assert.equal(canConnect(connected), false);
  assert.equal(canSync(connected), true);
  assert.equal(canDisconnect(connected), true);

  const disconnected: Pick<NetworkConnectorStatus, 'enabled' | 'state'> = { enabled: true, state: 'disconnected' };
  assert.equal(canConnect(disconnected), true);
  assert.equal(canSync(disconnected), false);
  assert.equal(canDisconnect(disconnected), false);

  const errored: Pick<NetworkConnectorStatus, 'enabled' | 'state'> = { enabled: true, state: 'error' };
  assert.equal(canConnect(errored), false, 'error 状态需先断开再重新连接');
  assert.equal(canSync(errored), false, 'error 状态不可触发全量同步');
  assert.equal(canDisconnect(errored), true);

  const disabled: Pick<NetworkConnectorStatus, 'enabled' | 'state'> = { enabled: false, state: 'disabled' };
  assert.equal(canConnect(disabled), false);
  assert.equal(canSync(disabled), false);
  assert.equal(canDisconnect(disabled), false);

  const enabledButDisabledState: Pick<NetworkConnectorStatus, 'enabled' | 'state'> = { enabled: true, state: 'disabled' };
  assert.equal(canConnect(enabledButDisabledState), false);
  assert.equal(canSync(enabledButDisabledState), false);
  assert.equal(canDisconnect(enabledButDisabledState), false);

  assert.equal(canConnect(null), false);
  assert.equal(canSync(undefined), false);
  assert.equal(canDisconnect(null), false);

  // 类型检查：NetworkConnectorSyncAccepted 字段
  const accepted: NetworkConnectorSyncAccepted = { queued: true };
  assert.equal(accepted.queued, true);
});
