// Package http 暴露内容模块公开 HTTP 处理器（页面 / 博客）。
package http

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	contentapp "niceshoply/api/internal/content/app"
	pub "niceshoply/api/internal/gen/contracts/publicapi"
	"niceshoply/api/internal/platform/httpx"
)

// Handler 内容 HTTP 处理器。
type Handler struct {
	Svc *contentapp.Service
}

func localeFrom(r *http.Request) string {
	al := strings.TrimSpace(r.Header.Get("Accept-Language"))
	if al == "" {
		return "en"
	}
	first := strings.TrimSpace(strings.Split(strings.Split(al, ",")[0], ";")[0])
	if first == "" || len(first) > 35 {
		return "en"
	}
	return first
}

// RegisterPublicRoutes 注册内容路由。
func (h *Handler) RegisterPublicRoutes(r chi.Router) {
	r.Get("/api/v1/content/pages/{slug}", h.getPage)
	r.Get("/api/v1/content/blog/posts", h.listPosts)
	r.Get("/api/v1/content/blog/posts/{slug}", h.getPost)
}

func seo(title, desc *string) *pub.Seo {
	if title == nil && desc == nil {
		return nil
	}
	return &pub.Seo{Title: title, Description: desc}
}

func (h *Handler) getPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.Svc.GetPage(r.Context(), chi.URLParam(r, "slug"), localeFrom(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pub.Page{
		Id: httpx.ToUUID(p.ID), Slug: p.Slug, Title: p.Title, BodyHtml: p.BodyHTML,
		PublishedAt: p.PublishedAt, Seo: seo(p.SeoTitle, p.SeoDescription),
	})
}

func toPubPost(b contentapp.BlogPost) pub.BlogPost {
	tags := b.Tags
	if tags == nil {
		tags = []string{}
	}
	return pub.BlogPost{
		Id: httpx.ToUUID(b.ID), Slug: b.Slug, Title: b.Title, Excerpt: b.Excerpt, BodyHtml: b.BodyHTML,
		Author: b.Author, Tags: &tags, PublishedAt: b.PublishedAt, Seo: seo(b.SeoTitle, b.SeoDescription),
	}
}

func (h *Handler) getPost(w http.ResponseWriter, r *http.Request) {
	b, err := h.Svc.GetBlogPost(r.Context(), chi.URLParam(r, "slug"), localeFrom(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toPubPost(*b))
}

func (h *Handler) listPosts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, next, err := h.Svc.ListBlogPosts(r.Context(), localeFrom(r), httpx.QueryInt(r, "limit", 10), q.Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]pub.BlogPost, 0, len(list))
	for _, b := range list {
		items = append(items, toPubPost(b))
	}
	httpx.WriteJSON(w, http.StatusOK, pub.BlogPostList{Items: items, NextCursor: next})
}

// New 创建内容 HTTP 处理器。
func New(svc *contentapp.Service) *Handler { return &Handler{Svc: svc} }
