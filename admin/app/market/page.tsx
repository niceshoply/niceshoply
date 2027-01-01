'use client';
// spec: UC-ADMIN-006
// 应用市场（Market）浏览页：type 筛选 / 关键词搜索 / 游标加载更多 / 空态·错误态·加载态；
// 主题条目直接「安装主题」（POST /api/admin/v1/themes/market，不自动激活）；
// 插件条目「安装扩展」跳转 /extensions?market_listing_id=…&market_version=… 由扩展页预填 market 来源表单。
import { useCallback, useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import type { ApiResult } from '@/lib/api';
import { formatDateTime } from '@/lib/format';
import {
  MARKET_LISTINGS_PAGE_SIZE,
  MARKET_SEARCH_MAX_LENGTH,
  buildExtensionMarketLink,
  installThemeFromMarket,
  isMarketListingType,
  listMarketListings,
  marketListingTypeBadgeClass,
  marketListingTypeLabel,
  marketResultError,
  mergeMarketListings,
  themeMarketInstallMessage,
  validateMarketSearchText,
  validateThemeMarketInstall,
  type MarketListing,
  type MarketListingList,
  type MarketListingType,
} from '@/lib/market';

interface Notice {
  kind: 'ok' | 'error';
  text: string;
  href?: string;
  linkLabel?: string;
}

interface ThemeInstallState {
  listing: MarketListing;
  version: string;
  error: string | null;
  submitting: boolean;
}

function ModalShell({ title, onClose, children }: { title: string; onClose: () => void; children: ReactNode }) {
  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div
        className="modal"
        role="dialog"
        aria-modal="true"
        aria-label={title}
        onClick={(e) => e.stopPropagation()}
      >
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
          <h3 style={{ margin: 0 }}>{title}</h3>
          <button type="button" className="secondary" onClick={onClose}>
            关闭
          </button>
        </div>
        {children}
      </div>
    </div>
  );
}

function dash(v: string | null | undefined): string {
  return v && v.trim() !== '' ? v : '—';
}

export default function AdminMarketPage() {
  const [typeFilter, setTypeFilter] = useState<'' | MarketListingType>('');
  const [searchInput, setSearchInput] = useState('');
  const [searchError, setSearchError] = useState<string | null>(null);
  const [q, setQ] = useState('');
  const [items, setItems] = useState<MarketListing[]>([]);
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<Notice | null>(null);
  const [themeInstall, setThemeInstall] = useState<ThemeInstallState | null>(null);

  // 支持 /market?type=theme（从「主题」页入口进入时预选类型）；仅在客户端读取，避免静态预渲染不一致。
  useEffect(() => {
    const fromUrl = new URLSearchParams(window.location.search).get('type');
    if (isMarketListingType(fromUrl)) setTypeFilter(fromUrl);
  }, []);

  const loadPage = useCallback(async (cursor: string | null, type: '' | MarketListingType, keyword: string) => {
    if (cursor) setLoadingMore(true);
    else setLoading(true);
    setError(null);
    let r: ApiResult<MarketListingList>;
    try {
      r = await listMarketListings({ type, q: keyword, limit: MARKET_LISTINGS_PAGE_SIZE, cursor });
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
      setItems((prev) => (cursor ? mergeMarketListings(prev, incoming) : incoming));
      setNextCursor(r.data.next_cursor ?? null);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setError(marketResultError(r, '加载应用市场条目失败'));
  }, []);

  useEffect(() => {
    void loadPage(null, typeFilter, q);
  }, [loadPage, typeFilter, q]);

  // Escape 关闭主题安装弹层
  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      if (e.key === 'Escape') setThemeInstall(null);
    }
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);

  function changeType(next: '' | MarketListingType) {
    setTypeFilter(next);
    setItems([]);
    setNextCursor(null);
    setLoading(true);
  }

  function submitSearch(e: React.FormEvent) {
    e.preventDefault();
    const text = searchInput.trim();
    const err = validateMarketSearchText(text);
    if (err) {
      setSearchError(err);
      return;
    }
    setSearchError(null);
    if (text === q) {
      void loadPage(null, typeFilter, text);
      return;
    }
    setItems([]);
    setNextCursor(null);
    setLoading(true);
    setQ(text);
  }

  function clearSearch() {
    setSearchInput('');
    setSearchError(null);
    if (q !== '') {
      setItems([]);
      setNextCursor(null);
      setLoading(true);
      setQ('');
    }
  }

  function openThemeInstall(listing: MarketListing) {
    setNotice(null);
    setThemeInstall({ listing, version: listing.latest_version ?? '', error: null, submitting: false });
  }

  async function submitThemeInstall(e: React.FormEvent) {
    e.preventDefault();
    if (!themeInstall || themeInstall.submitting) return;
    const pre = validateThemeMarketInstall(themeInstall.listing.id, themeInstall.version);
    if (pre) {
      setThemeInstall({ ...themeInstall, error: pre });
      return;
    }
    const listing = themeInstall.listing;
    const version = themeInstall.version;
    setThemeInstall({ ...themeInstall, submitting: true, error: null });
    try {
      const r = await installThemeFromMarket(listing.id, version);
      if (r.status === 201 || r.status === 200) {
        setThemeInstall(null);
        setNotice({
          kind: 'ok',
          text: themeMarketInstallMessage(r.status, r.data),
          href: r.data && r.data.theme_id ? `/themes/${r.data.theme_id}` : '/themes',
          linkLabel: '前往主题详情预览/激活',
        });
        return;
      }
      if (r.status === 401) {
        window.location.href = '/login';
        return;
      }
      const msg = marketResultError(r, '从应用市场安装主题失败');
      setThemeInstall((prev) => (prev ? { ...prev, submitting: false, error: msg } : prev));
    } catch {
      setThemeInstall((prev) => (prev ? { ...prev, submitting: false, error: '无法连接 API' } : prev));
    }
  }

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h1>应用市场</h1>
        <div className="row">
          <a href="/themes">主题</a>
          <a href="/extensions">扩展</a>
        </div>
      </div>

      <p className="muted" style={{ marginTop: 0 }}>
        浏览 Market 已发布条目（服务端只读代理 <code>GET /api/admin/v1/market/listings</code>，需要 extensions:manage 或 themes:manage）。
        主题条目可直接「安装主题」（<strong>不会自动激活</strong>）；插件条目「安装扩展」会跳转到「扩展」页并预填
        market_listing_id / market_version。Market 未配置或不可达时返回 503 MARKET_UNAVAILABLE，本地安装与交易不受影响。
      </p>

      <div className="card">
        <form className="row" onSubmit={submitSearch} style={{ marginBottom: 10 }}>
          <label htmlFor="market-type" style={{ margin: 0 }}>
            类型
          </label>
          <select
            id="market-type"
            aria-label="按条目类型筛选"
            value={typeFilter}
            onChange={(e) => changeType(e.target.value as '' | MarketListingType)}
          >
            <option value="">全部类型</option>
            <option value="plugin">插件（plugin）</option>
            <option value="theme">主题（theme）</option>
          </select>
          <label htmlFor="market-q" style={{ margin: 0 }}>
            关键词
          </label>
          <input
            id="market-q"
            aria-label="搜索应用市场条目"
            style={{ flex: 1, minWidth: 200 }}
            maxLength={MARKET_SEARCH_MAX_LENGTH}
            value={searchInput}
            onChange={(e) => {
              setSearchInput(e.target.value);
              setSearchError(null);
            }}
            placeholder="名称 / 摘要 / 标识符（≤ 200 字符）"
          />
          <button type="submit">搜索</button>
          {q || searchInput ? (
            <button type="button" className="secondary" onClick={clearSearch}>
              清空
            </button>
          ) : null}
          <span className="muted">已加载 {items.length} 个条目</span>
        </form>
        {searchError ? (
          <p className="error" role="alert" style={{ marginTop: 0 }}>
            {searchError}
          </p>
        ) : null}

        {notice ? (
          <p className={notice.kind === 'ok' ? 'ok' : 'error'} role="status" style={{ whiteSpace: 'pre-wrap' }}>
            {notice.text}
            {notice.href ? (
              <>
                {' '}
                <a href={notice.href}>{notice.linkLabel ?? '查看'}</a>
              </>
            ) : null}
          </p>
        ) : null}

        {error ? (
          <div className="row" style={{ marginBottom: 10 }}>
            <span className="error" role="alert">
              {error}
            </span>
            <button type="button" className="secondary" onClick={() => void loadPage(null, typeFilter, q)}>
              重试
            </button>
          </div>
        ) : null}

        <table>
          <thead>
            <tr>
              <th>条目</th>
              <th>类型</th>
              <th>开发者</th>
              <th>最新版本</th>
              <th>兼容范围</th>
              <th>许可</th>
              <th>更新时间</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {items.map((item) => (
              <tr key={item.id}>
                <td>
                  <strong>{item.name}</strong>
                  <div className="muted">
                    <code>{item.identifier}</code>
                  </div>
                  {item.summary ? <div className="muted">{item.summary}</div> : null}
                  <div className="muted">
                    ID：<code>{item.id}</code>
                    {item.category ? ` · ${item.category}` : ''}
                  </div>
                </td>
                <td>
                  <span className={marketListingTypeBadgeClass(item.type)}>{marketListingTypeLabel(item.type)}</span>
                </td>
                <td>{item.developer && item.developer.name ? item.developer.name : '—'}</td>
                <td>{item.latest_version ? <code>v{item.latest_version}</code> : <span className="muted">—</span>}</td>
                <td className="muted">{dash(item.compat_range)}</td>
                <td className="muted">{dash(item.license)}</td>
                <td className="muted">{formatDateTime(item.updated_at)}</td>
                <td>
                  {item.type === 'theme' ? (
                    <button type="button" onClick={() => openThemeInstall(item)}>
                      安装主题
                    </button>
                  ) : item.type === 'plugin' ? (
                    <a className="btn" href={buildExtensionMarketLink(item.id, item.latest_version)}>
                      安装扩展
                    </a>
                  ) : (
                    <span className="muted">—</span>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>

        {loading ? <p className="muted">加载中…</p> : null}
        {!loading && !error && items.length === 0 ? (
          <p className="muted" style={{ marginBottom: 0 }}>
            {q
              ? `没有匹配「${q}」的应用市场条目。`
              : typeFilter
                ? `「${marketListingTypeLabel(typeFilter)}」下暂无已发布条目。`
                : '应用市场暂无已发布条目。'}
          </p>
        ) : null}
        {nextCursor ? (
          <div style={{ marginTop: 12 }}>
            <button
              type="button"
              className="secondary"
              disabled={loadingMore}
              onClick={() => void loadPage(nextCursor, typeFilter, q)}
            >
              {loadingMore ? '加载中…' : '加载更多'}
            </button>
          </div>
        ) : null}
      </div>

      {themeInstall ? (
        <ModalShell
          title={`安装主题 — ${themeInstall.listing.name}`}
          onClose={() => {
            if (!themeInstall.submitting) setThemeInstall(null);
          }}
        >
          <p className="muted" style={{ marginTop: 0 }}>
            条目 <code>{themeInstall.listing.identifier}</code>（ID <code>{themeInstall.listing.id}</code>）。
            <code>POST /api/admin/v1/themes/market</code> 会从 Market 下载主题 ZIP 并校验 checksum 后写入主题版本库；
            <strong>不会自动激活</strong>，安装后请在主题详情页预览或激活。同一版本同内容幂等返回 200，同版本不同内容返回 409
            CONFLICT_DUPLICATE。
          </p>
          <form onSubmit={submitThemeInstall}>
            <label htmlFor="market-theme-version">版本号（version，必填 SemVer）</label>
            <input
              id="market-theme-version"
              style={{ width: '100%', maxWidth: 320 }}
              value={themeInstall.version}
              disabled={themeInstall.submitting}
              onChange={(e) => setThemeInstall({ ...themeInstall, version: e.target.value, error: null })}
              placeholder="1.0.0"
            />
            {themeInstall.listing.latest_version ? (
              <p className="muted" style={{ margin: '4px 0 0' }}>
                Market 最新版本：<code>v{themeInstall.listing.latest_version}</code>（契约要求显式指定要安装的版本）。
              </p>
            ) : (
              <p className="muted" style={{ margin: '4px 0 0' }}>
                该条目未提供 latest_version，请手动填写要安装的已发布版本号。
              </p>
            )}
            {themeInstall.error ? (
              <p className="error" role="alert" style={{ whiteSpace: 'pre-wrap' }}>
                {themeInstall.error}
              </p>
            ) : null}
            <div className="row" style={{ marginTop: 12 }}>
              <button type="submit" disabled={themeInstall.submitting}>
                {themeInstall.submitting ? '安装中…' : '确认安装'}
              </button>
              <button
                type="button"
                className="secondary"
                disabled={themeInstall.submitting}
                onClick={() => setThemeInstall(null)}
              >
                取消
              </button>
            </div>
          </form>
        </ModalShell>
      ) : null}
    </div>
  );
}
