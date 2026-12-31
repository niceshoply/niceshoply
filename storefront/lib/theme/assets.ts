// 主题静态资源路由（/theme-assets/[...path]）核心逻辑：
// 仅允许读取当前渲染主题 assets/ 目录内的白名单静态资源；
// 严格防路径穿越、URL 编码变体、绝对路径与符号链接逃逸。
// 当 API 提供 active 远程主题（DEBT-M2-001）时，按 active 主题 assets 清单代理远程资源；
// API 不可用/资源缺失/降级时回退本地默认主题（themes/default）。
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { defaultThemeDir } from './loader';
import {
  getThemeSourceMode,
  isNextDynamicServerError,
  resolveActiveThemeBundle,
  resolveThemeApiBase,
  THEME_API_TIMEOUT_MS,
  type FetchLike,
  type ResolvedActiveTheme,
  type RemoteThemeAssetMeta,
} from './remote';

export const THEME_ASSET_URL_PREFIX = '/theme-assets';

export const ALLOWED_ASSET_CONTENT_TYPES: Record<string, string> = {
  '.svg': 'image/svg+xml; charset=utf-8',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.webp': 'image/webp',
  '.avif': 'image/avif',
  '.woff2': 'font/woff2',
};

const CACHE_CONTROL = 'public, max-age=3600, stale-while-revalidate=86400';
/** 远程主题资源与契约一致：内容不可变（ETag=sha256）。 */
const REMOTE_CACHE_CONTROL = 'public, max-age=31536000, immutable';
/** 远程资源进程内短缓存（ms）；可用 opts.assetCacheTtlMs 覆盖，0 禁用。 */
export const REMOTE_ASSET_CACHE_TTL_MS = 60_000;
const REMOTE_ASSET_TIMEOUT_MS = THEME_API_TIMEOUT_MS;
const MAX_REMOTE_ASSET_CACHE_ENTRIES = 64;
const DIR_SEGMENT_RE = /^[a-z0-9][a-z0-9_-]*$/;
const FILE_SEGMENT_RE = /^[a-z0-9][a-z0-9_-]*(?:\.[a-z0-9_-]+)*\.[a-z0-9]+$/;

export interface ParsedThemeAssetPath {
  ok: boolean;
  status: 200 | 400 | 404;
  segments: string[];
  reason?: string;
}

function bad(status: 400 | 404, reason: string): ParsedThemeAssetPath {
  return { ok: false, status, segments: [], reason };
}

/**
 * 校验请求 pathname（原始 URL pathname，未解码）：
 * - 任何 `%`（URL 编码变体）、反斜杠、NUL 一律 400，避免二次解码绕过与编码穿越；
 * - `.`/`..`/隐藏段/绝对路径/空段 -> 400；
 * - 目录段只允许小写字母/数字/_/-；文件名同规则并带白名单扩展名，非白名单扩展名 -> 404。
 */
export function parseThemeAssetPathname(pathname: string): ParsedThemeAssetPath {
  const raw = pathname.split('?')[0].split('#')[0];
  const prefix = `${THEME_ASSET_URL_PREFIX}/`;
  if (raw === THEME_ASSET_URL_PREFIX || !raw.startsWith(prefix)) {
    return bad(404, 'not under theme-assets prefix');
  }
  if (raw.length > 600) return bad(400, 'path too long');
  const rest = raw.slice(prefix.length);
  if (rest === '') return bad(404, 'empty asset path'); // 不提供目录列表
  if (rest.includes('\\') || rest.includes('\0') || rest.includes('%')) {
    return bad(400, 'encoded or unsafe characters');
  }
  if (rest.startsWith('/')) return bad(400, 'absolute path');

  const segments = rest.split('/');
  if (segments.length > 10) return bad(400, 'too many segments');

  for (let i = 0; i < segments.length; i += 1) {
    const seg = segments[i] ?? '';
    if (seg === '' || seg === '.' || seg === '..' || seg.startsWith('.')) {
      return bad(400, 'traversal or hidden segment');
    }
    if (seg.length > 128) return bad(400, 'segment too long');
    if (/[\u0000-\u001f\u007f]/.test(seg)) return bad(400, 'control characters');
    const isLast = i === segments.length - 1;
    if (isLast) {
      if (!FILE_SEGMENT_RE.test(seg) || seg.includes('..')) return bad(400, 'invalid file name');
      const ext = path.extname(seg).toLowerCase();
      if (!Object.prototype.hasOwnProperty.call(ALLOWED_ASSET_CONTENT_TYPES, ext)) {
        return bad(404, 'asset type not allowed');
      }
    } else if (!DIR_SEGMENT_RE.test(seg)) {
      return bad(400, 'invalid directory name');
    }
  }
  return { ok: true, status: 200, segments };
}

export interface AssetLookupResult {
  status: 200 | 304 | 400 | 404;
  body?: Uint8Array;
  contentType?: string;
  etag?: string;
  contentLength?: number;
  cacheControl?: string;
  reason?: string;
}

function validateSegments(segments: unknown): { ok: true; segments: string[] } | { ok: false; status: 400 | 404 } {
  if (!Array.isArray(segments) || segments.length === 0 || segments.length > 10) {
    return { ok: false, status: 400 };
  }
  const out: string[] = [];
  for (let i = 0; i < segments.length; i += 1) {
    const seg = segments[i];
    if (typeof seg !== 'string' || seg.length === 0 || seg.length > 128) return { ok: false, status: 400 };
    if (seg === '.' || seg === '..' || seg.startsWith('.')) return { ok: false, status: 400 };
    if (seg.includes('/') || seg.includes('\\') || seg.includes('%') || seg.includes('\0') || /[\u0000-\u001f\u007f]/.test(seg)) {
      return { ok: false, status: 400 };
    }
    if (seg.includes('..')) return { ok: false, status: 400 };
    const isLast = i === segments.length - 1;
    if (isLast) {
      if (!FILE_SEGMENT_RE.test(seg)) return { ok: false, status: 400 };
      const ext = path.extname(seg).toLowerCase();
      if (!Object.prototype.hasOwnProperty.call(ALLOWED_ASSET_CONTENT_TYPES, ext)) return { ok: false, status: 404 };
    } else if (!DIR_SEGMENT_RE.test(seg)) {
      return { ok: false, status: 400 };
    }
    out.push(seg);
  }
  return { ok: true, segments: out };
}

/**
 * 从主题目录读取 assets/<segments...>：
 * - 逐段 lstat 拒绝符号链接（含 assets 目录本身）；
 * - realpath 二次确认最终文件仍位于 assets 真实目录内；
 * - 仅返回普通文件，目录/缺失/非法类型分别 404。
 */
export function resolveThemeAsset(themeDir: string, segmentsInput: unknown): AssetLookupResult {
  const checked = validateSegments(segmentsInput);
  if (!checked.ok) return { status: checked.status, reason: 'invalid asset path' };
  const segments = checked.segments;

  const themeAbs = path.resolve(themeDir);
  const assetsAbs = path.join(themeAbs, 'assets');
  let realRoot: string;
  try {
    const rootStat = fs.lstatSync(assetsAbs);
    if (rootStat.isSymbolicLink() || !rootStat.isDirectory()) {
      return { status: 404, reason: 'assets directory unavailable' };
    }
    realRoot = fs.realpathSync(assetsAbs);
  } catch {
    return { status: 404, reason: 'assets directory unavailable' };
  }

  let current = realRoot;
  for (let i = 0; i < segments.length; i += 1) {
    const seg = segments[i] as string;
    const next = path.join(current, seg);
    const rel = path.relative(realRoot, next);
    if (rel === '' || rel.startsWith('..') || path.isAbsolute(rel)) {
      return { status: 400, reason: 'path escapes assets directory' };
    }
    let stat: fs.Stats;
    try {
      stat = fs.lstatSync(next);
    } catch {
      return { status: 404, reason: 'asset not found' };
    }
    if (stat.isSymbolicLink()) return { status: 404, reason: 'symlink not allowed' };
    const isLast = i === segments.length - 1;
    if (isLast) {
      if (!stat.isFile()) return { status: 404, reason: 'not a regular file' };
    } else if (!stat.isDirectory()) {
      return { status: 404, reason: 'not a directory' };
    }
    current = next;
  }

  let realFile: string;
  try {
    realFile = fs.realpathSync(current);
  } catch {
    return { status: 404, reason: 'asset not found' };
  }
  const relFile = path.relative(realRoot, realFile);
  if (relFile === '' || relFile.startsWith('..') || path.isAbsolute(relFile)) {
    return { status: 400, reason: 'resolved path escapes assets directory' };
  }
  if (relFile !== segments.join(path.sep)) {
    return { status: 404, reason: 'resolved path mismatch' };
  }

  let body: Buffer;
  try {
    body = fs.readFileSync(realFile);
  } catch {
    return { status: 404, reason: 'asset unreadable' };
  }
  const fileName = segments[segments.length - 1] as string;
  const contentType = ALLOWED_ASSET_CONTENT_TYPES[path.extname(fileName).toLowerCase()];
  if (!contentType) return { status: 404, reason: 'asset type not allowed' };
  const etag = `"${crypto.createHash('sha256').update(body).digest('hex')}"`;

  return {
    status: 200,
    body: new Uint8Array(body),
    contentType,
    etag,
    contentLength: body.byteLength,
    cacheControl: CACHE_CONTROL,
  };
}

function plainError(status: 400 | 404): Response {
  return new Response(status === 400 ? 'Bad Request' : 'Not Found', {
    status,
    headers: {
      'Content-Type': 'text/plain; charset=utf-8',
      'Cache-Control': 'no-store',
      'X-Content-Type-Options': 'nosniff',
    },
  });
}

function rawSegmentsMatch(rawSegments: string[] | undefined, expected: string[]): boolean {
  if (rawSegments === undefined) return true;
  if (!Array.isArray(rawSegments) || rawSegments.length !== expected.length) return false;
  for (let i = 0; i < rawSegments.length; i += 1) {
    if (rawSegments[i] !== expected[i]) return false;
  }
  return true;
}

/**
 * Route Handler 公共入口：rawSegments 为 Next 捕获的 params.path（已解码数组），
 * 必须与原始 pathname 校验结果完全一致，防止编码变体绕过。
 */
export function handleThemeAssetRequest(
  request: Request,
  rawSegments?: string[],
  themeDir: string = defaultThemeDir(),
): Response {
  const url = new URL(request.url);
  const parsed = parseThemeAssetPathname(url.pathname);
  if (!parsed.ok) return plainError(parsed.status === 404 ? 404 : 400);

  if (!rawSegmentsMatch(rawSegments, parsed.segments)) return plainError(400);

  const result = resolveThemeAsset(themeDir, parsed.segments);
  if (result.status === 400) return plainError(400);
  if (result.status !== 200 || !result.body || !result.etag || !result.contentType || !result.cacheControl) {
    return plainError(404);
  }

  const ifNoneMatch = request.headers.get('if-none-match');
  if (ifNoneMatch && ifNoneMatch.split(',').map((s) => s.trim()).includes(result.etag)) {
    return new Response(null, {
      status: 304,
      headers: {
        ETag: result.etag,
        'Cache-Control': result.cacheControl,
        'X-Content-Type-Options': 'nosniff',
      },
    });
  }

  const bodyCopy = new Uint8Array(result.body.length);
  bodyCopy.set(result.body);
  return new Response(bodyCopy.buffer, {
    status: 200,
    headers: {
      'Content-Type': result.contentType,
      'Content-Length': String(result.contentLength ?? result.body.byteLength),
      'Cache-Control': result.cacheControl,
      ETag: result.etag,
      'X-Content-Type-Options': 'nosniff',
      'Content-Security-Policy': "default-src 'none'; sandbox",
    },
  });
}

// ---- 远程 active 主题资源代理（DEBT-M2-001 前端部分） ----

interface CachedRemoteAsset {
  body: Uint8Array;
  contentType: string;
  etag: string;
  contentLength: number;
  expiresAt: number;
}

const remoteAssetCache = new Map<string, CachedRemoteAsset>();

/** 测试用：清空远程主题资源字节缓存。 */
export function resetThemeAssetCacheForTests(): void {
  remoteAssetCache.clear();
}

function assetErrorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

function ifNoneMatchHits(header: string | null, etag: string): boolean {
  if (!header) return false;
  return header
    .split(',')
    .map((s) => s.trim())
    .some((token) => token === etag || token === '*');
}

function remoteAssetResponse(entry: CachedRemoteAsset): Response {
  const bodyCopy = new Uint8Array(entry.body.length);
  bodyCopy.set(entry.body);
  return new Response(bodyCopy.buffer, {
    status: 200,
    headers: {
      'Content-Type': entry.contentType,
      'Content-Length': String(entry.contentLength),
      'Cache-Control': REMOTE_CACHE_CONTROL,
      ETag: entry.etag,
      'X-Content-Type-Options': 'nosniff',
      'Content-Security-Policy': "default-src 'none'; sandbox",
    },
  });
}

export interface HandleThemeAssetRequestAsyncOptions {
  /** 注入 fetch 实现（测试用），默认 globalThis.fetch。 */
  fetchImpl?: FetchLike;
  /** 注入时钟（测试缓存 TTL 用），默认 Date.now。 */
  now?: () => number;
  /** 覆盖 API 基地址。 */
  apiBase?: string;
  /** 远程请求超时（ms），默认 1500。 */
  timeoutMs?: number;
  /** 本地默认主题目录（回退用），默认 defaultThemeDir()。 */
  themeDir?: string;
  /** 远程资源字节缓存 TTL（ms），默认 60000；0 禁用缓存。 */
  assetCacheTtlMs?: number;
}

/**
 * 代理远程 active 主题资源：成功返回带 Content-Type/ETag/Cache-Control/nosniff/CSP 的响应；
 * API 失败（404/503/网络/超时/内容校验和不符）返回 null，由调用方回退本地默认主题。
 */
async function proxyRemoteThemeAsset(
  request: Request,
  asset: RemoteThemeAssetMeta,
  resolved: ResolvedActiveTheme,
  opts: HandleThemeAssetRequestAsyncOptions,
): Promise<Response | null> {
  const info = resolved.info;
  if (!info) return null;

  const contentType = ALLOWED_ASSET_CONTENT_TYPES[path.extname(asset.relPath).toLowerCase()];
  if (!contentType) return null;

  const etag = `"${asset.sha256}"`;
  // 客户端已有当前 active 资源版本：无需回源/拉取字节，直接 304。
  if (ifNoneMatchHits(request.headers.get('if-none-match'), etag)) {
    return new Response(null, {
      status: 304,
      headers: {
        ETag: etag,
        'Cache-Control': REMOTE_CACHE_CONTROL,
        'X-Content-Type-Options': 'nosniff',
      },
    });
  }

  const now = opts.now ?? Date.now;
  const ttlMs = opts.assetCacheTtlMs ?? REMOTE_ASSET_CACHE_TTL_MS;
  const cacheKey = `${asset.sha256}:${asset.relPath}`;
  const cached = ttlMs > 0 ? remoteAssetCache.get(cacheKey) : undefined;
  if (cached && now() < cached.expiresAt) return remoteAssetResponse(cached);
  if (cached) remoteAssetCache.delete(cacheKey);

  const url = `${resolveThemeApiBase(opts.apiBase)}${info.assetsUrlPrefix}/${asset.relPath}`;
  const fetchImpl = opts.fetchImpl ?? (fetch as unknown as FetchLike);
  let res: Response;
  try {
    res = await fetchImpl(url, {
      method: 'GET',
      headers: { Accept: contentType },
      cache: 'no-store',
      signal: AbortSignal.timeout(opts.timeoutMs ?? REMOTE_ASSET_TIMEOUT_MS),
    });
  } catch (err) {
    if (isNextDynamicServerError(err)) throw err;
    console.warn(`[theme-assets] 远程主题资源拉取失败（${asset.relPath}）：${assetErrorMessage(err)}；回退本地默认主题`);
    return null;
  }
  if (!res.ok) {
    console.warn(`[theme-assets] 远程主题资源不可用（HTTP ${res.status}，${asset.relPath}）；回退本地默认主题`);
    return null;
  }

  let bytes: Uint8Array;
  try {
    bytes = new Uint8Array(await res.arrayBuffer());
  } catch (err) {
    console.warn(`[theme-assets] 远程主题资源读取失败（${asset.relPath}）：${assetErrorMessage(err)}；回退本地默认主题`);
    return null;
  }
  const actual = crypto.createHash('sha256').update(bytes).digest('hex');
  if (actual !== asset.sha256) {
    console.warn(`[theme-assets] 远程主题资源内容与清单 sha256 不一致（${asset.relPath}）；回退本地默认主题`);
    return null;
  }

  const entry: CachedRemoteAsset = {
    body: bytes,
    contentType,
    etag,
    contentLength: bytes.byteLength,
    expiresAt: now() + ttlMs,
  };
  if (ttlMs > 0) {
    if (remoteAssetCache.size >= MAX_REMOTE_ASSET_CACHE_ENTRIES) {
      const oldestKey = remoteAssetCache.keys().next().value;
      if (typeof oldestKey === 'string') remoteAssetCache.delete(oldestKey);
    }
    remoteAssetCache.set(cacheKey, entry);
  }
  return remoteAssetResponse(entry);
}

/**
 * Route Handler 异步入口（route.ts 使用）：
 * 1) 先执行与同步版本完全相同的 pathname / rawSegments 安全校验；
 * 2) THEME_SOURCE !== 'local' 且 active 主题来自 API 时，仅代理属于 active 主题 assets 清单的资源；
 * 3) 其余情况（本地主题、未列入清单、API 失败）一律回退 handleThemeAssetRequest（本地默认主题）。
 */
export async function handleThemeAssetRequestAsync(
  request: Request,
  rawSegments?: string[],
  opts: HandleThemeAssetRequestAsyncOptions = {},
): Promise<Response> {
  const url = new URL(request.url);
  const parsed = parseThemeAssetPathname(url.pathname);
  if (!parsed.ok) return plainError(parsed.status === 404 ? 404 : 400);
  if (!rawSegmentsMatch(rawSegments, parsed.segments)) return plainError(400);

  const themeDir = opts.themeDir ?? defaultThemeDir();

  if (getThemeSourceMode() !== 'local') {
    try {
      const resolved = await resolveActiveThemeBundle({
        fetchImpl: opts.fetchImpl,
        now: opts.now,
        apiBase: opts.apiBase,
        timeoutMs: opts.timeoutMs,
      });
      if (resolved.source === 'api' && resolved.info) {
        const relPath = parsed.segments.join('/');
        const asset = resolved.info.assets.find((item) => item.relPath === relPath);
        if (asset) {
          const response = await proxyRemoteThemeAsset(request, asset, resolved, opts);
          if (response) return response;
        }
      }
    } catch (err) {
      if (isNextDynamicServerError(err)) throw err;
      console.warn(`[theme-assets] 远程主题资源代理异常：${assetErrorMessage(err)}；回退本地默认主题`);
    }
  }

  return handleThemeAssetRequest(request, rawSegments, themeDir);
}
