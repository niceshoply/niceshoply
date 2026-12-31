// spec: UC-THEME-007
import { describe, it, expect } from 'vitest';
import {
  buildRouteContext,
  decideRoute,
  firstParam,
  isLockedRoute,
  normalizeParams,
  normalizeSearchParams,
  resolveRouteTemplate,
} from '@/lib/theme/routes';

describe('theme route decisions and context normalization', () => {
  it('maps theme routes to templates with order lookup before order id', () => {
    const cases: Array<[string, string]> = [
      ['/', 'index'],
      ['/products', 'collection'],
      ['/products/123', 'product'],
      ['/products?q=shoe', 'collection'],
      ['/collections', 'collection'],
      ['/collections/tops', 'collection'],
      ['/search?q=red', 'search'],
      ['/pages/about', 'page'],
      ['/blog', 'blog'],
      ['/blog/hello-world', 'article'],
      ['/cart', 'cart'],
      ['/orders/lookup', 'order-lookup'],
      ['/orders/123e4567-e89b-12d3-a456-426614174000', 'order-status'],
    ];
    for (const [path, template] of cases) {
      const decision = decideRoute(path);
      expect(decision.kind, path).toBe('theme');
      expect(decision.template, path).toBe(template);
      expect(resolveRouteTemplate(path), path).toBe(template);
    }
  });

  it('marks checkout, payment, login, register, auth and admin routes as locked', () => {
    const locked = [
      '/checkout',
      '/checkout/success',
      '/payment',
      '/payment/result',
      '/payment/callback',
      '/login',
      '/register',
      '/auth/callback',
      '/admin',
      '/admin/themes',
    ];
    for (const path of locked) {
      expect(isLockedRoute(path), path).toBe(true);
      expect(resolveRouteTemplate(path), path).toBeNull();
      expect(decideRoute(path).kind, path).toBe('locked');
    }
    expect(isLockedRoute('/products')).toBe(false);
    expect(isLockedRoute('/orders/lookup')).toBe(false);
  });

  it('keeps orders list and unknown routes on the legacy implementation', () => {
    for (const path of ['/orders', '/orders?status=paid', '/account', '/collections/a/b', '/orderz']) {
      const decision = decideRoute(path);
      expect(decision.kind, path).toBe('legacy');
      expect(decision.template, path).toBeUndefined();
    }
    expect(decideRoute('/orders').reason).toContain('我的订单列表');
  });

  it('sanitizes params and search params by key, control characters, length and array caps', () => {
    const long = 'x'.repeat(400);
    const params = normalizeParams({
      'good-key': `  hi\u0000there\u0007  `,
      'bad key': 'ignored',
      arr: ['first', 'second'],
      num: 123 as unknown as string,
      empty: '   ',
      long,
    });
    expect(params['good-key']).toBe('hithere');
    expect(params.arr).toBe('first');
    expect(params['bad key']).toBeUndefined();
    expect(params.num).toBeUndefined();
    expect(params.empty).toBeUndefined();
    expect(params.long).toHaveLength(200);

    const many = Array.from({ length: 30 }, (_, i) => `v${i}`);
    const sp = normalizeSearchParams({
      q: ' shoe\u0000 ',
      attributes: many,
      'bad key': 'x',
      empty: '',
      mixed: ['a', 5 as unknown as string, 'b'],
      big: 'y'.repeat(500),
    });
    expect(sp.q).toBe('shoe');
    expect(Array.isArray(sp.attributes)).toBe(true);
    expect((sp.attributes as string[]).length).toBe(20);
    expect(sp['bad key']).toBeUndefined();
    expect(sp.empty).toBeUndefined();
    expect(sp.mixed).toEqual(['a', 'b']);
    expect(sp.big).toHaveLength(300);
  });

  it('builds route context with locale default and normalized params/searchParams/data', () => {
    const data = { routePath: '/products' };
    const ctx = buildRouteContext({
      params: { id: 'p1' },
      searchParams: { q: ' shoe ', sort: 'price_asc' },
      data,
    });
    expect(ctx.locale).toBe('zh-CN');
    expect(ctx.params).toEqual({ id: 'p1' });
    expect(ctx.searchParams).toEqual({ q: 'shoe', sort: 'price_asc' });
    expect(ctx.data).toBe(data);

    const defaultCtx = buildRouteContext();
    expect(defaultCtx).toEqual({ locale: 'zh-CN', params: {}, searchParams: {}, data: {} });
    expect(buildRouteContext({ locale: 'en' }).locale).toBe('en');
  });

  it('firstParam returns the first string value or an empty string', () => {
    expect(firstParam({ q: 'shoe' }, 'q')).toBe('shoe');
    expect(firstParam({ q: ['a', 'b'] }, 'q')).toBe('a');
    expect(firstParam({ q: [] }, 'q')).toBe('');
    expect(firstParam({ q: 1 as unknown as string }, 'q')).toBe('');
    expect(firstParam({}, 'q')).toBe('');
    expect(firstParam(undefined, 'q')).toBe('');
  });
});
