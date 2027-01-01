'use client';
// spec: UC-ADMIN-002
import { useCallback, useEffect, useState } from 'react';
import {
  MEDIA_ACCEPT,
  MEDIA_MAX_BYTES,
  formatBytes,
  listMediaAssets,
  mergeMediaAssets,
  uploadMediaAsset,
  validateMediaFile,
  type MediaAsset,
} from '@/lib/media';

export interface MediaPickerProps {
  open: boolean;
  onClose: () => void;
  onSelect: (asset: MediaAsset) => void;
}

// 媒体库选择器：列出媒体资产、支持上传新文件与加载更多，点击缩略图后回调 onSelect 并关闭。
export function MediaPicker({ open, onClose, onSelect }: MediaPickerProps) {
  const [assets, setAssets] = useState<MediaAsset[]>([]);
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [uploadError, setUploadError] = useState<string | null>(null);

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
    if (!open) return;
    setAssets([]);
    setNextCursor(null);
    setError(null);
    setUploadError(null);
    void loadPage(null);
  }, [open, loadPage]);

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [open, onClose]);

  if (!open) return null;

  async function handleUpload(e: React.ChangeEvent<HTMLInputElement>) {
    const file = e.target.files?.[0];
    e.target.value = '';
    if (!file) return;
    setUploadError(null);
    const precheck = validateMediaFile(file);
    if (precheck) {
      setUploadError(precheck);
      return;
    }
    setUploading(true);
    const r = await uploadMediaAsset(file);
    setUploading(false);
    if (r.status !== 201) {
      if (r.status === 401) {
        window.location.href = '/login';
        return;
      }
      setUploadError(r.error ?? '上传失败');
      return;
    }
    setAssets((prev) => mergeMediaAssets([r.data], prev));
  }

  function pick(asset: MediaAsset) {
    onSelect(asset);
    onClose();
  }

  return (
    <div
      className="modal-backdrop"
      role="presentation"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="modal" role="dialog" aria-modal="true" aria-label="从媒体库选择图片">
        <div className="row" style={{ justifyContent: 'space-between' }}>
          <h2 style={{ margin: 0, fontSize: 18 }}>从媒体库选择</h2>
          <button type="button" className="secondary" onClick={onClose}>关闭</button>
        </div>
        <div className="row" style={{ marginTop: 10 }}>
          <label className="btn" style={{ margin: 0, cursor: 'pointer' }}>
            {uploading ? '上传中…' : '上传新图片'}
            <input
              type="file"
              accept={MEDIA_ACCEPT}
              onChange={handleUpload}
              disabled={uploading}
              style={{ display: 'none' }}
            />
          </label>
          <span className="muted">支持 JPEG / PNG / WebP / GIF，单文件 ≤ {formatBytes(MEDIA_MAX_BYTES)}</span>
        </div>
        {uploadError ? <p className="error" role="alert">{uploadError}</p> : null}
        {error ? (
          <div className="row" style={{ marginTop: 10 }}>
            <span className="error" role="alert">{error}</span>
            <button type="button" className="secondary" onClick={() => void loadPage(null)}>重试</button>
          </div>
        ) : null}
        {loading ? <p className="muted">加载中…</p> : null}
        {!loading && !error && assets.length === 0 ? (
          <p className="muted">媒体库暂无图片，可先上传新文件。</p>
        ) : null}
        {assets.length > 0 ? (
          <div className="pick-grid" style={{ marginTop: 12 }}>
            {assets.map((asset) => (
              <button
                key={asset.id}
                type="button"
                className="pick-item"
                title={`${asset.filename} · ${formatBytes(asset.size_bytes)}`}
                onClick={() => pick(asset)}
              >
                <img src={asset.url} alt={asset.filename} loading="lazy" />
                <span className="media-filename">{asset.filename}</span>
              </button>
            ))}
          </div>
        ) : null}
        {nextCursor ? (
          <div style={{ marginTop: 12 }}>
            <button
              type="button"
              className="secondary"
              disabled={loadingMore}
              onClick={() => void loadPage(nextCursor)}
            >
              {loadingMore ? '加载中…' : '加载更多'}
            </button>
          </div>
        ) : null}
      </div>
    </div>
  );
}
