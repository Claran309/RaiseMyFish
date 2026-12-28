# 接口契约（v2）

> 契约是模块之间的法律。实现必须符合契约；改契约先改文档并说明理由。

## 原则

1. `core` 依赖接口，不依赖 adapter/GORM/HTTP/平台 SDK。
2. 所有外部调用带 `context.Context` 与超时。
3. 写操作必须说明幂等键。
4. 错误显式返回，中文包装 `%w`，不吞错。
5. 隐私过滤在 repository/SQL 层，不靠 prompt。

## 契约列表

| 文件 | 契约 |
|---|---|
| [event.md](event.md) | Event、Scope、EventLog、Audience |
| [person.md](person.md) | 影子主体、账号治理与受众门控 |
| [cognition.md](cognition.md) | 影子经历、情景、认知与墓碑传播 |
| [collector.md](collector.md) | Channel、入站 ack、游标语义 |
| [sender.md](sender.md) | ActionLedger、Sender、Receipt、重试/核验 |
| [brain.md](brain.md) | Reasoner、ContextSnapshot、预算、事实帧 |
| [memory.md](memory.md) | MemoryBrief、权威、检索、遗忘、隐私 |
| [knowledge.md](knowledge.md) | KnowledgeBrief 与知识边界 |
| [persona.md](persona.md) | 人格包静态数据与加载 |
| [persona-eval.md](persona-eval.md) | 人格回归与评分 |
| [autonomous_world.md](autonomous_world.md) | 世界会话、租约与自主经历存储隔离 |
| [jobs.md](jobs.md) | 持久任务队列、过期租约接管与代次校验 |
| [growth_memory.md](growth_memory.md) | 成长经历、ACT-R 衰减与只读意图投影 |
| [growth_prompt.md](growth_prompt.md) | 四区 Prompt Cache 与会话关系冻结 |
| [growth_audit.md](growth_audit.md) | 周度漂移审计、原子回滚与 180 天仿真 |
| [growth_service.md](growth_service.md) | GrowthService 真实 HTTP 提取/巩固与主链装配 |

## 破坏性变更

新架构不保留旧 `Claim/Bus/Status`、旧 config key、旧 schema 或旧 API 兼容。
平台协议 DTO、人格素材、知识素材和有效安全测试按重构 ADR 保留。
