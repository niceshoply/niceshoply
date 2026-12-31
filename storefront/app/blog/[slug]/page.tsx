// /blog/[slug]：文章详情（article 模板）；404 -> notFound()，API 不可达 -> 错误态降级。
import { notFound } from 'next/navigation';
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { assembleArticleData } from '@/lib/route-data';
import { isSafeSlug } from '@/lib/theme/adapters';
import { buildThemePageProps } from '@/lib/theme/page-props';

export const dynamic = 'force-dynamic';

export default async function ArticlePage({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  if (!isSafeSlug(slug)) notFound();
  const result = await assembleArticleData(slug);
  if (result.notFound) notFound();
  const props = await buildThemePageProps('article', { params: { slug }, data: result.data, routePath: `/blog/${slug}` });
  return <ThemeRenderer {...props} />;
}
