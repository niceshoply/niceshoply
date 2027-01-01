'use client';
// spec: UC-ADMIN-002
import { useCallback, useEffect, useRef, useState } from 'react';
import { formatDateTime } from '@/lib/format';
import {
  MEDIA_ACCEPT,
  MEDIA_MAX_BYTES,
  deleteMediaAsset,
  formatBytes,
  listMediaAssets,
  mergeMediaAssets,
  uploadMediaAsset,
  validateMediaFile,
  type MediaAsset,
} from '@/lib/media';

export default function AdminMediaPage() {
  const [assets, setAssets] = useState<MediaAsset[]>([]);
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [dragActive, setDragActive] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [uploadErrors, setUploadErrors] = useState<string[]>([]);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);

  const loadPage = useCallback(async (cursor: string | null) => {
    if (cursor) setLoadingMore(true);
    else setLoading(true);
    setError(null);
    const r = await listMediaAssets({ limit: 24, cursor });
    if (cursor) setLoadingMore(false);
    else setLoading(false);
    if (r.status === 200) {
      const items = r.data.items ?? [];
      setAssets((prev) => (cursor ? mergeMediaAssets(prev, items) : items));
      setNextCursor(r.data.next_cursor ?? null);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setError(r.error ?? '加载媒体库失败');
  }, []);

  useEffect(() => {
    void loadPage(null);
  }, [loadPage]);

  async function handleFiles(fileList: FileList | File[]) {
    const files = Array.from(fileList);
    if (files.length === 0) return;
    setNotice(null);
    setUploadErrors([]);
    const errors: string[] = [];
    const uploaded: MediaAsset[] = [];
    setUploading(true);
    for (const file of files) {
      const precheck = validateMediaFile(file);
      if (precheck) {
        errors.push(`${file.name}：${precheck}`);
        continue;
      }
      const r = await uploadMediaAsset(file);
      if (r.status === 201) {
        uploaded.push(r.data);
        continue;
      }
      if (r.status === 401) {
        window.location.href = '/login';
        setUploading(false);
        return;
      }
      errors.push(`${file.name}：${r.error ?? '上传失败'}`);
    }
    setUploading(false);
    if (uploaded.length > 0) {
      setAssets((prev) => mergeMediaAssets(uploaded, prev));
      setNotice(`已上传 ${uploaded.length} 张图片`);
    }
    if (errors.length > 0) setUploadErrors(errors);
  }

  async function copyUrl(asset: MediaAsset) {
    try {
      if (!navigator.clipboard || typeof navigator.clipboard.writeText !== 'function') {
        throw new Error('clipboard unavailable');
      }
      await navigator.clipboard.writeText(asset.url);
      setCopiedId(asset.id);
      setNotice(`已复制公开 URL：${asset.url}`);
      window.setTimeout(() => setCopiedId((cur) => (cur === asset.id ? null : cur)), 2000);
    } catch {
      setNotice(`复制失败，请手动复制：${asset.url}`);
    }
  }

  async function removeAsset(asset: MediaAsset) {
    if (!window.confirm(`确认删除「${asset.filename}」？删除后其公开 URL 将立即失效。`)) return;
    setDeletingId(asset.id);
    setNotice(null);
    const r = await deleteMediaAsset(asset.id);
    setDeletingId(null);
    if (r.status === 204) {
      setAssets((prev) => prev.filter((a) => a.id !== asset.id));
      setNotice(`已删除「${asset.filename}」`);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setError(r.error ?? '删除媒体资产失败');
  }

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h1>媒体库</h1>
        <span className="muted">共 {assets.length} 张已加载</span>
      </div>

      <div
        className={`dropzone${dragActive ? ' active' : ''}`}
        onDragOver={(e) => {
          e.preventDefault();
          setDragActive(true);
        }}
        onDragLeave={() => setDragActive(false)}
        onDrop={(e) => {
          e.preventDefault();
          setDragActive(false);
          void handleFiles(e.dataTransfer.files);
        }}
      >
        <p style={{ margin: '0 0 10px' }}>{uploading ? '上传中…' : '拖拽图片到此处，或点击下方按钮选择文件'}</p>
        <input
          ref={inputRef}
          type="file"
          accept={MEDIA_ACCEPT}
          multiple
          style={{ display: 'none' }}
          onChange={(e) => {
            const files = e.target.files;
            if (files && files.length > 0) void handleFiles(files);
            e.target.value = '';
          }}
        />
        <button type="button" disabled={uploading} onClick={() => inputRef.current?.click()}>
          选择图片上传
        </button>
        <p className="muted" style={{ margin: '8px 0 0' }}>
          仅支持 JPEG / PNG / WebP / GIF，单文件 ≤ {formatBytes(MEDIA_MAX_BYTES)}；服务端按文件内容识别类型。
        </p>
      </div>

      {uploadErrors.length > 0 ? (
        <div className="card" role="alert">
          {uploadErrors.map((msg) => (
            <p key={msg} className="error" style={{ margin: '4px 0' }}>{msg}</p>
          ))}
        </div>
      ) : null}
      {notice ? <p className="ok" role="status">{notice}</p> : null}
      {error ? (
        <div className="row" style={{ marginBottom: 12 }}>
          <span className="error" role="alert">{error}</span>
          <button type="button" className="secondary" onClick={() => void loadPage(null)}>重试</button>
        </div>
      ) : null}

      {loading ? <p className="muted">加载中…</p> : null}
      {!loading && !error && assets.length === 0 ? (
        <div className="card">
          <p className="muted" style={{ margin: 0 }}>媒体库暂无图片。拖拽图片到上方区域或点击「选择图片上传」。</p>
        </div>
      ) : null}

      {assets.length > 0 ? (
        <div className="media-grid">
          {assets.map((asset) => (
            <div className="media-card" key={asset.id}>
              <img src={asset.url} alt={asset.filename} loading="lazy" />
              <div className="media-filename" title={asset.filename}>{asset.filename}</div>
              <div className="muted">
                {formatBytes(asset.size_bytes)} · {asset.content_type}
                {asset.width && asset.height ? ` · ${asset.width}×${asset.height}` : ''}
              </div>
              <div className="muted">{formatDateTime(asset.created_at)}</div>
              <div className="row">
                <button type="button" className="secondary" onClick={() => void copyUrl(asset)}>
                  {copiedId === asset.id ? '已复制' : '复制公开 URL'}
                </button>
                <button
                  type="button"
                  className="secondary"
                  disabled={deletingId === asset.id}
                  onClick={() => void removeAsset(asset)}
                  style={{ color: 'var(--danger)' }}
                >
                  {deletingId === asset.id ? '删除中…' : '删除'}
                </button>
              </div>
            </div>
          ))}
        </div>
      ) : null}

      {nextCursor ? (
        <div style={{ marginTop: 12 }}>
          <button type="button" className="secondary" disabled={loadingMore} onClick={() => void loadPage(nextCursor)}>
            {loadingMore ? '加载中…' : '加载更多'}
          </button>
        </div>
      ) : null}
    </div>
  );
}
