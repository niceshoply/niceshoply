'use client';
// spec: UC-ADMIN-005
import { useCallback, useEffect, useState } from 'react';
import { useParams } from 'next/navigation';
import { ThemePointerCards } from '@/components/ThemePointerCards';
import { formatDateTime } from '@/lib/format';
import { formatBytes } from '@/lib/media';
import {
  activateTheme,
  buildThemeVersionRequest,
  getTheme,
  parseSettingsDataInput,
  previewTheme,
  shortChecksum,
  sortThemeVersions,
  themeResultError,
  themeSlotBadgeClass,
  themeSlotLabel,
  versionSlotMarks,
  type ThemeDetail,
  type ThemeVersion,
} from '@/lib/themes';

interface ActionModal {
  kind: 'preview' | 'activate';
  version: ThemeVersion;
  settingsText: string;
  error: string | null;
  submitting: boolean;
}

export default function AdminThemeDetailPage() {
  const params = useParams<{ id: string }>();
  const id = params?.id ?? '';
  const [detail, setDetail] = useState<ThemeDetail | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [notice, setNotice] = useState<{ kind: 'ok' | 'error'; text: string } | null>(null);
  const [modal, setModal] = useState<ActionModal | null>(null);

  const load = useCallback(async () => {
    if (!id) {
      setLoading(false);
      setLoadError('缺少主题 ID');
      return;
    }
    setLoading(true);
    setLoadError(null);
    const r = await getTheme(id);
    setLoading(false);
    if (r.status === 200) {
      setDetail(r.data);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    if (r.status === 404) {
      setDetail(null);
      setLoadError('主题不存在或已被删除');
      return;
    }
    setLoadError(themeResultError(r, '加载主题详情失败'));
  }, [id]);

  useEffect(() => {
    void load();
  }, [load]);

  function openModal(kind: 'preview' | 'activate', version: ThemeVersion) {
    setNotice(null);
    setModal({ kind, version, settingsText: '', error: null, submitting: false });
  }

  async function submitModal(e: React.FormEvent) {
    e.preventDefault();
    if (!modal || modal.submitting) return;
    const parsed = parseSettingsDataInput(modal.settingsText);
    if (!parsed.ok) {
      setModal({ ...modal, error: parsed.error });
      return;
    }
    const { kind, version } = modal;
    const req = buildThemeVersionRequest(version.version, parsed.value);
    setModal({ ...modal, submitting: true, error: null });
    const r = kind === 'preview' ? await previewTheme(id, req) : await activateTheme(id, req);
    if (r.status === 200) {
      setModal(null);
      setNotice({
        kind: 'ok',
        text:
          kind === 'preview'
            ? `已设置预览版本 ${version.theme_key}@${version.version}（仅更新 preview 槽位）`
            : `已激活 ${version.theme_key}@${version.version}`,
      });
      await load();
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setModal((cur) =>
      cur
        ? {
            ...cur,
            submitting: false,
            error: themeResultError(r, kind === 'preview' ? '设置预览失败' : '激活版本失败'),
          }
        : cur,
    );
  }

  const versions = detail ? sortThemeVersions(detail.versions) : [];

  return (
    <div>
      <p style={{ marginTop: 0 }}><a href="/themes">← 返回主题列表</a></p>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h1 style={{ margin: 0 }}>{detail ? detail.theme.name : '主题详情'}</h1>
        {detail ? <code>{detail.theme.theme_key}</code> : null}
      </div>

      {notice ? (
        <p className={notice.kind === 'ok' ? 'ok' : 'error'} role="status">{notice.text}</p>
      ) : null}

      {loading && !detail ? <p className="muted">加载中…</p> : null}
      {loadError ? (
        <div className="row" style={{ margin: '12px 0' }}>
          <span className="error" role="alert">{loadError}</span>
          <button type="button" className="secondary" onClick={() => void load()}>重试</button>
        </div>
      ) : null}

      {detail ? (
        <>
          <div className="card">
            <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
              <h3 style={{ margin: 0 }}>主题摘要</h3>
              <button type="button" className="secondary" onClick={() => void load()}>
                {loading ? '刷新中…' : '刷新'}
              </button>
            </div>
            <div className="row" style={{ gap: 24 }}>
              <div>
                <div className="muted">主题 ID（theme_key）</div>
                <code>{detail.theme.theme_key}</code>
              </div>
              <div>
                <div className="muted">名称</div>
                <strong>{detail.theme.name}</strong>
              </div>
              <div>
                <div className="muted">供应商</div>
                {detail.theme.vendor || '—'}
              </div>
              <div>
                <div className="muted">版本数</div>
                {detail.theme.version_count}
              </div>
              <div>
                <div className="muted">更新时间</div>
                {formatDateTime(detail.theme.updated_at)}
              </div>
            </div>
          </div>

          <div className="card">
            <h3 style={{ marginTop: 0 }}>当前指针（active / previous / preview）</h3>
            <ThemePointerCards pointers={detail.pointers} />
          </div>

          <div className="card">
            <div className="row" style={{ justifyContent: 'space-between', marginBottom: 10 }}>
              <h3 style={{ margin: 0 }}>版本列表</h3>
              <span className="muted">共 {versions.length} 个版本（按发布时间倒序）</span>
            </div>
            <table>
              <thead>
                <tr>
                  <th>版本</th>
                  <th>状态标记</th>
                  <th>checksum</th>
                  <th>文件数</th>
                  <th>大小</th>
                  <th>发布时间</th>
                  <th>发布人</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {versions.map((v) => {
                  const marks = versionSlotMarks(v, detail.pointers);
                  const isActive = marks.includes('active');
                  return (
                    <tr key={v.id} style={isActive ? { background: '#f0fdf4' } : undefined}>
                      <td>
                        <strong>v{v.version}</strong>
                        {isActive ? <div className="muted">当前生效版本</div> : null}
                      </td>
                      <td>
                        <div className="row">
                          {marks.map((slot) => (
                            <span key={slot} className={themeSlotBadgeClass(slot)}>
                              {themeSlotLabel(slot)}
                            </span>
                          ))}
                          {marks.length === 0 ? <span className="muted">—</span> : null}
                        </div>
                      </td>
                      <td>
                        <code title={v.checksum}>{shortChecksum(v.checksum)}</code>
                      </td>
                      <td>{v.file_count}</td>
                      <td>{formatBytes(v.size_bytes)}</td>
                      <td className="muted">{formatDateTime(v.created_at)}</td>
                      <td className="muted">{v.created_by ? <code>{v.created_by}</code> : '—'}</td>
                      <td>
                        <div className="row">
                          <button type="button" className="secondary" onClick={() => openModal('preview', v)}>
                            预览
                          </button>
                          <button
                            type="button"
                            disabled={isActive}
                            title={isActive ? '当前已是生效版本' : '激活该版本（旧 active 将转入 previous）'}
                            onClick={() => openModal('activate', v)}
                          >
                            激活
                          </button>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
            {versions.length === 0 ? (
              <p className="muted" style={{ marginBottom: 0 }}>该主题暂无已发布版本。</p>
            ) : null}
          </div>
        </>
      ) : null}

      {modal ? (
        <div
          className="modal-backdrop"
          onClick={() => {
            if (!modal.submitting) setModal(null);
          }}
        >
          <div
            className="modal"
            role="dialog"
            aria-modal="true"
            aria-label={modal.kind === 'preview' ? '预览版本' : '激活版本'}
            onClick={(e) => e.stopPropagation()}
          >
            <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
              <h3 style={{ margin: 0 }}>
                {modal.kind === 'preview' ? '预览版本' : '激活版本'} v{modal.version.version}
              </h3>
              <button
                type="button"
                className="secondary"
                disabled={modal.submitting}
                onClick={() => setModal(null)}
              >
                关闭
              </button>
            </div>
            <p className="muted" style={{ marginTop: 0 }}>
              {modal.version.theme_key}@{modal.version.version} · checksum{' '}
              <code title={modal.version.checksum}>{shortChecksum(modal.version.checksum)}</code>
            </p>
            <p className="muted">
              {modal.kind === 'preview'
                ? '仅更新 preview 槽位，不改变 active / previous。settings_data 留空时后端写入 {}。'
                : '确认激活该版本？激活前会从对象存储读回全部文件复算 checksum，不一致将拒绝操作；旧 active（含其 settings_data 快照）转入 previous，settings_data 留空时写入 {}。'}
            </p>
            <form onSubmit={submitModal}>
              <label htmlFor="theme-settings-data">settings_data（JSON 对象，可选）</label>
              <textarea
                id="theme-settings-data"
                rows={6}
                value={modal.settingsText}
                placeholder={'{"logo":"..."}'}
                onChange={(e) =>
                  setModal((cur) => (cur ? { ...cur, settingsText: e.target.value, error: null } : cur))
                }
              />
              {modal.error ? (
                <p className="error" role="alert" style={{ whiteSpace: 'pre-wrap' }}>{modal.error}</p>
              ) : null}
              <div className="row" style={{ marginTop: 12 }}>
                <button type="submit" disabled={modal.submitting}>
                  {modal.submitting ? '提交中…' : modal.kind === 'preview' ? '提交预览' : '确认激活'}
                </button>
                <button
                  type="button"
                  className="secondary"
                  disabled={modal.submitting}
                  onClick={() => setModal(null)}
                >
                  取消
                </button>
              </div>
            </form>
          </div>
        </div>
      ) : null}
    </div>
  );
}
