'use client';
// 内容组件：page-content / blog-posts / article-content。
// 优先使用路由服务端注入的 ctx.data（已由 adapters 把 body_html 转为安全纯文本）；
// 缺失时保持空态或回退公开内容 API，不渲染任意 HTML。
import { useEffect, useState } from 'react';
import { api } from '@/lib/api';
import type { ArticleView, BlogPostSummaryView, CmsPageView } from '@/lib/theme/adapters';
import { EmptyHint, RichTextView, Section, bool, num, str, type ThemeComponentProps } from './shared';

export function PageContent({ ctx }: ThemeComponentProps) {
  const page = ctx.data.page as CmsPageView | undefined;
  const pageError = typeof ctx.data.pageError === 'string' ? ctx.data.pageError : null;
  if (pageError) {
    return (
      <Section>
        <p className="error">{pageError}</p>
      </Section>
    );
  }
  if (!page) {
    return (
      <Section>
        <EmptyHint>页面内容为空。</EmptyHint>
      </Section>
    );
  }
  return (
    <Section>
      {page.title ? <h1>{page.title}</h1> : null}
      <RichTextView text={page.content ?? ''} />
    </Section>
  );
}

export function BlogPosts({ settings, ctx }: ThemeComponentProps) {
  const limit = num(settings, 'limit', 6);
  const columns = Number(str(settings, 'columns', '2')) || 2;
  const showExcerpt = bool(settings, 'show_excerpt', true);
  const serverPosts = Array.isArray(ctx.data.posts) ? (ctx.data.posts as BlogPostSummaryView[]) : null;
  const serverError = ctx.data.postsError === true;
  const [posts, setPosts] = useState<BlogPostSummaryView[]>(serverPosts ?? []);
  const [error, setError] = useState<string | null>(
    serverError
      ? (typeof ctx.data.postsErrorMessage === 'string' ? ctx.data.postsErrorMessage : '文章暂时无法加载。')
      : null,
  );

  useEffect(() => {
    if (serverPosts || serverError) return;
    let alive = true;
    api<{ items?: BlogPostSummaryView[] }>(`/api/v1/content/blog/posts?limit=${limit}`)
      .then((r) => {
        if (!alive) return;
        if (r.status === 200) {
          setPosts(r.data.items ?? []);
          setError(null);
        } else {
          setError(r.error ?? '文章暂时无法加载。');
        }
      })
      .catch(() => alive && setError('无法连接 API'));
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [limit, serverError, serverPosts !== null]);

  if (error) {
    return <Section><p className="error">{error}</p></Section>;
  }
  const visible = (serverPosts ?? posts).slice(0, Math.max(0, limit));
  if (visible.length === 0) {
    return <Section><EmptyHint>暂无文章。</EmptyHint></Section>;
  }
  return (
    <Section>
      <div style={{ display: 'grid', gap: 16, gridTemplateColumns: `repeat(${columns}, minmax(0,1fr))` }}>
        {visible.map((p) => (
          <a key={p.id} href={`/blog/${encodeURIComponent(p.slug ?? p.handle ?? p.id)}`} className="card" style={{ color: 'inherit' }}>
            <h3>{p.title}</h3>
            {showExcerpt && p.excerpt ? <p className="muted">{p.excerpt}</p> : null}
          </a>
        ))}
      </div>
    </Section>
  );
}

export function ArticleContent({ settings, ctx }: ThemeComponentProps) {
  const showDate = bool(settings, 'show_date', true);
  const showAuthor = bool(settings, 'show_author', true);
  const articleError = typeof ctx.data.articleError === 'string' ? ctx.data.articleError : null;
  const article = ctx.data.article as ArticleView | undefined;
  if (articleError) {
    return <Section><p className="error">{articleError}</p></Section>;
  }
  if (!article) {
    return <Section><EmptyHint>文章不存在或尚未发布。</EmptyHint></Section>;
  }
  return (
    <Section>
      <h1>{article.title}</h1>
      <p className="muted">
        {showAuthor && article.author ? <span>{article.author} </span> : null}
        {showDate && article.published_at ? <time>{article.published_at.slice(0, 10)}</time> : null}
      </p>
      <RichTextView text={article.content ?? ''} />
    </Section>
  );
}
