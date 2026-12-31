// 全局 404：使用默认主题 404 模板经 ThemeRenderer 渲染；失败时使用最小兜底树。
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { buildThemePageProps } from '@/lib/theme/page-props';

export default async function NotFound() {
  const props = await buildThemePageProps('404', { routePath: '/404' });
  return <ThemeRenderer {...props} />;
}
