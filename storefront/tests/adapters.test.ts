// spec: UC-THEME-007, UC-SRCH-007
import { describe, it, expect } from 'vitest';
import {
  adaptArticle,
  adaptBlogPostList,
  adaptBlogPostSummary,
  adaptCollection,
  adaptCollectionList,
  adaptOrder,
  adaptPage,
  adaptProductDetail,
  adaptProductList,
  adaptProductSummary,
  asMoney,
  formatAddress,
  htmlToText,
  isSafeSlug,
  isValidHandle,
  isValidProductHandle,
  isUuid,
  productHref,
  selectFeaturedCollections,
} from '@/lib/theme/adapters';

describe('theme API adapters', () => {
  it('normalizes money objects and falls back to USD without finite amount', () => {
    expect(asMoney({ amount_minor: 1999, currency: 'CNY' })).toEqual({ amount_minor: 1999, currency: 'CNY' });
    expect(asMoney({ amount_minor: 100, currency: '   ' })).toEqual({ amount_minor: 100, currency: 'USD' });
    expect(asMoney({ amount_minor: '100', currency: 'CNY' })).toBeUndefined();
    expect(asMoney(null)).toBeUndefined();
    expect(asMoney([100])).toBeUndefined();
  });

  it('htmlToText strips scripts, converts blocks, decodes entities and neutralizes richtext syntax', () => {
    const text = htmlToText(
      '<h1>Hello &amp; world</h1><script>alert(1)</script><style>.x{display:none}</style>' +
        '<ul><li>One</li><li>Two</li></ul>' +
        '<p>see **bold** and [link](https://example.com)</p>',
    );
    expect(text).toContain('Hello & world');
    expect(text).toContain('- One');
    expect(text).toContain('- Two');
    expect(text).not.toContain('alert(1)');
    expect(text).not.toContain('display:none');
    expect(text).not.toContain('<');
    expect(text).not.toContain('**bold**');
    expect(text).toContain('*\u200b*');
    expect(text).not.toContain('](https://example.com)');
    expect(text).toContain(']\u200b(');
    expect(htmlToText(undefined)).toBe('');
    expect(htmlToText(123)).toBe('');
  });

  it('validates uuids, handles and slugs with strict formats', () => {
    expect(isUuid('123e4567-e89b-12d3-a456-426614174000')).toBe(true);
    expect(isUuid('123e4567e89b12d3a456426614174000')).toBe(false);
    expect(isUuid('not-a-uuid')).toBe(false);
    expect(isValidHandle('tops-2026')).toBe(true);
    expect(isValidHandle('Tops')).toBe(false);
    expect(isValidHandle('../tops')).toBe(false);
    expect(isValidHandle('')).toBe(false);
    expect(isSafeSlug('about-us')).toBe(true);
    expect(isSafeSlug('2026_FAQ')).toBe(true);
    expect(isSafeSlug('../secret')).toBe(false);
    expect(isSafeSlug('a/b')).toBe(false);
  });

  it('validates product handles and builds product links preferring handle with id fallback', () => {
    // 商品 handle（RFC-2027-011）：1..120，小写字母/数字/连字符
    expect(isValidProductHandle('classic-tee')).toBe(true);
    expect(isValidProductHandle('a')).toBe(true);
    expect(isValidProductHandle('a'.repeat(120))).toBe(true);
    expect(isValidProductHandle('a'.repeat(121))).toBe(false);
    expect(isValidProductHandle('Classic-Tee')).toBe(false);
    expect(isValidProductHandle('classic_tee')).toBe(false);
    expect(isValidProductHandle('-classic')).toBe(false);
    expect(isValidProductHandle('classic--tee')).toBe(false);
    expect(isValidProductHandle('')).toBe(false);
    expect(isValidProductHandle(' classic-tee')).toBe(false);

    // 卡片链接：优先 /products/{handle}，缺失或非法 handle 时回退 /products/{id}
    expect(productHref({ id: '123e4567-e89b-12d3-a456-426614174000', handle: 'classic-tee' })).toBe('/products/classic-tee');
    expect(productHref({ id: 'p1' })).toBe('/products/p1');
    expect(productHref({ id: 'p1', handle: '' })).toBe('/products/p1');
    expect(productHref({ id: 'p1', handle: 'Bad Handle' })).toBe('/products/p1');
    expect(productHref({ id: 'p1', handle: 'x'.repeat(121) })).toBe('/products/p1');
  });

  it('adapts product summaries and product lists while dropping invalid rows', () => {
    const summary = adaptProductSummary({
      id: 'p1',
      handle: 'shoe',
      name: 'Shoe',
      summary: 'Nice',
      image_url: '/img.png',
      price_range: { min: { amount_minor: 1000, currency: 'CNY' }, max: { amount_minor: 2000, currency: 'CNY' } },
      available: true,
    });
    expect(summary).toEqual({
      id: 'p1',
      name: 'Shoe',
      handle: 'shoe',
      summary: 'Nice',
      image_url: '/img.png',
      price_range: {
        min: { amount_minor: 1000, currency: 'CNY' },
        max: { amount_minor: 2000, currency: 'CNY' },
      },
      available: true,
    });
    expect(adaptProductSummary({ id: 'p2' })).toBeNull();
    expect(adaptProductSummary('bad')).toBeNull();

    const list = adaptProductList({
      items: [
        { id: 'p1', name: 'One' },
        { id: 'p2' },
        { id: 'p3', name: 'Three', price_range: { min: { amount_minor: 500 } } },
      ],
      next_cursor: 'next-1',
    });
    expect(list.items.map((p) => p.id)).toEqual(['p1', 'p3']);
    expect(list.items[1]?.price_range?.min).toEqual({ amount_minor: 500, currency: 'USD' });
    expect(list.next_cursor).toBe('next-1');
    expect(adaptProductList(null)).toEqual({ items: [], next_cursor: '' });
  });

  it('adapts product detail images, options, attributes and skus and skips malformed entries', () => {
    const detail = adaptProductDetail({
      id: 'p1',
      name: 'Sneaker',
      description: 'desc',
      brand: 'ACME',
      images: [
        { url: 'https://cdn/1.png', alt: 'front', position: 1 },
        { alt: 'missing-url' },
      ],
      options: [
        {
          id: 'o1',
          name: 'Color',
          type: 'color',
          values: [
            { id: 'v1', value: 'Red', position: 1 },
            { id: 'v2', value: '' },
          ],
        },
        { id: 'o2', name: '' },
      ],
      attributes: [
        { definition_id: 'd1', name: 'Material', value: 'Cotton', display_value: 'Cotton', is_long_text: false },
        { name: '', value: '' },
      ],
      skus: [
        {
          id: 's1',
          sku_code: 'SKU-1',
          name: 'Red M',
          price: { amount_minor: 2999, currency: 'CNY' },
          compare_at_price: { amount_minor: 3999, currency: 'CNY' },
          available: true,
          image_url: 'https://cdn/1.png',
          option_values: [
            { option_id: 'o1', option_name: 'Color', value: 'Red' },
            { option_name: 'Size', value: 'M' },
            { option_name: '', value: 'bad' },
          ],
        },
        { id: 's2', sku_code: 'NO-PRICE' },
      ],
    });
    expect(detail).not.toBeNull();
    expect(detail?.images).toEqual([{ url: 'https://cdn/1.png', alt: 'front', position: 1 }]);
    expect(detail?.options).toEqual([
      { id: 'o1', name: 'Color', type: 'color', values: [{ id: 'v1', value: 'Red', position: 1 }] },
    ]);
    expect(detail?.attributes).toHaveLength(1);
    expect(detail?.attributes[0]).toMatchObject({ name: 'Material', value: 'Cotton', is_long_text: false });
    expect(detail?.skus).toHaveLength(1);
    expect(detail?.skus[0]?.price).toEqual({ amount_minor: 2999, currency: 'CNY' });
    expect(detail?.skus[0]?.compare_at_price).toEqual({ amount_minor: 3999, currency: 'CNY' });
    expect(detail?.skus[0]?.available).toBe(true);
    expect(detail?.skus[0]?.option_values).toEqual([
      { option_id: 'o1', option_name: 'Color', value: 'Red' },
      { option_name: 'Size', value: 'M' },
    ]);
    expect(adaptProductDetail({ name: 'no id' })).toBeNull();
  });

  it('adapts collections and selects featured collections by handles and limit', () => {
    expect(adaptCollection({ id: 'c1', name: 'Root', parent_id: null, position: 1 })).toEqual({
      id: 'c1',
      handle: 'c1',
      name: 'Root',
      parent_id: null,
      position: 1,
    });
    const list = adaptCollectionList({
      items: [
        { id: 'c1', handle: 'a', name: 'A' },
        { id: 'c2', handle: 'b', name: 'B' },
        { id: 'c3', handle: 'c', name: 'C' },
        { name: 'invalid' },
      ],
    });
    expect(list.map((c) => c.handle)).toEqual(['a', 'b', 'c']);
    expect(selectFeaturedCollections(list, ['c', 'b'], 2).map((c) => c.handle)).toEqual(['b', 'c']);
    expect(selectFeaturedCollections(list, [], 2).map((c) => c.handle)).toEqual(['a', 'b']);
    expect(selectFeaturedCollections(list, ['a'], 0)).toEqual([]);
  });

  it('adapts CMS page and article body_html into safe plain text', () => {
    const page = adaptPage({
      id: 'pg1',
      slug: 'about',
      title: 'About',
      body_html: '<h1>Hello</h1><script>steal()</script><p>Body copy</p>',
      published_at: '2026-01-01',
    });
    expect(page).toEqual({
      id: 'pg1',
      slug: 'about',
      title: 'About',
      content: expect.stringContaining('Hello'),
      published_at: '2026-01-01',
    });
    expect(page?.content).toContain('Body copy');
    expect(page?.content).not.toContain('steal()');
    expect(page?.content).not.toContain('<');
    expect(adaptPage({})).toBeNull();

    const article = adaptArticle({
      id: 'a1',
      slug: 'news',
      title: 'News',
      body_html: '<p>Paragraph</p>',
      author: 'Editor',
      published_at: '2026-02-02',
    });
    expect(article).toMatchObject({ id: 'a1', slug: 'news', title: 'News', author: 'Editor', content: 'Paragraph' });
    expect(adaptArticle(null)).toBeNull();
  });

  it('adapts blog summaries with handle alias and list cursor', () => {
    expect(adaptBlogPostSummary({ id: 'b1', slug: 'hello-world', title: 'Hello', excerpt: 'ex' })).toEqual({
      id: 'b1',
      slug: 'hello-world',
      handle: 'hello-world',
      title: 'Hello',
      excerpt: 'ex',
    });
    expect(adaptBlogPostSummary({ id: 'b2', title: 'No slug' })).toEqual({
      id: 'b2',
      slug: 'b2',
      handle: 'b2',
      title: 'No slug',
    });
    const list = adaptBlogPostList({
      items: [{ id: 'b1', slug: 'one', title: 'One' }, { title: 'no id' }],
      next_cursor: 'c2',
    });
    expect(list.items).toHaveLength(1);
    expect(list.next_cursor).toBe('c2');
  });

  it('adapts orders with items, shipments, address text and totals', () => {
    expect(
      formatAddress({ recipient_name: ' Alice ', line1: '1 Main St', city: 'Hangzhou', country_code: 'CN', line2: '' }),
    ).toBe('Alice, 1 Main St, Hangzhou, CN');
    expect(formatAddress({})).toBeUndefined();

    const order = adaptOrder({
      id: 'o1',
      order_number: 'NS-1001',
      status: 'paid',
      payment_status: 'paid',
      fulfillment_status: 'unfulfilled',
      refund_status: 'none',
      subtotal: { amount_minor: 3000, currency: 'CNY' },
      discount_total: { amount_minor: 500, currency: 'CNY' },
      tax_total: { amount_minor: 100, currency: 'CNY' },
      shipping_total: { amount_minor: 200, currency: 'CNY' },
      grand_total: { amount_minor: 2800, currency: 'CNY' },
      created_at: '2026-03-03',
      items: [
        {
          id: 'i1',
          product_name: 'Shoe',
          sku_code: 'SKU-1',
          quantity: 2,
          unit_price: { amount_minor: 1500, currency: 'CNY' },
          line_total: { amount_minor: 3000, currency: 'CNY' },
          options: [{ option_name: 'Size', value: 'M' }, { option_name: '', value: 'bad' }],
        },
        { id: 'i2', product_name: 'No qty' },
      ],
      shipments: [
        { id: 'sh1', carrier: 'SF', tracking_number: 'TRK1', shipped_at: '2026-03-04' },
        { carrier: '', tracking_number: '' },
      ],
      shipping_address: { recipient_name: 'Alice', line1: '1 Main St', city: 'Hangzhou', country_code: 'CN' },
    });
    expect(order).not.toBeNull();
    expect(order?.items).toHaveLength(1);
    expect(order?.items[0]?.options).toEqual([{ option_name: 'Size', value: 'M' }]);
    expect(order?.shipments).toEqual([{ id: 'sh1', carrier: 'SF', tracking_number: 'TRK1', shipped_at: '2026-03-04' }]);
    expect(order?.shipping?.address).toBe('Alice, 1 Main St, Hangzhou, CN');
    expect(order?.shipping?.tracking_number).toBe('TRK1');
    expect(order?.shipping?.carrier).toBe('SF');
    expect(order?.grand_total).toEqual({ amount_minor: 2800, currency: 'CNY' });
    expect(order?.refund_status).toBe('none');
    expect(order?.shipping_address).toEqual({
      recipient_name: 'Alice',
      line1: '1 Main St',
      city: 'Hangzhou',
      country_code: 'CN',
    });
    expect(adaptOrder({ id: 'o1' })).toBeNull();
  });
});
