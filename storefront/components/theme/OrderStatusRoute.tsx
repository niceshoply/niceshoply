'use client';
// /orders/[id] 客户端数据适配层：
// 保留旧版订单详情的数据获取与鉴权方式（localStorage Bearer token + X-Cart-Token），
// 通过 adaptOrder 映射为 order-status 模板上下文后交给 ThemeRenderer 渲染；
// 取消/确认收货/创建沙箱支付等核心动作由 order-status 组件在提供 onReload 时渲染。
import { useCallback, useEffect, useState } from 'react';
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { api } from '@/lib/api';
import { cartHeaders, getTokens } from '@/lib/session';
import { adaptOrder, type OrderView } from '@/lib/theme/adapters';
import type { ResolvedPage, TokenSet } from '@/lib/theme/types';

export interface OrderStatusRouteProps {
  page: ResolvedPage;
  locale: string;
  tokens?: TokenSet;
  orderId: string;
}

export function OrderStatusRoute({ page, locale, tokens, orderId }: OrderStatusRouteProps) {
  const [order, setOrder] = useState<OrderView | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const r = await api<unknown>(`/api/v1/orders/${encodeURIComponent(orderId)}`, {
        token: getTokens()?.access_token ?? null,
        headers: cartHeaders(),
      });
      if (r.status === 200) {
        const adapted = adaptOrder(r.data);
        if (adapted) {
          setOrder(adapted);
          setError(null);
        } else {
          setOrder(null);
          setError('订单数据格式无效');
        }
      } else if (r.status === 401) {
        setOrder(null);
        setError('请先登录后查看订单');
      } else if (r.status === 404) {
        setOrder(null);
        setError('订单不存在或无权访问');
      } else {
        setOrder(null);
        setError(r.error ?? '加载失败');
      }
    } catch {
      setOrder(null);
      setError('无法连接 API');
    } finally {
      setLoading(false);
    }
  }, [orderId]);

  useEffect(() => {
    load().catch(() => undefined);
  }, [load]);

  return (
    <ThemeRenderer
      page={page}
      locale={locale}
      tokens={tokens}
      ctx={{
        locale,
        params: { id: orderId },
        searchParams: {},
        data: {
          order: order ?? undefined,
          orderStatusState: { loading, error },
          orderStatusActions: { onReload: () => { load().catch(() => undefined); } },
        },
      }}
    />
  );
}
