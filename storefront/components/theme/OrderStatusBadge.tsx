'use client';
import type { ThemeComponentProps } from './registry';

const LABELS: Record<string, string> = {
  pending_payment: '待支付', paid: '已支付', processing: '处理中', fulfilled: '已发货', completed: '已完成', cancelled: '已取消',
  unpaid: '未支付', pending: '支付中', succeeded: '成功', failed: '失败', expired: '已过期',
  partially_refunded: '部分退款', refunded: '已退款', none: '无退款', requested: '退款申请中', processing_refund: '退款处理中',
  unfulfilled: '未发货', partially_fulfilled: '部分发货',
};

export function OrderStatusBadge(props: ThemeComponentProps) {
  const value = String(props.value ?? '');
  return <span className="badge">{LABELS[value] ?? value}</span>;
}
