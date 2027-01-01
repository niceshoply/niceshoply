// spec: UC-MKT-005
package marketclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestMarketClientNewDownloadTimeoutConfig：New 的 downloadTimeout 语义（UC-MKT-005 / DEBT-M5-006）——
// 显式 > 0 时独立生效（可小于或大于元数据超时）；<= 0 时回退默认 max(30s, timeout)（保持旧行为）。
func TestMarketClientNewDownloadTimeoutConfig(t *testing.T) {
	explicit := New("http://market.example", 5*time.Second, 2*time.Minute, 0)
	if explicit.Timeout != 5*time.Second || explicit.DownloadTimeout != 2*time.Minute {
		t.Fatalf("explicit download timeout not applied: %+v", explicit)
	}
	smaller := New("http://market.example", 45*time.Second, 10*time.Second, 0)
	if smaller.Timeout != 45*time.Second || smaller.DownloadTimeout != 10*time.Second {
		t.Fatalf("explicit smaller download timeout not applied: %+v", smaller)
	}
	legacy := New("http://market.example", 45*time.Second, 0, 0)
	if legacy.DownloadTimeout != 45*time.Second {
		t.Fatalf("downloadTimeout<=0 with timeout>30s should follow timeout, got %v", legacy.DownloadTimeout)
	}
	def := New("http://market.example", 5*time.Second, 0, 0)
	if def.DownloadTimeout != DefaultDownloadTimeout {
		t.Fatalf("downloadTimeout<=0 with timeout<30s should default 30s, got %v", def.DownloadTimeout)
	}
	minus := New("http://market.example", 0, -1, 0)
	if minus.Timeout != DefaultTimeout || minus.DownloadTimeout != DefaultDownloadTimeout {
		t.Fatalf("non-positive values should fall back defaults: %+v", minus)
	}
}

// TestMarketClientDownloadTimeoutIndependentOfMetadataTimeout：下载请求使用 DownloadTimeout，
// 元数据请求使用 Timeout，两者互不干扰（UC-MKT-005）。
func TestMarketClientDownloadTimeoutIndependentOfMetadataTimeout(t *testing.T) {
	zipBytes := []byte("PK\x03\x04 w51-market-artifact")
	checksum := ChecksumBytes(zipBytes)
	slow := func(w http.ResponseWriter, r *http.Request, d time.Duration, write func()) {
		select {
		case <-r.Context().Done():
		case <-time.After(d):
			write()
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/listings":
			slow(w, r, 150*time.Millisecond, func() {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"items":[],"next_cursor":null}`))
			})
		case "/api/v1/listings/l1/versions/1.0.0/download":
			slow(w, r, 150*time.Millisecond, func() {
				w.Header().Set("Content-Type", "application/zip")
				w.Header().Set("X-Market-Checksum", checksum)
				_, _ = w.Write(zipBytes)
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	ctx := context.Background()

	// 情形 A：元数据超时 3s、下载超时 40ms → 元数据成功，下载因独立下载超时失败。
	a := New(srv.URL, 3*time.Second, 40*time.Millisecond, 0)
	if _, err := a.ListListings(ctx, ListQuery{}); err != nil {
		t.Fatalf("case A: metadata request should use Timeout (3s), got error: %v", err)
	}
	start := time.Now()
	_, err := a.DownloadVersion(ctx, "l1", "1.0.0")
	wantSentinel(t, err, ErrUnavailable, "case A: download exceeds 40ms download timeout")
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("case A: download timeout took too long: %v", elapsed)
	}

	// 情形 B：元数据超时 40ms、下载超时 3s → 下载成功（不受元数据短超时影响），元数据失败。
	b := New(srv.URL, 40*time.Millisecond, 3*time.Second, 0)
	art, err := b.DownloadVersion(ctx, "l1", "1.0.0")
	if err != nil {
		t.Fatalf("case B: download should use DownloadTimeout (3s), got error: %v", err)
	}
	if string(art.Bytes) != string(zipBytes) || art.Checksum != checksum {
		t.Fatalf("case B: unexpected artifact: %+v", art)
	}
	_, err = b.ListListings(ctx, ListQuery{})
	wantSentinel(t, err, ErrUnavailable, "case B: metadata exceeds 40ms metadata timeout")
}
