// spec: UC-MEDIA-004
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/objstore"
	"niceshoply/api/internal/platform/tenant"
)

// fakeStore 内存 fake objstore.Store：记录调用参数并返回脚本化结果（仅覆盖媒体服务用到的 Put/Get/Delete）。
type fakeStore struct {
	putErr    error
	getRC     io.ReadCloser
	getData   []byte
	getInfo   objstore.ObjectInfo
	getErr    error
	deleteErr error

	putCalls    []fakePutCall
	getCalls    []fakeGetCall
	deleteCalls []fakeDeleteCall
}

type fakePutCall struct {
	key         string
	size        int64
	contentType string
	body        []byte
	tenantID    string
}

type fakeGetCall struct {
	key      string
	tenantID string
}

type fakeDeleteCall struct {
	key      string
	tenantID string
}

var _ objstore.Store = (*fakeStore)(nil)

// trackingReadCloser 记录是否被 Close，用于断言对象流关闭。
type trackingReadCloser struct {
	r      io.Reader
	closed bool
}

func (c *trackingReadCloser) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *trackingReadCloser) Close() error {
	c.closed = true
	return nil
}

// errReadCloser 模拟读取对象流中途失败。
type errReadCloser struct{ err error }

func (e errReadCloser) Read([]byte) (int, error) { return 0, e.err }
func (e errReadCloser) Close() error             { return nil }

func (f *fakeStore) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) (objstore.ObjectInfo, error) {
	body, _ := io.ReadAll(r)
	f.putCalls = append(f.putCalls, fakePutCall{
		key: key, size: size, contentType: contentType, body: body, tenantID: tenant.FromContext(ctx),
	})
	if f.putErr != nil {
		return objstore.ObjectInfo{}, f.putErr
	}
	return objstore.ObjectInfo{Key: key, Size: int64(len(body)), ContentType: contentType}, nil
}

func (f *fakeStore) Get(ctx context.Context, key string) (io.ReadCloser, objstore.ObjectInfo, error) {
	f.getCalls = append(f.getCalls, fakeGetCall{key: key, tenantID: tenant.FromContext(ctx)})
	if f.getErr != nil {
		return nil, objstore.ObjectInfo{}, f.getErr
	}
	rc := f.getRC
	if rc == nil {
		rc = &trackingReadCloser{r: bytes.NewReader(f.getData)}
	}
	return rc, f.getInfo, nil
}

func (f *fakeStore) Stat(context.Context, string) (objstore.ObjectInfo, error) {
	return objstore.ObjectInfo{}, errors.New("fakeStore: Stat not implemented")
}

func (f *fakeStore) Delete(ctx context.Context, key string) error {
	f.deleteCalls = append(f.deleteCalls, fakeDeleteCall{key: key, tenantID: tenant.FromContext(ctx)})
	return f.deleteErr
}

func (f *fakeStore) List(context.Context, string) ([]objstore.ObjectInfo, error) {
	return nil, errors.New("fakeStore: List not implemented")
}

func (f *fakeStore) PresignPut(context.Context, string, string, time.Duration) (objstore.PresignedRequest, error) {
	return objstore.PresignedRequest{}, objstore.ErrPresignUnsupported
}

func (f *fakeStore) PresignGet(context.Context, string, time.Duration) (string, error) {
	return "", objstore.ErrPresignUnsupported
}

// TestPutObjectUsesExpectedKeySizeAndMapsError：putObject 以 key/size/content-type/租户 ctx 调用
// Store.Put；使底层错误映射为 503 UPSTREAM_UNAVAILABLE 且不透出底层错误细节（凭据等）。
func TestPutObjectUsesExpectedKeySizeAndMapsError(t *testing.T) {
	tenantID := ids.New()
	ctx := tenant.WithTenant(context.Background(), tenantID)
	key := "t/" + tenantID + "/media/asset.png"
	data := []byte("png-bytes")

	st := &fakeStore{}
	svc := &Service{Objects: st}
	if err := svc.putObject(ctx, key, data, "image/png"); err != nil {
		t.Fatalf("putObject: %v", err)
	}
	if len(st.putCalls) != 1 {
		t.Fatalf("Put calls = %d, want 1", len(st.putCalls))
	}
	call := st.putCalls[0]
	if call.key != key || call.size != int64(len(data)) || call.contentType != "image/png" || !bytes.Equal(call.body, data) {
		t.Fatalf("Put call mismatch: key=%q size=%d ct=%q body=%q", call.key, call.size, call.contentType, call.body)
	}
	if call.tenantID != tenantID {
		t.Fatalf("Put ctx tenant = %q, want %q", call.tenantID, tenantID)
	}

	// 失败映射：503 UPSTREAM_UNAVAILABLE，固定消息不泄露底层错误（如凭据/端点）。
	stErr := &fakeStore{putErr: errors.New("objstore: s3 put: access key SUPER-SECRET-KEY denied at http://s3.internal:9000")}
	svcErr := &Service{Objects: stErr}
	err := svcErr.putObject(ctx, key, data, "image/png")
	ae := apperr.As(err)
	if ae == nil || ae.Status != 503 || ae.Code != apperr.CodeUpstream {
		t.Fatalf("putObject error = %v, want 503 %s", err, apperr.CodeUpstream)
	}
	if strings.Contains(err.Error(), "SUPER-SECRET-KEY") || strings.Contains(err.Error(), "s3.internal") {
		t.Fatalf("putObject error leaks backend details: %v", err)
	}

	// Objects 为 nil 时同样返回 503，不 panic。
	err = (&Service{}).putObject(ctx, key, data, "image/png")
	if ae := apperr.As(err); ae == nil || ae.Status != 503 || ae.Code != apperr.CodeUpstream {
		t.Fatalf("putObject without store error = %v, want 503 %s", err, apperr.CodeUpstream)
	}
}

// TestReadObjectReturnsDataInfoAndMapsErrors：ReadObject 返回对象内容与元数据、读取后关闭流；
// 不存在 → 404 NOT_FOUND；其他存储错误/读取错误/未装配 → 503 UPSTREAM_UNAVAILABLE 且不透出底层细节。
func TestReadObjectReturnsDataInfoAndMapsErrors(t *testing.T) {
	tenantID := ids.New()
	ctx := tenant.WithTenant(context.Background(), tenantID)
	key := "t/" + tenantID + "/media/a.png"
	payload := []byte("png-data")

	rc := &trackingReadCloser{r: bytes.NewReader(payload)}
	st := &fakeStore{
		getRC:   rc,
		getInfo: objstore.ObjectInfo{Key: key, Size: int64(len(payload)), ContentType: "image/png", ETag: "abc123"},
	}
	svc := &Service{Objects: st}
	data, info, err := svc.ReadObject(ctx, key)
	if err != nil {
		t.Fatalf("ReadObject: %v", err)
	}
	if !bytes.Equal(data, payload) {
		t.Fatalf("ReadObject data = %q, want %q", data, payload)
	}
	if info.ETag != "abc123" || info.Size != int64(len(payload)) || info.ContentType != "image/png" {
		t.Fatalf("ReadObject info = %+v", info)
	}
	if !rc.closed {
		t.Fatal("ReadObject 未关闭对象读取流")
	}
	if len(st.getCalls) != 1 || st.getCalls[0].key != key || st.getCalls[0].tenantID != tenantID {
		t.Fatalf("Get calls = %+v, want key=%q tenant=%q", st.getCalls, key, tenantID)
	}

	// 不存在（含包装的 ErrNotFound）→ 404 NOT_FOUND。
	stNotFound := &fakeStore{getErr: fmt.Errorf("wrapped: %w", objstore.ErrNotFound)}
	_, _, err = (&Service{Objects: stNotFound}).ReadObject(ctx, key)
	if ae := apperr.As(err); ae == nil || ae.Status != 404 || ae.Code != apperr.CodeNotFound {
		t.Fatalf("ReadObject not found error = %v, want 404 %s", err, apperr.CodeNotFound)
	}

	// 非法 key → 404 NOT_FOUND（不暴露 key 校验细节）。
	stInvalid := &fakeStore{getErr: fmt.Errorf("wrapped: %w", objstore.ErrInvalidKey)}
	_, _, err = (&Service{Objects: stInvalid}).ReadObject(ctx, key)
	if ae := apperr.As(err); ae == nil || ae.Status != 404 || ae.Code != apperr.CodeNotFound {
		t.Fatalf("ReadObject invalid key error = %v, want 404 %s", err, apperr.CodeNotFound)
	}

	// 其他存储错误 → 503 UPSTREAM_UNAVAILABLE，固定文案不泄露底层错误。
	stErr := &fakeStore{getErr: errors.New("dial tcp s3.internal:9000: secret=TOPSECRET")}
	_, _, err = (&Service{Objects: stErr}).ReadObject(ctx, key)
	if ae := apperr.As(err); ae == nil || ae.Status != 503 || ae.Code != apperr.CodeUpstream {
		t.Fatalf("ReadObject backend error = %v, want 503 %s", err, apperr.CodeUpstream)
	}
	if strings.Contains(err.Error(), "TOPSECRET") || strings.Contains(err.Error(), "s3.internal") {
		t.Fatalf("ReadObject error leaks backend details: %v", err)
	}

	// 对象流读取失败 → 503 UPSTREAM_UNAVAILABLE。
	stReadErr := &fakeStore{getRC: errReadCloser{err: errors.New("read stream failed")}}
	_, _, err = (&Service{Objects: stReadErr}).ReadObject(ctx, key)
	if ae := apperr.As(err); ae == nil || ae.Status != 503 || ae.Code != apperr.CodeUpstream {
		t.Fatalf("ReadObject read error = %v, want 503 %s", err, apperr.CodeUpstream)
	}

	// Objects 为 nil → 503。
	_, _, err = (&Service{}).ReadObject(ctx, key)
	if ae := apperr.As(err); ae == nil || ae.Status != 503 || ae.Code != apperr.CodeUpstream {
		t.Fatalf("ReadObject without store error = %v, want 503 %s", err, apperr.CodeUpstream)
	}
}

// TestCleanupStoredObjectDeletesWithTenantContext：DB 事务失败后的对象清理以独立租户上下文调用 Delete；
// Objects 为 nil 时不 panic 不调用。
func TestCleanupStoredObjectDeletesWithTenantContext(t *testing.T) {
	tenantID := ids.New()
	key := "t/" + tenantID + "/media/x.png"
	st := &fakeStore{}
	(&Service{Objects: st}).cleanupStoredObject(tenantID, key)
	if len(st.deleteCalls) != 1 || st.deleteCalls[0].key != key || st.deleteCalls[0].tenantID != tenantID {
		t.Fatalf("Delete calls = %+v, want key=%q tenant=%q", st.deleteCalls, key, tenantID)
	}
	// 清理失败被忽略（尽力而为，不影响返回的原始 DB 错误）。
	stFail := &fakeStore{deleteErr: errors.New("delete failed")}
	(&Service{Objects: stFail}).cleanupStoredObject(tenantID, key)
	if len(stFail.deleteCalls) != 1 {
		t.Fatalf("Delete calls = %d, want 1", len(stFail.deleteCalls))
	}
	(&Service{}).cleanupStoredObject(tenantID, key)
}

// TestObjectETagFormatting：对象存储 ETag 规范化为带引号强 ETag（S3 裸 hex → "hex"）；
// 已有引号不重复添加；弱 ETag 保留 W/；空 ETag 回退内容 SHA-256。
func TestObjectETagFormatting(t *testing.T) {
	cases := []struct {
		name    string
		objETag string
		sha     string
		want    string
	}{
		{"bare s3 etag quoted", "d41d8cd98f00b204e9800998ecf8427e", "deadbeef", `"d41d8cd98f00b204e9800998ecf8427e"`},
		{"already quoted", `"abc"`, "deadbeef", `"abc"`},
		{"weak preserved", `W/"abc"`, "deadbeef", `W/"abc"`},
		{"empty falls back to sha256", "", "deadbeef", `"deadbeef"`},
		{"quotes only falls back to sha256", `""`, "deadbeef", `"deadbeef"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ObjectETag(tc.objETag, tc.sha); got != tc.want {
				t.Fatalf("ObjectETag(%q, %q) = %q, want %q", tc.objETag, tc.sha, got, tc.want)
			}
		})
	}
}
