// /collections/[handle]：分类详情与分类商品（collection 模板）；分类 404 -> notFound()。
import { notFound } from 'next/navigation';
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { assembleCollectionData } from '@/lib/route-data';
import { isValidHandle } from '@/lib/theme/adapters';
import { buildThemePageProps } from '@/lib/theme/page-props';
import type { RawSearchParams } from '@/lib/theme/routes';

export const dynamic = 'force-dynamic';

export default async function CollectionDetailPage({
  params,
  searchParams,
}: {
  params: Promise<{ handle: string }>;
  searchParams: Promise<RawSearchParams>;
}) {
  const { handle } = await params;
  if (!isValidHandle(handle)) notFound();
  const sp = await searchParams;
  const result = await assembleCollectionData(handle, sp);
  if (result.notFound) notFound();
  const props = await buildThemePageProps('collection', {
    params: { handle },
    searchParams: sp,
    data: result.data,
    routePath: `/collections/${handle}`,
  });
  return <ThemeRenderer {...props} />;
}
