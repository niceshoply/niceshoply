'use client';
// spec: UC-EXT-017
import { useCallback, useEffect, useRef, useState } from 'react';
import {
  buildInitMessage,
  clampSlotHeight,
  fetchAdminSlots,
  isSlotExpired,
  isSlotMessage,
  slotOrigin,
  type AdminSlot,
  type AdminSlotId,
} from '@/lib/slots';

export interface ExtensionSlotHostProps {
  slot: AdminSlotId;
  resourceId: string;
  title?: string;
  height?: number;
}

interface LoadedSlot {
  key: string;
  item: AdminSlot;
  origin: string;
  receivedAtMs: number;
}

type Phase = 'loading' | 'ready' | 'empty' | 'hidden' | 'error';

/**
 * 管理端扩展 Slot iframe 宿主。
 * 安全边界：
 * - iframe 仅允许 HTTPS 入口，sandbox 固定为 allow-scripts allow-forms allow-popups（不含 allow-same-origin）；
 * - session_token 只在收到同源 iframe 的 ready 消息后通过 postMessage 发送，绝不进入 URL/DOM 属性；
 * - postMessage 仅发给精确 origin，不使用 '*'。
 */
export function ExtensionSlotHost({ slot, resourceId, title, height = 320 }: ExtensionSlotHostProps) {
  const initialHeight = clampSlotHeight(height, 320);
  const [loadedItems, setLoadedItems] = useState<LoadedSlot[]>([]);
  const [heights, setHeights] = useState<Record<string, number>>({});
  const [phase, setPhase] = useState<Phase>('loading');
  const [error, setError] = useState<string | null>(null);
  const [reloadNonce, setReloadNonce] = useState(0);

  const iframeRefs = useRef<Record<string, HTMLIFrameElement | null>>({});
  const loadedRef = useRef<LoadedSlot[]>([]);
  const reloadedForKeyRef = useRef<string | null>(null);

  // 每个 (slot, resourceId) 组合最多自动重新拉取一次，避免过期循环刷新。
  const requestReloadOnce = useCallback(() => {
    const key = `${slot}:${resourceId}`;
    if (reloadedForKeyRef.current === key) return;
    reloadedForKeyRef.current = key;
    setReloadNonce((n) => n + 1);
  }, [slot, resourceId]);

  useEffect(() => {
    loadedRef.current = loadedItems;
  }, [loadedItems]);

  useEffect(() => {
    if (!resourceId || resourceId.trim() === '') {
      setLoadedItems([]);
      setPhase('hidden');
      setError(null);
      return;
    }
    let cancelled = false;
    setPhase('loading');
    setError(null);
    fetchAdminSlots(slot, resourceId)
      .then((res) => {
        if (cancelled) return;
        if (res.status === 401) {
          window.location.href = '/login';
          return;
        }
        if (res.status === 403 || res.status === 404) {
          // 无权限/无匹配扩展：静默不渲染，不打扰管理员。
          console.warn(`[ExtensionSlotHost] 跳过 ${slot}（status=${res.status}）`);
          setLoadedItems([]);
          setPhase('hidden');
          return;
        }
        if (res.status !== 200) {
          setLoadedItems([]);
          setPhase('error');
          setError(res.error ?? '扩展加载失败');
          return;
        }
        if (!res.data || !Array.isArray(res.data.items)) {
          setLoadedItems([]);
          setPhase('error');
          setError('扩展返回数据格式异常');
          return;
        }
        const receivedAtMs = Date.now();
        const next: LoadedSlot[] = [];
        res.data.items.forEach((item, index) => {
          const origin = slotOrigin(item?.entry_url);
          if (!origin) {
            console.warn(`[ExtensionSlotHost] 跳过非法入口（${slot} / ${item?.plugin_id ?? 'unknown'}）`);
            return;
          }
          next.push({
            key: `${slot}:${item.plugin_id}:${index}:${reloadNonce}`,
            item,
            origin,
            receivedAtMs,
          });
        });
        setHeights({});
        setLoadedItems(next);
        setPhase(next.length > 0 ? 'ready' : 'empty');
      })
      .catch(() => {
        if (cancelled) return;
        setLoadedItems([]);
        setPhase('error');
        setError('无法连接 API');
      });
    return () => {
      cancelled = true;
    };
  }, [slot, resourceId, reloadNonce]);

  useEffect(() => {
    const onMessage = (event: MessageEvent) => {
      for (const entry of loadedRef.current) {
        const iframe = iframeRefs.current[entry.key];
        if (!iframe || !iframe.contentWindow || event.source !== iframe.contentWindow) continue;
        const origin = slotOrigin(entry.item.entry_url);
        if (!origin || event.origin !== origin) continue;
        if (!isSlotMessage(event.data)) continue;

        if (event.data.type === 'niceshoply:slot:ready') {
          if (typeof event.data.height === 'number') {
            const nextHeight = clampSlotHeight(event.data.height, initialHeight);
            setHeights((prev) => ({ ...prev, [entry.key]: nextHeight }));
          }
          if (isSlotExpired(entry.receivedAtMs, entry.item.expires_in)) {
            // 过期后绝不重发旧 session_token；最多重新拉取一次新 token。
            requestReloadOnce();
            continue;
          }
          iframe.contentWindow.postMessage(buildInitMessage(entry.item), origin);
          continue;
        }

        if (event.data.type === 'niceshoply:slot:resize') {
          const nextHeight = clampSlotHeight(event.data.height, initialHeight);
          setHeights((prev) => ({ ...prev, [entry.key]: nextHeight }));
        }
      }
    };
    window.addEventListener('message', onMessage);
    return () => window.removeEventListener('message', onMessage);
  }, [initialHeight, requestReloadOnce]);

  if (phase === 'error') {
    return (
      <p className="muted slot-error" role="status">
        扩展暂时无法加载{error ? `：${error}` : ''}
      </p>
    );
  }

  if (phase !== 'ready' || loadedItems.length === 0) return null;

  return (
    <section className="slot-host" aria-label={title ?? '扩展插槽'}>
      {title ? <h3 className="slot-title">{title}</h3> : null}
      {loadedItems.map((entry) => {
        const frameHeight = heights[entry.key] ?? initialHeight;
        return (
          <div className="card slot-card" key={entry.key}>
            <div className="muted slot-plugin">{entry.item.plugin_id}</div>
            <iframe
              ref={(el) => {
                if (el) iframeRefs.current[entry.key] = el;
                else delete iframeRefs.current[entry.key];
              }}
              className="slot-frame"
              src={entry.item.entry_url}
              title={`${title ?? '扩展'} - ${entry.item.plugin_id}`}
              sandbox="allow-scripts allow-forms allow-popups"
              referrerPolicy="no-referrer"
              style={{ height: frameHeight }}
            />
          </div>
        );
      })}
    </section>
  );
}
