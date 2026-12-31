'use client';
// spec: UC-ADMIN-001
import { useCallback, useEffect, useState } from 'react';
import { MediaPicker } from '@/components/MediaPicker';
import { formatDateTime } from '@/lib/format';
import {
  brandErrorMessage,
  brandStatusLabel,
  buildBrandCreatePayload,
  createBrand,
  deleteBrand,
  emptyBrandDraft,
  listBrands,
  mergeBrands,
  validateBrandDraft,
  type Brand,
  type BrandDraft,
  type BrandStatus,
} from '@/lib/brands';

export default function AdminBrandsPage() {
  const [brands, setBrands] = useState<Brand[]>([]);
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [statusFilter, setStatusFilter] = useState<'' | BrandStatus>('');
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<{ kind: 'ok' | 'error'; text: string } | null>(null);
  const [showCreate, setShowCreate] = useState(false);
  const [draft, setDraft] = useState<BrandDraft>(emptyBrandDraft);
  const [formError, setFormError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [deletingId, setDeletingId] = useState<string | null>(null);

  const loadPage = useCallback(async (cursor: string | null, status: '' | BrandStatus) => {
    if (cursor) setLoadingMore(true);
    else setLoading(true);
    setError(null);
    const r = await listBrands({ status, limit: 20, cursor });
    if (cursor) setLoadingMore(false);
    else setLoading(false);
    if (r.status === 200) {
      const items = r.data.items ?? [];
      setBrands((prev) => (cursor ? mergeBrands(prev, items) : items));
      setNextCursor(r.data.next_cursor ?? null);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setError(brandErrorMessage(r, '加载品牌列表失败'));
  }, []);

  useEffect(() => {
    void loadPage(null, statusFilter);
  }, [loadPage, statusFilter]);

  function updateDraft<K extends keyof BrandDraft>(key: K, value: BrandDraft[K]) {
    setDraft((d) => ({ ...d, [key]: value }));
  }

  async function submitCreate(e: React.FormEvent) {
    e.preventDefault();
    setFormError(null);
    const precheck = validateBrandDraft(draft);
    if (precheck) {
      setFormError(precheck);
      return;
    }
    setSubmitting(true);
    const r = await createBrand(buildBrandCreatePayload(draft));
    setSubmitting(false);
    if (r.status === 201) {
      setNotice({ kind: 'ok', text: `品牌「${r.data.name}」已创建` });
      setDraft(emptyBrandDraft());
      setShowCreate(false);
      await loadPage(null, statusFilter);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setFormError(brandErrorMessage(r, '创建品牌失败'));
  }

  async function removeBrand(brand: Brand) {
    if (!window.confirm(`确认删除品牌「${brand.name}」？删除后不可恢复；仍被商品引用的品牌无法删除。`)) return;
    setDeletingId(brand.id);
    setNotice(null);
    const r = await deleteBrand(brand.id);
    setDeletingId(null);
    if (r.status === 204) {
      setBrands((prev) => prev.filter((b) => b.id !== brand.id));
      setNotice({ kind: 'ok', text: `品牌「${brand.name}」已删除` });
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setNotice({ kind: 'error', text: brandErrorMessage(r, '删除品牌失败') });
  }

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h1>品牌</h1>
        <button
          type="button"
          onClick={() => {
            setShowCreate((v) => !v);
            setFormError(null);
          }}
        >
          {showCreate ? '收起' : '新建品牌'}
        </button>
      </div>

      {notice ? (
        <p className={notice.kind === 'ok' ? 'ok' : 'error'} role="status">{notice.text}</p>
      ) : null}

      {showCreate ? (
        <form className="card" onSubmit={submitCreate}>
          <h3 style={{ marginTop: 0 }}>新建品牌</h3>
          <div className="row">
            <div>
              <label>Handle（小写字母/数字/连字符）</label>
              <input
                required
                value={draft.handle}
                onChange={(e) => updateDraft('handle', e.target.value)}
                pattern="[a-z0-9]+(-[a-z0-9]+)*"
                maxLength={120}
                placeholder="acme"
              />
            </div>
            <div>
              <label>名称</label>
              <input
                required
                value={draft.name}
                onChange={(e) => updateDraft('name', e.target.value)}
                maxLength={120}
                placeholder="Acme"
              />
            </div>
            <div>
              <label>状态</label>
              <select value={draft.status} onChange={(e) => updateDraft('status', e.target.value as BrandStatus)}>
                <option value="active">公开（active）</option>
                <option value="hidden">隐藏（hidden）</option>
              </select>
            </div>
          </div>
          <label>描述</label>
          <textarea rows={3} maxLength={2000} value={draft.description} onChange={(e) => updateDraft('description', e.target.value)} />
          <label>Logo 地址（http(s):// 或 / 开头，可留空）</label>
          <div className="row">
            <input
              style={{ flex: 1, minWidth: 260 }}
              maxLength={500}
              value={draft.logo_url}
              onChange={(e) => updateDraft('logo_url', e.target.value)}
              placeholder="https://... 或 /media/..."
            />
            <button type="button" className="secondary" onClick={() => setPickerOpen(true)}>从媒体库选择</button>
          </div>
          {draft.logo_url.trim() ? (
            <div style={{ marginTop: 8 }}>
              <img className="logo-preview" src={draft.logo_url.trim()} alt="Logo 预览" />
            </div>
          ) : null}
          <div className="row">
            <div style={{ flex: 1, minWidth: 260 }}>
              <label>SEO 标题（可选）</label>
              <input
                style={{ width: '100%' }}
                maxLength={200}
                value={draft.seo_title}
                onChange={(e) => updateDraft('seo_title', e.target.value)}
              />
            </div>
            <div style={{ flex: 1, minWidth: 260 }}>
              <label>SEO 描述（可选）</label>
              <input
                style={{ width: '100%' }}
                maxLength={500}
                value={draft.seo_description}
                onChange={(e) => updateDraft('seo_description', e.target.value)}
              />
            </div>
          </div>
          {formError ? <p className="error" role="alert">{formError}</p> : null}
          <div className="row" style={{ marginTop: 12 }}>
            <button type="submit" disabled={submitting}>{submitting ? '创建中…' : '创建品牌'}</button>
            <button
              type="button"
              className="secondary"
              onClick={() => {
                setShowCreate(false);
                setDraft(emptyBrandDraft());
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
          <div className="row">
            <label htmlFor="brand-status-filter" style={{ margin: 0 }}>状态筛选</label>
            <select
              id="brand-status-filter"
              aria-label="按状态筛选品牌"
              value={statusFilter}
              onChange={(e) => {
                setStatusFilter(e.target.value as '' | BrandStatus);
                setBrands([]);
                setNextCursor(null);
                setLoading(true);
              }}
            >
              <option value="">全部状态</option>
              <option value="active">公开（active）</option>
              <option value="hidden">隐藏（hidden）</option>
            </select>
          </div>
          <span className="muted">已加载 {brands.length} 个品牌</span>
        </div>

        {error ? (
          <div className="row" style={{ marginBottom: 10 }}>
            <span className="error" role="alert">{error}</span>
            <button type="button" className="secondary" onClick={() => void loadPage(null, statusFilter)}>重试</button>
          </div>
        ) : null}

        <table>
          <thead>
            <tr>
              <th>Logo</th>
              <th>名称</th>
              <th>Handle</th>
              <th>状态</th>
              <th>更新时间</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {brands.map((brand) => (
              <tr key={brand.id}>
                <td>
                  {brand.logo_url ? (
                    <img className="thumb" src={brand.logo_url} alt={`${brand.name} Logo`} />
                  ) : (
                    <span className="muted">—</span>
                  )}
                </td>
                <td><a href={`/brands/${brand.id}`}>{brand.name}</a></td>
                <td><code>{brand.handle}</code></td>
                <td>
                  <span className={brand.status === 'hidden' ? 'badge badge-muted' : 'badge'}>
                    {brandStatusLabel(brand.status)}
                  </span>
                </td>
                <td className="muted">{formatDateTime(brand.updated_at)}</td>
                <td>
                  <div className="row">
                    <a href={`/brands/${brand.id}`}>编辑</a>
                    <button
                      type="button"
                      className="secondary"
                      disabled={deletingId === brand.id}
                      onClick={() => void removeBrand(brand)}
                      style={{ color: 'var(--danger)' }}
                    >
                      {deletingId === brand.id ? '删除中…' : '删除'}
                    </button>
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {loading ? <p className="muted">加载中…</p> : null}
        {!loading && !error && brands.length === 0 ? (
          <p className="muted" style={{ marginBottom: 0 }}>
            {statusFilter ? '该状态下暂无品牌。' : '暂无品牌。点击「新建品牌」创建第一个品牌。'}
          </p>
        ) : null}
        {nextCursor ? (
          <div style={{ marginTop: 12 }}>
            <button
              type="button"
              className="secondary"
              disabled={loadingMore}
              onClick={() => void loadPage(nextCursor, statusFilter)}
            >
              {loadingMore ? '加载中…' : '加载更多'}
            </button>
          </div>
        ) : null}
      </div>

      <MediaPicker
        open={pickerOpen}
        onClose={() => setPickerOpen(false)}
        onSelect={(asset) => updateDraft('logo_url', asset.url)}
      />
    </div>
  );
}
