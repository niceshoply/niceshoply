import { handleThemeAssetRequestAsync } from '@/lib/theme/assets';

export const dynamic = 'force-dynamic';

// 主题静态资源：GET /theme-assets/[...path]
// active 主题来自 API 时按 active 主题 assets 清单代理远程资源（/api/v1/theme/active/assets/<path>）；
// 本地默认主题 / 远程不可用时回退读取 themes/default（可用 NS_DEFAULT_THEME_DIR 覆盖）的 assets/ 目录。
export async function GET(
  request: Request,
  context: { params: Promise<{ path: string[] }> },
): Promise<Response> {
  const { path } = await context.params;
  return handleThemeAssetRequestAsync(request, path);
}
