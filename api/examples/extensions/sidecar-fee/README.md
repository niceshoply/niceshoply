# sidecar-fee —— 示例 Sidecar 费用函数

一个可运行、可安装的最小 **Sidecar** 扩展示例（Go 标准库，无第三方依赖），完整实现 **Sidecar RPC v1** 服务端：

- `POST /sidecar.v1.SidecarExtension/Health` → `{"status":"SERVING","version":"example-sidecar-fee/1.0.0"}`
- `POST /sidecar.v1.SidecarExtension/InvokeHook` → 实现 `checkout.fee`：小计 `< 5000`（最小货币单位）加收 `200`，`>= 5000` 为 `0`
- `POST /sidecar.v1.SidecarExtension/DeliverEvent` → 记录日志并 `{"accepted":true}`
- `POST /sidecar.v1.SidecarExtension/Shutdown` → `{"accepted":true}` 后异步退出（延迟 50ms，`os.Exit(0)`）
- `GET /healthz` → Manifest `healthcheck` 声明的诊断路径（仅诊断；Supervisor 健康探测始终走 RPC `Health`）

> 规格与测试矩阵见 `niceshoply/docs/spec/extensions/example-extensions.md`；Supervisor 语义见 `docs/spec/extensions/sidecar-supervisor.md`。

## 目录

```
sidecar-fee/
├── plugin.json                 # Manifest（id: com.example.sidecar-fee, version: 1.0.0）
├── main.go                     # 可执行入口：读取 SIDECAR_ADDR / PORT / SIDECAR_TOKEN / EXAMPLE_FAULT
├── server/
│   ├── server.go               # Sidecar RPC v1 服务端（纯标准库；Config + NewHandler / NewServer）
│   └── server_test.go          # RPC 语义/鉴权/故障注入/并发单测
└── README.md
```

## 鉴权与线协议

- 所有 RPC 路由要求 `Authorization: Bearer <SIDECAR_TOKEN>`；`InvokeHook`/`DeliverEvent` 还要求请求体 `token` 等于同一令牌（常数时间比较）。`Health`/`Shutdown` 请求体为空对象（无 token 字段），只校验 Bearer。
- 令牌缺失/不匹配 → `401 {"code":"UNAUTHENTICATED","message":"invalid or missing sidecar token"}`。
- 请求错误 → `400 {"code":"INVALID_ARGUMENT","message":"..."}`；未知方法 → `404 {"code":"NOT_FOUND",...}`；非 POST → `405`。

`InvokeHook` 的 `checkout.fee` 语义：

| `input.subtotalMinor` | `output.fees[0].amountMinor` | `explanation` |
| --- | --- | --- |
| `< 5000`（如 `4000`） | `200`（`code=example-sidecar-fee`, `label=Small order fee`） | `[{"code":"SMALL_ORDER","message":"subtotal < 5000 minor units"}]` |
| `>= 5000`（如 `10000`） | `0` | `[]` |

- 未知 hook、`deadlineMs` 不在 `1..2000`、`input.subtotalMinor` 缺失/非整数/为负 → `400 INVALID_ARGUMENT`。
- 计算在调用 context/`deadlineMs` 内尽量响应；若调用方已取消（例如 Supervisor 超时）则立即返回，不遗留挂起 goroutine。

## Manifest 要点

```json
{
  "id": "com.example.sidecar-fee",
  "version": "1.0.0",
  "runtime": {
    "type": "sidecar",
    "entry": "registry.example.com/example-sidecar-fee:1.0.0",
    "healthcheck": "/healthz",
    "timeoutMs": 3000
  },
  "capabilities": ["checkout:fee"],
  "hooks": [{"name": "checkout.fee", "mode": "sync", "timeoutMs": 200, "onFailure": "use_default"}]
}
```

当前 `plugin.schema.json` 的 hooks 允许 `checkout.fee` / `discount.calculate` / `shipping.rate` / `cart.validate` / `payment.filter`，`timeoutMs` 允许 `1..2000`，`onFailure` 允许 `use_default` / `reject`；本示例使用 `timeoutMs: 200` + `use_default`（可由平台 `Supervisor`/Dispatcher 按 `OnFailure` 映射超时/崩溃）。

## 运行

```bash
cd niceshoply/api
go build -o /tmp/sidecar-fee ./examples/extensions/sidecar-fee

# 方式一：SIDECAR_ADDR
SIDECAR_ADDR=127.0.0.1:18090 SIDECAR_TOKEN=test-token /tmp/sidecar-fee

# 方式二：PORT（监听 127.0.0.1:${PORT}）
PORT=18090 SIDECAR_TOKEN=test-token /tmp/sidecar-fee
```

- `SIDECAR_ADDR` 与 `PORT` 都未设置时启动失败（退出码 2）。
- 正常情况下由平台 Supervisor 启动并注入 `SIDECAR_ADDR`/`PORT`/`SIDECAR_TOKEN`（`Spec.Env` 不能覆盖这三个保留键）；Supervisor 通过 RPC `Health` 判定健康。

手动调用示例：

```bash
curl -s -X POST http://127.0.0.1:18090/sidecar.v1.SidecarExtension/Health \
  -H "Authorization: Bearer test-token" -d '{}'

curl -s -X POST http://127.0.0.1:18090/sidecar.v1.SidecarExtension/InvokeHook \
  -H "Authorization: Bearer test-token" \
  -d '{"hook":"checkout.fee","invocationId":"inv-1","deadlineMs":200,"token":"test-token","input":{"subtotalMinor":4000}}'
```

## 安装（W14 包管理）

sidecar 扩展必须使用 Ed25519 签名（或服务端显式开启 `EXTENSION_ALLOW_UNSIGNED=true` 仅用于开发）：

1. 注册发布者公钥：`POST /api/admin/v1/extension-publisher-keys`（名称 + PKIX Ed25519 公钥 PEM）。
2. 计算示例目录确定性 ZIP 的签名：`domain.PackDirectory(dir)` → `Ed25519.Sign(priv, zipBytes)` + `checksum = domain.PackageChecksum(zipBytes)`，组装 `.sig` JSON（`algorithm: "Ed25519"`、`artifact`、`checksum`、`signature`）。
3. 安装：

```http
POST /api/admin/v1/extension-packages
Idempotency-Key: <...>

{"source_type":"local_dir","path":"<允许根内的 sidecar-fee 目录>","signature":"<上面的 .sig>"}
```

成功返回 201，`signature_status = "verified"`，`installation.runtime_type = "sidecar"`。集成测试 `TestExampleSidecarPackageSignedInstall` 覆盖该流程。

> `runtime.entry`（`registry.example.com/example-sidecar-fee:1.0.0`）是示例镜像引用占位符；实际部署请替换为真实镜像地址并按 Manifest `entry` 构建/分发二进制。

## 故障注入 env（仅测试/演示用）

| `EXAMPLE_FAULT` | 行为 | 用途 |
| --- | --- | --- |
| 未设置 / 空 | 正常服务 | 生产/普通演示 |
| `hang` | `InvokeHook` 睡眠 5s（`HangDelay` 可配置，默认 5s） | 触发 Supervisor 超时（`ErrTimeout` / `onFailure=use_default` 回落） |
| `crash-on-invoke` | 该进程首次 `InvokeHook` 直接 `os.Exit(2)` | 触发崩溃隔离与自动重启；连续崩溃耗尽 `MaxRestarts` → `StateFailed` |
| `crash-on-start` | 进程启动后立刻 `os.Exit(3)` | 触发 `Supervisor.Start` 返回 `ErrStartFailed` 且不注册实例 |
| `bad-token` | 接受任意 Bearer 与请求体 token | 令牌注入测试 |

> 重启后的新进程会继承 Supervisor 传入的 `Spec.Env`，因此 `crash-on-invoke` 在每个进程世代的首次调用都会崩溃；测试中验证自动重启（新 PID/新端口/`Health=SERVING`）后，用无故障 env 的干净 `Spec` 重拉同一 installation 验证正常调用。**生产部署禁止设置 `EXAMPLE_FAULT`。**

## 限制

- 只实现 `checkout.fee` 一个示例 hook，其他 hook 返回 `400 INVALID_ARGUMENT`。
- 不做真实的订单/货币计算，仅按 `subtotalMinor` 阈值返回固定附加费。
- `DeliverEvent` 只记录日志并接受，不做持久化或重试（重试由平台 Outbox/Dispatcher 负责）。
- 示例不实现 TLS / 外部网络访问，仅监听 `127.0.0.1` 上的明文 HTTP（由 Supervisor 在回环地址调用）。
