'use client';
import { useEffect, useState } from 'react';
import { useParams } from 'next/navigation';
import { api } from '@/lib/api';

export default function ContentPage() {
  const params = useParams<{ slug: string }>();
  const slug = params?.slug ?? '';
  const [page, setPage] = useState<{ title: string; body_html: string } | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    api<{ title: string; body_html: string }>(`/api/v1/content/pages/${slug}`, { headers: { 'Accept-Language': 'zh-CN,en;q=0.8' } })
      .then((r) => {
        if (r.status === 200) setPage(r.data);
        else setError(r.error ?? '页面不存在');
      })
      .catch(() => setError('无法连接 API'));
  }, [slug]);

  if (error) return <p className="error">{error}</p>;
  if (!page) return <p className="muted">加载中…</p>;
  // 服务端已按白名单净化 body_html；此处仅渲染净化后的 HTML。
  return (
    <article className="card">
      <h1>{page.title}</h1>
      <div dangerouslySetInnerHTML={{ __html: page.body_html }} />
    </article>
  );
}
