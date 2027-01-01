'use client';
// 内容组件：page-content / blog-posts / article-content。
// 优先使用路由服务端注入的 ctx.data（已由 adapters 把 body_html 转为安全纯文本）；
// 缺失时保持空态或回退公开内容 API，不渲染任意 HTML。
// 视觉遵循 Aurelle：窄栏衬线标题排版（.au-prose）与杂志式文章卡片。
import { useEffect, useState, type CSSProperties } from 'react';
import { api } from '@/lib/api';
import type { ArticleView, BlogPostSummaryView, CmsPageView } from '@/lib/theme/adapters';
import {
  ArrowIcon, EmptyHint, RichTextView, Section, SectionHeading, bool, num, str, type ThemeComponentProps,
} from './shared';

function Crumb({ zh, leaf }: { zh: boolean; leaf: string }) {
  return (
    <nav className="au-crumb" aria-label="面包屑">
      <span className="au-crumb-item"><a href="/">{zh ? '首页' : 'Home'}</a></span>
      <span className="au-crumb-item"><span className="au-crumb-sep" aria-hidden="true">/</span><span aria-current="page">{leaf}</span></span>
    </nav>
  );
}

export function PageContent({ ctx }: ThemeComponentProps) {
  const zh = ctx.locale === 'zh-CN';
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
        <EmptyHint>{zh ? '页面内容为空。' : 'This page has no content yet.'}</EmptyHint>
      </Section>
    );
  }
  return (
    <Section className="au-page-section">
      <article className="au-prose">
        <Crumb zh={zh} leaf={page.title || (zh ? '页面' : 'Page')} />
        {page.title ? <h1 className="au-page-title">{page.title}</h1> : null}
        <RichTextView text={page.content ?? ''} />
      </article>
    </Section>
  );
}

export function BlogPosts({ settings, ctx }: ThemeComponentProps) {
  const limit = num(settings, 'limit', 6);
  const columns = Number(str(settings, 'columns', '2')) || 2;
  const showExcerpt = bool(settings, 'show_excerpt', true);
  const zh = ctx.locale === 'zh-CN';
  const isHome = ctx.data.routePath === '/';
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

  // 首页的杂志区块沿用 Aurelle 行为：仅在存在文章时展示，无文章时不占位。
  if (error) {
    if (isHome) return null;
    return <Section><p className="error">{error}</p></Section>;
  }
  const visible = (serverPosts ?? posts).slice(0, Math.max(0, limit));
  if (visible.length === 0) {
    if (isHome) return null;
    return <Section><EmptyHint>{zh ? '暂无文章。' : 'No articles yet.'}</EmptyHint></Section>;
  }
  const cols = Math.max(1, Math.min(3, Math.round(columns) || 2));
  return (
    <Section className={`au-blog-section${isHome ? ' is-home' : ''}`}>
      {isHome ? (
        <SectionHeading title={zh ? '品牌杂志' : 'Journal'} linkHref="/blog" linkLabel={zh ? '更多文章' : 'Read more'} />
      ) : (
        <>
          <Crumb zh={zh} leaf={zh ? '品牌杂志' : 'Journal'} />
          <h1 className="au-page-title">{zh ? '品牌杂志' : 'Journal'}</h1>
        </>
      )}
      <div className="au-blog-grid" style={{ '--ns-grid-cols': cols } as CSSProperties}>
        {visible.map((p) => (
          <a key={p.id} href={`/blog/${encodeURIComponent(p.slug ?? p.handle ?? p.id)}`} className="au-post-card">
            <span className="au-post-meta">
              {p.published_at ? p.published_at.slice(0, 10) : (zh ? '品牌杂志' : 'Journal')}
              {p.author ? ` · ${p.author}` : ''}
            </span>
            <h3>{p.title}</h3>
            {showExcerpt && p.excerpt ? <p className="au-post-excerpt">{p.excerpt}</p> : null}
            <span className="au-link">
              <span>{zh ? '阅读全文' : 'Read the story'}</span>
              <ArrowIcon />
            </span>
          </a>
        ))}
      </div>
    </Section>
  );
}

export function ArticleContent({ settings, ctx }: ThemeComponentProps) {
  const showDate = bool(settings, 'show_date', true);
  const showAuthor = bool(settings, 'show_author', true);
  const zh = ctx.locale === 'zh-CN';
  const articleError = typeof ctx.data.articleError === 'string' ? ctx.data.articleError : null;
  const article = ctx.data.article as ArticleView | undefined;
  if (articleError) {
    return <Section><p className="error">{articleError}</p></Section>;
  }
  if (!article) {
    return <Section><EmptyHint>{zh ? '文章不存在或尚未发布。' : 'This article does not exist or is not published yet.'}</EmptyHint></Section>;
  }
  return (
    <Section className="au-article-section">
      <article className="au-prose">
        <Crumb zh={zh} leaf={zh ? '品牌杂志' : 'Journal'} />
        <span className="au-eyebrow">{zh ? '品牌杂志' : 'Journal'}</span>
        <h1 className="au-article-title">{article.title}</h1>
        <p className="au-article-meta muted">
          {showAuthor && article.author ? <span>{article.author}</span> : null}
          {showAuthor && article.author && showDate && article.published_at ? <span aria-hidden="true"> · </span> : null}
          {showDate && article.published_at ? <time dateTime={article.published_at}>{article.published_at.slice(0, 10)}</time> : null}
        </p>
        <RichTextView text={article.content ?? ''} />
      </article>
    </Section>
  );
}
