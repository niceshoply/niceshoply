// spec: UC-MKT-001, UC-MKT-002
package domain

import (
	"strings"
	"testing"
)

// TestValidateMarketPackageRequest 覆盖 source_type=market 的请求校验：market_listing_id 必填 UUID、market_version 可选 SemVer、
// 其它来源专属字段在 market 来源下被拒绝，以及 market 字段不得用于离线来源。
func TestValidateMarketPackageRequest(t *testing.T) {
	lid := "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c"
	valid := []PackageRequest{
		{SourceType: SourceTypeMarket, MarketListingID: lid},
		{SourceType: SourceTypeMarket, MarketListingID: strings.ToUpper(lid), MarketVersion: "1.2.3"},
		{SourceType: SourceTypeMarket, MarketListingID: lid, MarketVersion: "1.2.3-beta.1+build.5", AllowUnsigned: true, Signature: "sig"},
	}
	for i, req := range valid {
		if errs := ValidatePackageRequest(req); len(errs) > 0 {
			t.Fatalf("valid market case %d failed: %+v", i, errs)
		}
	}

	invalid := []struct {
		name  string
		req   PackageRequest
		field string
	}{
		{"missing listing id", PackageRequest{SourceType: SourceTypeMarket}, "market_listing_id"},
		{"bad uuid", PackageRequest{SourceType: SourceTypeMarket, MarketListingID: "not-a-uuid"}, "market_listing_id"},
		{"bad semver", PackageRequest{SourceType: SourceTypeMarket, MarketListingID: lid, MarketVersion: "v1"}, "market_version"},
		{"path not allowed", PackageRequest{SourceType: SourceTypeMarket, MarketListingID: lid, Path: "/tmp/x"}, "path"},
		{"url not allowed", PackageRequest{SourceType: SourceTypeMarket, MarketListingID: lid, URL: "https://x"}, "url"},
		{"ref not allowed", PackageRequest{SourceType: SourceTypeMarket, MarketListingID: lid, Ref: "main"}, "ref"},
		{"subdir not allowed", PackageRequest{SourceType: SourceTypeMarket, MarketListingID: lid, Subdir: "pkg"}, "subdir"},
		{"id not allowed", PackageRequest{SourceType: SourceTypeMarket, MarketListingID: lid, ID: "com.example.x"}, "id"},
		{"version not allowed", PackageRequest{SourceType: SourceTypeMarket, MarketListingID: lid, Version: "1.0.0"}, "version"},
		{"market id on zip_file", PackageRequest{SourceType: SourceTypeZipFile, Path: "/tmp/a.zip", MarketListingID: lid}, "market_listing_id"},
		{"market version on registry", PackageRequest{SourceType: SourceTypeRegistry, ID: "com.example.x", MarketVersion: "1.0.0"}, "market_version"},
		{"unknown source type", PackageRequest{SourceType: "s3"}, "source_type"},
	}
	for _, tc := range invalid {
		errs := ValidatePackageRequest(tc.req)
		found := false
		for _, e := range errs {
			if e.Field == tc.field {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%s: expected field error on %q, got %+v", tc.name, tc.field, errs)
		}
	}
}

// TestSatisfiesCurrentCoreRange 覆盖 Market compat_range 与当前核心版本（CurrentCoreVersion=1.0.0）的匹配规则。
func TestSatisfiesCurrentCoreRange(t *testing.T) {
	cases := []struct {
		rng  string
		want bool
	}{
		{">=1.0.0 <2.0.0", true},
		{">=0.1.0 <1.0.0", false},
		{">=2.0.0 <3.0.0", false},
		{"=1.0.0", true},
		{">1.0.0", false},
		{">=1.0.0", true},
		{"^1.0.0", true},
		{"~1.0.0", true},
		{"", false},
		{"not-a-range", false},
	}
	for _, tc := range cases {
		if got := SatisfiesCurrentCoreRange(tc.rng); got != tc.want {
			t.Fatalf("SatisfiesCurrentCoreRange(%q) = %v, want %v", tc.rng, got, tc.want)
		}
	}
}
