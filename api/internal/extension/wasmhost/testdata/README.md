# wasmhost 测试夹具（testdata）

本目录是 `niceshoply/api/internal/extension/wasmhost` 的 WASM 测试夹具，总计约 262 KiB（< 1.5 MB）。
所有 `.wasm` 均可由 `src/` 下的源码与下列命令重新构建；`wasm-fee.wasm` 来自 plugin-kit 模板（Rust std + serde_json，通过 cargo 构建）。

## 工具链

- `rustc 1.99.1 (58cf8f9c3 2026-10-13)`，`cargo 1.99.1 (5f94df478 2026-08-27)`
- target：`wasm32-wasip1`（`rustup target add wasm32-wasip1`）
- 重新构建探针（仓库根目录执行）：

  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File niceshoply/api/internal/extension/wasmhost/testdata/src/build.ps1
  ```

  等价于对每个 `src/<name>.rs` 执行：

  ```powershell
  rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o <name>.wasm src/<name>.rs
  ```

  其中 `mem-large.wasm` 额外带 `-C link-arg=--initial-memory=2097152`（初始内存 32 页 = 2 MiB）；`import-memory.wasm` 由 `src/trap.rs` 额外带 `-C link-arg=--import-memory=env,memory` 编译（导入 `env.memory` 且导出它，用于验证非函数导入被拒）。

## wasm-fee.wasm

- 来源模板：`niceshoply-plugin-kit/templates/wasm-fee/src/lib.rs`（本次最小编译修复：`invoke` 末尾返回值增加 `as i64`，修复 `E0308` 返回类型不匹配）。
- 构建命令（仓库根目录）：

  ```powershell
  Copy-Item niceshoply-plugin-kit/templates/wasm-fee/src/lib.rs .agents/wasm-build/wasm-fee/src/lib.rs -Force
  Push-Location .agents/wasm-build/wasm-fee
  cargo build --release --target wasm32-wasip1 --offline
  Pop-Location
  Copy-Item .agents/wasm-build/wasm-fee/target/wasm32-wasip1/release/wasm_fee.wasm niceshoply/api/internal/extension/wasmhost/testdata/wasm-fee.wasm -Force
  ```

- 依赖：`serde` / `serde_json`（已缓存于宿主机 cargo 缓存）；产物 136,859 字节。
- 导入：`wasi_snapshot_preview1.{environ_get, environ_sizes_get, fd_write, proc_exit}`；导出：`memory`、`alloc`、`dealloc`、`invoke`。

## 夹具清单

| 夹具 | 字节 | SHA-256 | 来源 / 用途 |
|---|---:|---|---|
| `wasm-fee.wasm` | 136859 | `53af5b7992b3dfac5951d4723ed1f0b533f9e9b6055a82edc23f96e98b22ec06` | plugin-kit `templates/wasm-fee`；Hook 探针（费用 0/500、explanation、确定性、guest INVALID_ARGUMENT） |
| `loop.wasm` | 113 | `386526e3f90607a946a0617eaecbb82f658c052b624f23ad6ea01ceaa13b47d1` | `src/loop.rs`；`invoke` 死循环 → `ErrTimeout` |
| `trap.wasm` | 109 | `16be70b0968a0f88345ae646e48c15affb4e7d26980990f0286c48fbb5ff6bd0` | `src/trap.rs`；`invoke` 执行 `unreachable` → `ErrTrap` |
| `proc-exit.wasm` | 159 | `ccd50feaef914c7fdd840b917f56c9e80132393d6a33912d2260faa674ea4fd8` | `src/proc-exit.rs`；`invoke` 调 WASI `proc_exit(7)` → `ErrTrap`（不退出宿主进程） |
| `big-output.wasm` | 70138 | `438e34460a0233aafb00fe3678088be8a86bbe9fcdcbb591a2b51c2b26554a2b` | `src/big-output.rs`；返回 70,000 字节输出 → `ErrOutputTooLarge` |
| `mem-bomb.wasm` | 121 | `28b3fe836034472ada91d16e48bd528bd23b855eb5f1659bf7bfdba968585004` | `src/mem-bomb.rs`；循环 `memory.grow` 触达页数上限后 `unreachable` → `ErrMemoryLimit` |
| `mem-large.wasm` | 109 | `8fee474ad3e71095894c6c9470da8fbd824a5773d8179dd1ece37d557eb843eb` | `src/mem-large.rs`（`--initial-memory=2097152`，32 页）；`memoryMb=1` → `ErrMemoryLimit`，`memoryMb=16` → `ErrTrap` |
| `env-probe.wasm` | 58046 | `69bb55d0e4e7ee034d12bc12cc1a16c2a2e19117d8b219dfee31e60287a1080b` | `src/env-probe.rs`（std）；验证 `std::env::var("PATH")` 为空、env/args 数量为 0、`fd_write` 丢弃 stdout 且成功 |
| `counter.wasm` | 925 | `1f2d7ecf60a02c3a3e9126160d3ad4dac7a392b7339a345103bdeffa6ad8e6f2` | `src/counter.rs`；guest 全局计数器每次调用返回 `count=1`（每次全新实例） |
| `bad-output.wasm` | 140 | `d98ac9469d9313c096e0c4c878343c9015a6fbec1a1396aa00ac5d1d417210b3` | `src/bad-output.rs`；返回非 JSON 文本 → `ErrInvalidOutput` |
| `missing-output.wasm` | 143 | `b5d5f5786f52d2d1b023861834268db39a7cded29f85d723f7654d18cca99204` | `src/missing-output.rs`；返回 `{"ok":true}` 缺 `output` → `ErrInvalidOutput` |
| `bad-pointer.wasm` | 119 | `09c84d0c682ed8406f9dd2002b786e9f649fe121dcf43d5f72ec6a2c82a1c555` | `src/bad-pointer.rs`；返回越界输出指针 → `ErrInvalidOutput` |
| `alloc-fail.wasm` | 93 | `0537b7f3245148a41a6f8d94c4a3e31a345ba0a8a5ca9329c311f0a10a7fe219` | `src/alloc-fail.rs`；`alloc` 恒返回 0 → `ErrMemoryLimit` |
| `import-clock.wasm` | 303 | `bcd38838e95d5a48333d6b8df9d3874a16a7b7ca3305b2eda81e17ca067873d5` | `src/import-clock.rs`；导入 `wasi_snapshot_preview1.{clock_time_get,random_get}` → `ErrImportDenied` |
| `import-path-open.wasm` | 239 | `3e228e83e0d0104840fb5d2a35cabc305ff98107294e58f3e532c7973cb3f822` | `src/import-path-open.rs`；导入 `wasi_snapshot_preview1.path_open` → `ErrImportDenied` |
| `import-env-missing.wasm` | 136 | `bff4c4f7ef8206b3630456643f1bcb17295ea9193d1217d281d164c99ce99332` | `src/import-env-missing.rs`；导入 `env.missing` → `ErrImportDenied` |
| `import-memory.wasm` | 135 | `dd65235e7ec3e7adfb195bc730c215d27da21adfa7599971ab8110ea95f3bb76` | `src/trap.rs`（`--import-memory=env,memory`）；导入 `env.memory` → `ErrImportDenied` |
| `missing-export.wasm` | 89 | `01d9cee14323fa2a5816c907e743678e597de33bdd10adb1a23b365baabe669d` | `src/missing-export.rs`；缺 `invoke` 导出 → `ErrInvalidModule` |
| `bad-signature.wasm` | 104 | `530e2b55ca140c0762899ef49e52087ff250d054ea1cf3c9380b09f9ddd08327` | `src/bad-signature.rs`；`invoke(i32)->i32` 签名错误 → `ErrInvalidModule` |

## 测试内手工构造的模块

以下场景无法由 Rust 工具链直接产出，由 `wasmbytes_test.go` 的 `buildTestWasm` 在测试运行时构造：

- 无 `memory` 导出模块（`buildTestWasm(false, 0)`）→ `Compile` 返回 `ErrInvalidModule`；
- 声明 17 页内存的最小合法模块（`buildTestWasm(true, 17)`）→ 编译通过（ABI 元数据校验基准）；
- 声明 4097 页（> 256 MiB = 4096 页）内存的模块（`buildTestWasm(true, 4097)`）→ `Compile` 返回 `ErrMemoryLimit`。
