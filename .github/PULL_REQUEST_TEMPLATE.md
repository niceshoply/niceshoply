## 变更摘要

<!-- 说明做了什么、为什么 -->

## 关联

- Issue / 需求 ID：Closes #
- ADR / RFC：<!-- 架构、契约、安全边界变更必须关联（RFC 模板位于 niceshoply-shared/docs/04-实施与验收/templates/RFC模板.md）；无则填“无” -->

## 变更类型

- [ ] 缺陷修复 `fix`
- [ ] 新功能 `feat`
- [ ] 文档 `docs`
- [ ] 重构 / 性能 `refactor` / `perf`
- [ ] 测试 / CI `test` / `ci`
- [ ] 破坏性变更（请说明迁移方式，并在提交信息中使用 `!` / `BREAKING CHANGE:`）

## 测试证据

<!-- 列出实际运行的命令与结果（或 CI 链接）；未运行的说明原因。不要只写“已测试”。 -->

```text
# 示例：
# make test-unit
# make lint fmt
# pnpm -C admin typecheck && pnpm -C admin build
```

## 兼容影响

- [ ] 无兼容影响
- [ ] 有兼容影响（请说明 API/契约、SDK、数据库迁移、部署配置、环境变量等影响与迁移步骤）

## 检查清单

- [ ] 提交包含 DCO `Signed-off-by`（`git commit -s`，符合 Developer Certificate of Origin 1.1）
- [ ] 我确认本次贡献按 Apache License 2.0 授权（与本仓库 `LICENSE` 一致），且有权提交所包含的代码/资产
- [ ] 新增或修改的行为有对应测试，且未削弱/删除既有断言
- [ ] 未包含密钥、Token、个人敏感数据或未脱敏日志
- [ ] 未公开披露安全漏洞（如有安全相关问题，已按 `SECURITY.md` 私下联系维护者）
