// 公开 API JSON -> 主题组件视图的纯函数适配器。
// 本模块不依赖 fs / 网络 / React，可在服务端数据装配、客户端组件与 vitest 中复用。
// 所有字段均按白名单读取并归一化；不执行、不保留原始 HTML（body_html 统一转为纯文本）。

export interface MoneyView {
  amount_minor: number;
  currency: string;
}

export interface PriceRangeView {
  min?: MoneyView;
  max?: MoneyView;
}

export interface ProductSummaryView {
  id: string;
  handle?: string;
  name: string;
  summary?: string;
  image_url?: string;
  price_range?: PriceRangeView;
  available?: boolean;
}

export interface ProductListResult {
  items: ProductSummaryView[];
  next_cursor: string;
}

export interface ProductImageView {
  url: string;
  alt?: string;
  position?: number;
}

export interface OptionValueView {
  id?: string;
  value: string;
  position?: number;
}

export interface ProductOptionView {
  id: string;
  name: string;
  type: string;
  values: OptionValueView[];
}

export interface OptionSelectionView {
  option_id?: string;
  option_name: string;
  value: string;
}

export interface SkuView {
  id: string;
  sku_code: string;
  name?: string;
  price: MoneyView;
  compare_at_price?: MoneyView;
  available: boolean;
  image_url?: string;
  option_values: OptionSelectionView[];
}

export interface ProductAttributeView {
  definition_id?: string;
  name: string;
  type?: string;
  value: string;
  display_value?: string;
  is_long_text?: boolean;
}

export interface ProductDetailView {
  id: string;
  handle?: string;
  name: string;
  description?: string;
  brand?: string;
  images: ProductImageView[];
  options: ProductOptionView[];
  attributes: ProductAttributeView[];
  skus: SkuView[];
}

export interface CollectionView {
  id: string;
  handle: string;
  name: string;
  description?: string;
  image_url?: string;
  parent_id?: string | null;
  position?: number;
}

export interface CmsPageView {
  id?: string;
  slug?: string;
  title: string;
  content: string;
  published_at?: string;
}

export interface BlogPostSummaryView {
  id: string;
  slug: string;
  handle: string;
  title: string;
  excerpt?: string;
  author?: string;
  published_at?: string;
}

export interface BlogPostListResult {
  items: BlogPostSummaryView[];
  next_cursor: string;
}

export interface ArticleView {
  id?: string;
  slug?: string;
  title: string;
  content: string;
  author?: string;
  published_at?: string;
}

export interface OrderItemView {
  id: string;
  product_name: string;
  sku_code?: string;
  quantity: number;
  unit_price?: MoneyView;
  line_total?: MoneyView;
  options: { option_name: string; value: string }[];
}

export interface ShipmentView {
  id?: string;
  carrier: string;
  tracking_number: string;
  shipped_at?: string;
}

export interface OrderView {
  id: string;
  order_number: string;
  status: string;
  payment_status: string;
  fulfillment_status?: string;
  refund_status?: string;
  subtotal?: MoneyView;
  discount_total?: MoneyView;
  tax_total?: MoneyView;
  shipping_total?: MoneyView;
  grand_total?: MoneyView;
  items: OrderItemView[];
  shipments: ShipmentView[];
  shipping?: { address?: string; tracking_number?: string; carrier?: string };
  shipping_address?: Record<string, string>;
  created_at?: string;
}

export type RawRecord = Record<string, unknown>;

export function asRecord(v: unknown): RawRecord | null {
  return v !== null && typeof v === 'object' && !Array.isArray(v) ? (v as RawRecord) : null;
}

function asArray(v: unknown): unknown[] {
  return Array.isArray(v) ? v : [];
}

function asString(v: unknown): string | undefined {
  return typeof v === 'string' ? v : undefined;
}

function asNumber(v: unknown): number | undefined {
  return typeof v === 'number' && Number.isFinite(v) ? v : undefined;
}

function asBoolean(v: unknown, fallback = false): boolean {
  return typeof v === 'boolean' ? v : fallback;
}

export function asMoney(v: unknown): MoneyView | undefined {
  const r = asRecord(v);
  if (!r) return undefined;
  const amount = asNumber(r.amount_minor);
  if (amount === undefined) return undefined;
  const currency = asString(r.currency);
  return { amount_minor: amount, currency: currency && currency.trim() ? currency : 'USD' };
}

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const HANDLE_RE = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;
const SLUG_RE = /^[A-Za-z0-9][A-Za-z0-9_-]*$/;

export function isUuid(v: string): boolean {
  return UUID_RE.test(v);
}

export function isValidHandle(v: string): boolean {
  return v.length > 0 && v.length <= 200 && HANDLE_RE.test(v);
}

/** 商品 handle 校验（RFC-2027-011）：1..120，小写字母/数字/连字符（与 API domain.ValidHandle 一致）。 */
export function isValidProductHandle(v: string): boolean {
  return v.length > 0 && v.length <= 120 && HANDLE_RE.test(v);
}

/** 商品详情规范路径（RFC-2027-011）：优先 `/products/{handle}`，handle 缺失或非法时回退 `/products/{id}`。 */
export function productHref(product: { id: string; handle?: string }): string {
  if (typeof product.handle === 'string' && isValidProductHandle(product.handle)) {
    return `/products/${product.handle}`;
  }
  return `/products/${encodeURIComponent(product.id)}`;
}

export function isSafeSlug(v: string): boolean {
  return v.length > 0 && v.length <= 200 && SLUG_RE.test(v);
}

const NAMED_ENTITIES: Record<string, string> = {
  nbsp: ' ',
  lt: '<',
  gt: '>',
  quot: '"',
  apos: "'",
  '#39': "'",
};

function decodeHtmlEntities(input: string): string {
  // 先解码除 &amp; 外的命名/数字实体，最后解码 &amp;，避免二次解码。
  const withNumeric = input
    .replace(/&#x([0-9a-fA-F]{1,6});/g, (m, hex: string) => {
      const code = Number.parseInt(hex, 16);
      return Number.isFinite(code) && code > 0 && code <= 0x10ffff ? String.fromCodePoint(code) : m;
    })
    .replace(/&#(\d{1,7});/g, (m, dec: string) => {
      const code = Number.parseInt(dec, 10);
      return Number.isFinite(code) && code > 0 && code <= 0x10ffff ? String.fromCodePoint(code) : m;
    });
  const named = withNumeric.replace(/&([A-Za-z#0-9]+);/g, (m, name: string) => {
    if (name === 'amp') return m; // 最后统一处理
    const hit = NAMED_ENTITIES[name.toLowerCase()];
    return hit !== undefined ? hit : m;
  });
  return named.replace(/&amp;/gi, '&');
}

/**
 * 将服务端净化后的 body_html 转为受限 DSL 可安全渲染的纯文本。
 * RichTextView 只接受换行、**粗体**、[安全链接]，不渲染任意 HTML。
 */
export function htmlToText(html: unknown): string {
  if (typeof html !== 'string' || html === '') return '';
  let s = html.slice(0, 200000);
  s = s.replace(/<\s*(script|style)[^>]*>[\s\S]*?<\s*\/\s*\1\s*>/gi, ' ');
  s = s.replace(/<\s*br\s*\/?\s*>/gi, '\n');
  s = s.replace(/<\s*li[^>]*>/gi, '\n- ');
  s = s.replace(/<\s*\/\s*(p|div|li|tr|h[1-6]|section|article|blockquote|pre|ul|ol|table)\s*>/gi, '\n');
  s = s.replace(/<[^>]*>/g, '');
  s = decodeHtmlEntities(s);
  s = s.replace(/\r\n?/g, '\n');
  s = s.replace(/[ \t]+\n/g, '\n');
  s = s.replace(/\n{3,}/g, '\n\n');
  // 避免正文意外触发受限 richtext 的 **粗体** / [链接](url) 语法（视觉保持原样）。
  s = s.replace(/\*\*/g, '*\u200b*');
  s = s.replace(/\]\(/g, ']\u200b(');
  return s.trim().slice(0, 50000);
}

export function adaptProductSummary(raw: unknown): ProductSummaryView | null {
  const r = asRecord(raw);
  if (!r) return null;
  const id = asString(r.id);
  const name = asString(r.name);
  if (!id || !name) return null;
  const out: ProductSummaryView = { id, name };
  const handle = asString(r.handle);
  if (handle) out.handle = handle;
  const summary = asString(r.summary);
  if (summary) out.summary = summary;
  const image = asString(r.image_url);
  if (image) out.image_url = image;
  const pr = asRecord(r.price_range);
  if (pr) {
    const min = asMoney(pr.min);
    const max = asMoney(pr.max);
    if (min || max) {
      out.price_range = {
        ...(min ? { min } : {}),
        ...(max ? { max } : {}),
      };
    }
  }
  if (typeof r.available === 'boolean') out.available = r.available;
  return out;
}

export function adaptProductList(raw: unknown): ProductListResult {
  const r = asRecord(raw);
  const items = asArray(r?.items)
    .map(adaptProductSummary)
    .filter((x): x is ProductSummaryView => x !== null);
  return { items, next_cursor: asString(r?.next_cursor) ?? '' };
}

export function adaptProductDetail(raw: unknown): ProductDetailView | null {
  const r = asRecord(raw);
  if (!r) return null;
  const id = asString(r.id);
  const name = asString(r.name);
  if (!id || !name) return null;

  const images: ProductImageView[] = [];
  for (const item of asArray(r.images)) {
    const img = asRecord(item);
    const url = asString(img?.url);
    if (!url) continue;
    const image: ProductImageView = { url };
    const alt = asString(img?.alt);
    if (alt !== undefined) image.alt = alt;
    const position = asNumber(img?.position);
    if (position !== undefined) image.position = position;
    images.push(image);
  }

  const options: ProductOptionView[] = [];
  for (const item of asArray(r.options)) {
    const opt = asRecord(item);
    const optId = asString(opt?.id);
    const optName = asString(opt?.name);
    if (!optId || !optName) continue;
    const values: OptionValueView[] = [];
    for (const rawValue of asArray(opt?.values)) {
      const val = asRecord(rawValue);
      const value = asString(val?.value);
      if (!value) continue;
      const v: OptionValueView = { value };
      const vid = asString(val?.id);
      if (vid) v.id = vid;
      const pos = asNumber(val?.position);
      if (pos !== undefined) v.position = pos;
      values.push(v);
    }
    options.push({ id: optId, name: optName, type: asString(opt?.type) ?? 'select', values });
  }

  const attributes: ProductAttributeView[] = [];
  for (const item of asArray(r.attributes)) {
    const attr = asRecord(item);
    if (!attr) continue;
    const attrName = asString(attr.name);
    const value = asString(attr.value);
    if (!attrName && !value) continue;
    const a: ProductAttributeView = { name: attrName ?? '', value: value ?? '' };
    const defId = asString(attr.definition_id);
    if (defId) a.definition_id = defId;
    const type = asString(attr.type);
    if (type) a.type = type;
    const display = asString(attr.display_value);
    if (display !== undefined) a.display_value = display;
    if (typeof attr.is_long_text === 'boolean') a.is_long_text = attr.is_long_text;
    attributes.push(a);
  }

  const skus: SkuView[] = [];
  for (const item of asArray(r.skus)) {
    const sku = asRecord(item);
    const skuId = asString(sku?.id);
    const skuCode = asString(sku?.sku_code);
    const price = asMoney(sku?.price);
    if (!skuId || !skuCode || !price) continue;
    const s: SkuView = {
      id: skuId,
      sku_code: skuCode,
      price,
      available: asBoolean(sku?.available, false),
      option_values: [],
    };
    const skuName = asString(sku?.name);
    if (skuName) s.name = skuName;
    const compare = asMoney(sku?.compare_at_price);
    if (compare) s.compare_at_price = compare;
    const imageUrl = asString(sku?.image_url);
    if (imageUrl) s.image_url = imageUrl;
    for (const rawSel of asArray(sku?.option_values)) {
      const sel = asRecord(rawSel);
      const optionName = asString(sel?.option_name);
      const value = asString(sel?.value);
      if (!optionName || !value) continue;
      const selection: OptionSelectionView = { option_name: optionName, value };
      const optionId = asString(sel?.option_id);
      if (optionId) selection.option_id = optionId;
      s.option_values.push(selection);
    }
    skus.push(s);
  }

  const out: ProductDetailView = { id, name, images, options, attributes, skus };
  const handle = asString(r.handle);
  if (handle) out.handle = handle;
  const description = asString(r.description);
  if (description !== undefined) out.description = description;
  const brand = asString(r.brand);
  if (brand) out.brand = brand;
  return out;
}

export function adaptCollection(raw: unknown): CollectionView | null {
  const r = asRecord(raw);
  if (!r) return null;
  const id = asString(r.id);
  const name = asString(r.name);
  if (!id || !name) return null;
  const handle = asString(r.handle);
  const out: CollectionView = { id, handle: handle && handle.trim() ? handle : id, name };
  const description = asString(r.description);
  if (description !== undefined) out.description = description;
  const image = asString(r.image_url);
  if (image) out.image_url = image;
  if (r.parent_id === null) out.parent_id = null;
  else {
    const parent = asString(r.parent_id);
    if (parent) out.parent_id = parent;
  }
  const position = asNumber(r.position);
  if (position !== undefined) out.position = position;
  return out;
}

export function adaptCollectionList(raw: unknown): CollectionView[] {
  const r = asRecord(raw);
  return asArray(r?.items)
    .map(adaptCollection)
    .filter((x): x is CollectionView => x !== null);
}

/** 首页精选分类：按配置 handles 过滤（为空表示不限制）并截取 limit。 */
export function selectFeaturedCollections(
  items: CollectionView[],
  handles: readonly string[] | undefined,
  limit: number,
): CollectionView[] {
  const max = Number.isFinite(limit) && limit > 0 ? Math.floor(limit) : 0;
  if (max === 0) return [];
  const allowed = handles && handles.length > 0 ? new Set(handles) : null;
  const filtered = allowed ? items.filter((c) => allowed.has(c.handle)) : items;
  return filtered.slice(0, max);
}

export function adaptPage(raw: unknown): CmsPageView | null {
  const r = asRecord(raw);
  if (!r) return null;
  const title = asString(r.title) ?? '';
  const content = htmlToText(r.body_html);
  if (!title && !content) return null;
  const out: CmsPageView = { title, content };
  const id = asString(r.id);
  if (id) out.id = id;
  const slug = asString(r.slug);
  if (slug) out.slug = slug;
  const published = asString(r.published_at);
  if (published) out.published_at = published;
  return out;
}

export function adaptBlogPostSummary(raw: unknown): BlogPostSummaryView | null {
  const r = asRecord(raw);
  if (!r) return null;
  const id = asString(r.id);
  const title = asString(r.title);
  if (!id || !title) return null;
  const slug = asString(r.slug) && asString(r.slug)!.trim() ? (asString(r.slug) as string) : id;
  const out: BlogPostSummaryView = { id, slug, handle: slug, title };
  const excerpt = asString(r.excerpt);
  if (excerpt) out.excerpt = excerpt;
  const author = asString(r.author);
  if (author) out.author = author;
  const published = asString(r.published_at);
  if (published) out.published_at = published;
  return out;
}

export function adaptBlogPostList(raw: unknown): BlogPostListResult {
  const r = asRecord(raw);
  const items = asArray(r?.items)
    .map(adaptBlogPostSummary)
    .filter((x): x is BlogPostSummaryView => x !== null);
  return { items, next_cursor: asString(r?.next_cursor) ?? '' };
}

export function adaptArticle(raw: unknown): ArticleView | null {
  const r = asRecord(raw);
  if (!r) return null;
  const title = asString(r.title) ?? '';
  const content = htmlToText(r.body_html);
  if (!title && !content) return null;
  const out: ArticleView = { title, content };
  const id = asString(r.id);
  if (id) out.id = id;
  const slug = asString(r.slug);
  if (slug) out.slug = slug;
  const author = asString(r.author);
  if (author) out.author = author;
  const published = asString(r.published_at);
  if (published) out.published_at = published;
  return out;
}

export function formatAddress(raw: unknown): string | undefined {
  const r = asRecord(raw);
  if (!r) return undefined;
  const parts = [
    asString(r.recipient_name),
    asString(r.line1),
    asString(r.line2),
    asString(r.city),
    asString(r.province),
    asString(r.postal_code),
    asString(r.country_code),
  ]
    .map((p) => (typeof p === 'string' ? p.trim() : ''))
    .filter((p) => p !== '');
  return parts.length > 0 ? parts.join(', ') : undefined;
}

export function adaptOrder(raw: unknown): OrderView | null {
  const r = asRecord(raw);
  if (!r) return null;
  const id = asString(r.id);
  const orderNumber = asString(r.order_number);
  if (!id || !orderNumber) return null;

  const items: OrderItemView[] = [];
  for (const rawItem of asArray(r.items)) {
    const it = asRecord(rawItem);
    const itemId = asString(it?.id);
    const productName = asString(it?.product_name);
    const quantity = asNumber(it?.quantity);
    if (!itemId || !productName || quantity === undefined) continue;
    const item: OrderItemView = { id: itemId, product_name: productName, quantity, options: [] };
    const skuCode = asString(it?.sku_code);
    if (skuCode) item.sku_code = skuCode;
    const unit = asMoney(it?.unit_price);
    if (unit) item.unit_price = unit;
    const line = asMoney(it?.line_total);
    if (line) item.line_total = line;
    for (const rawOpt of asArray(it?.options)) {
      const opt = asRecord(rawOpt);
      const optionName = asString(opt?.option_name);
      const value = asString(opt?.value);
      if (optionName && value) item.options.push({ option_name: optionName, value });
    }
    items.push(item);
  }

  const shipments: ShipmentView[] = [];
  for (const rawShip of asArray(r.shipments)) {
    const ship = asRecord(rawShip);
    const carrier = asString(ship?.carrier);
    const tracking = asString(ship?.tracking_number);
    if (!carrier && !tracking) continue;
    const s: ShipmentView = { carrier: carrier ?? '', tracking_number: tracking ?? '' };
    const sid = asString(ship?.id);
    if (sid) s.id = sid;
    const shippedAt = asString(ship?.shipped_at);
    if (shippedAt) s.shipped_at = shippedAt;
    shipments.push(s);
  }

  const shippingAddress: Record<string, string> = {};
  const rawAddress = asRecord(r.shipping_address);
  if (rawAddress) {
    for (const [k, v] of Object.entries(rawAddress)) {
      if (typeof v === 'string') shippingAddress[k] = v;
    }
  }

  const out: OrderView = {
    id,
    order_number: orderNumber,
    status: asString(r.status) ?? '',
    payment_status: asString(r.payment_status) ?? '',
    items,
    shipments,
  };
  const fulfillment = asString(r.fulfillment_status);
  if (fulfillment) out.fulfillment_status = fulfillment;
  const refund = asString(r.refund_status);
  if (refund) out.refund_status = refund;
  const subtotal = asMoney(r.subtotal);
  if (subtotal) out.subtotal = subtotal;
  const discount = asMoney(r.discount_total);
  if (discount) out.discount_total = discount;
  const tax = asMoney(r.tax_total);
  if (tax) out.tax_total = tax;
  const shippingTotal = asMoney(r.shipping_total);
  if (shippingTotal) out.shipping_total = shippingTotal;
  const grand = asMoney(r.grand_total);
  if (grand) out.grand_total = grand;
  if (Object.keys(shippingAddress).length > 0) out.shipping_address = shippingAddress;
  const addressText = formatAddress(rawAddress);
  const firstShip = shipments[0];
  if (addressText || firstShip) {
    out.shipping = {};
    if (addressText) out.shipping.address = addressText;
    if (firstShip?.tracking_number) out.shipping.tracking_number = firstShip.tracking_number;
    if (firstShip?.carrier) out.shipping.carrier = firstShip.carrier;
  }
  const createdAt = asString(r.created_at);
  if (createdAt) out.created_at = createdAt;
  return out;
}
