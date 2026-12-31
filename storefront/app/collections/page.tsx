// /collections：全部分类列表 + 全部商品（collection 模板）。
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { assembleCollectionsIndexData } from '@/lib/route-data';
import { buildThemePageProps } from '@/lib/theme/page-props';
import type { RawSearchParams } from '@/lib/theme/routes';

export const dynamic = 'force-dynamic';

export default async function CollectionsPage({ searchParams }: { searchParams: Promise<RawSearchParams> }) {
  const sp = await searchParams;
  const data = await assembleCollectionsIndexData(sp);
  const props = await buildThemePageProps('collection', { searchParams: sp, data, routePath: '/collections' });
  return <ThemeRenderer {...props} />;
}
