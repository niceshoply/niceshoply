'use client';
// spec: UC-ADMIN-001
import { useCallback, useEffect, useState } from 'react';
import { useParams } from 'next/navigation';
import { MediaPicker } from '@/components/MediaPicker';
import { formatDateTime } from '@/lib/format';
import {
  brandErrorMessage,
  brandStatusLabel,
  brandToDraft,
  buildBrandPatch,
  deleteBrand,
  emptyBrandDraft,
  getBrand,
  hasBrandPatch,
  updateBrand,
  validateBrandDraft,
  type Brand,
  type BrandDraft,
  type BrandStatus,
} from '@/lib/brands';

export default function AdminBrandDetailPage() {
  const params = useParams<{ id: string }>();
  const id = params?.id ?? '';
  const [brand, setBrand] = useState<Brand | null>(null);
  const [draft, setDraft] = useState<BrandDraft>(emptyBrandDraft);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const [notice, setNotice] = useState<{ kind: 'ok' | 'error'; text: string } | null>(null);
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [pickerOpen, setPickerOpen] = useState(false);

  const load = useCallback(async () => {
    if (!id) {
      setLoading(false);
      setLoadError('缺少品牌 ID');
      return;
    }
    setLoading(true);
    setLoadError(null);
    const r = await getBrand(id);
    setLoading(false);
    if (r.status === 200) {
      setBrand(r.data);
      setDraft(brandToDraft(r.data));
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    if (r.status === 404) {
      setLoadError('品牌不存在或已被删除');
      return;
    }
    setLoadError(brandErrorMessage(r, '加载品牌详情失败'));
  }, [id]);

  useEffect(() => {
    void load();
  }, [load]);

  function updateDraft<K extends keyof BrandDraft>(key: K, value: BrandDraft[K]) {
    setDraft((d) => ({ ...d, [key]: value }));
  }

  async function save(e: React.FormEvent) {
    e.preventDefault();
    if (!brand) return;
    setFormError(null);
    setNotice(null);
    const precheck = validateBrandDraft(draft);
    if (precheck) {
      setFormError(precheck);
      return;
    }
    const patch = buildBrandPatch(brand, draft);
    if (!hasBrandPatch(patch)) {
      setNotice({ kind: 'ok', text: '没有需要保存的变更' });
      return;
    }
    setSaving(true);
    const r = await updateBrand(brand.id, patch);
    setSaving(false);
    if (r.status === 200) {
      setBrand(r.data);
      setDraft(brandToDraft(r.data));
      setNotice({ kind: 'ok', text: '品牌已保存' });
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setFormError(brandErrorMessage(r, '保存品牌失败'));
  }

  async function remove() {
    if (!brand) return;
    if (!window.confirm(`确认删除品牌「${brand.name}」？删除后不可恢复；仍被商品引用的品牌无法删除。`)) return;
    setDeleting(true);
    setNotice(null);
    const r = await deleteBrand(brand.id);
    setDeleting(false);
    if (r.status === 204) {
      window.location.href = '/brands';
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setNotice({ kind: 'error', text: brandErrorMessage(r, '删除品牌失败') });
  }

  if (loading) {
    return (
      <div>
        <p className="muted"><a href="/brands">← 返回品牌列表</a></p>
        <h1>品牌详情</h1>
        <p className="muted">加载中…</p>
      </div>
    );
  }

  if (loadError || !brand) {
    return (
      <div>
        <p className="muted"><a href="/brands">← 返回品牌列表</a></p>
        <h1>品牌详情</h1>
        <div className="card">
          <p className="error" role="alert">{loadError ?? '品牌不存在或已被删除'}</p>
          <button type="button" className="secondary" onClick={() => void load()}>重试</button>
        </div>
      </div>
    );
  }

  return (
    <div>
      <p className="muted"><a href="/brands">← 返回品牌列表</a></p>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h1>{brand.name}</h1>
        <span className={brand.status === 'hidden' ? 'badge badge-muted' : 'badge'}>{brandStatusLabel(brand.status)}</span>
      </div>

      <div className="card">
        <div className="row" style={{ gap: 24 }}>
          <div><div className="muted">品牌 ID</div><code>{brand.id}</code></div>
          <div><div className="muted">Handle</div><code>{brand.handle}</code></div>
          <div><div className="muted">创建时间</div>{formatDateTime(brand.created_at)}</div>
          <div><div className="muted">更新时间</div>{formatDateTime(brand.updated_at)}</div>
        </div>
      </div>

      {notice ? (
        <p className={notice.kind === 'ok' ? 'ok' : 'error'} role="status">{notice.text}</p>
      ) : null}

      <form className="card" onSubmit={save}>
        <h3 style={{ marginTop: 0 }}>编辑品牌</h3>
        <div className="row">
          <div>
            <label>Handle（小写字母/数字/连字符）</label>
            <input
              required
              value={draft.handle}
              onChange={(e) => updateDraft('handle', e.target.value)}
              pattern="[a-z0-9]+(-[a-z0-9]+)*"
              maxLength={120}
            />
          </div>
          <div>
            <label>名称</label>
            <input
              required
              value={draft.name}
              onChange={(e) => updateDraft('name', e.target.value)}
              maxLength={120}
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

        <label>描述（清空后保存将清除该字段）</label>
        <textarea rows={4} maxLength={2000} value={draft.description} onChange={(e) => updateDraft('description', e.target.value)} />

        <label>Logo 地址（http(s):// 或 / 开头，可留空）</label>
        <div className="row">
          <input
            style={{ flex: 1, minWidth: 260 }}
            maxLength={500}
            value={draft.logo_url}
            onChange={(e) => updateDraft('logo_url', e.target.value)}
            placeholder="https://... 或 /media/..."
          />
          <button type="button" className="secondary" onClick={() => setPickerOpen(true)}>从媒体库选择 Logo</button>
          <button type="button" className="secondary" onClick={() => updateDraft('logo_url', '')} disabled={!draft.logo_url}>
            清除
          </button>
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
          <button type="submit" disabled={saving}>{saving ? '保存中…' : '保存修改'}</button>
          <button
            type="button"
            className="secondary"
            onClick={() => {
              setDraft(brandToDraft(brand));
              setFormError(null);
              setNotice(null);
            }}
          >
            重置
          </button>
          <span style={{ flex: 1 }} />
          <button
            type="button"
            className="secondary"
            disabled={deleting}
            onClick={() => void remove()}
            style={{ color: 'var(--danger)' }}
          >
            {deleting ? '删除中…' : '删除品牌'}
          </button>
        </div>
      </form>

      <MediaPicker
        open={pickerOpen}
        onClose={() => setPickerOpen(false)}
        onSelect={(asset) => updateDraft('logo_url', asset.url)}
      />
    </div>
  );
}
