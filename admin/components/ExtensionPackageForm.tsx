'use client';
// spec: UC-ADMIN-004, UC-ADMIN-006
// 扩展包来源表单：按来源（本地目录 / ZIP / Git / Registry / 应用市场 / 上传 ZIP）显示对应字段。
// 受控组件：草稿与文件状态由父级持有，校验与请求体构造在 lib/extensions.ts（及 lib/market.ts）中单测覆盖。
import type { ExtensionPackageSourceChoice, PackageSourceDraft } from '@/lib/extensions';

export interface ExtensionPackageFormProps {
  draft: PackageSourceDraft;
  onChange: (next: PackageSourceDraft) => void;
  allowUpload?: boolean;
  idPrefix: string;
  disabled?: boolean;
  file?: File | null;
  onFileChange?: (file: File | null) => void;
}

const SOURCE_OPTIONS: { value: ExtensionPackageSourceChoice; label: string }[] = [
  { value: 'local_dir', label: '本地目录（local_dir）' },
  { value: 'zip_file', label: '服务器 ZIP 文件（zip_file）' },
  { value: 'git', label: 'Git 仓库（git）' },
  { value: 'registry', label: '本地 Registry（registry）' },
  { value: 'market', label: '应用市场（market）' },
  { value: 'upload', label: '上传 ZIP 文件（multipart）' },
];

export function ExtensionPackageForm({
  draft,
  onChange,
  allowUpload = false,
  idPrefix,
  disabled = false,
  file = null,
  onFileChange,
}: ExtensionPackageFormProps) {
  const options = allowUpload ? SOURCE_OPTIONS : SOURCE_OPTIONS.filter((o) => o.value !== 'upload');
  const src = draft.sourceType;

  function set<K extends keyof PackageSourceDraft>(key: K, value: PackageSourceDraft[K]) {
    onChange({ ...draft, [key]: value });
  }

  return (
    <div>
      <label htmlFor={`${idPrefix}-source`}>包来源</label>
      <select
        id={`${idPrefix}-source`}
        value={src}
        disabled={disabled}
        onChange={(e) => {
          const next = e.target.value as ExtensionPackageSourceChoice;
          onChange({ ...draft, sourceType: next });
          if (next !== 'upload' && onFileChange) onFileChange(null);
        }}
      >
        {options.map((o) => (
          <option key={o.value} value={o.value}>
            {o.label}
          </option>
        ))}
      </select>

      {src === 'local_dir' || src === 'zip_file' ? (
        <>
          <label htmlFor={`${idPrefix}-path`}>
            {src === 'local_dir' ? '服务器本地目录绝对路径' : '服务器本地 ZIP 文件绝对路径'}
          </label>
          <input
            id={`${idPrefix}-path`}
            style={{ width: '100%' }}
            value={draft.path}
            disabled={disabled}
            onChange={(e) => set('path', e.target.value)}
            placeholder={src === 'local_dir' ? '/srv/niceshoply/extensions/demo' : '/srv/niceshoply/packages/demo-1.0.0.zip'}
          />
          <p className="muted" style={{ margin: '4px 0 0' }}>
            路径必须位于服务端 <code>EXTENSION_SOURCE_ROOTS</code> 允许根目录内；local_dir 会按确定性 ZIP 规则现场打包。
          </p>
        </>
      ) : null}

      {src === 'git' ? (
        <>
          <label htmlFor={`${idPrefix}-url`}>Git 仓库地址</label>
          <input
            id={`${idPrefix}-url`}
            style={{ width: '100%' }}
            value={draft.url}
            disabled={disabled}
            onChange={(e) => set('url', e.target.value)}
            placeholder="https://github.com/acme/niceshoply-plugin-demo.git"
          />
          <div className="row">
            <div style={{ flex: 1, minWidth: 200 }}>
              <label htmlFor={`${idPrefix}-ref`}>ref（分支/标签，可选）</label>
              <input
                id={`${idPrefix}-ref`}
                style={{ width: '100%' }}
                value={draft.ref}
                disabled={disabled}
                onChange={(e) => set('ref', e.target.value)}
                placeholder="main 或 v1.2.0"
              />
            </div>
            <div style={{ flex: 1, minWidth: 200 }}>
              <label htmlFor={`${idPrefix}-subdir`}>subdir（仓库内子目录，可选）</label>
              <input
                id={`${idPrefix}-subdir`}
                style={{ width: '100%' }}
                value={draft.subdir}
                disabled={disabled}
                onChange={(e) => set('subdir', e.target.value)}
                placeholder="packages/demo"
              />
            </div>
          </div>
          <p className="muted" style={{ margin: '4px 0 0' }}>
            服务端执行 <code>git clone --depth 1</code>（30 秒超时）；本地路径与 <code>file://</code> 也必须位于允许根内。
          </p>
        </>
      ) : null}

      {src === 'registry' ? (
        <>
          <div className="row">
            <div style={{ flex: 1, minWidth: 220 }}>
              <label htmlFor={`${idPrefix}-id`}>扩展 id（反向域名）</label>
              <input
                id={`${idPrefix}-id`}
                style={{ width: '100%' }}
                value={draft.id}
                disabled={disabled}
                onChange={(e) => set('id', e.target.value)}
                placeholder="com.example.demo"
              />
            </div>
            <div style={{ flex: 1, minWidth: 160 }}>
              <label htmlFor={`${idPrefix}-version`}>version（SemVer，可选）</label>
              <input
                id={`${idPrefix}-version`}
                style={{ width: '100%' }}
                value={draft.version}
                disabled={disabled}
                onChange={(e) => set('version', e.target.value)}
                placeholder="1.0.0（留空取最新）"
              />
            </div>
          </div>
          <p className="muted" style={{ margin: '4px 0 0' }}>
            读取服务端 <code>EXTENSION_REGISTRY_DIR/index.json</code>；索引中的 checksum 必须与制品一致。
          </p>
        </>
      ) : null}

      {src === 'market' ? (
        <>
          <div className="row">
            <div style={{ flex: 1, minWidth: 260 }}>
              <label htmlFor={`${idPrefix}-market-listing`}>Market 条目 ID（market_listing_id，UUID，必填）</label>
              <input
                id={`${idPrefix}-market-listing`}
                style={{ width: '100%' }}
                value={draft.marketListingId}
                disabled={disabled}
                onChange={(e) => set('marketListingId', e.target.value)}
                placeholder="0195f0c4-7c1a-7e3b-9a55-1f2e3d4c5b6a"
              />
            </div>
            <div style={{ flex: 1, minWidth: 160 }}>
              <label htmlFor={`${idPrefix}-market-version`}>market_version（SemVer，可选）</label>
              <input
                id={`${idPrefix}-market-version`}
                style={{ width: '100%' }}
                value={draft.marketVersion}
                disabled={disabled}
                onChange={(e) => set('marketVersion', e.target.value)}
                placeholder="1.0.0（留空取兼容最高版本）"
              />
            </div>
          </div>
          <p className="muted" style={{ margin: '4px 0 0' }}>
            从 Market 下载并校验 checksum（及可选 Ed25519 签名）后按与离线来源相同的流水线安装/升级；省略版本时选择满足当前
            NiceShoply 核心版本兼容范围的最高已发布版本。条目 ID 与最新版本可在「应用市场」页查看（插件条目点「安装扩展」会自动预填本表单）。
          </p>
        </>
      ) : null}

      {src === 'upload' ? (
        <>
          <label htmlFor={`${idPrefix}-file`}>扩展 ZIP 包（≤ 64 MiB）</label>
          <input
            id={`${idPrefix}-file`}
            type="file"
            accept=".zip,application/zip"
            disabled={disabled}
            onChange={(e) => {
              const picked = e.target.files && e.target.files.length > 0 ? e.target.files[0] : null;
              if (onFileChange) onFileChange(picked);
            }}
          />
          {file ? (
            <p className="muted" style={{ margin: '4px 0 0' }}>
              已选择：{file.name}（{file.size} 字节）
            </p>
          ) : (
            <p className="muted" style={{ margin: '4px 0 0' }}>
              上传端点不接受 granted_capabilities（安装后默认授予 Manifest 全部能力）。
            </p>
          )}
        </>
      ) : null}

      <label style={{ display: 'flex', alignItems: 'center', gap: 6, marginTop: 10 }}>
        <input
          type="checkbox"
          checked={draft.allowUnsigned}
          disabled={disabled}
          onChange={(e) => set('allowUnsigned', e.target.checked)}
        />
        允许未签名安装（allow_unsigned）
      </label>
      <p className="muted" style={{ margin: '2px 0 0' }}>
        仅当服务端开启 <code>EXTENSION_ALLOW_UNSIGNED=true</code> 时生效；未签名的 sidecar/wasm 包会被标记为 unsigned 并写入审计告警。
      </p>

      <label htmlFor={`${idPrefix}-signature`}>签名（可选：.sig JSON 文本，或裸 base64 Ed25519 签名）</label>
      <textarea
        id={`${idPrefix}-signature`}
        rows={2}
        value={draft.signature}
        disabled={disabled}
        onChange={(e) => set('signature', e.target.value)}
        placeholder='{"algorithm":"Ed25519","artifact":"demo-1.0.0.zip","checksum":"sha256:...","signature":"..."}'
      />

      {src !== 'upload' ? (
        <>
          <label htmlFor={`${idPrefix}-granted`}>granted_capabilities（可选：逗号或空格分隔；留空默认授予全部能力）</label>
          <input
            id={`${idPrefix}-granted`}
            style={{ width: '100%' }}
            value={draft.grantedCapabilities}
            disabled={disabled}
            onChange={(e) => set('grantedCapabilities', e.target.value)}
            placeholder="orders:read storage:kv"
          />
          <p className="muted" style={{ margin: '4px 0 0' }}>
            升级时显式填写视为管理员确认新权限（状态保持）；留空且新版本扩大了能力时不会静默扩权，会降为 installed。
          </p>
        </>
      ) : null}
    </div>
  );
}
