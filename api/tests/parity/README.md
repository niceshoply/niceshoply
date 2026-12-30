# niceshoply/api/tests/parity

Parity fixture 与 runner 目录（`docs/03-AI开发规格包/07` 第 8 节）：

- `fixtures/<domain>/<case>.json`：`{ id, source, input, expected, notes }`
- 运行：`cd niceshoply/api && go test ./tests/parity/...`（根 `make parity`）
- `known_failure` 夹具以 `@known_failure.json` 结尾并登记 `niceshoply/docs/ai/debt.md`
- 更新 expected 必须在 PR 中说明原因并关联 UC/ADR
