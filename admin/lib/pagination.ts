// 游标分页通用工具：查询串构造、按 key 去重合并与 next_cursor 规范化（品牌、媒体库列表复用）。
export interface PageResponse<T> {
  items: T[];
  next_cursor: string | null;
}

// 将查询参数拼到路径上；空字符串 / null / undefined 不参与编码，避免发送空筛选条件。
export function withQuery(path: string, params: Record<string, string | number | null | undefined>): string {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value === null || value === undefined || value === '') continue;
    search.set(key, String(value));
  }
  const qs = search.toString();
  return qs ? `${path}?${qs}` : path;
}

// 追加下一页并去重：保持先出现顺序（上一页在前，新页在后），避免游标翻页边界重复项。
export function mergeUniquePage<T>(prev: readonly T[], incoming: readonly T[], keyOf: (item: T) => string): T[] {
  const seen = new Set<string>();
  const merged: T[] = [];
  for (const item of prev) {
    const key = keyOf(item);
    if (seen.has(key)) continue;
    seen.add(key);
    merged.push(item);
  }
  for (const item of incoming) {
    const key = keyOf(item);
    if (seen.has(key)) continue;
    seen.add(key);
    merged.push(item);
  }
  return merged;
}

// 规范化后端返回的 next_cursor：null / undefined / 空字符串统一视为「没有下一页」。
export function normalizeNextCursor(value: unknown): string | null {
  return typeof value === 'string' && value.length > 0 ? value : null;
}
