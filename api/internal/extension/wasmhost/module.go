package wasmhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"

	"github.com/tetratelabs/wazero"
)

// Module 是通过 Host.Compile 校验过的 WASM 模块（不可变 wasm 字节 + ABI 元数据）。
// Module 按调用内存上限（memoryMb）懒创建独立的 wazero Runtime 与 CompiledModule 缓存；
// 每次 InvokeHook 在这些 Runtime 中实例化全新的 guest 实例（内存/全局状态不跨调用残留）。
// Module 可并发使用；Close 幂等，且会等待在途调用结束后释放全部 wazero Runtime。
type Module struct {
	host     *Host
	wasm     []byte
	sha256   [sha256.Size]byte
	size     int
	minPages uint32

	// mu 保护 closed，并用于等待在途调用（InvokeHook 持有 RLock，Close 持有 Lock）。
	mu sync.RWMutex
	// bucketMu 保护 buckets 的读取与懒创建（获取顺序：mu -> bucketMu）。
	bucketMu sync.Mutex
	closed   bool
	buckets  map[int]*memBucket
}

// memBucket 是某个 memoryMb 上限对应的 wazero Runtime 与编译产物。
type memBucket struct {
	memoryMb   int
	limitPages uint32
	runtime    wazero.Runtime
	compiled   wazero.CompiledModule
}

// SHA256 返回模块二进制的十六进制 SHA-256（用于日志/审计）。
func (m *Module) SHA256() string {
	if m == nil {
		return ""
	}
	return hex.EncodeToString(m.sha256[:])
}

// Size 返回模块二进制字节数。
func (m *Module) Size() int {
	if m == nil {
		return 0
	}
	return m.size
}

// MinMemoryPages 返回模块声明的线性内存初始页数。
func (m *Module) MinMemoryPages() uint32 {
	if m == nil {
		return 0
	}
	return m.minPages
}

// Closed 报告模块是否已 Close。
func (m *Module) Closed() bool {
	if m == nil {
		return true
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.closed
}

// Close 幂等释放该模块创建的全部 wazero Runtime（含编译产物与桩模块实例）。
// 会等待在途 InvokeHook 返回后释放；重复调用返回 nil。
func (m *Module) Close(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true

	m.bucketMu.Lock()
	defer m.bucketMu.Unlock()
	var errs []error
	for memoryMb, bucket := range m.buckets {
		if bucket.runtime != nil {
			if err := bucket.runtime.Close(ctx); err != nil {
				errs = append(errs, fmt.Errorf("wasmhost: close runtime (memoryMb=%d): %w", memoryMb, err))
			}
		}
		delete(m.buckets, memoryMb)
	}
	if m.host != nil {
		m.host.unregister(m)
	}
	return errors.Join(errs...)
}

// bucket 返回（必要时创建）指定 memoryMb 上限对应的 Runtime/CompiledModule。
// 调用方必须已持有 m.mu.RLock（确保模块未 Close）；Runtime 创建使用 Background，不受调用方 ctx 影响。
func (m *Module) bucket(memoryMb int) (*memBucket, error) {
	m.bucketMu.Lock()
	defer m.bucketMu.Unlock()
	if existing, ok := m.buckets[memoryMb]; ok {
		return existing, nil
	}
	limitPages := uint32(memoryMb * PagesPerMiB)
	cfg := wazero.NewRuntimeConfigInterpreter().
		WithCloseOnContextDone(true).
		WithMemoryLimitPages(limitPages)
	rt := wazero.NewRuntimeWithConfig(context.Background(), cfg)
	if err := instantiateWASIStubs(context.Background(), rt); err != nil {
		_ = rt.Close(context.Background())
		return nil, fmt.Errorf("%w: register wasi stubs: %w", ErrInvalidModule, err)
	}
	compiled, err := rt.CompileModule(context.Background(), m.wasm)
	if err != nil {
		_ = rt.Close(context.Background())
		return nil, classifyCompileError(err)
	}
	b := &memBucket{
		memoryMb:   memoryMb,
		limitPages: limitPages,
		runtime:    rt,
		compiled:   compiled,
	}
	m.buckets[memoryMb] = b
	return b, nil
}
