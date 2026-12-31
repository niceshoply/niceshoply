package app

import (
	"context"
	"testing"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/tenant"
)

// TestServiceStoreUnavailable 对象存储缺失（objstore.New 失败 / store 为 nil）时所有依赖存储的操作返回 503 THEME_STORAGE_UNAVAILABLE。
func TestServiceStoreUnavailable(t *testing.T) {
	svc := New(nil, nil, nil)
	ctx := tenant.WithTenant(context.Background(), "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c")
	cases := []struct {
		name string
		fn   func() error
	}{
		{"Publish", func() error { _, err := svc.Publish(ctx, []byte("zip"), "", "", ""); return err }},
		{"Preview", func() error {
			_, err := svc.Preview(ctx, "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d", "1.0.0", nil, "", "", "")
			return err
		}},
		{"Activate", func() error {
			_, err := svc.Activate(ctx, "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d", "1.0.0", nil, "", "", "")
			return err
		}},
		{"Rollback", func() error {
			_, err := svc.Rollback(ctx, nil, "", "", "")
			return err
		}},
		{"PublicActive", func() error {
			_, err := svc.PublicActive(ctx)
			return err
		}},
		{"PublicAsset", func() error {
			_, err := svc.PublicAsset(ctx, "logo.svg")
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn()
			ae := apperr.As(err)
			if ae == nil {
				t.Fatalf("%s: expected *apperr.Error, got %v", tc.name, err)
			}
			if ae.Status != 503 || ae.Code != CodeThemeStorageUnavailable {
				t.Fatalf("%s: got status=%d code=%s, want 503 %s", tc.name, ae.Status, ae.Code, CodeThemeStorageUnavailable)
			}
		})
	}
}
