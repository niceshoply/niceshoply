// /products：商品列表与筛选（collection 模板）；?q= 兼容重定向到 /search。
import { redirect } from 'next/navigation';
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { assembleProductsData } from '@/lib/route-data';
import { buildThemePageProps } from '@/lib/theme/page-props';
import { firstParam, type RawSearchParams } from '@/lib/theme/routes';

export const dynamic = 'force-dynamic';

export default async function ProductsPage({ searchParams }: { searchParams: Promise<RawSearchParams> }) {
  const sp = await searchParams;
  const q = firstParam(sp, 'q').trim();
  if (q) {
    redirect(`/search?q=${encodeURIComponent(q.slice(0, 200))}`);
  }
  const data = await assembleProductsData(sp);
  const props = await buildThemePageProps('collection', { searchParams: sp, data, routePath: '/products' });
  return <ThemeRenderer {...props} />;
}
