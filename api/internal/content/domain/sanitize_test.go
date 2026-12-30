// spec: UC-CAT-005
package domain

import (
	"strings"
	"testing"
)

func TestSanitizeRemovesScriptsAndEventHandlers(t *testing.T) {
	in := `<h1>Hello</h1><script>alert(1)</script><p onclick="steal()">Text</p><iframe src="https://evil.example"></iframe>`
	out := Sanitize(in)
	if strings.Contains(strings.ToLower(out), "<script") || strings.Contains(out, "alert(1)") {
		t.Fatalf("script content survived: %q", out)
	}
	if strings.Contains(strings.ToLower(out), "onclick") || strings.Contains(out, "steal") {
		t.Fatalf("event handler survived: %q", out)
	}
	if strings.Contains(strings.ToLower(out), "<iframe") || strings.Contains(out, "evil.example") {
		t.Fatalf("iframe survived: %q", out)
	}
	if !strings.Contains(out, "<h1>Hello</h1>") || !strings.Contains(out, "<p>Text</p>") {
		t.Fatalf("allowed markup lost: %q", out)
	}
	// javascript: 链接被剥离 href；外链保留并加 noopener
	link := Sanitize(`<a href="javascript:alert(1)">x</a><a href="https://example.com" target="_blank">ok</a>`)
	if strings.Contains(strings.ToLower(link), "javascript:") {
		t.Fatalf("javascript URL survived: %q", link)
	}
	if !strings.Contains(link, `href="https://example.com"`) || !strings.Contains(link, `rel="noopener noreferrer"`) {
		t.Fatalf("safe link not preserved: %q", link)
	}
	if strings.Contains(link, "target=") {
		t.Fatalf("target attribute must not be whitelisted: %q", link)
	}
	// 协议相对 URL 与 data: 图片被拒绝
	img := Sanitize(`<img src="//evil.example/x.png"><img src="data:image/svg+xml;base64,AAA"><img src="/images/a.png" alt="A">`)
	if strings.Contains(img, "evil.example") || strings.Contains(img, "data:") {
		t.Fatalf("unsafe img src survived: %q", img)
	}
	if !strings.Contains(img, `src="/images/a.png"`) || !strings.Contains(img, `loading="lazy"`) {
		t.Fatalf("safe image lost: %q", img)
	}
	// 未知标签去壳保留文本；form/input 子树整体丢弃；注释丢弃
	unknown := Sanitize(`<div><span>keep</span></div><form><input value="secret"><button>Go</button></form><!-- hidden -->`)
	if strings.Contains(unknown, "secret") || strings.Contains(strings.ToLower(unknown), "<form") || strings.Contains(unknown, "hidden") {
		t.Fatalf("unsafe subtree survived: %q", unknown)
	}
	if !strings.Contains(unknown, "keep") {
		t.Fatalf("text in unknown tags lost: %q", unknown)
	}
}

func TestSanitizeKeepsAllowedMarkup(t *testing.T) {
	in := `<h2>Title</h2><ul><li><strong>Bold</strong> <em>italic</em></li></ul><blockquote>Q</blockquote><pre><code>x := 1</code></pre><hr><br>`
	out := Sanitize(in)
	for _, want := range []string{"<h2>Title</h2>", "<ul><li>", "<strong>Bold</strong>", "<em>italic</em>", "<blockquote>Q</blockquote>", "<pre><code>x := 1</code></pre>", "<hr>", "<br>"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in sanitized output: %q", want, out)
		}
	}
	if got := Sanitize("   "); got != "" {
		t.Fatalf("blank input should sanitize to empty string: %q", got)
	}
}
