# 重新构建 wasmhost 测试夹其中的 Rust 探针（宿主机需要 rustc 与已安装的 wasm32-wasip1 target）。
# 用法（仓库根目录）：
#   powershell -NoProfile -ExecutionPolicy Bypass -File niceshoply/api/internal/extension/wasmhost/testdata/src/build.ps1
# wasm-fee.wasm 来自 plugin-kit 模板（含 cargo 依赖），构建方式见 testdata/README.md。
$ErrorActionPreference = 'Stop'
$src = Split-Path -Parent $MyInvocation.MyCommand.Path
$out = Split-Path -Parent $src

$probes = @(
    'loop', 'trap', 'proc-exit', 'big-output', 'mem-bomb', 'env-probe',
    'import-clock', 'import-path-open', 'import-env-missing',
    'missing-export', 'bad-signature', 'counter',
    'bad-output', 'missing-output', 'bad-pointer', 'alloc-fail'
)
foreach ($name in $probes) {
    & rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols `
        -o (Join-Path $out "$name.wasm") (Join-Path $src "$name.rs")
    if ($LASTEXITCODE -ne 0) { throw "rustc failed for $name" }
}

& rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols `
    -C link-arg=--initial-memory=2097152 `
    -o (Join-Path $out 'mem-large.wasm') (Join-Path $src 'mem-large.rs')
if ($LASTEXITCODE -ne 0) { throw 'rustc failed for mem-large' }

& rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols `
    -C link-arg=--import-memory=env,memory `
    -o (Join-Path $out 'import-memory.wasm') (Join-Path $src 'trap.rs')
if ($LASTEXITCODE -ne 0) { throw 'rustc failed for import-memory' }

Write-Output "built $($probes.Count + 2) probe fixtures into $out"
