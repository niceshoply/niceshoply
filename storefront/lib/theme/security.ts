// 主题文本安全工具：URL 协议白名单、HTML 标签检测、受限 richtext 标记解析。
// 渲染器不得使用 dangerouslySetInnerHTML；richtext 只允许换行、**粗体**、[链接](url)。

/** 允许的链接协议：相对路径、https、mailto、tel；禁止 javascript:/data:/http 外带等。 */
export function isAllowedUrl(value: unknown): boolean {
  if (typeof value !== 'string') return false;
  const v = value.trim();
  if (v === '') return true; // 空链接允许（组件不渲染 <a>）
  if (v.startsWith('/') && !v.startsWith('//')) return !/[\s<>]/.test(v);
  if (/^https:\/\//i.test(v)) return true;
  if (/^mailto:[^\s<>]+$/i.test(v)) return true;
  if (/^tel:[+\d][\d\s-]*$/i.test(v)) return true;
  return false;
}

const HTML_TAG_RE = /<\s*(?:\/?[a-zA-Z][a-zA-Z0-9-]*|!|\/)[^>]*>?/;

/** 设置项单行/多行纯文本中不得出现 HTML 标签（<...>）。 */
export function containsHtmlTag(value: unknown): boolean {
  if (typeof value !== 'string') return false;
  return HTML_TAG_RE.test(value);
}

export interface RichTextToken {
  type: 'text' | 'bold' | 'link' | 'newline';
  /** text/bold/link 的文本内容（link 为链接文案）。 */
  text?: string;
  /** link 的安全 URL（已通过协议白名单）。 */
  href?: string;
  /** 嵌套子节点（bold/link 内仅允许纯文本，v1 不支持嵌套标记）。 */
  children?: RichTextToken[];
}

/**
 * 校验 richtext 原始字符串：不得含 HTML 标签；链接 URL 必须在协议白名单内。
 * 返回错误信息（含字段上下文由调用方拼接），合法返回 null。
 */
export function validateRichText(value: unknown): string | null {
  if (typeof value !== 'string') return '必须是字符串';
  if (containsHtmlTag(value)) return '不允许包含 HTML 标签';
  const linkRe = /\[([^\]\n]*)\]\(([^)\s]+)\)/g;
  let m: RegExpExecArray | null;
  while ((m = linkRe.exec(value)) !== null) {
    if (!isAllowedUrl(m[2])) return `链接协议不被允许: ${m[2]}`;
  }
  // 未闭合的 [ 或 ]( 不视为错误，按纯文本渲染；仅拦截可形成危险 URL 的内容。
  return null;
}

/**
 * 把受限 richtext 解析为 token 流（供 React 节点渲染，绝不拼 HTML 字符串）。
 * 支持：\n 换行、**粗体**、[文案](安全URL)。其余字符全部按文本处理。
 */
export function parseRichText(input: string): RichTextToken[] {
  const tokens: RichTextToken[] = [];
  let i = 0;
  let buffer = '';

  const flushText = () => {
    if (buffer) {
      tokens.push({ type: 'text', text: buffer });
      buffer = '';
    }
  };

  while (i < input.length) {
    const ch = input[i];

    if (ch === '\n') {
      flushText();
      tokens.push({ type: 'newline' });
      i += 1;
      continue;
    }

    // **bold**
    if (input.startsWith('**', i)) {
      const end = input.indexOf('**', i + 2);
      if (end > i + 2) {
        flushText();
        tokens.push({ type: 'bold', children: [{ type: 'text', text: input.slice(i + 2, end) }] });
        i = end + 2;
        continue;
      }
    }

    // [label](url)
    if (ch === '[') {
      const closeBracket = input.indexOf(']', i + 1);
      if (closeBracket > i + 1 && input[closeBracket + 1] === '(') {
        const closeParen = input.indexOf(')', closeBracket + 2);
        if (closeParen > closeBracket + 2) {
          const label = input.slice(i + 1, closeBracket);
          const url = input.slice(closeBracket + 2, closeParen);
          if (isAllowedUrl(url)) {
            flushText();
            tokens.push({ type: 'link', text: label, href: url });
            i = closeParen + 1;
            continue;
          }
        }
      }
    }

    buffer += ch;
    i += 1;
  }
  flushText();
  return tokens;
}
