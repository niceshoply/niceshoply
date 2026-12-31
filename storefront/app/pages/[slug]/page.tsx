// /pages/[slug]：自定义页面（page 模板）；404 -> notFound()，API 不可达 -> 页面错误态降级。
// body_html 经 adapters.htmlToText 转纯文本，由 RichTextView 安全渲染（不使用 dangerouslySetInnerHTML）。
import { notFound } from 'next/navigation';
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { assemblePageData } from '@/lib/route-data';
import { isSafeSlug } from '@/lib/theme/adapters';
import { buildThemePageProps } from '@/lib/theme/page-props';

export const dynamic = 'force-dynamic';

export default async function ContentPage({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  if (!isSafeSlug(slug)) notFound();
  const result = await assemblePageData(slug);
  if (result.notFound) notFound();
  const props = await buildThemePageProps('page', { params: { slug }, data: result.data, routePath: `/pages/${slug}` });
  return <ThemeRenderer {...props} />;
}
