// 首页：服务端加载默认主题 -> 装配精选分类/精选商品（失败降级）-> 解析 index 模板 -> ThemeRenderer 水合。
import { ThemeRenderer } from '@/components/theme/ThemeRenderer';
import { assembleHomeData } from '@/lib/route-data';
import { buildThemePageProps } from '@/lib/theme/page-props';

export const dynamic = 'force-dynamic';

export default async function HomePage() {
  const data = await assembleHomeData();
  const props = await buildThemePageProps('index', { data, routePath: '/' });
  return <ThemeRenderer {...props} />;
}
