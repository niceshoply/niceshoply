// spec: UC-MEDIA-001, UC-MEDIA-002
package domain

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"path/filepath"
	"strings"
	"testing"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/ids"
)

func makePNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, w, h), color.Palette{color.Black, color.White})
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetColorIndex(x, y, uint8((x+y)%2))
		}
	}
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

func TestDetectContentTypeWhitelist(t *testing.T) {
	pngBytes := makePNG(t, 3, 2, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	jpgBytes := makeJPEG(t, 4, 3)
	gifBytes := makeGIF(t, 5, 4)
	webpBytes := append([]byte("RIFF\x24\x00\x00\x00WEBPVP8 "), bytes.Repeat([]byte{0x00}, 16)...)

	cases := []struct {
		name string
		data []byte
		ct   string
		ext  string
		ok   bool
	}{
		{"png", pngBytes, "image/png", "png", true},
		{"jpeg", jpgBytes, "image/jpeg", "jpg", true},
		{"gif", gifBytes, "image/gif", "gif", true},
		{"webp", webpBytes, "image/webp", "webp", true},
		{"html", []byte("<html><body><script>alert(1)</script></body></html>"), "", "", false},
		{"svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), "", "", false},
		{"text", []byte("just some text pretending to be an image"), "", "", false},
		{"empty", nil, "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ct, ext, ok := DetectContentType(c.data)
			if ok != c.ok || ct != c.ct || ext != c.ext {
				t.Fatalf("DetectContentType = (%q, %q, %v), want (%q, %q, %v)", ct, ext, ok, c.ct, c.ext, c.ok)
			}
		})
	}
}

func TestSanitizeFilename(t *testing.T) {
	cases := []struct {
		in, ext, want string
	}{
		{"photo.png", "png", "photo.png"},
		{"../../etc/passwd", "png", "passwd"},
		{"..\\..\\windows\\system32\\cmd.exe", "jpg", "cmd.exe"},
		{"/abs/path/pic.jpg", "jpg", "pic.jpg"},
		{"bad\x00name\x1f\r\n.png", "png", "badname.png"},
		{"  ..dots..  ", "png", "dots"},
		{"", "png", "asset.png"},
		{"...", "webp", "asset.webp"},
		{".", "gif", "asset.gif"},
		{strings.Repeat("a", 260) + ".png", "png", strings.Repeat("a", MaxFilenameLen)},
		{"文件夹/图片.png", "png", "图片.png"},
	}
	for _, c := range cases {
		got := SanitizeFilename(c.in, c.ext)
		if got != c.want {
			t.Errorf("SanitizeFilename(%q, %q) = %q, want %q", c.in, c.ext, got, c.want)
		}
		if strings.ContainsAny(got, "/\\\x00") || len([]rune(got)) > MaxFilenameLen {
			t.Errorf("sanitized %q still unsafe/too long", got)
		}
	}
}

func TestStorageKeyAndSafeJoinRejectsTraversal(t *testing.T) {
	tid := ids.New()
	aid := ids.New()
	key, err := StorageKey(tid, aid, "png")
	if err != nil {
		t.Fatalf("StorageKey: %v", err)
	}
	if key != "t/"+tid+"/media/"+aid+".png" {
		t.Fatalf("unexpected key %q", key)
	}
	if _, err := StorageKey("not-a-uuid", aid, "png"); err == nil {
		t.Fatal("expected invalid tenant UUID to fail")
	}
	if _, err := StorageKey(tid, aid, "../png"); err == nil {
		t.Fatal("expected unsupported extension to fail")
	}
	if _, err := StorageKey(tid, aid, "svg"); err == nil {
		t.Fatal("expected svg extension to be rejected")
	}
	root := filepath.Join(t.TempDir(), "media-root")
	joined, err := SafeJoin(root, key)
	if err != nil {
		t.Fatalf("SafeJoin valid key: %v", err)
	}
	absRoot, _ := filepath.Abs(root)
	rel, err := filepath.Rel(absRoot, joined)
	if err != nil || rel != filepath.FromSlash(key) {
		t.Fatalf("SafeJoin escaped root: rel=%q err=%v", rel, err)
	}
	badKeys := []string{
		"", "../etc/passwd", "t/../../etc/passwd", "/etc/passwd", "t//media/x.png",
		"t/x/./y.png", "t\\x\\y.png", "t/" + tid + "/media/../../secret",
	}
	for _, bad := range badKeys {
		if _, err := SafeJoin(root, bad); err == nil {
			t.Errorf("SafeJoin(%q) should fail", bad)
		}
	}
}

func TestValidateSize(t *testing.T) {
	if err := ValidateSize(10, 100); err != nil {
		t.Fatalf("within limit: %v", err)
	}
	err := ValidateSize(101, 100)
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.Status != 400 || ae.Code != apperr.CodeValidationFailed {
		t.Fatalf("over limit error = %#v, want 400 VALIDATION_FAILED", err)
	}
	err = ValidateSize(0, 100)
	if !errors.As(err, &ae) || ae.Code != apperr.CodeRequiredField {
		t.Fatalf("empty file error = %#v, want VALIDATION_REQUIRED_FIELD", err)
	}
}

func TestImageDimensionsDecode(t *testing.T) {
	pngBytes := makePNG(t, 7, 5, color.RGBA{R: 1, G: 2, B: 3, A: 255})
	w, h, err := Dimensions("image/png", pngBytes)
	if err != nil || w == nil || h == nil || *w != 7 || *h != 5 {
		t.Fatalf("png dimensions = (%v,%v,%v), want 7x5", w, h, err)
	}
	jpgBytes := makeJPEG(t, 9, 4)
	w, h, err = Dimensions("image/jpeg", jpgBytes)
	if err != nil || w == nil || h == nil || *w != 9 || *h != 4 {
		t.Fatalf("jpeg dimensions = (%v,%v,%v), want 9x4", w, h, err)
	}
	gifBytes := makeGIF(t, 6, 3)
	w, h, err = Dimensions("image/gif", gifBytes)
	if err != nil || w == nil || h == nil || *w != 6 || *h != 3 {
		t.Fatalf("gif dimensions = (%v,%v,%v), want 6x3", w, h, err)
	}
	if _, _, err := Dimensions("image/webp", []byte("RIFF\x24\x00\x00\x00WEBPVP8 ")); !errors.Is(err, ErrDimensionsUnsupported) {
		t.Fatalf("webp dimensions err = %v, want ErrDimensionsUnsupported", err)
	}
	if _, _, err := Dimensions("image/png", []byte("\x89PNG\r\n\x1a\nbroken")); err == nil || errors.Is(err, ErrDimensionsUnsupported) {
		t.Fatalf("corrupt png should fail decoding, got %v", err)
	}
}
