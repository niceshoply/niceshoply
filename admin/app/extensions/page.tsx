'use client';
// spec: UC-ADMIN-003, UC-ADMIN-004, UC-ADMIN-006
import { Suspense, useCallback, useEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { useSearchParams } from 'next/navigation';
import { ExtensionPackageForm } from '@/components/ExtensionPackageForm';
import type { ApiResult } from '@/lib/api';
import { formatDateTime } from '@/lib/format';
import { parseMarketInstallQuery } from '@/lib/market';
import {
  EXTENSION_STATUSES,
  authorizeExtensionOAuth,
  availableActions,
  buildInstallRequest,
  buildOAuthAuthorizeRequest,
  buildPackageRequest,
  buildRollbackRequest,
  dataDispositionLabel,
  disableExtension,
  emptyPackageDraft,
  enableExtension,
  extensionActionLabel,
  extensionResultError,
  extensionStatusBadgeClass,
  extensionStatusLabel,
  generateCodeVerifier,
  generateOAuthState,
  installExtension,
  installExtensionPackage,
  listExtensionVersions,
  listExtensionWebhooks,
  listExtensions,
  mergeExtensionVersions,
  mergeExtensions,
  parseManifestText,
  pkceChallengeS256,
  rollbackExtension,
  runtimeTypeBadgeClass,
  runtimeTypeLabel,
  signatureStatusBadgeClass,
  signatureStatusLabel,
  sourceTypeLabel,
  uninstallExtension,
  upgradeExtension,
  uploadExtensionPackage,
  validateExtensionPackageFile,
  validateGrantedSelection,
  validateOAuthDraft,
  validatePackageDraft,
  versionStatusBadgeClass,
  versionStatusLabel,
  type ExtensionAction,
  type ExtensionInstallation,
  type ExtensionInstallationList,
  type ExtensionPackageResult,
  type ExtensionStatus,
  type ExtensionVersion,
  type ExtensionWebhook,
  type OAuthAuthorizeResponse,
  type OAuthDraft,
  type PackageSourceDraft,
  type ParsedManifest,
} from '@/lib/extensions';

interface Notice {
  kind: 'ok' | 'error';
  text: string;
}

interface BusyState {
  id: string;
  action: ExtensionAction;
}

interface WebhooksState {
  target: ExtensionInstallation;
  loading: boolean;
  error: string | null;
  items: ExtensionWebhook[];
}

interface VersionsState {
  target: ExtensionInstallation;
  items: ExtensionVersion[];
  nextCursor: string | null;
  loading: boolean;
  loadingMore: boolean;
  error: string | null;
}

interface UpgradeState {
  target: ExtensionInstallation;
  draft: PackageSourceDraft;
  error: string | null;
  submitting: boolean;
}

interface OAuthState {
  target: ExtensionInstallation;
  draft: OAuthDraft;
  error: string | null;
  busy: boolean;
  result: (OAuthAuthorizeResponse & { codeVerifier: string; codeChallenge: string }) | null;
  copied: string | null;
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

function packageSuccessText(prefix: string, res: ExtensionPackageResult): string {
  const sig = signatureStatusLabel(res.signature_status);
  const checksum = res.checksum ? `，校验和 ${res.checksum.slice(0, 24)}…` : '';
  const name = res.installation?.name ?? res.installation?.plugin_id ?? '';
  return `${prefix}「${name}」：版本 v${res.version}，签名状态 ${sig}${checksum}`;
}

export default function AdminExtensionsPage() {
  // useSearchParams 在静态预渲染页面上需处于 Suspense 边界内（Next.js App Router 要求）。
  return (
    <Suspense fallback={<p className="muted">加载中…</p>}>
      <AdminExtensionsInner />
    </Suspense>
  );
}

function AdminExtensionsInner() {
  const searchParams = useSearchParams();
  const [items, setItems] = useState<ExtensionInstallation[]>([]);
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [statusFilter, setStatusFilter] = useState<'' | ExtensionStatus>('');
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<Notice | null>(null);
  const [busy, setBusy] = useState<BusyState | null>(null);

  // 安装面板：null | 'manifest' | 'package'
  const [showPanel, setShowPanel] = useState<null | 'manifest' | 'package'>(null);

  // Manifest 直装表单
  const [manifestText, setManifestText] = useState('');
  const [parsedManifest, setParsedManifest] = useState<ParsedManifest | null>(null);
  const [parseError, setParseError] = useState<string | null>(null);
  const [selectedCaps, setSelectedCaps] = useState<string[]>([]);
  const [sourceInput, setSourceInput] = useState('');
  const [manifestFormError, setManifestFormError] = useState<string | null>(null);
  const [installingManifest, setInstallingManifest] = useState(false);
  const [manifestFileKey, setManifestFileKey] = useState(0);

  // 包安装表单
  const [pkgDraft, setPkgDraft] = useState<PackageSourceDraft>(() => emptyPackageDraft());
  const [pkgFile, setPkgFile] = useState<File | null>(null);
  const [pkgFormError, setPkgFormError] = useState<string | null>(null);
  const [installingPackage, setInstallingPackage] = useState(false);
  const [pkgFormKey, setPkgFormKey] = useState(0);

  // 弹层状态
  const [webhooks, setWebhooks] = useState<WebhooksState | null>(null);
  const [versions, setVersions] = useState<VersionsState | null>(null);
  const [upgrade, setUpgrade] = useState<UpgradeState | null>(null);
  const [oauth, setOauth] = useState<OAuthState | null>(null);

  const loadPage = useCallback(async (cursor: string | null, status: '' | ExtensionStatus) => {
    if (cursor) setLoadingMore(true);
    else setLoading(true);
    setError(null);
    let r: ApiResult<ExtensionInstallationList>;
    try {
      r = await listExtensions({ status, limit: 20, cursor });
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
      setItems((prev) => (cursor ? mergeExtensions(prev, incoming) : incoming));
      setNextCursor(r.data.next_cursor ?? null);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setError(extensionResultError(r, '加载扩展列表失败'));
  }, []);

  useEffect(() => {
    void loadPage(null, statusFilter);
  }, [loadPage, statusFilter]);

  // 应用市场跳转预填：/extensions?market_listing_id=…&market_version=… 打开「从包安装」并预选 market 来源。
  const marketPrefillApplied = useRef(false);
  useEffect(() => {
    if (marketPrefillApplied.current) return;
    marketPrefillApplied.current = true;
    const prefill = parseMarketInstallQuery(searchParams);
    if (!prefill.listingId) return;
    setPkgDraft({ ...emptyPackageDraft('market'), marketListingId: prefill.listingId, marketVersion: prefill.version });
    setPkgFormError(null);
    setShowPanel('package');
  }, [searchParams]);

  // Escape 关闭所有弹层
  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      if (e.key !== 'Escape') return;
      setWebhooks(null);
      setVersions(null);
      setUpgrade(null);
      setOauth(null);
    }
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);

  function setRow(updated: ExtensionInstallation) {
    setItems((prev) => prev.map((e) => (e.id === updated.id ? updated : e)));
  }

  // 状态变化后：当前筛选条件下仍匹配则原位更新，否则重新加载第一页保证筛选结果正确。
  function applyUpdated(updated: ExtensionInstallation) {
    if (statusFilter && updated.status !== statusFilter) {
      void loadPage(null, statusFilter);
    } else {
      setRow(updated);
    }
  }

  // -------------------------------------------------------------------------
  // Manifest 直装
  // -------------------------------------------------------------------------

  function handleManifestText(text: string) {
    setManifestText(text);
    setManifestFormError(null);
    const res = parseManifestText(text);
    if (res.ok) {
      setParsedManifest(res.value);
      setSelectedCaps(res.value.capabilities);
      setParseError(null);
    } else {
      setParsedManifest(null);
      setSelectedCaps([]);
      setParseError(text.trim() === '' ? null : res.error);
    }
  }

  async function handleManifestFile(e: React.ChangeEvent<HTMLInputElement>) {
    const file = e.target.files && e.target.files.length > 0 ? e.target.files[0] : null;
    e.target.value = '';
    if (!file) return;
    try {
      const text = await file.text();
      handleManifestText(text);
    } catch {
      setParseError('读取文件失败，请确认文件为 UTF-8 文本');
    }
  }

  function toggleCap(cap: string) {
    setSelectedCaps((prev) => (prev.includes(cap) ? prev.filter((c) => c !== cap) : [...prev, cap]));
  }

  function resetManifestForm() {
    setManifestText('');
    setParsedManifest(null);
    setSelectedCaps([]);
    setParseError(null);
    setSourceInput('');
    setManifestFormError(null);
    setManifestFileKey((k) => k + 1);
  }

  async function submitManifest(e: React.FormEvent) {
    e.preventDefault();
    setManifestFormError(null);
    const res = parseManifestText(manifestText);
    if (!res.ok) {
      setParseError(res.error);
      setManifestFormError(res.error);
      return;
    }
    const grantedErr = validateGrantedSelection(res.value.capabilities, selectedCaps);
    if (grantedErr) {
      setManifestFormError(grantedErr);
      return;
    }
    const req = buildInstallRequest(res.value, selectedCaps, sourceInput);
    setInstallingManifest(true);
    let r: ApiResult<ExtensionInstallation>;
    try {
      r = await installExtension(req);
    } catch {
      setInstallingManifest(false);
      setManifestFormError('无法连接 API');
      return;
    }
    setInstallingManifest(false);
    if (r.status === 201) {
      setNotice({
        kind: 'ok',
        text: `扩展「${r.data.name}」v${r.data.version} 已安装（状态：${r.data.status}），启用后才会运行`,
      });
      resetManifestForm();
      setShowPanel(null);
      await loadPage(null, statusFilter);
      return;
    }
    if (r.status === 401) {
      window.location.href = '/login';
      return;
    }
    setManifestFormError(extensionResultError(r, '安装扩展失败'));
  }

  // -------------------------------------------------------------------------
  // 包安装 / 上传
  // -------------------------------------------------------------------------

  function finishPackageInstall(prefix: string, res: ExtensionPackageResult) {
    setNotice({ kind: 'ok', text: packageSuccessText(prefix, res) });
    setPkgDraft(emptyPackageDraft());
    setPkgFile(null);
    setPkgFormKey((k) => k + 1);
    setPkgFormError(null);
    setShowPanel(null);
    if (statusFilter && res.installation && res.installation.status !== statusFilter) {
      void loadPage(null, statusFilter);
    } else if (res.installation) {
      setItems((prev) => (prev.some((e) => e.id === res.installation.id) ? prev.map((e) => (e.id === res.installation.id ? res.installation : e)) : [res.installation, ...prev]));
    } else {
      void loadPage(null, statusFilter);
    }
  }

  async function submitPackageInstall(e: React.FormEvent) {
    e.preventDefault();
    setPkgFormError(null);
    const draft = pkgDraft;
    setInstallingPackage(true);
    try {
      if (draft.sourceType === 'upload') {
        const fileErr = validateExtensionPackageFile(pkgFile);
        if (fileErr) {
          setInstallingPackage(false);
          setPkgFormError(fileErr);
          return;
        }
        const r = await uploadExtensionPackage(pkgFile as File, {
          signature: draft.signature,
          allowUnsigned: draft.allowUnsigned,
        });
        setInstallingPackage(false);
        if (r.status === 201) {
          finishPackageInstall('已从上传 ZIP 安装', r.data);
          return;
        }
        if (r.status === 401) {
          window.location.href = '/login';
          return;
        }
        setPkgFormError(r.error ?? '安装扩展包失败');
        return;
      }
      const pre = validatePackageDraft(draft);
      if (pre) {
        setInstallingPackage(false);
        setPkgFormError(pre);
        return;
      }
      const req = buildPackageRequest(draft);
      const r = await installExtensionPackage(req);
      setInstallingPackage(false);
      if (r.status === 201) {
        finishPackageInstall('已从扩展包安装', r.data);
        return;
      }
      if (r.status === 401) {
        window.location.href = '/login';
        return;
      }
      setPkgFormError(extensionResultError(r, '安装扩展包失败'));
    } catch {
      setInstallingPackage(false);
      setPkgFormError('无法连接 API');
    }
  }

  // -------------------------------------------------------------------------
  // 行内生命周期动作
  // -------------------------------------------------------------------------

  async function runRowAction(action: ExtensionAction, item: ExtensionInstallation) {
    if (action === 'upgrade') {
      setNotice(null);
      setUpgrade({ target: item, draft: emptyPackageDraft('local_dir'), error: null, submitting: false });
      return;
    }
    let confirmText = '';
    if (action === 'disable') {
      confirmText = `确认禁用扩展「${item.name}」？Kill Switch 会立即撤销该扩展的全部 access/refresh token（再次启用后旧令牌仍失效），并停用其 Webhook 订阅。`;
    } else if (action === 'uninstall') {
      const disp =
        item.data_disposition === 'delete'
          ? '数据处置为 delete：该扩展的 KV/Records 数据将被永久删除。'
          : '数据处置为 retain：扩展数据会保留但卸载后不可再访问，重新安装时清空。';
      confirmText = `确认卸载扩展「${item.name}」？卸载将撤销全部令牌与授权码；${disp}`;
    } else if (action === 'rollback') {
      confirmText = `确认将扩展「${item.name}」回滚到上一版本？回滚会撤销该扩展的全部令牌；连续回滚会在最近两个版本之间交替。`;
    }
    if (confirmText && !window.confirm(confirmText)) return;

    setBusy({ id: item.id, action });
    setNotice(null);
    try {
      if (action === 'enable') {
        const r = await enableExtension(item.id);
        if (r.status === 200) {
          applyUpdated(r.data);
          setNotice({ kind: 'ok', text: `扩展「${item.name}」已启用` });
        } else if (r.status === 401) {
          window.location.href = '/login';
        } else {
          setNotice({ kind: 'error', text: extensionResultError(r, '启用扩展失败') });
        }
      } else if (action === 'disable') {
        const r = await disableExtension(item.id);
        if (r.status === 200) {
          applyUpdated(r.data);
          setNotice({ kind: 'ok', text: `扩展「${item.name}」已禁用（Kill Switch 已撤销全部令牌并停用 Webhook 订阅）` });
        } else if (r.status === 401) {
          window.location.href = '/login';
        } else {
          setNotice({ kind: 'error', text: extensionResultError(r, '禁用扩展失败') });
        }
      } else if (action === 'rollback') {
        // 行内回滚使用空 body（契约允许），授权规则按交集、不静默扩权。
        const r = await rollbackExtension(item.id, buildRollbackRequest(''));
        if (r.status === 200) {
          if (r.data.installation) applyUpdated(r.data.installation);
          else void loadPage(null, statusFilter);
          setNotice({
            kind: 'ok',
            text: `已回滚扩展「${item.name}」到 v${r.data.version}（签名状态：${signatureStatusLabel(r.data.signature_status)}）`,
          });
        } else if (r.status === 401) {
          window.location.href = '/login';
        } else {
          setNotice({ kind: 'error', text: extensionResultError(r, '回滚扩展失败') });
        }
      } else if (action === 'uninstall') {
        const r = await uninstallExtension(item.id);
        if (r.status === 200 && r.data && r.data.id) {
          applyUpdated(r.data);
          setNotice({
            kind: 'ok',
            text: `扩展「${item.name}」已卸载（数据处置：${dataDispositionLabel(item.data_disposition)}）`,
          });
        } else if (r.status === 204) {
          await loadPage(null, statusFilter);
          setNotice({ kind: 'ok', text: `扩展「${item.name}」已卸载` });
        } else if (r.status === 401) {
          window.location.href = '/login';
        } else {
          setNotice({ kind: 'error', text: extensionResultError(r, '卸载扩展失败') });
        }
      }
    } catch {
      setNotice({ kind: 'error', text: '无法连接 API' });
    }
    setBusy(null);
  }

  // -------------------------------------------------------------------------
  // Webhook 订阅摘要弹层
  // -------------------------------------------------------------------------

  async function openWebhooks(item: ExtensionInstallation) {
    setWebhooks({ target: item, loading: true, error: null, items: [] });
    try {
      const r = await listExtensionWebhooks(item.id);
      if (r.status === 200) {
        setWebhooks({ target: item, loading: false, error: null, items: r.data.items ?? [] });
        return;
      }
      if (r.status === 401) {
        window.location.href = '/login';
        return;
      }
      setWebhooks({ target: item, loading: false, error: extensionResultError(r, '加载 Webhook 订阅失败'), items: [] });
    } catch {
      setWebhooks({ target: item, loading: false, error: '无法连接 API', items: [] });
    }
  }

  // -------------------------------------------------------------------------
  // 版本历史弹层（游标分页）
  // -------------------------------------------------------------------------

  async function loadVersionPage(item: ExtensionInstallation, cursor: string | null) {
    setVersions((prev) =>
      prev && prev.target.id === item.id ? { ...prev, loading: !cursor, loadingMore: !!cursor, error: null } : prev,
    );
    try {
      const r = await listExtensionVersions(item.id, { limit: 20, cursor });
      if (r.status === 200) {
        const incoming = r.data.items ?? [];
        setVersions((prev) =>
          prev && prev.target.id === item.id
            ? {
                ...prev,
                loading: false,
                loadingMore: false,
                error: null,
                items: cursor ? mergeExtensionVersions(prev.items, incoming) : incoming,
                nextCursor: r.data.next_cursor ?? null,
              }
            : prev,
        );
        return;
      }
      if (r.status === 401) {
        window.location.href = '/login';
        return;
      }
      const msg = extensionResultError(r, '加载版本历史失败');
      setVersions((prev) => (prev && prev.target.id === item.id ? { ...prev, loading: false, loadingMore: false, error: msg } : prev));
    } catch {
      setVersions((prev) =>
        prev && prev.target.id === item.id ? { ...prev, loading: false, loadingMore: false, error: '无法连接 API' } : prev,
      );
    }
  }

  function openVersions(item: ExtensionInstallation) {
    setVersions({ target: item, items: [], nextCursor: null, loading: true, loadingMore: false, error: null });
    void loadVersionPage(item, null);
  }

  // -------------------------------------------------------------------------
  // 升级弹层
  // -------------------------------------------------------------------------

  async function submitUpgrade(e: React.FormEvent) {
    e.preventDefault();
    if (!upgrade) return;
    const pre = validatePackageDraft(upgrade.draft);
    if (pre) {
      setUpgrade({ ...upgrade, error: pre });
      return;
    }
    let req;
    try {
      req = buildPackageRequest(upgrade.draft);
    } catch (err) {
      setUpgrade({ ...upgrade, error: err instanceof Error ? err.message : '请求体构造失败' });
      return;
    }
    const targetId = upgrade.target.id;
    setUpgrade({ ...upgrade, submitting: true, error: null });
    try {
      const r = await upgradeExtension(targetId, req);
      if (r.status === 200) {
        const res = r.data;
        setNotice({ kind: 'ok', text: packageSuccessText('升级成功', res) });
        setUpgrade(null);
        if (res.installation && (!statusFilter || res.installation.status === statusFilter)) setRow(res.installation);
        else void loadPage(null, statusFilter);
        return;
      }
      if (r.status === 401) {
        window.location.href = '/login';
        return;
      }
      setUpgrade((prev) => (prev ? { ...prev, submitting: false, error: extensionResultError(r, '升级扩展失败') } : prev));
    } catch {
      setUpgrade((prev) => (prev ? { ...prev, submitting: false, error: '无法连接 API' } : prev));
    }
  }

  // -------------------------------------------------------------------------
  // OAuth 授权助手弹层（可选加分项）
  // -------------------------------------------------------------------------

  function openOAuth(item: ExtensionInstallation) {
    setOauth({
      target: item,
      draft: {
        pluginId: item.plugin_id,
        redirectUri: '',
        scope: (item.granted_capabilities ?? []).join(' '),
        state: generateOAuthState(),
      },
      error: null,
      busy: false,
      result: null,
      copied: null,
    });
  }

  async function submitOAuth(e: React.FormEvent) {
    e.preventDefault();
    if (!oauth) return;
    const pre = validateOAuthDraft(oauth.draft);
    if (pre) {
      setOauth({ ...oauth, error: pre });
      return;
    }
    setOauth({ ...oauth, busy: true, error: null, result: null });
    let verifier = '';
    let challenge = '';
    try {
      verifier = generateCodeVerifier();
      challenge = await pkceChallengeS256(verifier);
    } catch (err) {
      setOauth((prev) =>
        prev ? { ...prev, busy: false, error: err instanceof Error ? err.message : '生成 PKCE 失败' } : prev,
      );
      return;
    }
    const req = buildOAuthAuthorizeRequest(oauth.draft, challenge);
    try {
      const r = await authorizeExtensionOAuth(req);
      if (r.status === 201) {
        setOauth((prev) =>
          prev
            ? { ...prev, busy: false, error: null, result: { ...r.data, codeVerifier: verifier, codeChallenge: challenge } }
            : prev,
        );
        return;
      }
      if (r.status === 401) {
        window.location.href = '/login';
        return;
      }
      setOauth((prev) => (prev ? { ...prev, busy: false, error: extensionResultError(r, '生成授权链接失败') } : prev));
    } catch {
      setOauth((prev) => (prev ? { ...prev, busy: false, error: '无法连接 API' } : prev));
    }
  }

  async function copyOAuthField(label: string, value: string) {
    try {
      if (!navigator.clipboard || typeof navigator.clipboard.writeText !== 'function') {
        throw new Error('clipboard unavailable');
      }
      await navigator.clipboard.writeText(value);
      setOauth((prev) => (prev ? { ...prev, copied: label } : prev));
    } catch {
      setOauth((prev) => (prev ? { ...prev, copied: `复制失败，请手动复制：${value}` } : prev));
    }
  }

  // -------------------------------------------------------------------------

  const oauthRows: [string, string][] = oauth?.result
    ? [
        ['code', oauth.result.code],
        ['redirect_to', oauth.result.redirect_to],
        ['expires_in', `${oauth.result.expires_in} 秒`],
        ['code_verifier（交给 Remote App 用 PKCE 换取令牌）', oauth.result.codeVerifier],
        ['code_challenge', oauth.result.codeChallenge],
      ]
    : [];

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h1>扩展</h1>
        <div className="row">
          <a href="/market">应用市场</a>
          <a href="/extensions/publisher-keys">发布者公钥</a>
        </div>
      </div>

      <div className="row" style={{ marginBottom: 12 }}>
        <button
          type="button"
          onClick={() => {
            setShowPanel(showPanel === 'manifest' ? null : 'manifest');
            setManifestFormError(null);
          }}
        >
          {showPanel === 'manifest' ? '收起 Manifest 表单' : '安装扩展（Manifest）'}
        </button>
        <button
          type="button"
          className="secondary"
          onClick={() => {
            setShowPanel(showPanel === 'package' ? null : 'package');
            setPkgFormError(null);
          }}
        >
          {showPanel === 'package' ? '收起包表单' : '从包安装'}
        </button>
        <span className="muted">
          状态机：installed → enabled ⇄ disabled；禁用（Kill Switch）、升级、回滚、卸载都会撤销扩展令牌
        </span>
      </div>

      {notice ? (
        <p className={notice.kind === 'ok' ? 'ok' : 'error'} role="status">
          {notice.text}
        </p>
      ) : null}

      {showPanel === 'manifest' ? (
        <form className="card" onSubmit={submitManifest}>
          <h3 style={{ marginTop: 0 }}>安装扩展（Manifest）</h3>
          <p className="muted" style={{ marginTop: 0 }}>
            粘贴或上传 <code>plugin.json</code>（Manifest v1）。前端只做 JSON 与必填字段的轻量校验，完整 Schema 与语义校验由服务端执行；
            安装后初始状态为 installed（不发放令牌，需要再点「启用」）。
          </p>
          <div className="row" style={{ marginBottom: 6 }}>
            <input key={manifestFileKey} type="file" accept=".json,application/json" onChange={(e) => void handleManifestFile(e)} />
            <button type="button" className="secondary" onClick={resetManifestForm}>
              清空
            </button>
          </div>
          <label htmlFor="manifest-json">plugin.json 内容</label>
          <textarea
            id="manifest-json"
            rows={10}
            value={manifestText}
            onChange={(e) => handleManifestText(e.target.value)}
            placeholder='{ "schemaVersion": "1", "id": "com.example.demo", "name": "Demo", "version": "1.0.0", "runtime": { "type": "remote", "entry": "https://ext.example.com" }, "capabilities": ["orders:read"] }'
          />
          {parseError ? (
            <p className="error" role="alert">
              {parseError}
            </p>
          ) : null}
          {parsedManifest ? (
            <div style={{ marginTop: 8 }}>
              <p className="muted" style={{ margin: '0 0 6px' }}>
                解析成功：<strong>{parsedManifest.name}</strong>（<code>{parsedManifest.id}</code>）v{parsedManifest.version} · 运行时{' '}
                {runtimeTypeLabel(parsedManifest.runtimeType)}
              </p>
              <label>授予能力（granted_capabilities；默认全选，取消勾选后显式提交子集）</label>
              <div className="row">
                {parsedManifest.capabilities.map((cap) => (
                  <label key={cap} style={{ display: 'flex', alignItems: 'center', gap: 4, margin: 0 }}>
                    <input type="checkbox" checked={selectedCaps.includes(cap)} onChange={() => toggleCap(cap)} />
                    <code>{cap}</code>
                  </label>
                ))}
              </div>
            </div>
          ) : null}
          <label htmlFor="manifest-source">来源说明 source（可选，默认 local，≤200 字符）</label>
          <input
            id="manifest-source"
            style={{ width: '100%', maxWidth: 420 }}
            maxLength={200}
            value={sourceInput}
            onChange={(e) => setSourceInput(e.target.value)}
            placeholder="local"
          />
          {manifestFormError ? (
            <p className="error" role="alert">
              {manifestFormError}
            </p>
          ) : null}
          <div className="row" style={{ marginTop: 12 }}>
            <button type="submit" disabled={installingManifest}>
              {installingManifest ? '安装中…' : '安装扩展'}
            </button>
            <button type="button" className="secondary" onClick={() => setShowPanel(null)}>
              取消
            </button>
          </div>
        </form>
      ) : null}

      {showPanel === 'package' ? (
        <form className="card" onSubmit={submitPackageInstall}>
          <h3 style={{ marginTop: 0 }}>从包安装</h3>
          <p className="muted" style={{ marginTop: 0 }}>
            支持本地目录、服务器 ZIP、Git、本地 Registry、应用市场（market）或直接上传 ZIP。sidecar/wasm 包默认必须提供有效 Ed25519 签名，
            remote 包无签名要求（not_required）；同 plugin_id 已安装其它版本会返回 409，请改用行内「升级」。
          </p>
          <ExtensionPackageForm
            key={pkgFormKey}
            idPrefix="install-pkg"
            allowUpload
            draft={pkgDraft}
            onChange={setPkgDraft}
            file={pkgFile}
            onFileChange={setPkgFile}
            disabled={installingPackage}
          />
          {pkgFormError ? (
            <p className="error" role="alert">
              {pkgFormError}
            </p>
          ) : null}
          <div className="row" style={{ marginTop: 12 }}>
            <button type="submit" disabled={installingPackage}>
              {installingPackage ? '安装中…' : '安装扩展包'}
            </button>
            <button type="button" className="secondary" onClick={() => setShowPanel(null)}>
              取消
            </button>
          </div>
        </form>
      ) : null}

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 10 }}>
          <div className="row">
            <label htmlFor="extension-status-filter" style={{ margin: 0 }}>
              状态筛选
            </label>
            <select
              id="extension-status-filter"
              aria-label="按状态筛选扩展"
              value={statusFilter}
              onChange={(e) => {
                setStatusFilter(e.target.value as '' | ExtensionStatus);
                setItems([]);
                setNextCursor(null);
                setLoading(true);
              }}
            >
              <option value="">全部状态</option>
              {EXTENSION_STATUSES.map((s) => (
                <option key={s} value={s}>
                  {extensionStatusLabel(s)}
                </option>
              ))}
            </select>
          </div>
          <span className="muted">已加载 {items.length} 个扩展</span>
        </div>

        {error ? (
          <div className="row" style={{ marginBottom: 10 }}>
            <span className="error" role="alert">
              {error}
            </span>
            <button type="button" className="secondary" onClick={() => void loadPage(null, statusFilter)}>
              重试
            </button>
          </div>
        ) : null}

        <table>
          <thead>
            <tr>
              <th>名称 / plugin_id</th>
              <th>版本</th>
              <th>运行时</th>
              <th>状态</th>
              <th>已授权能力</th>
              <th>安装时间</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {items.map((item) => {
              const actions = availableActions(item.status);
              const granted = item.granted_capabilities ?? [];
              const declared = item.capabilities ?? [];
              const rowBusy = busy?.id === item.id;
              return (
                <tr key={item.id}>
                  <td>
                    <strong>{item.name}</strong>
                    <div className="muted">
                      <code>{item.plugin_id}</code>
                    </div>
                  </td>
                  <td>
                    <code>v{item.version}</code>
                  </td>
                  <td>
                    <span className={runtimeTypeBadgeClass(item.runtime_type)}>{runtimeTypeLabel(item.runtime_type)}</span>
                  </td>
                  <td>
                    <span className={extensionStatusBadgeClass(item.status)} title={`更新于 ${formatDateTime(item.updated_at)}`}>
                      {extensionStatusLabel(item.status)}
                    </span>
                  </td>
                  <td>
                    {granted.length > 0 ? (
                      <div>
                        <div className="muted">
                          已授权 {granted.length}/{declared.length}
                        </div>
                        <div className="row" style={{ gap: 4 }}>
                          {granted.map((cap) => (
                            <code key={cap} className="badge badge-muted">
                              {cap}
                            </code>
                          ))}
                        </div>
                      </div>
                    ) : (
                      <span className="muted">未授权任何能力</span>
                    )}
                  </td>
                  <td className="muted">{formatDateTime(item.installed_at)}</td>
                  <td>
                    <div className="row">
                      {actions.map((action) => (
                        <button
                          key={action}
                          type="button"
                          className="secondary"
                          disabled={rowBusy}
                          onClick={() => void runRowAction(action, item)}
                          style={action === 'uninstall' ? { color: 'var(--danger)' } : undefined}
                        >
                          {rowBusy && busy?.action === action ? `${extensionActionLabel(action)}中…` : extensionActionLabel(action)}
                        </button>
                      ))}
                      <button type="button" className="secondary" onClick={() => void openWebhooks(item)}>
                        Webhook
                      </button>
                      <button type="button" className="secondary" onClick={() => openVersions(item)}>
                        版本历史
                      </button>
                      {item.status !== 'uninstalled' ? (
                        <button type="button" className="secondary" onClick={() => openOAuth(item)}>
                          授权链接
                        </button>
                      ) : null}
                    </div>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
        {loading ? <p className="muted">加载中…</p> : null}
        {!loading && !error && items.length === 0 ? (
          <p className="muted" style={{ marginBottom: 0 }}>
            {statusFilter ? '该状态下暂无扩展。' : '暂无扩展。点击「安装扩展（Manifest）」或「从包安装」开始。'}
          </p>
        ) : null}
        {nextCursor ? (
          <div style={{ marginTop: 12 }}>
            <button type="button" className="secondary" disabled={loadingMore} onClick={() => void loadPage(nextCursor, statusFilter)}>
              {loadingMore ? '加载中…' : '加载更多'}
            </button>
          </div>
        ) : null}
      </div>

      {webhooks ? (
        <ModalShell title={`Webhook 订阅 — ${webhooks.target.name}`} onClose={() => setWebhooks(null)}>
          <p className="muted" style={{ marginTop: 0 }}>
            plugin_id：<code>{webhooks.target.plugin_id}</code>（仅展示订阅摘要，不包含签名 secret）
          </p>
          {webhooks.loading ? <p className="muted">加载中…</p> : null}
          {webhooks.error ? (
            <div className="row">
              <span className="error" role="alert">
                {webhooks.error}
              </span>
              <button type="button" className="secondary" onClick={() => void openWebhooks(webhooks.target)}>
                重试
              </button>
            </div>
          ) : null}
          {!webhooks.loading && !webhooks.error && webhooks.items.length === 0 ? (
            <p className="muted">
              该扩展暂无 Webhook 订阅（remote 扩展在启用后按 Manifest webhooks 创建订阅；禁用/卸载会停用订阅）。
            </p>
          ) : null}
          {webhooks.items.length > 0 ? (
            <table>
              <thead>
                <tr>
                  <th>Topics</th>
                  <th>URL</th>
                  <th>状态</th>
                  <th>更新时间</th>
                </tr>
              </thead>
              <tbody>
                {webhooks.items.map((w) => (
                  <tr key={w.id}>
                    <td>
                      {(w.topics ?? []).map((t) => (
                        <code key={t} className="badge badge-muted" style={{ marginRight: 4 }}>
                          {t}
                        </code>
                      ))}
                    </td>
                    <td style={{ wordBreak: 'break-all' }}>{w.url}</td>
                    <td>
                      <span className={w.active ? 'badge' : 'badge badge-muted'}>{w.active ? '订阅中（active）' : '已停用（inactive）'}</span>
                    </td>
                    <td className="muted">{formatDateTime(w.updated_at)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : null}
        </ModalShell>
      ) : null}

      {versions ? (
        <ModalShell title={`版本历史 — ${versions.target.name}`} onClose={() => setVersions(null)}>
          <p className="muted" style={{ marginTop: 0 }}>
            plugin_id：<code>{versions.target.plugin_id}</code>，当前安装版本 <code>v{versions.target.version}</code>
          </p>
          {versions.error ? (
            <div className="row">
              <span className="error" role="alert">
                {versions.error}
              </span>
              <button type="button" className="secondary" onClick={() => void loadVersionPage(versions.target, null)}>
                重试
              </button>
            </div>
          ) : null}
          {versions.loading ? <p className="muted">加载中…</p> : null}
          {!versions.loading && !versions.error && versions.items.length === 0 ? <p className="muted">暂无版本历史记录。</p> : null}
          {versions.items.length > 0 ? (
            <table>
              <thead>
                <tr>
                  <th>版本</th>
                  <th>状态</th>
                  <th>签名</th>
                  <th>来源</th>
                  <th>校验和</th>
                  <th>创建时间</th>
                </tr>
              </thead>
              <tbody>
                {versions.items.map((v) => (
                  <tr key={v.id}>
                    <td>
                      <code>v{v.version}</code> <span className="muted">{runtimeTypeLabel(v.runtime_type)}</span>
                    </td>
                    <td>
                      <span className={versionStatusBadgeClass(v.status)}>{versionStatusLabel(v.status)}</span>
                    </td>
                    <td>
                      <span className={signatureStatusBadgeClass(v.signature_status)}>{signatureStatusLabel(v.signature_status)}</span>
                    </td>
                    <td>
                      {sourceTypeLabel(v.source_type)}
                      {v.source_ref ? (
                        <div className="muted" style={{ wordBreak: 'break-all' }}>
                          {v.source_ref}
                        </div>
                      ) : null}
                    </td>
                    <td className="muted" title={v.checksum ?? ''}>
                      {v.checksum ? `${v.checksum.slice(0, 24)}…` : '—'}
                    </td>
                    <td className="muted">{formatDateTime(v.created_at)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : null}
          {versions.nextCursor ? (
            <div style={{ marginTop: 12 }}>
              <button
                type="button"
                className="secondary"
                disabled={versions.loadingMore}
                onClick={() => void loadVersionPage(versions.target, versions.nextCursor)}
              >
                {versions.loadingMore ? '加载中…' : '加载更多'}
              </button>
            </div>
          ) : null}
        </ModalShell>
      ) : null}

      {upgrade ? (
        <ModalShell title={`升级扩展 — ${upgrade.target.name}`} onClose={() => setUpgrade(null)}>
          <p className="muted" style={{ marginTop: 0 }}>
            plugin_id：<code>{upgrade.target.plugin_id}</code>，当前版本 <code>v{upgrade.target.version}</code>。
            新包的 plugin_id 必须一致且版本严格大于当前版本；升级会撤销该扩展的全部令牌。
          </p>
          <form onSubmit={submitUpgrade}>
            <ExtensionPackageForm
              idPrefix="upgrade-pkg"
              draft={upgrade.draft}
              onChange={(d) => setUpgrade((prev) => (prev ? { ...prev, draft: d } : prev))}
              disabled={upgrade.submitting}
            />
            {upgrade.error ? (
              <p className="error" role="alert">
                {upgrade.error}
              </p>
            ) : null}
            <div className="row" style={{ marginTop: 12 }}>
              <button type="submit" disabled={upgrade.submitting}>
                {upgrade.submitting ? '升级中…' : '提交升级'}
              </button>
              <button type="button" className="secondary" onClick={() => setUpgrade(null)}>
                取消
              </button>
            </div>
          </form>
        </ModalShell>
      ) : null}

      {oauth ? (
        <ModalShell title={`生成 OAuth 授权链接 — ${oauth.target.name}`} onClose={() => setOauth(null)}>
          <p className="muted" style={{ marginTop: 0 }}>
            浏览器使用 <code>crypto.subtle.digest(&apos;SHA-256&apos;, …)</code> 生成 PKCE S256 verifier/challenge（仅 HTTPS 或 localhost
            安全上下文可用），然后调用 <code>POST /api/ext/v1/oauth/authorize</code>（管理员 JWT + Idempotency-Key）。
          </p>
          <form onSubmit={submitOAuth}>
            <div className="row">
              <div style={{ flex: 1, minWidth: 220 }}>
                <label htmlFor="oauth-plugin">plugin_id</label>
                <input
                  id="oauth-plugin"
                  style={{ width: '100%' }}
                  value={oauth.draft.pluginId}
                  onChange={(e) => setOauth({ ...oauth, draft: { ...oauth.draft, pluginId: e.target.value } })}
                />
              </div>
              <div style={{ flex: 1, minWidth: 200 }}>
                <label htmlFor="oauth-state">state（8..200 字符）</label>
                <div className="row">
                  <input
                    id="oauth-state"
                    style={{ flex: 1, minWidth: 120 }}
                    value={oauth.draft.state}
                    onChange={(e) => setOauth({ ...oauth, draft: { ...oauth.draft, state: e.target.value } })}
                  />
                  <button
                    type="button"
                    className="secondary"
                    onClick={() => setOauth({ ...oauth, draft: { ...oauth.draft, state: generateOAuthState() } })}
                  >
                    重新生成
                  </button>
                </div>
              </div>
            </div>
            <label htmlFor="oauth-redirect">redirect_uri（绝对 URI；除 localhost 外必须 https）</label>
            <input
              id="oauth-redirect"
              style={{ width: '100%' }}
              value={oauth.draft.redirectUri}
              onChange={(e) => setOauth({ ...oauth, draft: { ...oauth.draft, redirectUri: e.target.value } })}
              placeholder="https://ext.example.com/oauth/callback"
            />
            <label htmlFor="oauth-scope">scope（空格分隔，必须是已授权 capabilities 的子集）</label>
            <input
              id="oauth-scope"
              style={{ width: '100%' }}
              value={oauth.draft.scope}
              onChange={(e) => setOauth({ ...oauth, draft: { ...oauth.draft, scope: e.target.value } })}
              placeholder="orders:read storage:kv"
            />
            {oauth.error ? (
              <p className="error" role="alert">
                {oauth.error}
              </p>
            ) : null}
            <div className="row" style={{ marginTop: 12 }}>
              <button type="submit" disabled={oauth.busy}>
                {oauth.busy ? '生成中…' : '生成授权链接'}
              </button>
              <button type="button" className="secondary" onClick={() => setOauth(null)}>
                取消
              </button>
            </div>
          </form>
          {oauth.result ? (
            <div className="card" style={{ marginTop: 12, marginBottom: 0 }}>
              <h4 style={{ marginTop: 0 }}>授权结果（授权码一次性有效）</h4>
              {oauthRows.map(([label, value]) => (
                <div key={label} style={{ marginBottom: 8 }}>
                  <label style={{ marginTop: 0 }}>{label}</label>
                  <div className="row">
                    <input readOnly style={{ flex: 1, minWidth: 260 }} value={value} />
                    <button type="button" className="secondary" onClick={() => void copyOAuthField(label, value)}>
                      复制
                    </button>
                  </div>
                </div>
              ))}
              {oauth.copied ? (
                <p className="muted" role="status" style={{ marginBottom: 0 }}>
                  {oauth.copied.startsWith('复制失败') ? oauth.copied : `已复制：${oauth.copied}`}
                </p>
              ) : null}
            </div>
          ) : null}
        </ModalShell>
      ) : null}
    </div>
  );
}
