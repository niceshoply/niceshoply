'use client';
import type { ThemeComponentProps } from './registry';
import { money } from '@/lib/api';

export function PriceTag(props: ThemeComponentProps) {
  return <span>{money(props.money)}</span>;
}
