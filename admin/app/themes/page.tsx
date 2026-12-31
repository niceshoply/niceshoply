'use client';
// spec: UC-ADMIN-005
import { useCallback, useEffect, useState } from 'react';
import { ThemePointerCards } from '@/components/ThemePointerCards';
import { formatDateTime } from '@/lib/format';
import { formatBytes } from '@/lib/media';
import {
  THEME_PACKAGE_MAX_BYTES,
  canRollback,
  getThemeState,
  listThemes,
  mergeThemes,
  pointerBadge,
  publishResultMessage,
  publishTheme,
  rollbackTheme,
  themeResultError,
  validateThemePackageFile,
  type ThemePointers,
  type ThemeSummary,
} from '@/lib/themes';

interface Notice {
  kind: 'ok' | 'error';
  text: string;
}

export default function AdminThemesPage() {
  const [pointers, setPointers] = useState<ThemePointers | null>(null);
  const [stateLoading, setStateLoading] = useState(true);
  const [stateError, setStateError] = useState<string | null>(null);

  const [themes, setThemes] = useState<ThemeSummary[]>([]);
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [listError, setListError] = useState<string | null>(null);

  const [notice, setNotice] = useState<Notice | null>(null);

  const [showPublish, setShowPublish] = useState(false);
  const [publishFile, setPublishFile] = useState<File | null>(null);
  const [publishError, setPublishError] = useState<string | null>(null);
  const [publishing, setPublishing] = useState(false);
  const [fileInputKey, setFileInputKey] = useState(0);

  const [rollingBack, setRollingBack] = useState(false);

  const loadState = useCallback(async () => {
    setStateLoading(true);
    setStateError(null);
    const r = await getThemeState();
    setStateLoading(false);
    if (r.status === 200) {
      setPointers(r.data);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setStateError(themeResultError(r, '加载当前主题状态失败'));
  }, []);

  const loadThemes = useCallback(async (cursor: string | null) => {
    if (cursor) setLoadingMore(true);
    else setLoading(true);
    setListError(null);
    const r = await listThemes({ limit: 20, cursor });
    if (cursor) setLoadingMore(false);
    else setLoading(false);
    if (r.status === 200) {
      const items = r.data.items ?? [];
      setThemes((prev) => (cursor ? mergeThemes(prev, items) : items));
      setNextCursor(r.data.next_cursor ?? null);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setListError(themeResultError(r, '加载主题列表失败'));
  }, []);

  useEffect(() => {
    void loadState();
    void loadThemes(null);
  }, [loadState, loadThemes]);

  async function doRollback(target?: ThemeSummary) {
    if (!canRollback(pointers)) {
      setNotice({ kind: 'error', text: '没有可回滚的上一版本（previous 槽位为空）' });
      return;
    }
    const prevRef = pointerBadge(pointers?.previous);
    const who = target ? `主题「${target.name}」` : '当前主题';
    const ok = window.confirm(
      `确认回滚${who}？将把 ${prevRef} 恢复为 active，并与当前 active 交换（旧 active 转为 previous），同时恢复 previous 的 settings_data 快照；连续回滚会在最近两个版本间交替。`,
    );
    if (!ok) return;
    setRollingBack(true);
    setNotice(null);
    const r = await rollbackTheme();
    setRollingBack(false);
    if (r.status === 200) {
      setPointers(r.data);
      setNotice({
        kind: 'ok',
        text: r.data.active ? `已回滚：当前生效 ${pointerBadge(r.data.active)}` : '回滚完成',
      });
      await Promise.all([loadState(), loadThemes(null)]);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setNotice({ kind: 'error', text: themeResultError(r, '回滚失败') });
  }

  function selectPublishFile(file: File | null) {
    setPublishError(null);
    setPublishFile(file);
    if (!file) return;
    const precheck = validateThemePackageFile(file);
    if (precheck) setPublishError(precheck);
  }

  function resetPublishForm() {
    setPublishFile(null);
    setPublishError(null);
    setFileInputKey((k) => k + 1);
  }

  async function submitPublish(e: React.FormEvent) {
    e.preventDefault();
    setPublishError(null);
    if (!publishFile) {
      setPublishError('请选择要上传的主题 ZIP 包（文件不能为空）');
      return;
    }
    const precheck = validateThemePackageFile(publishFile);
    if (precheck) {
      setPublishError(precheck);
      return;
    }
    setPublishing(true);
    const r = await publishTheme(publishFile);
    setPublishing(false);
    if (r.status === 201 || r.status === 200) {
      setNotice({ kind: 'ok', text: publishResultMessage(r.status, r.data) });
      setShowPublish(false);
      resetPublishForm();
      await Promise.all([loadThemes(null), loadState()]);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setPublishError(themeResultError(r, '发布主题版本失败'));
  }

  const canRollbackNow = canRollback(pointers);
  const rollbackHint = canRollbackNow
    ? '交换 active 与 previous 并恢复上一版本配置快照'
    : '没有可回滚的上一版本（previous 槽位为空）';

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h1>主题</h1>
        <button
          type="button"
          onClick={() => {
            setShowPublish((v) => !v);
            setPublishError(null);
          }}
        >
          {showPublish ? '收起发布' : '发布主题版本'}
        </button>
      </div>

      {notice ? (
        <p className={notice.kind === 'ok' ? 'ok' : 'error'} role="status">{notice.text}</p>
      ) : null}

      {showPublish ? (
        <form className="card" onSubmit={submitPublish}>
          <h3 style={{ marginTop: 0 }}>发布主题版本</h3>
          <p className="muted" style={{ marginTop: 0 }}>
            上传主题 ZIP 包（≤ {formatBytes(THEME_PACKAGE_MAX_BYTES)} / 15 MiB）：支持 theme-kit 产物 ZIP
            或普通主题 ZIP（根目录含 theme.json）。同主题同版本且 checksum 相同会幂等返回已有版本；
            同版本内容不同需先提升版本号。
          </p>
          <label htmlFor="theme-package-file">主题包（.zip）</label>
          <input
            key={fileInputKey}
            id="theme-package-file"
            type="file"
            accept=".zip,application/zip"
            onChange={(e) => selectPublishFile(e.target.files?.[0] ?? null)}
          />
          {publishFile ? (
            <p className="muted" style={{ margin: '6px 0 0' }}>
              已选择：{publishFile.name}（{formatBytes(publishFile.size)}）
            </p>
          ) : null}
          {publishError ? (
            <p className="error" role="alert" style={{ whiteSpace: 'pre-wrap' }}>{publishError}</p>
          ) : null}
          <div className="row" style={{ marginTop: 12 }}>
            <button type="submit" disabled={publishing || !publishFile}>
              {publishing ? '发布中…' : '发布'}
            </button>
            <button
              type="button"
              className="secondary"
              onClick={() => {
                setShowPublish(false);
                resetPublishForm();
              }}
            >
              取消
            </button>
          </div>
        </form>
      ) : null}

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
          <h3 style={{ margin: 0 }}>当前状态</h3>
          <div className="row">
            <button
              type="button"
              className="secondary"
              disabled={rollingBack || !canRollbackNow}
              title={rollbackHint}
              onClick={() => void doRollback()}
            >
              {rollingBack ? '回滚中…' : '回滚到上一版本'}
            </button>
            <button type="button" className="secondary" onClick={() => void loadState()}>刷新状态</button>
          </div>
        </div>
        {!stateLoading && !stateError && !canRollbackNow ? (
          <p className="muted" style={{ marginTop: 0 }}>
            当前没有可回滚的上一版本（previous 未设置）：首次激活新版本后，旧 active 才会进入 previous 槽位。
          </p>
        ) : null}
        {stateError ? (
          <div className="row" style={{ marginBottom: 8 }}>
            <span className="error" role="alert">{stateError}</span>
            <button type="button" className="secondary" onClick={() => void loadState()}>重试</button>
          </div>
        ) : null}
        {stateLoading && !pointers ? <p className="muted">加载中…</p> : null}
        <ThemePointerCards pointers={pointers} />
      </div>

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 10 }}>
          <h3 style={{ margin: 0 }}>主题列表</h3>
          <span className="muted">已加载 {themes.length} 个主题</span>
        </div>

        {listError ? (
          <div className="row" style={{ marginBottom: 10 }}>
            <span className="error" role="alert">{listError}</span>
            <button type="button" className="secondary" onClick={() => void loadThemes(null)}>重试</button>
          </div>
        ) : null}

        <table>
          <thead>
            <tr>
              <th>主题</th>
              <th>供应商</th>
              <th>槽位徽标</th>
              <th>版本数</th>
              <th>更新时间</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {themes.map((t) => (
              <tr key={t.id}>
                <td>
                  <strong>{t.name}</strong>
                  <div className="muted"><code>{t.theme_key}</code></div>
                </td>
                <td>{t.vendor || '—'}</td>
                <td>
                  <div className="row">
                    {t.active_version ? <span className="badge">active v{t.active_version}</span> : null}
                    {t.previous_version ? <span className="badge badge-info">previous v{t.previous_version}</span> : null}
                    {t.preview_version ? <span className="badge badge-warn">preview v{t.preview_version}</span> : null}
                    {!t.active_version && !t.previous_version && !t.preview_version ? (
                      <span className="muted">未设置</span>
                    ) : null}
                  </div>
                </td>
                <td>{t.version_count}</td>
                <td className="muted">{formatDateTime(t.updated_at)}</td>
                <td>
                  <div className="row">
                    <a href={`/themes/${t.id}`}>查看详情</a>
                    <button
                      type="button"
                      className="secondary"
                      disabled={rollingBack || !canRollbackNow}
                      title={rollbackHint}
                      onClick={() => void doRollback(t)}
                    >
                      {rollingBack ? '回滚中…' : '回滚到上一版本'}
                    </button>
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {loading ? <p className="muted">加载中…</p> : null}
        {!loading && !listError && themes.length === 0 ? (
          <p className="muted" style={{ marginBottom: 0 }}>
            暂无主题。点击「发布主题版本」上传主题 ZIP 包发布第一个版本。
          </p>
        ) : null}
        {nextCursor ? (
          <div style={{ marginTop: 12 }}>
            <button
              type="button"
              className="secondary"
              disabled={loadingMore}
              onClick={() => void loadThemes(nextCursor)}
            >
              {loadingMore ? '加载中…' : '加载更多'}
            </button>
          </div>
        ) : null}
      </div>
    </div>
  );
}
