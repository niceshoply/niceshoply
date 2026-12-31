// Package wasmhost 实现 WASM 扩展宿主接口 v0.1：模块 ABI 校验（Compile）、受限 WASI 桩、
// 每次调用全新实例的同步 Hook 执行（InvokeHook）与资源释放（Close）。
//
// 设计边界：
//   - 仅依赖 Go 标准库与 github.com/tetratelabs/wazero（不 import extension/app、extension/http 等包）；
//   - guest 无网络、无文件系统、无环境变量/参数、无系统时钟/随机源：只提供 WASI 白名单桩，
//     任何其它导入在 Compile 阶段即被拒绝（ErrImportDenied）；
//   - 沙箱限制以「墙钟超时（context deadline + WithCloseOnContextDone 中断）+ 每调用内存页上限
//   - 输入/输出字节上限」实现；wazero v1.12 无公开的确定性指令计量（fuel）API，fuel 未强制（见
//     docs/spec/extensions/wasm-host.md 与 DEBT 建议）；
//   - 本包不接入扩展生命周期与 hook 调度（后续波次由 extension/app 调用）。
package wasmhost
