'use client';
// not-found 与 app-block（Theme App Extension 容器，规范 §11 / REQ-NICESHOPLY-061）。
// v0.1 未安装/未授权对应 Remote App 时 app-block 不渲染且不报错；
// 已安装时仅渲染 sandbox iframe，主题内容本身没有任何脚本执行能力。
import { SafeLink, Section, str, type ThemeComponentProps } from './shared';

export function NotFound({ settings, ctx }: ThemeComponentProps) {
  const heading = str(settings, 'heading', 'Page not found');
  const message = str(settings, 'message');
  const rawButtonLabel = str(settings, 'button_label', 'Back to home');
  const buttonLink = str(settings, 'button_link', '/');
  const zh = ctx.locale === 'zh-CN';
  const buttonLabel = zh && rawButtonLabel === 'Back to home' ? '返回首页' : rawButtonLabel;
  return (
    <Section className="au-notfound">
      <span className="au-notfound-code" aria-hidden="true">404</span>
      <h1>{zh && heading === 'Page not found' ? '页面不存在' : heading}</h1>
      {message ? <p className="au-notfound-msg">{message}</p> : (
        <p className="au-notfound-msg">{zh ? '你访问的页面不存在或已被移动。' : 'The page you requested does not exist.'}</p>
      )}
      <SafeLink href={buttonLink} className="au-solid-btn">{buttonLabel}</SafeLink>
      <div className="au-notfound-links">
        <a href="/products">{zh ? '浏览全部商品 →' : 'Shop all →'}</a>
        <a href="/blog">{zh ? '品牌杂志 →' : 'Journal →'}</a>
        <a href="/orders/lookup">{zh ? '订单查询 →' : 'Order lookup →'}</a>
      </div>
    </Section>
  );
}

interface InstalledThemeApp {
  entry?: string;
  /** 仅当商家已安装且授权时由服务端注入。 */
  granted?: boolean;
}

export function AppBlock({ settings, ctx }: ThemeComponentProps) {
  const appBlockId = str(settings, 'appBlockId');
  if (!appBlockId) return null;

  const installed = (ctx.data.installedThemeApps ?? {}) as Record<string, InstalledThemeApp>;
  const app = installed[appBlockId];

  // 未安装/未授权：不渲染、不报错（规范 §11）。
  if (!app || !app.granted || !app.entry) return null;

  // 仅允许 https 入口（或同源相对路径）；拒绝 javascript:/data: 等。
  const entry = app.entry;
  const safe = entry.startsWith('https://') || (entry.startsWith('/') && !entry.startsWith('//'));
  if (!safe) return null;

  return (
    <div className="ns-app-block au-app-block" data-app-block={appBlockId}>
      <iframe
        title={appBlockId}
        src={entry}
        loading="lazy"
        sandbox="allow-scripts allow-same-origin allow-forms"
        style={{ width: '100%', minHeight: 120, border: 0 }}
      />
    </div>
  );
}
