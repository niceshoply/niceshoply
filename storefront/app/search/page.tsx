// /search：商品搜索（search 模板，/api/v1/catalog/search，支持 q/sort/价格/属性筛选）。
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { assembleSearchData } from '@/lib/route-data';
import { buildThemePageProps } from '@/lib/theme/page-props';
import type { RawSearchParams } from '@/lib/theme/routes';

export const dynamic = 'force-dynamic';

export default async function SearchPage({ searchParams }: { searchParams: Promise<RawSearchParams> }) {
  const sp = await searchParams;
  const data = await assembleSearchData(sp);
  const props = await buildThemePageProps('search', { searchParams: sp, data, routePath: '/search' });
  return <ThemeRenderer {...props} />;
}
