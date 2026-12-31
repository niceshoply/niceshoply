// spec: UC-MKT-001, UC-MKT-002
package app

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/marketclient"
)

func mktStrPtr(s string) *string { return &s }

// TestSelectLatestCompatibleMarketVersion 覆盖 market_version 省略时的候选选择规则：
// 仅已发布（published_at 非空）、compat_range 被当前核心版本满足的版本参与比较，取最高 SemVer。
func TestSelectLatestCompatibleMarketVersion(t *testing.T) {
	versions := []marketclient.ListingVersion{
		{Version: "1.2.0", CompatRange: ">=1.0.0 <2.0.0", PublishedAt: mktStrPtr("2027-01-01T00:00:00Z")},
		{Version: "1.10.0", CompatRange: ">=1.0.0 <2.0.0", PublishedAt: mktStrPtr("2027-01-02T00:00:00Z")},
		{Version: "1.11.0", CompatRange: ">=1.0.0 <2.0.0", PublishedAt: nil},                              // 未发布：跳过
		{Version: "2.0.0", CompatRange: ">=2.0.0 <3.0.0", PublishedAt: mktStrPtr("2027-01-03T00:00:00Z")}, // 与核心版本不兼容：跳过
		{Version: "1.3.0", CompatRange: ">=0.1.0 <1.0.0", PublishedAt: mktStrPtr("2027-01-04T00:00:00Z")}, // 不兼容：跳过
		{Version: "bad", CompatRange: ">=1.0.0 <2.0.0", PublishedAt: mktStrPtr("2027-01-05T00:00:00Z")},   // 非法 SemVer：跳过
		{Version: "1.9.0", CompatRange: "bogus", PublishedAt: mktStrPtr("2027-01-06T00:00:00Z")},          // 非法范围：跳过
	}
	got, ok := selectLatestCompatibleMarketVersion(versions)
	if !ok || got != "1.10.0" {
		t.Fatalf("selectLatestCompatibleMarketVersion = %q, %v; want 1.10.0, true", got, ok)
	}

	if got, ok := selectLatestCompatibleMarketVersion([]marketclient.ListingVersion{
		{Version: "2.0.0", CompatRange: ">=2.0.0 <3.0.0", PublishedAt: mktStrPtr("2027-01-01T00:00:00Z")},
		{Version: "1.0.0", CompatRange: ">=1.0.0 <2.0.0", PublishedAt: nil},
	}); ok || got != "" {
		t.Fatalf("expected no compatible published version, got %q %v", got, ok)
	}
	if got, ok := selectLatestCompatibleMarketVersion(nil); ok || got != "" {
		t.Fatalf("empty versions must not select: %q %v", got, ok)
	}
}

// TestMarketResolveErrorMapping 覆盖 Market 客户端错误到扩展包错误码/HTTP 状态的映射（RFC-2027-008 §5）。
func TestMarketResolveErrorMapping(t *testing.T) {
	svc := &PackageService{}
	cases := []struct {
		name   string
		err    error
		code   string
		status int
	}{
		{"not found", &marketclient.Error{Kind: marketclient.ErrNotFound, Status: 404}, apperr.CodeMarketListingNotFound, http.StatusNotFound},
		{"gone", &marketclient.Error{Kind: marketclient.ErrGone, Status: 410}, apperr.CodeMarketListingNotFound, http.StatusNotFound},
		{"not configured", &marketclient.Error{Kind: marketclient.ErrNotConfigured}, apperr.CodeMarketUnavailable, http.StatusServiceUnavailable},
		{"unavailable", &marketclient.Error{Kind: marketclient.ErrUnavailable, Status: 503}, apperr.CodeMarketUnavailable, http.StatusServiceUnavailable},
		{"rate limited", &marketclient.Error{Kind: marketclient.ErrRateLimited, Status: 429}, apperr.CodeMarketUnavailable, http.StatusServiceUnavailable},
		{"bad request", &marketclient.Error{Kind: marketclient.ErrBadRequest, Status: 400}, apperr.CodeMarketUnavailable, http.StatusServiceUnavailable},
		{"too large", &marketclient.Error{Kind: marketclient.ErrArtifactTooLarge}, domain.CodePackageInvalid, http.StatusBadRequest},
		{"plain error", errors.New("boom"), apperr.CodeMarketUnavailable, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		ae := apperr.As(svc.marketResolveError(tc.err))
		if ae == nil {
			t.Fatalf("%s: expected *apperr.Error", tc.name)
		}
		if ae.Code != tc.code || ae.Status != tc.status {
			t.Fatalf("%s: got %s/%d, want %s/%d (%v)", tc.name, ae.Code, ae.Status, tc.code, tc.status, fmt.Sprint(ae))
		}
	}
}
