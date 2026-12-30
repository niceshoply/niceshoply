// Package domain 提供富文本 HTML 服务端净化（白名单标签/属性，移除脚本与事件处理器，防 XSS）。
package domain

import (
	"bytes"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// allowedTags 白名单标签 → 允许的属性。
var allowedTags = map[atom.Atom]map[string]bool{
	atom.P: {}, atom.Br: {}, atom.Hr: {}, atom.Strong: {}, atom.B: {}, atom.Em: {}, atom.I: {}, atom.U: {},
	atom.H1: {}, atom.H2: {}, atom.H3: {}, atom.H4: {},
	atom.Ul: {}, atom.Ol: {}, atom.Li: {}, atom.Blockquote: {}, atom.Code: {}, atom.Pre: {},
	atom.A:     {"href": true, "title": true},
	atom.Img:   {"src": true, "alt": true, "width": true, "height": true},
	atom.Table: {"class": false}, atom.Thead: {}, atom.Tbody: {}, atom.Tr: {}, atom.Th: {}, atom.Td: {},
}

// dropSubtree 这些标签连同内容整体丢弃。
var dropSubtree = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Iframe: true, atom.Object: true, atom.Embed: true,
	atom.Svg: true, atom.Math: true, atom.Form: true, atom.Input: true, atom.Button: true, atom.Textarea: true, atom.Select: true,
	atom.Link: true, atom.Meta: true, atom.Base: true, atom.Title: true, atom.Head: true,
}

func safeURL(u string, allowMailto bool) bool {
	u = strings.TrimSpace(strings.ToLower(u))
	if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "/") {
		// 禁止协议相对 URL（//evil.com）
		if strings.HasPrefix(u, "//") {
			return false
		}
		return true
	}
	if allowMailto && strings.HasPrefix(u, "mailto:") {
		return true
	}
	return false
}

func sanitizeNode(buf *bytes.Buffer, n *html.Node) {
	switch n.Type {
	case html.TextNode:
		buf.WriteString(html.EscapeString(n.Data))
		return
	case html.CommentNode, html.DoctypeNode:
		return
	case html.ElementNode:
		a := n.DataAtom
		if dropSubtree[a] {
			return
		}
		allowed, ok := allowedTags[a]
		if !ok {
			// 未知标签：去壳保留子节点
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				sanitizeNode(buf, c)
			}
			return
		}
		buf.WriteString("<" + n.Data)
		for _, attr := range n.Attr {
			key := strings.ToLower(attr.Key)
			if !allowed[key] {
				continue
			}
			val := attr.Val
			if key == "href" && !safeURL(val, a == atom.A) {
				continue
			}
			if key == "src" && !safeURL(val, false) {
				continue
			}
			buf.WriteString(" " + key + `="` + html.EscapeString(val) + `"`)
		}
		if a == atom.A && strings.HasPrefix(strings.TrimSpace(strings.ToLower(attrValue(n, "href"))), "http") {
			buf.WriteString(` rel="noopener noreferrer"`)
		}
		if a == atom.Img {
			buf.WriteString(` loading="lazy"`)
		}
		buf.WriteString(">")
		if a == atom.Br || a == atom.Hr || a == atom.Img {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			sanitizeNode(buf, c)
		}
		buf.WriteString("</" + n.Data + ">")
	}
}

// attrValue 读取属性值（不区分大小写）。
func attrValue(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

// Sanitize 净化 HTML 片段：仅保留白名单标签与安全属性，事件处理器（on*）、javascript: URL、script/style 等全部移除。
func Sanitize(input string) string {
	if strings.TrimSpace(input) == "" {
		return ""
	}
	ctx := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := html.ParseFragment(strings.NewReader(input), ctx)
	if err != nil {
		return html.EscapeString(input)
	}
	var buf bytes.Buffer
	for _, n := range nodes {
		sanitizeNode(&buf, n)
	}
	return buf.String()
}
