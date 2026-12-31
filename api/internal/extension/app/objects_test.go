// spec: UC-EXT-009, UC-EXT-010, UC-EXT-011
package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/objstore"
	"niceshoply/api/internal/platform/tenant"
)

func objectTestContext() (context.Context, TokenContext) {
	tid := "00000000-0000-7000-8000-000000000000"
	tc := TokenContext{
		TenantID:       tid,
		InstallationID: "0192f1a0-7b3c-7d2e-8f00-0123456789ab",
		PluginID:       "com.example.objects",
		Scopes:         []string{domain.ScopeStorageObject},
	}
	ctx := tenant.WithTenant(context.Background(), tid)
	ctx = WithTokenContext(ctx, tc)
	return ctx, tc
}

func requireAppError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var ae *apperr.Error
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want *apperr.Error (status=%d code=%s)", err, status, code)
	}
	if ae.Status != status || ae.Code != code {
		t.Fatalf("apperr = {status:%d code:%s}, want {status:%d code:%s} (msg=%q)", ae.Status, ae.Code, status, code, ae.Message)
	}
}

func TestMapObjectStoreError(t *testing.T) {
	if got := mapObjectStoreError(nil); got != nil {
		t.Fatalf("mapObjectStoreError(nil) = %v, want nil", got)
	}
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"not found", fmt.Errorf("wrapped: %w", objstore.ErrNotFound), http.StatusNotFound, apperr.CodeNotFound},
		{"invalid key", fmt.Errorf("wrapped: %w", objstore.ErrInvalidKey), http.StatusBadRequest, apperr.CodeValidationFailed},
		{"presign unsupported", fmt.Errorf("wrapped: %w", objstore.ErrPresignUnsupported), http.StatusServiceUnavailable, domain.CodeObjectsUnavailable},
		{"invalid ttl", fmt.Errorf("wrapped: %w", objstore.ErrInvalidTTL), http.StatusBadRequest, apperr.CodeValidationFailed},
		{"invalid argument", fmt.Errorf("wrapped: %w", objstore.ErrInvalidArgument), http.StatusBadRequest, apperr.CodeValidationFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			requireAppError(t, mapObjectStoreError(c.err), c.status, c.code)
		})
	}
	raw := errors.New("backend down")
	if got := mapObjectStoreError(raw); !errors.Is(got, raw) {
		t.Fatalf("unknown error must pass through, got %v", got)
	}
	if got := mapObjectStoreError(context.Canceled); !errors.Is(got, context.Canceled) {
		t.Fatalf("context.Canceled must pass through, got %v", got)
	}
}

func TestObjectServiceStoreMissing(t *testing.T) {
	ctx, _ := objectTestContext()
	svc := &Service{}
	_, err := svc.ObjectPresignUpload(ctx, ObjectPresignUploadInput{Key: "a.txt", ContentType: "text/plain", SizeBytes: 3})
	requireAppError(t, err, http.StatusServiceUnavailable, domain.CodeObjectsUnavailable)
	_, err = svc.ObjectPresignDownload(ctx, "a.txt")
	requireAppError(t, err, http.StatusServiceUnavailable, domain.CodeObjectsUnavailable)
	err = svc.ObjectDelete(ctx, "a.txt")
	requireAppError(t, err, http.StatusServiceUnavailable, domain.CodeObjectsUnavailable)

	// 没有扩展令牌上下文 → 401 AUTH_UNAUTHENTICATED。
	_, err = svc.ObjectPresignUpload(context.Background(), ObjectPresignUploadInput{Key: "a.txt", ContentType: "text/plain", SizeBytes: 1})
	requireAppError(t, err, http.StatusUnauthorized, apperr.CodeUnauthenticated)
}

func TestObjectServiceValidationAndLocalFallback(t *testing.T) {
	store, err := objstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	ctx, tc := objectTestContext()
	svc := &Service{D: nil, Objects: store}

	valid := ObjectPresignUploadInput{Key: "dir/a.txt", ContentType: "text/plain", SizeBytes: 5}

	badInputs := []struct {
		name   string
		in     ObjectPresignUploadInput
		status int
		code   string
	}{
		{"key traversal", ObjectPresignUploadInput{Key: "../x", ContentType: "text/plain", SizeBytes: 1}, http.StatusBadRequest, apperr.CodeValidationFailed},
		{"key absolute", ObjectPresignUploadInput{Key: "/abs.txt", ContentType: "text/plain", SizeBytes: 1}, http.StatusBadRequest, apperr.CodeValidationFailed},
		{"key empty", ObjectPresignUploadInput{Key: "", ContentType: "text/plain", SizeBytes: 1}, http.StatusBadRequest, apperr.CodeValidationFailed},
		{"key encoded", ObjectPresignUploadInput{Key: "a%2e%2e/b", ContentType: "text/plain", SizeBytes: 1}, http.StatusBadRequest, apperr.CodeValidationFailed},
		{"content type", ObjectPresignUploadInput{Key: "a.txt", ContentType: "text/html", SizeBytes: 1}, http.StatusBadRequest, apperr.CodeValidationFailed},
		{"size zero", ObjectPresignUploadInput{Key: "a.txt", ContentType: "text/plain", SizeBytes: 0}, http.StatusBadRequest, apperr.CodeValidationFailed},
		{"size negative", ObjectPresignUploadInput{Key: "a.txt", ContentType: "text/plain", SizeBytes: -1}, http.StatusBadRequest, apperr.CodeValidationFailed},
		{"size too large", ObjectPresignUploadInput{Key: "a.txt", ContentType: "text/plain", SizeBytes: domain.ObjectMaxSizeBytes + 1}, http.StatusRequestEntityTooLarge, domain.CodeQuotaExceeded},
	}
	for _, c := range badInputs {
		t.Run(c.name, func(t *testing.T) {
			_, err := svc.ObjectPresignUpload(ctx, c.in)
			requireAppError(t, err, c.status, c.code)
		})
	}

	// 本地回退不支持预签名：不存在的对象先 Stat 未命中，然后 PresignPut 返回 ErrPresignUnsupported → 503。
	_, err = svc.ObjectPresignUpload(ctx, valid)
	requireAppError(t, err, http.StatusServiceUnavailable, domain.CodeObjectsUnavailable)

	// 下载：不存在的对象先返回 404。
	_, err = svc.ObjectPresignDownload(ctx, "missing.txt")
	requireAppError(t, err, http.StatusNotFound, apperr.CodeNotFound)

	// 本地已存在对象：PreSignGet 返回 ErrPresignUnsupported → 503。
	fullKey := "t/" + tc.TenantID + "/extensions/" + tc.PluginID + "/local/obj.txt"
	if _, err := store.Put(ctx, fullKey, strings.NewReader("hello"), 5, "text/plain"); err != nil {
		t.Fatalf("local Put: %v", err)
	}
	_, err = svc.ObjectPresignDownload(ctx, "local/obj.txt")
	requireAppError(t, err, http.StatusServiceUnavailable, domain.CodeObjectsUnavailable)

	// 本地删除仍可用且幂等：存在与不存在的 key 均返回 nil。
	if err := svc.ObjectDelete(ctx, "local/obj.txt"); err != nil {
		t.Fatalf("ObjectDelete existing err = %v", err)
	}
	if _, err := store.Stat(ctx, fullKey); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("Stat after delete err = %v, want ErrNotFound", err)
	}
	if err := svc.ObjectDelete(ctx, "never/existed.txt"); err != nil {
		t.Fatalf("ObjectDelete missing err = %v", err)
	}
}
