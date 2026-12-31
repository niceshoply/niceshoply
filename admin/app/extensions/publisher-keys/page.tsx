'use client';
// spec: UC-ADMIN-004
import { useCallback, useEffect, useState } from 'react';
import { formatDateTime } from '@/lib/format';
import {
  buildPublisherKeyRequest,
  createPublisherKey,
  emptyPublisherKeyDraft,
  extensionResultError,
  listPublisherKeys,
  mergePublisherKeys,
  publisherKeyStatusLabel,
  revokePublisherKey,
  validatePublisherKeyDraft,
  type ExtensionPublisherKey,
  type ExtensionPublisherKeyList,
  type PublisherKeyDraft,
} from '@/lib/extensions';
import type { ApiResult } from '@/lib/api';

const PEM_PLACEHOLDER = `-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEA...（Ed25519 PKIX 公钥，Base64 单行或多行）
-----END PUBLIC KEY-----`;

export default function AdminExtensionPublisherKeysPage() {
  const [keys, setKeys] = useState<ExtensionPublisherKey[]>([]);
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<{ kind: 'ok' | 'error'; text: string } | null>(null);
  const [showCreate, setShowCreate] = useState(false);
  const [draft, setDraft] = useState<PublisherKeyDraft>(emptyPublisherKeyDraft);
  const [formError, setFormError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [revokingId, setRevokingId] = useState<string | null>(null);

  const loadPage = useCallback(async (cursor: string | null) => {
    if (cursor) setLoadingMore(true);
    else setLoading(true);
    setError(null);
    let r: ApiResult<ExtensionPublisherKeyList>;
    try {
      r = await listPublisherKeys({ limit: 20, cursor });
    } catch {
      if (cursor) setLoadingMore(false);
      else setLoading(false);
      setError('无法连接 API');
      return;
    }
    if (cursor) setLoadingMore(false);
    else setLoading(false);
    if (r.status === 200) {
      const incoming = r.data.items ?? [];
      setKeys((prev) => (cursor ? mergePublisherKeys(prev, incoming) : incoming));
      setNextCursor(r.data.next_cursor ?? null);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setError(extensionResultError(r, '加载发布者公钥失败'));
  }, []);

  useEffect(() => {
    void loadPage(null);
  }, [loadPage]);

  async function submitCreate(e: React.FormEvent) {
    e.preventDefault();
    setFormError(null);
    const precheck = validatePublisherKeyDraft(draft);
    if (precheck) {
      setFormError(precheck);
      return;
    }
    setSubmitting(true);
    let r: ApiResult<ExtensionPublisherKey>;
    try {
      r = await createPublisherKey(buildPublisherKeyRequest(draft));
    } catch {
      setSubmitting(false);
      setFormError('无法连接 API');
      return;
    }
    setSubmitting(false);
    if (r.status === 201) {
      setNotice({ kind: 'ok', text: `发布者公钥「${r.data.name}」已添加（指纹 ${r.data.fingerprint.slice(0, 16)}…）` });
      setDraft(emptyPublisherKeyDraft());
      setShowCreate(false);
      await loadPage(null);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setFormError(extensionResultError(r, '添加发布者公钥失败'));
  }

  async function revokeKey(key: ExtensionPublisherKey) {
    if (!window.confirm(`确认吊销发布者公钥「${key.name}」？吊销后该公钥不再参与扩展包验签，且不可恢复。`)) return;
    setRevokingId(key.id);
    setNotice(null);
    let r: ApiResult<ExtensionPublisherKey>;
    try {
      r = await revokePublisherKey(key.id);
    } catch {
      setRevokingId(null);
      setNotice({ kind: 'error', text: '无法连接 API' });
      return;
    }
    setRevokingId(null);
    if (r.status === 200) {
      const updated = r.data;
      setKeys((prev) => prev.map((k) => (k.id === key.id ? updated : k)));
      setNotice({ kind: 'ok', text: `发布者公钥「${key.name}」已吊销` });
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setNotice({ kind: 'error', text: extensionResultError(r, '吊销发布者公钥失败') });
  }

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h1>发布者公钥</h1>
        <div className="row">
          <a href="/extensions">返回扩展列表</a>
          <button
            type="button"
            onClick={() => {
              setShowCreate((v) => !v);
              setFormError(null);
            }}
          >
            {showCreate ? '收起' : '添加公钥'}
          </button>
        </div>
      </div>

      <p className="muted">
        扩展包签名（Ed25519）验签使用的租户级信任公钥。仅保存公钥；已吊销（revoked）的公钥不再参与验签。
      </p>

      {notice ? (
        <p className={notice.kind === 'ok' ? 'ok' : 'error'} role="status">
          {notice.text}
        </p>
      ) : null}

      {showCreate ? (
        <form className="card" onSubmit={submitCreate}>
          <h3 style={{ marginTop: 0 }}>添加发布者公钥</h3>
          <label htmlFor="publisher-key-name">名称（1..100 字符，同租户不可重名）</label>
          <input
            id="publisher-key-name"
            style={{ width: '100%', maxWidth: 420 }}
            maxLength={100}
            value={draft.name}
            onChange={(e) => setDraft((d) => ({ ...d, name: e.target.value }))}
            placeholder="acme-release-2027"
          />
          <label htmlFor="publisher-key-pem">Ed25519 公钥 PEM（PKIX，PUBLIC KEY 块）</label>
          <textarea
            id="publisher-key-pem"
            rows={8}
            value={draft.publicKeyPem}
            onChange={(e) => setDraft((d) => ({ ...d, publicKeyPem: e.target.value }))}
            placeholder={PEM_PLACEHOLDER}
          />
          <p className="muted" style={{ margin: '4px 0 0' }}>
            格式：<code>-----BEGIN PUBLIC KEY-----</code> … <code>-----END PUBLIC KEY-----</code>，算法固定为 Ed25519（PKIX 公钥，通常由{' '}
            <code>openssl genpkey -algorithm ED25519</code> 生成密钥后导出）。请勿粘贴私钥；同一指纹重复提交会返回 409。
          </p>
          {formError ? (
            <p className="error" role="alert">
              {formError}
            </p>
          ) : null}
          <div className="row" style={{ marginTop: 12 }}>
            <button type="submit" disabled={submitting}>
              {submitting ? '提交中…' : '添加公钥'}
            </button>
            <button
              type="button"
              className="secondary"
              onClick={() => {
                setShowCreate(false);
                setDraft(emptyPublisherKeyDraft());
                setFormError(null);
              }}
            >
              取消
            </button>
          </div>
        </form>
      ) : null}

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 10 }}>
          <span className="muted">已加载 {keys.length} 个公钥</span>
        </div>

        {error ? (
          <div className="row" style={{ marginBottom: 10 }}>
            <span className="error" role="alert">
              {error}
            </span>
            <button type="button" className="secondary" onClick={() => void loadPage(null)}>
              重试
            </button>
          </div>
        ) : null}

        <table>
          <thead>
            <tr>
              <th>名称</th>
              <th>算法</th>
              <th>指纹（SHA-256 DER）</th>
              <th>状态</th>
              <th>创建时间</th>
              <th>吊销时间</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {keys.map((key) => (
              <tr key={key.id}>
                <td>
                  <strong>{key.name}</strong>
                  <div className="muted">
                    <code>{key.id}</code>
                  </div>
                </td>
                <td>
                  <code>{key.algorithm}</code>
                </td>
                <td className="muted" style={{ wordBreak: 'break-all' }} title={key.fingerprint}>
                  {key.fingerprint}
                </td>
                <td>
                  <span className={key.status === 'active' ? 'badge' : 'badge badge-muted'}>
                    {publisherKeyStatusLabel(key.status)}
                  </span>
                </td>
                <td className="muted">{formatDateTime(key.created_at)}</td>
                <td className="muted">{formatDateTime(key.revoked_at)}</td>
                <td>
                  {key.status === 'active' ? (
                    <button
                      type="button"
                      className="secondary"
                      disabled={revokingId === key.id}
                      onClick={() => void revokeKey(key)}
                      style={{ color: 'var(--danger)' }}
                    >
                      {revokingId === key.id ? '吊销中…' : '吊销'}
                    </button>
                  ) : (
                    <span className="muted">已吊销</span>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {loading ? <p className="muted">加载中…</p> : null}
        {!loading && !error && keys.length === 0 ? (
          <p className="muted" style={{ marginBottom: 0 }}>
            暂无发布者公钥。点击「添加公钥」注册 Ed25519 公钥后，才能验证 sidecar/wasm 扩展包签名。
          </p>
        ) : null}
        {nextCursor ? (
          <div style={{ marginTop: 12 }}>
            <button type="button" className="secondary" disabled={loadingMore} onClick={() => void loadPage(nextCursor)}>
              {loadingMore ? '加载中…' : '加载更多'}
            </button>
          </div>
        ) : null}
      </div>
    </div>
  );
}
