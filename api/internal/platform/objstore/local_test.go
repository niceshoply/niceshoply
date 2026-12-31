// spec: UC-OBJ-004, UC-OBJ-005
package objstore

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

type cancelAfterReadReader struct {
	cancel func()
	data   []byte
	done   bool
}

func (r *cancelAfterReadReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		r.cancel()
		n := copy(p, r.data)
		return n, nil
	}
	return 0, io.EOF
}

func assertNoTempFiles(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".objstore-tmp-") || strings.HasPrefix(name, ".objstore-meta-") {
			t.Errorf("leftover temp file: %s", p)
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("walk temp files: %v", err)
	}
}

func TestLocalStorePutGetStatListDelete(t *testing.T) {
	mediaRoot := t.TempDir()
	st, err := New(config.Config{MediaRoot: mediaRoot})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, ok := st.(*LocalStore); !ok {
		t.Fatalf("New returned %T, want *LocalStore", st)
	}

	tenantID := ids.New()
	ctx := testCtx(tenantID)
	prefix := ExtensionPrefix(tenantID, "com.test.w9")
	keyA := prefix + "notes/a.txt"
	keyB := prefix + "notes/b.txt"
	keyC := prefix + "other/c.bin"

	payloadA := []byte("hello objstore local")
	payloadB := []byte(`{"second":true}`)
	if _, err := st.Put(ctx, keyB, bytes.NewReader(payloadB), int64(len(payloadB)), "application/json"); err != nil {
		t.Fatalf("put keyB: %v", err)
	}
	infoC, err := st.Put(ctx, keyC, bytes.NewReader(nil), 0, "")
	if err != nil {
		t.Fatalf("put keyC: %v", err)
	}
	if infoC.Size != 0 || infoC.ContentType != DefaultContentType {
		t.Fatalf("put keyC info = %+v", infoC)
	}
	infoA, err := st.Put(ctx, keyA, bytes.NewReader(payloadA), int64(len(payloadA)), "text/plain")
	if err != nil {
		t.Fatalf("put keyA: %v", err)
	}
	sumMD5 := md5.Sum(payloadA)
	sumSHA := sha256.Sum256(payloadA)
	if infoA.Key != keyA || infoA.Size != int64(len(payloadA)) || infoA.ContentType != "text/plain" {
		t.Fatalf("put keyA info = %+v", infoA)
	}
	if infoA.ETag != hex.EncodeToString(sumMD5[:]) {
		t.Fatalf("ETag = %q, want md5 %q", infoA.ETag, hex.EncodeToString(sumMD5[:]))
	}
	if infoA.SHA256 != hex.EncodeToString(sumSHA[:]) {
		t.Fatalf("SHA256 = %q, want %q", infoA.SHA256, hex.EncodeToString(sumSHA[:]))
	}
	if infoA.LastModified.IsZero() {
		t.Fatalf("LastModified is zero")
	}

	// 对象落在 <MediaRoot>/objects/<key>
	onDisk := filepath.Join(mediaRoot, "objects", filepath.FromSlash(keyA))
	if b, err := os.ReadFile(onDisk); err != nil || !bytes.Equal(b, payloadA) {
		t.Fatalf("object on disk = (%q, %v)", b, err)
	}

	// Stat
	si, err := st.Stat(ctx, keyA)
	if err != nil {
		t.Fatalf("stat keyA: %v", err)
	}
	if si.Key != keyA || si.Size != int64(len(payloadA)) || si.ContentType != "text/plain" || si.ETag != infoA.ETag || si.SHA256 != infoA.SHA256 {
		t.Fatalf("stat keyA = %+v, want %+v", si, infoA)
	}

	// Get
	rc, gi, err := st.Get(ctx, keyA)
	if err != nil {
		t.Fatalf("get keyA: %v", err)
	}
	got, rerr := io.ReadAll(rc)
	cerr := rc.Close()
	if rerr != nil || cerr != nil {
		t.Fatalf("read keyA: read=%v close=%v", rerr, cerr)
	}
	if !bytes.Equal(got, payloadA) {
		t.Fatalf("get keyA content = %q, want %q", got, payloadA)
	}
	if gi.Size != int64(len(payloadA)) || gi.ContentType != "text/plain" || gi.ETag != infoA.ETag {
		t.Fatalf("get keyA info = %+v", gi)
	}

	// List：按 key 升序
	objs, err := st.List(ctx, prefix)
	if err != nil {
		t.Fatalf("list prefix: %v", err)
	}
	wantKeys := []string{keyA, keyB, keyC}
	if len(objs) != len(wantKeys) {
		t.Fatalf("list len = %d, want %d: %+v", len(objs), len(wantKeys), objs)
	}
	for i, want := range wantKeys {
		if objs[i].Key != want {
			t.Fatalf("list[%d].Key = %q, want %q", i, objs[i].Key, want)
		}
	}
	notes, err := st.List(ctx, prefix+"notes/")
	if err != nil || len(notes) != 2 || notes[0].Key != keyA || notes[1].Key != keyB {
		t.Fatalf("list notes = (%+v, %v)", notes, err)
	}
	if notes[0].ContentType != "text/plain" || notes[1].ContentType != "application/json" {
		t.Fatalf("list content types = %q, %q", notes[0].ContentType, notes[1].ContentType)
	}
	all, err := st.List(ctx, TenantPrefix(tenantID))
	if err != nil || len(all) != 3 {
		t.Fatalf("list tenant = (%d, %v), want 3", len(all), err)
	}
	missing, err := st.List(ctx, prefix+"does-not-exist/")
	if err != nil || len(missing) != 0 {
		t.Fatalf("list missing prefix = (%+v, %v), want empty", missing, err)
	}

	// Delete 幂等
	if err := st.Delete(ctx, keyA); err != nil {
		t.Fatalf("delete keyA: %v", err)
	}
	if _, err := st.Stat(ctx, keyA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stat deleted keyA = %v, want ErrNotFound", err)
	}
	if _, _, err := st.Get(ctx, keyA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted keyA = %v, want ErrNotFound", err)
	}
	if err := st.Delete(ctx, keyA); err != nil {
		t.Fatalf("delete keyA again: %v", err)
	}
	after, err := st.List(ctx, prefix)
	if err != nil || len(after) != 2 || after[0].Key != keyB || after[1].Key != keyC {
		t.Fatalf("list after delete = (%+v, %v)", after, err)
	}

	// 同 key 覆盖写（原子替换）
	newBody := []byte("overwritten!")
	if _, err := st.Put(ctx, keyB, bytes.NewReader(newBody), int64(len(newBody)), "text/plain"); err != nil {
		t.Fatalf("overwrite keyB: %v", err)
	}
	rc2, si2, err := st.Get(ctx, keyB)
	if err != nil {
		t.Fatalf("get overwritten keyB: %v", err)
	}
	got2, _ := io.ReadAll(rc2)
	_ = rc2.Close()
	if !bytes.Equal(got2, newBody) || si2.Size != int64(len(newBody)) || si2.ContentType != "text/plain" {
		t.Fatalf("overwritten keyB = (%q, %+v)", got2, si2)
	}

	// 空 content-type 默认值；畸形 content-type 拒绝
	if _, err := st.Put(ctx, prefix+"bad/ct.txt", strings.NewReader("x"), 1, "bad\r\nX: y"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("put bad content type err = %v, want ErrInvalidArgument", err)
	}
	if _, err := st.Put(ctx, prefix+"bad/nil.txt", nil, 0, "text/plain"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("put nil reader err = %v, want ErrInvalidArgument", err)
	}

	assertNoTempFiles(t, filepath.Join(mediaRoot, "objects"))
}

func TestLocalStoreAtomicWriteAndConcurrentPuts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "objects")
	st, err := NewLocal(root)
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	tenantID := ids.New()
	ctx := testCtx(tenantID)
	prefix := ExtensionPrefix(tenantID, "com.test.w9")

	// 读失败：不留下半成品对象与临时文件
	keyFail := prefix + "fail/partial.bin"
	if _, err := st.Put(ctx, keyFail, io.MultiReader(bytes.NewReader([]byte("partial")), errReader{}), -1, DefaultContentType); err == nil {
		t.Fatalf("put failing reader succeeded")
	}
	if _, err := st.Stat(ctx, keyFail); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stat after failed put = %v, want ErrNotFound", err)
	}

	// size 不一致：ErrSizeMismatch，且不落盘
	keyMismatch := prefix + "fail/mismatch.bin"
	if _, err := st.Put(ctx, keyMismatch, strings.NewReader("short"), 100, "text/plain"); !errors.Is(err, ErrSizeMismatch) {
		t.Fatalf("put mismatch err = %v, want ErrSizeMismatch", err)
	}
	if _, err := st.Stat(ctx, keyMismatch); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stat after size mismatch = %v, want ErrNotFound", err)
	}

	// 已取消 context
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	keyCanceled := prefix + "fail/canceled.bin"
	if _, err := st.Put(canceledCtx, keyCanceled, strings.NewReader("x"), 1, "text/plain"); !errors.Is(err, context.Canceled) {
		t.Fatalf("put canceled ctx err = %v, want context.Canceled", err)
	}
	if _, err := st.Stat(ctx, keyCanceled); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stat after canceled put = %v, want ErrNotFound", err)
	}

	// 拷贝中途取消：不落盘、清理临时文件
	midCtx, midCancel := context.WithCancel(ctx)
	keyMid := prefix + "fail/mid-cancel.bin"
	cr := &cancelAfterReadReader{cancel: midCancel, data: []byte("first-chunk")}
	if _, err := st.Put(midCtx, keyMid, cr, -1, "text/plain"); !errors.Is(err, context.Canceled) {
		t.Fatalf("put mid-cancel err = %v, want context.Canceled", err)
	}
	if _, err := st.Stat(ctx, keyMid); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stat after mid-cancel put = %v, want ErrNotFound", err)
	}
	assertNoTempFiles(t, root)

	// 并发 Put 不同 key
	const workers = 16
	var wg sync.WaitGroup
	errCh := make(chan error, workers*2)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := fmt.Sprintf("%sconcurrent/%02d.txt", prefix, i)
			payload := fmt.Sprintf("payload-%02d", i)
			info, err := st.Put(ctx, key, strings.NewReader(payload), int64(len(payload)), "text/plain")
			if err != nil {
				errCh <- fmt.Errorf("put %d: %w", i, err)
				return
			}
			if info.Size != int64(len(payload)) {
				errCh <- fmt.Errorf("put %d size = %d", i, info.Size)
				return
			}
			rc, _, err := st.Get(ctx, key)
			if err != nil {
				errCh <- fmt.Errorf("get %d: %w", i, err)
				return
			}
			b, rerr := io.ReadAll(rc)
			_ = rc.Close()
			if rerr != nil || string(b) != payload {
				errCh <- fmt.Errorf("get %d = (%q, %v), want %q", i, string(b), rerr, payload)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent: %v", err)
	}
	objs, err := st.List(ctx, prefix+"concurrent/")
	if err != nil {
		t.Fatalf("list concurrent: %v", err)
	}
	if len(objs) != workers {
		t.Fatalf("list concurrent len = %d, want %d", len(objs), workers)
	}
	for i, o := range objs {
		want := fmt.Sprintf("%sconcurrent/%02d.txt", prefix, i)
		if o.Key != want {
			t.Fatalf("list[%d].Key = %q, want %q", i, o.Key, want)
		}
	}
	assertNoTempFiles(t, root)
}

func TestLocalStoreRejectsPathTraversalAndSymlinkEscape(t *testing.T) {
	root := filepath.Join(t.TempDir(), "objects")
	st, err := NewLocal(root)
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	tenantID := ids.New()
	ctx := testCtx(tenantID)

	badKeys := []string{
		"../outside.txt",
		"/etc/passwd",
		"t/" + tenantID + "/../outside.txt",
		"t/" + tenantID + "/extensions/../../x",
		"t/" + tenantID + "/./x",
		"t\\" + tenantID + "\\x",
		"t/" + tenantID + "//x",
		"t/" + tenantID + "/%2e%2e/x",
		"t/" + tenantID + "/a\x00b",
	}
	for _, key := range badKeys {
		if _, err := st.Put(ctx, key, strings.NewReader("x"), 1, "text/plain"); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Put(%q) err = %v, want ErrInvalidKey", key, err)
		}
		if _, _, err := st.Get(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Get(%q) err = %v, want ErrInvalidKey", key, err)
		}
		if _, err := st.Stat(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Stat(%q) err = %v, want ErrInvalidKey", key, err)
		}
		if err := st.Delete(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Delete(%q) err = %v, want ErrInvalidKey", key, err)
		}
	}
	if _, err := st.List(ctx, "t/"+tenantID+"/../"); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("List traversal prefix err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.List(ctx, "/t/"+tenantID+"/"); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("List absolute prefix err = %v, want ErrInvalidKey", err)
	}

	// 符号链接目录逃逸：root/.../link -> outside dir
	prefix := ExtensionPrefix(tenantID, "com.test.w9")
	prefixDir := filepath.Join(root, filepath.FromSlash(prefix))
	if err := os.MkdirAll(prefixDir, 0o755); err != nil {
		t.Fatalf("mkdir prefix: %v", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(prefixDir, "link")); err != nil {
		t.Fatalf("create dir symlink: %v", err)
	}
	keyViaLink := prefix + "link/evil.txt"
	if _, err := st.Put(ctx, keyViaLink, strings.NewReader("evil"), 4, "text/plain"); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Put via symlink dir err = %v, want ErrInvalidKey", err)
	}
	if _, _, err := st.Get(ctx, keyViaLink); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Get via symlink dir err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.Stat(ctx, keyViaLink); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Stat via symlink dir err = %v, want ErrInvalidKey", err)
	}
	if err := st.Delete(ctx, keyViaLink); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Delete via symlink dir err = %v, want ErrInvalidKey", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlink escape wrote outside root: %v", err)
	}

	// 符号链接文件逃逸
	secretPath := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secretPath, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	if err := os.Symlink(secretPath, filepath.Join(prefixDir, "leak.txt")); err != nil {
		t.Fatalf("create file symlink: %v", err)
	}
	keyLinkFile := prefix + "leak.txt"
	if _, _, err := st.Get(ctx, keyLinkFile); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Get symlink file err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.Stat(ctx, keyLinkFile); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Stat symlink file err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.Put(ctx, keyLinkFile, strings.NewReader("overwrite"), 9, "text/plain"); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Put onto symlink file err = %v, want ErrInvalidKey", err)
	}
	if err := st.Delete(ctx, keyLinkFile); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Delete symlink file err = %v, want ErrInvalidKey", err)
	}
	if b, err := os.ReadFile(secretPath); err != nil || string(b) != "secret" {
		t.Fatalf("symlink target modified: (%q, %v)", b, err)
	}

	// List 跳过符号链接条目，只返回常规文件
	if _, err := st.Put(ctx, prefix+"ok.txt", strings.NewReader("ok"), 2, "text/plain"); err != nil {
		t.Fatalf("put ok.txt: %v", err)
	}
	objs, err := st.List(ctx, prefix)
	if err != nil {
		t.Fatalf("list prefix: %v", err)
	}
	if len(objs) != 1 || objs[0].Key != prefix+"ok.txt" {
		t.Fatalf("list with symlinks = %+v, want only ok.txt", objs)
	}
}

func TestLocalStoreRejectsCrossTenantKeys(t *testing.T) {
	st, err := NewLocal(filepath.Join(t.TempDir(), "objects"))
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	tenantA := ids.New()
	tenantB := ids.New()
	ctxA := testCtx(tenantA)
	ctxB := testCtx(tenantB)
	prefixA := ExtensionPrefix(tenantA, "com.test.w9")
	prefixB := ExtensionPrefix(tenantB, "com.test.w9")
	keyA, err := ExtensionKey(tenantA, "com.test.w9", "docs/a.txt")
	if err != nil {
		t.Fatalf("ExtensionKey A: %v", err)
	}
	keyB, err := ExtensionKey(tenantB, "com.test.w9", "docs/b.txt")
	if err != nil {
		t.Fatalf("ExtensionKey B: %v", err)
	}
	if _, err := st.Put(ctxA, keyA, strings.NewReader("tenant-a"), 8, "text/plain"); err != nil {
		t.Fatalf("put tenant A: %v", err)
	}

	// 租户 B 访问租户 A 的 key/前缀：全部 ErrInvalidKey
	if _, err := st.Put(ctxB, keyA, strings.NewReader("x"), 1, "text/plain"); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("B Put(A key) err = %v, want ErrInvalidKey", err)
	}
	if _, _, err := st.Get(ctxB, keyA); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("B Get(A key) err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.Stat(ctxB, keyA); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("B Stat(A key) err = %v, want ErrInvalidKey", err)
	}
	if err := st.Delete(ctxB, keyA); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("B Delete(A key) err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.PresignPut(ctxB, keyA, "text/plain", time.Minute); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("B PresignPut(A key) err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.PresignGet(ctxB, keyA, time.Minute); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("B PresignGet(A key) err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.List(ctxB, prefixA); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("B List(A prefix) err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.List(ctxB, TenantPrefix(tenantA)); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("B List(A tenant prefix) err = %v, want ErrInvalidKey", err)
	}
	if err := st.Delete(ctxB, keyB); err != nil {
		t.Fatalf("B Delete(own missing key): %v", err)
	}

	// 租户 A 访问租户 B 的 key/前缀：ErrInvalidKey
	if _, err := st.Stat(ctxA, keyB); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("A Stat(B key) err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.List(ctxA, prefixB); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("A List(B prefix) err = %v, want ErrInvalidKey", err)
	}
	rc, _, err := st.Get(ctxA, keyA)
	if err != nil {
		t.Fatalf("A Get(own key) after B attempts: %v", err)
	}
	_ = rc.Close()

	// 无租户前缀的 key 不允许
	if _, err := st.Stat(ctxA, "catalog/product/x.png"); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("A Stat(tenantless key) err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.List(ctxA, ""); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("A List(empty prefix) err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.List(ctxA, "t/"); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("A List(t/) err = %v, want ErrInvalidKey", err)
	}

	// 非法租户 ID
	ctxBad := tenant.WithTenant(context.Background(), "not-a-uuid")
	if _, err := st.Stat(ctxBad, keyA); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("invalid tenant ctx err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.List(ctxBad, TenantPrefix(tenantA)); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("invalid tenant list err = %v, want ErrInvalidKey", err)
	}

	// 无租户上下文按平台约定回退默认租户
	defaultKey, err := ExtensionKey(tenant.DefaultTenantID, "com.test.w9", "default.txt")
	if err != nil {
		t.Fatalf("ExtensionKey default tenant: %v", err)
	}
	if _, err := st.Put(context.Background(), defaultKey, strings.NewReader("default"), 7, "text/plain"); err != nil {
		t.Fatalf("put default tenant without tenant ctx: %v", err)
	}
	if _, err := st.Stat(ctxA, defaultKey); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("A Stat(default tenant key) err = %v, want ErrInvalidKey", err)
	}
	if _, err := st.List(context.Background(), TenantPrefix(tenant.DefaultTenantID)); err != nil {
		t.Fatalf("list default tenant without tenant ctx: %v", err)
	}
}

func TestLocalStoreListCapsAtMaxObjects(t *testing.T) {
	root := filepath.Join(t.TempDir(), "objects")
	st, err := NewLocal(root)
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	tenantID := ids.New()
	ctx := testCtx(tenantID)
	prefix := ExtensionPrefix(tenantID, "com.test.w9")
	dir := filepath.Join(root, filepath.FromSlash(prefix))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	total := MaxListObjects + 2
	for i := 0; i < total; i++ {
		name := fmt.Sprintf("obj-%04d.txt", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	objs, err := st.List(ctx, prefix)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(objs) != MaxListObjects {
		t.Fatalf("list len = %d, want %d", len(objs), MaxListObjects)
	}
	if objs[0].Key != prefix+"obj-0000.txt" {
		t.Fatalf("first key = %q", objs[0].Key)
	}
	last := fmt.Sprintf("%sobj-%04d.txt", prefix, MaxListObjects-1)
	if objs[len(objs)-1].Key != last {
		t.Fatalf("last key = %q, want %q", objs[len(objs)-1].Key, last)
	}
}
