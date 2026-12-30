# Feature Flag 登记（ADR-016）

> 规则：代码中禁止散落硬编码字符串 key，必须引用 `internal/platform/flags` 常量清单；每个 flag 必须在本表登记；功能全量后 2 个发布周期内清理代码与登记。
> key 格式：`niceshoply.<domain>.<feature>`；默认安全；不得用于控制支付验签、金额/库存计算正确性、鉴权/权限校验。

| key | 用途 | 默认值 | client_visible | owner | 计划移除版本 | 状态 |
|---|---|---|---|---|---|---|
| （M1-11 起登记） | | | | | | |
