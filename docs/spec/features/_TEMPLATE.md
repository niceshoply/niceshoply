# 功能规格：<功能名称>

- 需求 ID：`REQ-<产品代号>-<编号>`
- 所属系统/产品目录：<系统 ID（如 niceshoply / niceshoply-app / niceshoply-market）> / `<niceshoply/ | niceshoply-app/ | niceshoply-mini-program/ | niceshoply-market/ | niceshoply-network/ | niceshoply-plugin-kit/ | niceshoply-theme-kit/>`
- 状态：Draft / Ready / In Progress / Verified / Deprecated
- 版本：v0.1
- 负责人/评审人：<待填>
- 关联契约：<OpenAPI/事件/Manifest/主题 DSL 版本>
- 关联 ADR/RFC/TASK：<链接或编号>

## 1. 背景与目标

- 用户/业务问题：
- 本功能目标：
- 成功度量（可观察）：

## 2. 非目标

明确不做什么，防止范围蔓延。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 游客/会员/管理员/开发者/节点/插件/主题 |  |  |

权限点/scope：

## 4. 用户流程与交互

1. 前置条件：
2. 主流程：
3. 分支/异常流程：
4. 空态/错误态/加载态/无权限态（前端适用）：

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 |  |  |

## 6. 状态机与生命周期

（如适用）

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
|  |  |  |  |

## 7. 数据模型

- 新增/修改实体与字段（所有业务表必须含 `tenant_id UUID NOT NULL`，唯一约束首列 `tenant_id`，ADR-012）：
- 数据所有权/模块归属（schema 归属）：
- 迁移/兼容要求（expand/contract、迁移文件名 `<timestamp>_<module>_<desc>.sql`）：
- 审计/保留/隐私要求：
- 扩展数据是否走 Extension Data API（KV/Records/对象存储，不分配 schema）：
- Feature Flag（如涉及）：key 格式、默认值、owner、登记到 `docs/spec/flags.md`

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API |  |  |  |
| Event |  |  |  |
| Webhook |  |  |  |

错误码：

## 9. 边界与失败处理

- 幂等/并发：
- 超时/重试/补偿/对账：
- 降级（可选系统不可用时）：
- 安全/越权/输入校验：
- 依赖系统故障：

## 10. 验收标准

> 使用 Given / When / Then 或明确可检查条目，每条必须有对应测试/验证方式。
> 每条验收标准同时落成 `<product>/docs/spec/uc/<UC-ID>.yaml` 并在 `<product>/docs/spec/traceability.yaml` 中映射到至少一个自动化测试。

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态（known_failure/passing） |
|---|---|---|---|---|---|
| UC-001 |  |  |  | `<path>#<name>` |  |

## 11. 测试与证据

- 单元测试：
- 集成/契约/E2E：
- Parity fixture（主题渲染/扩展 Hook/DSL 校验等，如适用）：
- 安全/性能/可访问性：
- 手动验证（如有）：
- 命令：`make traceability` / `make verify`

## 12. 指标与告警

- 业务指标：
- 技术指标：
- 审计日志：
- 告警条件：

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
|  |  |  |
