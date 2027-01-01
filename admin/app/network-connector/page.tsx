'use client';
// spec: UC-ADMIN-007
// 「网络连接」页：Network Connector 状态卡片（全部字段；null 显示「—」）、
// 未连接时的 connect 表单（https network_base_url / binding_code / node_name / 可选 official_domain）、
// 已连接时的「立即同步」（202 queued=true）与「断开连接」（二次确认）；
// 写操作双击守卫 + Idempotency-Key（失败重试复用同一键，成功后清除）；enabled=false 显示配置提示。
import { useCallback, useEffect, useRef, useState } from 'react';
import { idemKey } from '@/lib/api';
import { formatDateTime } from '@/lib/format';
import {
  buildConnectRequest,
  canConnect,
  canDisconnect,
  canSync,
  connectNetworkConnector,
  connectorResultError,
  connectorStateBadgeClass,
  connectorStateLabel,
  disconnectNetworkConnector,
  emptyConnectForm,
  getNetworkConnectorStatus,
  syncNetworkConnector,
  validateConnectForm,
  type NetworkConnectorConnectRequest,
  type NetworkConnectorStatus,
} from '@/lib/network-connector';

interface Notice {
  kind: 'ok' | 'error';
  text: string;
}

type BusyAction = 'connect' | 'disconnect' | 'sync' | null;

function dash(v: string | null | undefined): string {
  return v && v.trim() !== '' ? v : '—';
}

export default function AdminNetworkConnectorPage() {
  const [status, setStatus] = useState<NetworkConnectorStatus | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [notice, setNotice] = useState<Notice | null>(null);
  const [form, setForm] = useState<NetworkConnectorConnectRequest>(() => emptyConnectForm());
  const [formError, setFormError] = useState<string | null>(null);
  const [busy, setBusy] = useState<BusyAction>(null);
  // 失败重试复用同一 Idempotency-Key（同动作 + 同请求体）；成功后清除，避免回放到过期的首次响应。
  const pendingKeyRef = useRef<{ action: string; payload: string; key: string } | null>(null);

  const loadStatus = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    try {
      const r = await getNetworkConnectorStatus();
      setLoading(false);
      if (r.status === 200) {
        setStatus(r.data);
        return;
      }
      if (r.status === 401) {
        window.location.href = '/login';
        return;
      }
      setLoadError(connectorResultError(r, '加载 Network Connector 状态失败'));
    } catch {
      setLoading(false);
      setLoadError('无法连接 API');
    }
  }, []);

  useEffect(() => {
    void loadStatus();
  }, [loadStatus]);

  function keyFor(action: string, payload: string): string {
    const cur = pendingKeyRef.current;
    if (cur && cur.action === action && cur.payload === payload) return cur.key;
    const key = idemKey();
    pendingKeyRef.current = { action, payload, key };
    return key;
  }

  function setField<K extends keyof NetworkConnectorConnectRequest>(key: K, value: NetworkConnectorConnectRequest[K]) {
    setForm((prev) => ({ ...prev, [key]: value }));
    setFormError(null);
  }

  // -------------------------------------------------------------------------
  // 写操作（双击守卫：busy 非空时直接返回；按钮同时 disabled）
  // -------------------------------------------------------------------------

  async function submitConnect(e: React.FormEvent) {
    e.preventDefault();
    if (busy) return;
    const pre = validateConnectForm(form);
    if (pre) {
      setFormError(pre);
      return;
    }
    const req = buildConnectRequest(form);
    const key = keyFor('connect', JSON.stringify(req));
    setFormError(null);
    setNotice(null);
    setBusy('connect');
    try {
      const r = await connectNetworkConnector(form, { idempotencyKey: key });
      setBusy(null);
      if (r.status === 200) {
        pendingKeyRef.current = null;
        setStatus(r.data);
        setForm(emptyConnectForm());
        setNotice({
          kind: 'ok',
          text: `已连接 Network：节点「${r.data.node_name ?? r.data.node_id ?? '—'}」（${r.data.network_base_url ?? '—'}），已触发首次全量同步（generation ${r.data.full_sync_generation ?? 1}）。`,
        });
        return;
      }
      if (r.status === 401) {
        window.location.href = '/login';
        return;
      }
      setFormError(connectorResultError(r, '连接 Network 失败'));
    } catch {
      setBusy(null);
      setFormError('无法连接 API');
    }
  }

  async function handleSync() {
    if (busy) return;
    setNotice(null);
    const key = keyFor('sync', '');
    setBusy('sync');
    try {
      const r = await syncNetworkConnector({ idempotencyKey: key });
      setBusy(null);
      if (r.status === 202 && r.data && r.data.queued) {
        pendingKeyRef.current = null;
        setNotice({
          kind: 'ok',
          text: '已触发全量同步（已入队，202 queued=true）：worker 将在下一轮执行新的全量 Feed 代次，稍后点击「刷新状态」查看 full_sync_generation 与 last_sync_at。',
        });
        return;
      }
      if (r.status === 401) {
        window.location.href = '/login';
        return;
      }
      setNotice({ kind: 'error', text: connectorResultError(r, '触发全量同步失败') });
    } catch {
      setBusy(null);
      setNotice({ kind: 'error', text: '无法连接 API' });
    }
  }

  async function handleDisconnect() {
    if (busy) return;
    const ok = window.confirm(
      '确认断开 Network 连接？将清除本地加密保存的节点凭据、停用全部出站同步并把未发送批次置为 dead；远端节点撤销为尽力而为（Network 离线时仍会本地断开）。',
    );
    if (!ok) return;
    setNotice(null);
    const key = keyFor('disconnect', '');
    setBusy('disconnect');
    try {
      const r = await disconnectNetworkConnector({ idempotencyKey: key });
      setBusy(null);
      if (r.status === 200) {
        pendingKeyRef.current = null;
        setStatus(r.data);
        const remote = r.data.last_error ? `（提示：${r.data.last_error}）` : '';
        setNotice({ kind: 'ok', text: `已断开 Network 连接：${connectorStateLabel(r.data.state)}${remote}` });
        return;
      }
      if (r.status === 401) {
        window.location.href = '/login';
        return;
      }
      setNotice({ kind: 'error', text: connectorResultError(r, '断开 Network 连接失败') });
    } catch {
      setBusy(null);
      setNotice({ kind: 'error', text: '无法连接 API' });
    }
  }

  const showDisabledHint = Boolean(status && !status.enabled);
  const showConnectForm = Boolean(status && canConnect(status));
  const showActions = Boolean(status && status.enabled && (status.state === 'connected' || status.state === 'error'));

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h1>网络连接</h1>
        <span className="muted">Network Connector（需要 network-connector:manage 权限）</span>
      </div>

      <p className="muted" style={{ marginTop: 0 }}>
        在管理员显式授权绑定后，把本商城的已上架商品 Feed 与上下架/变更事件经 HMAC 签名同步到 Network。默认关闭
        （<code>NETWORK_CONNECTOR_ENABLED=false</code>），不影响商品、购物车、下单与支付等交易路径。
      </p>

      {notice ? (
        <p className={notice.kind === 'ok' ? 'ok' : 'error'} role="status" style={{ whiteSpace: 'pre-wrap' }}>
          {notice.text}
        </p>
      ) : null}

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
          <h3 style={{ margin: 0 }}>连接状态</h3>
          <button type="button" className="secondary" disabled={loading || busy !== null} onClick={() => void loadStatus()}>
            {loading ? '刷新中…' : '刷新状态'}
          </button>
        </div>
        {loadError ? (
          <div className="row" style={{ marginBottom: 8 }}>
            <span className="error" role="alert">
              {loadError}
            </span>
            <button type="button" className="secondary" onClick={() => void loadStatus()}>
              重试
            </button>
          </div>
        ) : null}
        {loading && !status ? <p className="muted">加载中…</p> : null}
        {status ? (
          <table>
            <thead>
              <tr>
                <th style={{ width: 240 }}>字段</th>
                <th>值</th>
              </tr>
            </thead>
            <tbody>
              <tr>
                <th>启用开关（enabled）</th>
                <td>{status.enabled ? '已启用（true）' : '未启用（false）'}</td>
              </tr>
              <tr>
                <th>状态（state）</th>
                <td>
                  <span className={connectorStateBadgeClass(status.state)}>{connectorStateLabel(status.state)}</span>
                </td>
              </tr>
              <tr>
                <th>节点 ID（node_id）</th>
                <td>{status.node_id ? <code>{status.node_id}</code> : '—'}</td>
              </tr>
              <tr>
                <th>节点名称（node_name）</th>
                <td>{dash(status.node_name)}</td>
              </tr>
              <tr>
                <th>Network 基址（network_base_url）</th>
                <td>{status.network_base_url ? <code>{status.network_base_url}</code> : '—'}</td>
              </tr>
              <tr>
                <th>连接时间（connected_at）</th>
                <td className="muted">{formatDateTime(status.connected_at)}</td>
              </tr>
              <tr>
                <th>最近心跳（last_heartbeat_at）</th>
                <td className="muted">{formatDateTime(status.last_heartbeat_at)}</td>
              </tr>
              <tr>
                <th>最近同步（last_sync_at）</th>
                <td className="muted">{formatDateTime(status.last_sync_at)}</td>
              </tr>
              <tr>
                <th>待发送 Outbox（pending_outbox）</th>
                <td>{status.pending_outbox}</td>
              </tr>
              <tr>
                <th>最近错误（last_error）</th>
                <td>{status.last_error ? <span className="error">{status.last_error}</span> : '—'}</td>
              </tr>
              <tr>
                <th>全量同步代次（full_sync_generation）</th>
                <td>{status.full_sync_generation === null ? '—' : status.full_sync_generation}</td>
              </tr>
            </tbody>
          </table>
        ) : null}
      </div>

      {showDisabledHint ? (
        <div className="card">
          <h3 style={{ marginTop: 0 }}>配置提示：Network Connector 未启用</h3>
          <p className="muted" style={{ marginTop: 0 }}>
            当前 <code>enabled=false</code>、<code>state=disabled</code>。请在部署配置中设置{' '}
            <code>NETWORK_CONNECTOR_ENABLED=true</code>，并配置 <code>NETWORK_CONNECTOR_SECRET_KEY</code>（base64 编码的 32 字节
            AES-256-GCM 主密钥）与 <code>STOREFRONT_PUBLIC_URL</code>（https 公网地址）后重启服务。未启用时 connect 返回 409
            NETWORK_CONNECTOR_DISABLED、sync 返回 409 CONFLICT_STATE，disconnect 幂等返回 disabled 状态。
          </p>
        </div>
      ) : null}

      {showActions && status ? (
        <div className="card">
          <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
            <h3 style={{ margin: 0 }}>{status.state === 'error' ? '异常状态处理' : '连接操作'}</h3>
            <div className="row">
              <button
                type="button"
                onClick={() => void handleSync()}
                disabled={busy !== null || !canSync(status)}
                title={
                  canSync(status)
                    ? '触发新的全量 Feed 同步代次（异步，202 queued=true）'
                    : '仅已连接（connected）状态可触发全量同步；异常状态请先断开连接'
                }
              >
                {busy === 'sync' ? '同步中…' : '立即同步'}
              </button>
              <button
                type="button"
                className="secondary"
                onClick={() => void handleDisconnect()}
                disabled={busy !== null || !canDisconnect(status)}
                style={{ color: 'var(--danger)' }}
              >
                {busy === 'disconnect' ? '断开中…' : '断开连接'}
              </button>
            </div>
          </div>
          {status.state === 'error' ? (
            <p className="muted" style={{ margin: 0 }}>
              连接处于异常状态（error）：worker 已停止全部出站同步。请查看上方 last_error；处理后可「断开连接」清除异常连接行并重新连接。
              异常状态下不可触发全量同步。
            </p>
          ) : (
            <p className="muted" style={{ margin: 0 }}>
              「立即同步」触发新的全量 Feed 同步代次（异步执行，不阻塞等待）；「断开连接」会清除本地加密保存的节点凭据、停用未发送批次并停止全部出站请求（需二次确认；Network 离线时仍会本地断开）。
            </p>
          )}
        </div>
      ) : null}

      {showConnectForm ? (
        <form className="card" onSubmit={submitConnect}>
          <h3 style={{ marginTop: 0 }}>连接 Network</h3>
          <p className="muted" style={{ marginTop: 0 }}>
            使用 Network 管理端签发的一次性绑定码连接：服务端调用 Network <code>POST /connector/v1/nodes/register</code>{' '}
            换取节点凭据并加密保存，成功后触发首次全量同步（generation=1）。Network 不可达时返回 503
            NETWORK_UNAVAILABLE 且不保存任何连接信息；绑定码无效/过期返回 400 VALIDATION_FAILED（details 标明 binding_code）。
          </p>
          <label htmlFor="nc-base-url">Network 基址（network_base_url，仅 https://，无路径/查询串/片段，≤ 2048 字符）</label>
          <input
            id="nc-base-url"
            style={{ width: '100%' }}
            value={form.network_base_url}
            disabled={busy !== null}
            onChange={(e) => setField('network_base_url', e.target.value)}
            placeholder="https://network.example.com"
          />
          <div className="row">
            <div style={{ flex: 1, minWidth: 220 }}>
              <label htmlFor="nc-binding-code">绑定码（binding_code，一次性，1..128 字符）</label>
              <input
                id="nc-binding-code"
                style={{ width: '100%' }}
                value={form.binding_code}
                disabled={busy !== null}
                onChange={(e) => setField('binding_code', e.target.value)}
                placeholder="Network 管理端签发的绑定码"
              />
            </div>
            <div style={{ flex: 1, minWidth: 200 }}>
              <label htmlFor="nc-node-name">节点名称（node_name，1..120 字符）</label>
              <input
                id="nc-node-name"
                style={{ width: '100%' }}
                value={form.node_name}
                disabled={busy !== null}
                onChange={(e) => setField('node_name', e.target.value)}
                placeholder="示例商城"
              />
            </div>
          </div>
          <label htmlFor="nc-official-domain">
            官方域名（official_domain，可选：小写主机名如 shop.example.com；留空由服务端按 STOREFRONT_PUBLIC_URL 推导）
          </label>
          <input
            id="nc-official-domain"
            style={{ width: '100%' }}
            value={form.official_domain ?? ''}
            disabled={busy !== null}
            onChange={(e) => setField('official_domain', e.target.value)}
            placeholder="shop.example.com"
          />
          {formError ? (
            <p className="error" role="alert" style={{ whiteSpace: 'pre-wrap' }}>
              {formError}
            </p>
          ) : null}
          <div className="row" style={{ marginTop: 12 }}>
            <button type="submit" disabled={busy !== null}>
              {busy === 'connect' ? '连接中…' : '连接 Network'}
            </button>
            <button
              type="button"
              className="secondary"
              disabled={busy !== null}
              onClick={() => {
                setForm(emptyConnectForm());
                setFormError(null);
              }}
            >
              清空
            </button>
          </div>
        </form>
      ) : null}
    </div>
  );
}
