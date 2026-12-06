# 认知核心重构 ADR

> 状态：已接受  
> 日期：2026-11-25  
> 范围：`D:\CodeStudy\RaiseMyFish` 全量认知层重构  
> 真源：`docs/design/goal-refactor.md` 优先于本文件
>
> **编者注（2026-12-07）**：保留原 ADR 标题、范围与正文不改写。过程提示词 `docs/design/goal-refactor.md` 已于仓库治理阶段退场（留存于 Git 历史），当前验收场景与现行证据入口请参见 [docs/testing.md](../testing.md)、[docs/evidence/v2-refactor/refactor-log.md](../evidence/v2-refactor/refactor-log.md) 与 [docs/status.md](../status.md)。

## 1. 背景

现有系统已经具备可靠的事件落库、租约、发送核验、隐私过滤、记忆版本与观测能力，
但运行模型仍是「一个输入事件对应一次生成尝试」。直播间因此存在房间级串行锁，
缺少场景意识、持久自我、关系/承诺/边界一等对象，以及统一上下文编译入口。

本次重构不继续在旧逐事件链路上打补丁，而是新建一条认知脊柱，并逐步替换旧路径。

## 2. 决策

### D1 单主体、多通道、模块化单体

仍是一个 Go 进程、一个 PostgreSQL、一个 pgvector 索引。禁止 Redis、MQ、Milvus、
服务发现、K8s 与微服务拆分。通道只是感知与表达接口，不是独立人格。

### D2 事件不等于回复

所有输入先进入 `event_log`，再由场景 actor 更新当前态。注意力按时间窗评估场景，
输出 0..N 个 `ReplyOpportunity`。没有机会时保持沉默，不为每条事件创建生成任务。

### D3 房间/线程串行更新，生成并行

- 每个 room/thread 只有一个 `RoomActor`/`ThreadActor` 写者。
- actor 只更新 Scene、结构化事实与事件游标，不调用 LLM。
- Worker 按 opportunity 并行生成；同一用户/线程串行，不同用户并行。
- 全局动作提交串行化，发送前检查重复、矛盾、隐私与承诺。

### D4 全局状态不是无限 history

全局对象只有：事件时间线、场景当前态、自我状态、长期记忆、动作账本、人格核心。
每次生成从这些对象编译一份有预算的 `ContextSnapshot`，不维护全局聊天数组。

### D5 关键事实同步写入

称呼、边界、承诺、纠正必须在事件进入 Scene 的同一事务内写入结构化表，
不等摘要器、向量索引或重复阈值。长尾偏好、情景与关系可以异步提炼。

### D6 统一上下文编译

`ContextCompiler` 只负责 provider 聚合、排序、预算与渲染，不写 SQL、不读平台 SDK。
`ContextSnapshot` 固定包含 SelfCard、SceneDigest、ParticipantCards、PinnedFacts、
MemoryBrief、KnowledgeBrief、RecentTurns、ToolEvidence、PolicyHints、BudgetManifest。

### D7 记忆有权威与证据

读取权威顺序：persona > self ledger > structured facts > episodic > knowledge。
每条记忆必须有 scope、provenance、confidence、validity。pgvector 只是索引，
不是真相；向量不可用时，结构化称呼/边界/承诺仍必须可用。

### D8 隐私在查询层强制

`public` / `room` / `user_private` / `system` 四个 scope 由 repository/SQL 过滤。
公开直播上下文不得读取 `user_private`；DM 上下文只能读取该 peer 的私有记忆。
不依赖提示词自觉。

### D9 只有回执才算“说过”

动作状态机为 `proposed -> validated -> committed -> sending -> acked`，
失败进入 `failed`。只有持久化 receipt 且 verified 的动作进入自我叙事与“我说过”事实。

### D10 事实高于人格

自我事实检测必须查询 presence/action/event 账本，返回
`supported / contradicted / unknown`。人格表达不能覆盖账本；不知道必须承认。

### D11 生态资产保留，认知层重写

保留 B站/QQ 协议客户端、采集解析、发送核验、人格包、知识素材、有效安全/隐私测试、
发送幂等与租约经验。删除旧 scheduler 逐事件路径、旧 brain/context 拼装、
旧内存 presence、旧 conversation window、旧 web 页面与旧配置兼容层。

### D12 新库 baseline，不做旧库迁移

新架构使用独立 baseline schema。破坏性测试只允许数据库名包含 `_refactor` 或 `_test`。
需要数据库时使用环境变量，例如 `FISH_REFACTOR_DSN`，不读取 `.env`。

## 3. 模块边界

```text
cmd/fishd                只 import internal/app
cmd/fishctl              运维/主人 CLI

internal/core/*          纯领域模型、端口、策略、纯函数
internal/runtime/*       场景 actor、worker、jobs 编排
internal/adapters/*      PostgreSQL、LLM、B站、QQ、媒体实现
internal/app             依赖装配与进程生命周期
internal/operator        主人控制面
internal/web             最小运维面板与 API
internal/obs             日志、指标、trace、audit、replay
internal/config          新配置 v2
internal/adapters/postgres + internal/app  PG/HTTP/lifecycle
```

依赖规则：

1. `internal/core/*` 不 import `adapters`、GORM、HTTP、平台 SDK。
2. `adapters/*` 实现 `core` 端口，不写认知决策。
3. `cmd/fishd` 不拼业务逻辑，只调用 `app`。
4. 新 Go 文件软上限 500 行，超出按所有权拆分。

## 4. 数据模型方向

核心表：

- `event_log`：全局 seq、dedupe、来源、线程、actor、kind、payload、时间。
- `thread`、`room_scene`、`participant`、`alias_binding`、`boundary`、`commitment`。
- `presence_interval`、`self_state`、`self_narrative`、`self_growth_log`。
- `relationship`、`social_observation`。
- `viewer_profile`、`perception_observation`、`memory_extract_cursor`、`legacy_import_record`。
- `memory_item`、`memory_summary`、`memory_link`、`memory_evidence`。
- `reply_opportunity`、`context_snapshot`、`action`、`delivery_attempt`、`receipt`。
- `operator_message`、`approval`、`audit_log`。
- `llm_usage`、`job`、`dead_letter`、`event_error`；不保留无消费者的 `outbox` 表。

关键约束：

- `event_log(dedupe_key)` 唯一。
- `action(idempotency_key)` 唯一。
- `receipt(action_id)` 唯一。
- `memory_item` 有 scope/status/kind/owner 过滤索引与 pgvector HNSW。
- `presence_interval` 有 started_at/ended_at 区间索引。

## 5. 运行时与一致性

- Scene actor 单写者，版本号乐观递增。
- Worker 生成可以并行，提交动作必须经过账本。
- `context_snapshot` 记录编译时的 seq/version 与 manifest，保证回复可解释。
- 进程随时可死：场景可从事件重建；未完成动作按状态恢复，已 ack 的不重发。
- DB 断连策略：主服务退出并由 watchdog 重启，不做静默假死。
- 降级模式：`normal / busy / text_only / read_only / offline`。

### 2026-11-26 增补

- 直接 @/回复主体进入 Scene.Mention，Attention 使用 mustReply；普通噪音仍不回复。
- 只读工具走 `runtime/toolruntime`（native tool calling 优先，JSON ReAct fallback）；
  写/外发仍必须走 Operator ToolGateway 审批。
- 观众档案按 scope 注入；长期提炼由 `memory.extract` 异步写入，claim 与 fact 分离。
- 看播/ASR 只把 Observation 摘要注入上下文；原始媒体由工具按需读取。
- 旧数据只读导入默认 dry-run，低质量条目 quarantine，不迁移凭据或完整私信到公开表。

## 6. 非目标

- 不保留旧 API、旧配置 key、旧数据库 schema 兼容层。
- 不把 19 个旧工具机械迁移；只保留真正需要的只读能力，写/外发统一走 ToolGateway。
- 不在 Scene/Self 成立前新增页面、工具或多模态。
- 不做全局无限 history。
- 不让 LLM 决定隐私、权限或称呼权威。
- 不调用真实 B站/QQ/LLM 做破坏性测试。

## 7. 验收

以 `docs/design/goal-refactor.md` 第 11 节十个场景为准（编者注：原文件已留存于 Git 历史，现行验收场景清单见 `docs/testing.md`）。每个阶段还必须满足：

```text
gofmt -l .
go vet ./...
go test ./...
go test -race ./internal/core/... ./internal/runtime/...
go build ./...
```

阶段证据、基线、已知红项与风险写入 `docs/design/refactor-log.md`（编者注：现已归档至 `docs/evidence/v2-refactor/refactor-log.md`，实时状态见 `docs/status.md`）。
