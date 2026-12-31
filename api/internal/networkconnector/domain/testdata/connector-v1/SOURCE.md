# Connector v1 签名测试向量

来源（只读契约，复制自共享仓库，测试不直接依赖共享目录）：

- `niceshoply-shared/contracts/connector/v1/signature-vectors/connector-v1-*.json`
- `niceshoply-shared/contracts/connector/v1/signature-vectors/connector-*.body.json`
- `niceshoply-shared/contracts/connector/v1/signature-vectors/negative/connector-v1-negative-*.json`
- `niceshoply-shared/contracts/connector/v1/signature-vectors/negative/tampered-heartbeat.body.json`

对应契约：`RFC-2027-007` / `contracts/connector/v1/openapi.yaml`（HMAC-SHA256，signed_payload=`{timestamp}.{raw_body}`，签名头 `v1=<hex>`）。
如契约向量更新，需同步复制本目录。
