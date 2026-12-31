// /blog：文章列表（blog 模板，/api/v1/content/blog/posts）。
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { assembleBlogData } from '@/lib/route-data';
import { buildThemePageProps } from '@/lib/theme/page-props';

export const dynamic = 'force-dynamic';

export default async function BlogPage() {
  const data = await assembleBlogData();
  const props = await buildThemePageProps('blog', { data, routePath: '/blog' });
  return <ThemeRenderer {...props} />;
}
