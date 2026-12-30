'use client';
import { useCallback, useEffect, useState } from 'react';
import { api } from '@/lib/api';

interface Flag { key: string; description: string; enabled: boolean; client_visible: boolean; owner: string; expires_at?: string | null; updated_at?: string }

export default function AdminFlagsPage() {
  const [flags, setFlags] = useState<Flag[]>([]);
  const [reasons, setReasons] = useState<Record<string, string>>({});
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);

  const load = useCallback(async () => {
    const r = await api<{ items?: Flag[] }>('/api/admin/v1/feature-flags');
    if (r.status === 200) { setFlags(r.data.items ?? []); setError(null); }
    else if (r.status === 401) window.location.href = '/login';
    else if (r.status === 403) setError('缺少 platform:flags.write 权限');
    else setError(r.error ?? '加载失败');
  }, []);

  useEffect(() => {
    load().catch(() => setError('无法连接 API'));
  }, [load]);

  async function toggle(f: Flag) {
    setMessage(null);
    const reason = (reasons[f.key] ?? '').trim();
    if (!reason) { setMessage('请填写变更原因（审计必填）'); return; }
    const r = await api(`/api/admin/v1/feature-flags/${f.key}`, { method: 'PUT', idem: true, body: { enabled: !f.enabled, reason } });
    if (r.status !== 200) { setMessage(r.error ?? '更新失败'); return; }
    setMessage(`已更新 ${f.key} → ${!f.enabled ? '开启' : '关闭'}（已写审计）`);
    setReasons({ ...reasons, [f.key]: '' });
    await load();
  }

  return (
    <div>
      <h1>特性开关</h1>
      {error ? <p className="error">{error}</p> : null}
      {message ? <p className="ok">{message}</p> : null}
      <div className="card">
        <table>
          <thead><tr><th>key</th><th>说明</th><th>当前</th><th>client_visible</th><th>变更原因（必填）</th><th></th></tr></thead>
          <tbody>
            {flags.map((f) => (
              <tr key={f.key}>
                <td><code>{f.key}</code></td>
                <td>{f.description}<div className="muted">owner: {f.owner}</div></td>
                <td><span className="badge">{f.enabled ? '已开启' : '已关闭'}</span></td>
                <td>{f.client_visible ? '是' : '否'}</td>
                <td>
                  <input value={reasons[f.key] ?? ''} onChange={(e) => setReasons({ ...reasons, [f.key]: e.target.value })} placeholder="例如：灰度开启新导航" style={{ width: 220 }} />
                </td>
                <td><button className="secondary" onClick={() => toggle(f)}>{f.enabled ? '关闭' : '开启'}</button></td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}
