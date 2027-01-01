'use client';
// 浏览器端会话与购物车令牌（localStorage；仅保存可展示数据，结算/支付始终以服务端为准）。
const TOKEN_KEY = 'niceshoply.tokens';
const CART_KEY = 'niceshoply.cart_token';

export interface Tokens {
  access_token: string;
  refresh_token?: string;
  id_token?: string;
}

export function getTokens(): Tokens | null {
  if (typeof window === 'undefined') return null;
  try {
    const raw = window.localStorage.getItem(TOKEN_KEY);
    return raw ? (JSON.parse(raw) as Tokens) : null;
  } catch {
    return null;
  }
}

export function setTokens(t: Tokens): void {
  try {
    window.localStorage.setItem(TOKEN_KEY, JSON.stringify(t));
  } catch {
    /* ignore */
  }
}

export function clearTokens(): void {
  try {
    window.localStorage.removeItem(TOKEN_KEY);
  } catch {
    /* ignore */
  }
}

export function getCartToken(): string | null {
  if (typeof window === 'undefined') return null;
  try {
    return window.localStorage.getItem(CART_KEY);
  } catch {
    return null;
  }
}

export function setCartToken(t: string | null | undefined): void {
  if (!t) return;
  try {
    window.localStorage.setItem(CART_KEY, t);
  } catch {
    /* ignore */
  }
}

export function cartHeaders(): Record<string, string> {
  const t = getCartToken();
  return t ? { 'X-Cart-Token': t } : {};
}

// ---------- 订单备注（草稿；结算页提交订单时随 CreateOrderRequest.note 发送） ----------
const CART_NOTE_KEY = 'niceshoply.cart_note';
const CART_NOTE_MAX = 500;

export function getCartNote(): string {
  if (typeof window === 'undefined') return '';
  try {
    return (window.localStorage.getItem(CART_NOTE_KEY) ?? '').slice(0, CART_NOTE_MAX);
  } catch {
    return '';
  }
}

export function setCartNote(note: string): void {
  if (typeof window === 'undefined') return;
  try {
    const v = note.slice(0, CART_NOTE_MAX);
    if (v) window.localStorage.setItem(CART_NOTE_KEY, v);
    else window.localStorage.removeItem(CART_NOTE_KEY);
  } catch {
    /* ignore */
  }
}

// ---------- OIDC 授权码 + PKCE（浏览器 Web Crypto） ----------
function b64url(bytes: Uint8Array): string {
  let s = '';
  bytes.forEach((b) => {
    s += String.fromCharCode(b);
  });
  return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '');
}

export function randomVerifier(): string {
  const arr = new Uint8Array(48);
  crypto.getRandomValues(arr);
  return b64url(arr);
}

export async function pkceChallenge(verifier: string): Promise<string> {
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(verifier));
  return b64url(new Uint8Array(digest));
}
