# Codex Goal：全量重构（单 Goal 自包含）

你是本项目的首席工程师，拥有主人的完整授权，对 `D:\CodeStudy\RaiseMyFish` 执行一次完整的、激进的重构。这个 Goal 就是全部重构任务：不要把它拆成需要主人参与的多个 Goal，也不要让主人做阶段性决策。你自己在内部拆分阶段、自己验收、自己修复、自己继续，直到完成或遇到真正的外部阻塞。

## 1. 先读

先读这些文件；如果与本 Goal 冲突，以本 Goal 为准：

- `docs/design/companion-agent-blueprint.md`
- `docs/design/architecture-review-2026-11-25.md`
- `docs/design/refactor-plan-and-goal-prompt.md`
- `docs/design/refactor-execution-playbook.md`
- `README.md`
- `docs/02-architecture.md`
- `docs/03-events.md`
- `docs/04-scheduler.md`
- `docs/05-brain.md`
- `docs/06-memory.md`
- `docs/09-data-model.md`
- `docs/10-observability-cost.md`
- `docs/14-decisions.md`
- `AGENTS.md`
- `cmd/`、`internal/`、`migrations/`、`contracts/`

## 2. 目标

把当前「逐事件消息处理器」重构成：

```text
一个主体
├─ Scene/WorkingSet：房间/线程级场景意识
├─ Self/Presence：持久自我状态、离线原因、自传、成长
├─ Memory：结构化事实 + 情景摘要 + 关系 + 承诺 + 边界 + pgvector
├─ ContextCompiler：统一 ContextSnapshot，不再由多个模块各拼一段 prompt
├─ Attention：场景级 ReplyOpportunity，不再每事件一个 Task
├─ ActionLedger：proposal→policy→send→receipt→memory
└─ Operator：主人直连控制面
```

核心运行链：

```text
Channel Adapter
  → EventLog（幂等、全局 seq）
  → SceneActor（房间/线程场景，始终更新）
  → Attention（1-2 秒评估，产出 0..N 个 ReplyOpportunity）
  → Worker（按用户/话题并行生成）
  → ContextCompiler（统一意识快照）
  → LLM / Reasoner
  → ActionProposal
  → Policy / Operator Approval
  → ActionLedger
  → Sender
  → Receipt
  → Reflection / Memory / Self Growth
```

关键变化：

- 事件不等于回复：所有事件先进入场景；只有机会才进入生成。
- 房间锁只保护场景更新与动作提交，不保护 LLM 调用。
- 同用户串行、跨用户并行；全局动作账本保证不矛盾。
- 自我、关系、承诺、边界、称呼是一等对象，不是 prompt 里的临时文本。
- 上下文统一编译，不再由多个模块各拼一段。

## 3. 已定决策（不要再问）

1. 允许删除、替换、推翻旧结构；不做旧数据迁移、旧配置兼容、旧 API 兼容。
2. 保留平台协议客户端、人格内容、知识素材、有效隐私/安全测试；其余旧认知层可删除。
3. 新库使用新 baseline migration；不写旧库迁移；只允许对名字含 `_refactor` 或 `_test` 的库做破坏性操作。
4. 不引入 Redis、MQ、Milvus、服务发现、K8s、微服务；保持 Go + PostgreSQL + pgvector + 模块化单体。
5. Go 1.25+；GORM 为主，关键 SQL 用 Raw/Exec；zap；net/http。
6. 新核心目录：`internal/core/*`、`internal/runtime/*`、`internal/adapters/*`、`internal/app`、`internal/operator`、`internal/obs`、`internal/web`。
7. `core` 不 import `adapters`/GORM/HTTP/平台 SDK；`adapters` 实现端口；`cmd/fishd` 只做装配。
8. 新文件软上限 500 行；超过必须按职责拆分；禁止新的上帝文件。
9. 关键事实同步写入：称呼、边界、承诺、纠正；长尾事实异步提炼。
10. 隐私在查询层强制；DM 不进公开上下文；不靠 prompt 自觉。
11. 发送必须“投递→确认→记账”；只有 ack 才算“说过”。
12. 事实检测必须查账本；人格不能高于事实；不知道就说不知道。
13. LLM 看“案卷”：原文 + 结构化证据 + 权威标注 + 硬约束；表达方式交给 LLM，事实/权限/隐私由代码守住。
14. 说话人本人意愿优先于围观意见；平台规则/安全优先于本人意愿。
15. 旁观争议只写 `social_observation`，不写成用户事实。
16. 不做旧 19 工具的机械迁移；只保留真正需要的能力，全部走 ToolGateway。
17. 在 Scene/Self 成立前不新增工具、页面、多模态；成立后也只做最小必要。
18. 不做“全局 history 数组”；全局的是事件、场景、自我、记忆、动作账本。

## 4. 保留与删除

保留并迁入新适配器：

- B站/QQ 协议客户端、采集解析、发送/核验实现。
- `personas/` 人格内容与 eval cases。
- `knowledge/` 知识素材、梗库、别名数据。
- 记忆抽取中经过验证的规则（承诺/事实/偏好/别名/关系）。
- 安全/隐私测试中仍然有效的部分。
- 发送幂等、租约、状态机、trace/metrics 的设计经验。

最终删除：

- 旧 `cmd/fishd/serve.go`、`control.go`、`context.go` 的逐事件大文件。
- 旧 `internal/brain/context.go` 的 ad hoc prompt 装配。
- 旧 `internal/scheduler` 的“每事件 Task + 房间串行”路径。
- 旧 `internal/presence` 内存标签表。
- 旧 `internal/conversation/window.go` 的按用户 3 条直播窗口。
- 旧 `internal/web` 9 页面结构（保留思想，页面按新对象重做）。
- 旧 migrations、旧 config、旧架构专属测试。
- 所有兼容层、双跑层、临时 feature flag。

## 5. 目标目录

```text
cmd/
  fishd/                 # 只做启动、装配、生命周期
  fishctl/               # 运维/主人 CLI

internal/
  app/                   # 依赖装配、进程生命周期
  core/
    event/               # 事件、去重、全局序号
    scene/               # RoomScene / ThreadScene / SceneActor
    self/                # Presence / SelfState / Narrative / Growth
    memory/              # MemoryItem / Summary / Relationship / Commitment
    context/             # ContextSnapshot / providers / budget / render
    attention/           # 显著性、机会生成、发言仲裁
    action/              # ActionProposal / Ledger / Receipt
    policy/              # 称呼、披露、工具权限、同意
    persona/             # 人格包与回归
    social/              # SocialObservation / 受众/关系
    perception/          # 文本/多模态 Observation
  runtime/
    room/                # 每房间 actor
    worker/              # 生成 worker pool
    jobs/                # 反思、摘要、embedding、清理
  adapters/
    postgres/            # repository / migrations
    llm/                 # provider / routing / usage
    bilibili/            # 协议客户端与通道适配
    qq/                  # OneBot 适配
    media/               # vision / ASR / frame
  operator/              # 主人控制面：问答、注入、审批、暂停
  web/                   # 最小运维面板
  obs/                   # log / metrics / trace / audit / replay
  config/                # 新配置
  infra/                 # PG / HTTP / lifecycle
```

开发期间如果必须保留旧入口做影子对比，可临时使用 `cmd/fishd-next`；最终只保留新 `cmd/fishd`。

## 6. 新数据模型

新库 baseline，不实现旧库迁移：

- `event_log`：全局 `seq`、`dedupe_key`、source/channel/thread/actor/kind/payload、occurred_at/received_at。
- `thread`：room、DM peer、comment thread、QQ conversation。
- `room_scene` / `scene_snapshot`：场景当前态与版本。
- `participant`：UID、昵称、别名、首次/最近出现。
- `alias_binding`：称呼、owner、scope、来源、状态、有效期。
- `boundary`：明确边界、来源、撤回状态。
- `commitment`：对谁、什么、到期、状态、来源。
- `relationship`：熟悉度、信任、好感、张力、最近互动。
- `presence_interval`：online/offline、reason、source、审计。
- `self_state`：energy/mood/arousal/social_battery/engagement/stress/boredom。
- `self_narrative`：章节、当前关注、未完成事项、来源事件。
- `self_growth_log`：候选变化、证据、门槛、批准/拒绝。
- `social_observation`：topic/entity、观点分布、置信度、时间窗、来源事件。
- `memory_item`：kind/scope/content/embedding/importance/confidence/validity/status。
- `memory_summary`：micro/session/day/week/chapter。
- `memory_link`：实体关系，Postgres 1-2 跳。
- `memory_evidence`：来源事件、原文片段、派生方式。
- `action` / `delivery_attempt` / `receipt`：提议、策略、发送、核验、回执。
- `operator_message` / `operator_context` / `approval`：主人问答、注入、审批、审计。
- `llm_usage` / `job` / `dead_letter` / `event_error`。

索引要求：

- `event_log(dedupe_key)` 唯一。
- `event_log(thread_id, seq)`、`event_log(channel, received_at)`。
- `memory_item` 的 scope/status/kind/owner 过滤索引 + pgvector HNSW。
- `action` 幂等键唯一。
- `presence_interval` 时间区间索引。

## 7. 运行时与并发

- `RoomActor`：每房间一个 actor，串行更新 Scene；不调用 LLM。
- `ThreadActor`：DM/评论/QQ 线程级更新；与 Room 共用 Scene 抽象。
- `Attention`：每 1-2 秒评估一次；输出 0..N 个 `ReplyOpportunity`。
- `ReplyOpportunity`：关联多条事件、addressee、topic、salience、deadline、mode。
- `WorkerPool`：按 opportunity 生成；同用户/同 thread 串行，不同用户并行。
- `ActionLedger`：全局串行提交；发送前检查重复、矛盾、承诺、隐私。
- `Sender`：房间级限流；发送→核验→回执→记账。
- 快慢双车道：直播反射/短句 vs 私信/评论/深度思考。
- 过载降级：保留 @/问句/私信/主人；环境闲聊合并/采样/丢弃语义处理。

## 8. 上下文、记忆、自我、社交

### 上下文

`ContextSnapshot` 包含：

- SelfCard
- SceneDigest
- ParticipantCards
- PinnedFacts（alias/boundary/commitment）
- MemoryBrief
- KnowledgeBrief
- RecentTurns
- ToolEvidence
- PolicyHints
- BudgetManifest

`ContextCompiler` 只做 provider 聚合、排序、预算、渲染；不写 SQL。

### 记忆

- `MemoryBrief` 统一门面：authority（persona > self ledger > structured facts > episodic > knowledge）、scope、provenance。
- 关键事实同步写入；长尾事实异步提炼。
- 多分辨率摘要；pgvector 混合检索（向量 + 全文/trigram + 结构化过滤 + MMR）。
- 遗忘：strength 衰减、access 强化、archive；边界/承诺/核心记忆不归零。
- 隐私过滤在 repository/SQL 层。

### 自我

- `presence_interval` 记录在线/离线/原因/来源。
- 启动检测 gap；必要时向 operator 询问原因。
- `self_state` 有界、可衰减、事件驱动。
- `self_narrative` 第一人称、可追溯、按场/按天生成。
- `relationship`、`commitment`、`boundary` 是一等对象。
- 人格核心不可被单条消息改写；成长走门槛、证据、版本、回滚。

### 社交

- 称呼冲突：本人意愿 > 围观意见；平台规则/安全 > 本人意愿。
- 旁观争议只写 `social_observation`，不写用户事实。
- 玩梗与事实检测分帧；用户认真求证时查账本。
- 事实检测返回 supported/contradicted/unknown；不知道就承认。

## 9. 控制面、通道、工具、观测、容灾

- `operator`：主人 CLI/HTTP，支持问答、注入、审批、暂停、解释、查看状态。
- `account`：凭据/登录态/刷新/风控/限频；凭据不进 prompt/日志。
- `tool gateway`：风险等级、确认、限频、审计、幂等。
- 通道：B站 live/comment/DM、QQ；统一走新 `Channel` 端口。
- Web：概览、场景、消息、自我、动作、审批、日志、账号；最小实现。
- “为什么这样回复”：ContextManifest + memory ids + policy decisions + model + latency + token。
- metrics：事件率、队列、场景延迟、生成延迟、发送成功率、token、记忆召回、fact-guard 失败。
- crash-only：进程可随时死；场景/动作可从事件重建。
- outbox/DLQ、超时、重试、熔断、退避。
- DB 断连策略明确：退出+watchdog 或进程内重连；不能静默假死。
- 降级模式：normal/busy/text_only/read_only/offline。
- 备份/恢复演练；pgvector 可重建。

## 10. 执行方式（重要）

你必须在内部自己分阶段、自己验收、自己修复、自己继续。不要把任务拆给主人，不要在每个阶段停下来等主人确认。

内部阶段建议：

1. 基线与 ADR：盘点、scene harness、refactor-log、新库说明。
2. 新脊柱：EventLog、SceneSnapshot、ActionLedger、ContextSnapshot、最小观测；fake channel + fake LLM + dry-run。
3. Scene + Attention + Live：RoomActor、即时 alias/boundary/commitment、ReplyOpportunity、WorkerPool、600/min 压测。
4. Self + Presence + Operator：持久 presence、self_state/narrative、relationship/commitment/boundary、operator、事实检测。
5. Context + Memory：ContextSnapshot 完整化、MemoryBrief、pgvector、摘要/反思/遗忘。
6. Channels + Account + Tools：B站/QQ、账号、ToolGateway、审批。
7. Web + Observability + Resilience：最小面板、为什么这样回复、故障注入、降级。
8. 删除旧世界：删旧代码/配置/迁移/测试/页面，重写文档，最终验收。

每个内部阶段结束都跑：

```text
gofmt -l .
go vet ./...
go test ./...
go test -race ./internal/core/... ./internal/runtime/...
go build ./...
```

红的就修，不要进入下一阶段。不要删测试来伪造通过；旧架构测试可以删除/替换，但平台协议、安全、隐私、人格回归的有效测试必须保留并迁移。

## 11. 必须通过的场景

1. A 让叫“A”，B 问“为什么叫他 A”，摘要器关闭也正确。
2. 房间争论 A 幽默/偏颇，只更新 social observation，不写用户事实。
3. 离线两天，问“为什么没上线”，回答与 presence 账本一致；主人可注入原因。
4. 先接梗，用户认真求证时切事实帧。
5. 用户说“你说你在直播”，查 action/presence 账本，返回 supported/contradicted/unknown。
6. DM 内容不出现在 live 上下文。
7. 进程重启后 scene/action 可重建，不重复发送。
8. 600 条/分钟同房间不再无界积压；给出 P50/P95/未完成数/重复数。
9. 向量故障时，结构化称呼/边界/承诺仍可用。
10. 工具外发需要确认或白名单，并有审计。

## 12. 安全边界

- 不读取 `.env`；需要数据库时用环境变量，例如 `FISH_REFACTOR_DSN`。
- 不调用真实 B站/QQ/LLM 做破坏性测试；使用 fake / dry-run。
- 不对生产库执行 DROP/TRUNCATE/迁移；只允许名字含 `_refactor` / `_test` 的库。
- 不打印完整 prompt、消息正文、cookie/token。
- 不自动 commit/push，除非主人明确授权。
- 允许删除旧代码，但必须在新路径通过验收后删除。

## 13. 停止条件

只有以下情况可以停：

1. 需要真实凭据才能继续，且 fake/dry-run 无法验证关键路径。
2. 需要执行破坏性数据库/平台操作，且目标不是 `_refactor` / `_test` 环境。
3. 环境确实无法运行（例如没有 Go/PG 且无法安装），继续只会产生假证据。

其他情况一律自己决策、自己修复、自己继续。不要问“要不要继续”“选哪个方案”“要不要先做某阶段”；按本 Goal 的已定决策执行。

## 14. 交付

- 新架构代码与 baseline migrations。
- 新 config、README、architecture、presence、memory、context、operator、runbook。
- `docs/design/refactor-adr.md`、`docs/design/refactor-log.md`、最终验收证据。
- 场景回放/压测/故障注入结果。
- 最终重构报告：保留/删除/新增、指标、剩余风险。

## 15. 完成定义

- 新 `cmd/fishd` 只依赖 `internal/app`。
- EventLog → Scene → Attention → Opportunity → Context → Action → Sender → Receipt 全链路可跑。
- 十个验收场景全部通过。
- 旧架构代码删除，没有兼容层。
- 新文档与代码一致。
- 没有真实凭据/消息正文进入日志。
- 全量测试/race/vet/lint/build 通过。
- 最终重构报告完成。
