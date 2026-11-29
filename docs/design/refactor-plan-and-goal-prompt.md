# 全量重构清单与 Codex Goal 提示词

> **重要：单 Goal 执行版见 `docs/design/goal-refactor.md`。**
> 本文件保留为重构清单、决策背景和提示词参考；不要在多个 Goal 之间让主人做阶段决策。

> 状态：重构规划稿  
> 日期：2026-11-25  
> 决策：主人已授权更激进、更全面的重构；**不考虑旧数据迁移、旧配置兼容、旧 API 兼容**。  
> 原则：保留平台协议与产品资产，重写认知核心；不继续在旧逐事件链路上打补丁。

---

# Part A · 重构清单

## A0. 重构目标

把当前的「逐事件消息处理器」重构为：

```text
一个主体
├─ 场景意识（RoomScene / WorkingSet）
├─ 自我状态（Presence / SelfState / Narrative）
├─ 长期记忆（MemoryBrief / Episodes / Relationships）
├─ 注意力与表达（Attention / ReplyOpportunity / ActionLedger）
└─ 控制面（Operator / Policy / Account / Observability）
```

目标运行链：

```text
Channel Adapter
  → EventLog（幂等、全局序号）
  → SceneActor（房间/线程场景，始终更新）
  → Attention（定期评估，产出 0..N 个 ReplyOpportunity）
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

- **事件不等于回复**：所有事件先进入场景；只有机会才进入生成。
- **房间锁只保护场景更新与动作提交**，不保护 LLM 调用。
- **同用户串行、跨用户并行**；全局动作账本保证不矛盾。
- **自我、关系、承诺、边界、称呼是一等对象**，不是 prompt 里的临时文本。
- **上下文统一编译**，不再由多个模块各拼一段。

---

## A1. 必须保留的资产

- [ ] B站/QQ 协议客户端、采集解析、发送/核验实现（可搬进新适配器，但不要重写协议）。
- [ ] `personas/` 人格内容与 eval cases。
- [ ] `knowledge/` 知识素材、梗库、观众别名数据。
- [ ] 现有安全/隐私测试中仍然有效的部分。
- [ ] 记忆抽取中经过验证的规则（承诺/事实/偏好/别名/关系），迁入新提炼管线。
- [ ] trace/metrics/日报/面板中仍然有价值的思想（不是页面代码本身）。
- [ ] 发送幂等、租约、状态机的设计经验。

## A2. 可以删除/替换的旧结构

> 目标不是“保留旧代码再包一层”，而是新架构跑通后删除旧路径。

- [ ] `cmd/fishd/serve.go` 的逐事件 Generate/Deliver/Verify 大文件。
- [ ] `cmd/fishd/context.go` 的 ad hoc Viewer/Roster/Injection/RecentSelf 拼装。
- [ ] `cmd/fishd/control.go` 的巨型运行时控制聚合（拆成 operator/runtime）。
- [ ] `internal/brain/context.go` 的旧 prompt 装配。
- [ ] `internal/scheduler` 中“每事件一个 Task + 房间级串行”的旧路径。
- [ ] `internal/presence` 的内存标签表（替换为持久 self/presence）。
- [ ] `internal/conversation/window.go` 的“按用户 3 条直播短窗口”。
- [ ] 旧的 `internal/web` 9 页面结构（保留 API/观测思想，页面按新对象重做）。
- [ ] 旧 migrations（不要求兼容；新库使用新 baseline）。
- [ ] 旧 config key（不要求兼容；新配置只保留新架构需要的项）。
- [ ] 旧架构专属测试（平台解析、隐私、人格回归等有效测试保留并迁移）。
- [ ] 任何“为了兼容旧路径”的 feature flag、双写、适配层（重构完成后删除）。

## A3. 目标目录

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

硬规则：

- `core/*` 不 import `adapters/*`、GORM、HTTP、平台 SDK。
- `adapters/*` 实现 `core` 定义的端口，不写业务决策。
- `cmd/fishd` 只 import `app`，不直接拼业务逻辑。
- 新核心文件软上限 500 行；超过必须按职责拆分。

---

## A4. 目标数据模型（新库，不兼容旧表）

- [ ] `event_log`：全局 `seq`、`dedupe_key`、source/channel/thread/actor/kind/payload、occurred_at/received_at。
- [ ] `thread`：room、DM peer、comment thread、QQ conversation。
- [ ] `room_scene` / `scene_snapshot`：场景当前态与版本。
- [ ] `participant`：UID、昵称、别名、首次/最近出现。
- [ ] `alias_binding`：称呼、owner、scope、来源、状态、有效期。
- [ ] `boundary`：明确边界、来源、撤回状态。
- [ ] `commitment`：对谁、什么、到期、状态、来源。
- [ ] `relationship`：熟悉度、信任、好感、张力、最近互动。
- [ ] `presence_interval`：online/offline、reason、source、审计。
- [ ] `self_state`：energy/mood/arousal/social_battery/engagement/stress/boredom。
- [ ] `self_narrative`：章节、当前关注、未完成事项、来源事件。
- [ ] `self_growth_log`：候选变化、证据、门槛、批准/拒绝。
- [ ] `social_observation`：topic/entity、观点分布、置信度、时间窗、来源事件。
- [ ] `memory_item`：kind/scope/content/embedding/importance/confidence/validity/status。
- [ ] `memory_summary`：micro/session/day/week/chapter。
- [ ] `memory_link`：实体关系，Postgres 1-2 跳。
- [ ] `memory_evidence`：来源事件、原文片段、派生方式。
- [ ] `action` / `delivery_attempt` / `receipt`：提议、策略、发送、核验、回执。
- [ ] `operator_message` / `operator_context` / `approval`：主人问答、注入、审批、审计。
- [ ] `llm_usage` / `job` / `dead_letter` / `event_error`。

索引要求：

- `event_log(dedupe_key)` 唯一。
- `event_log(thread_id, seq)`、`event_log(channel, received_at)`。
- `memory_item` 的 scope/status/kind/owner 过滤索引 + pgvector HNSW。
- `action` 幂等键唯一。
- `presence_interval` 时间区间索引。

---

## A5. 目标运行时

- [ ] `RoomActor`：每房间一个 actor，串行更新 Scene；不调用 LLM。
- [ ] `ThreadActor`：DM/评论/QQ 线程级更新；与 Room 共用 Scene 抽象。
- [ ] `Attention`：每 1-2 秒评估一次；输出 0..N 个 `ReplyOpportunity`。
- [ ] `ReplyOpportunity`：关联多条事件、addressee、topic、salience、deadline、mode。
- [ ] `WorkerPool`：按 opportunity 生成；同用户/同 thread 串行，不同用户并行。
- [ ] `ActionLedger`：全局串行提交；发送前检查重复、矛盾、承诺、隐私。
- [ ] `Sender`：房间级限流；发送→核验→回执→记账。
- [ ] 快慢双车道：直播反射/短句 vs 私信/评论/深度思考。
- [ ] 过载降级：保留 @/问句/私信/主人；环境闲聊合并/采样/丢弃语义处理。

验收：

- [ ] 600 条/分钟同房间不再无界积压；P50/P95 有基线对比。
- [ ] 同用户不被自己插话；不同用户可并行。
- [ ] 不重复发送；不丢直接问题/私信/主人指令。

---

## A6. 目标上下文与记忆

- [ ] `ContextSnapshot` 统一承载：SelfCard、SceneDigest、ParticipantCards、PinnedFacts、MemoryBrief、KnowledgeBrief、RecentTurns、ToolEvidence、PolicyHints、BudgetManifest。
- [ ] `ContextCompiler` 只做 provider 聚合、排序、预算、渲染；不写 SQL。
- [ ] `MemoryBrief` 统一门面：authority（persona > self ledger > structured facts > episodic > knowledge）、scope、provenance。
- [ ] 关键事实同步写入：称呼、边界、承诺、纠正；不等摘要/重复阈值。
- [ ] 长尾事实异步提炼：偏好、情景、关系、摘要。
- [ ] 多分辨率摘要：1-5 分钟 / 单场 / 日 / 周 / 章节。
- [ ] 遗忘：strength 衰减、access 强化、archive；边界/承诺/核心记忆不归零。
- [ ] pgvector：混合检索（向量 + 全文/trigram + 结构化过滤 + MMR）。
- [ ] 来源/置信/有效期/证据链：每条记忆可追溯。
- [ ] 隐私过滤在 repository/SQL 层，不靠 prompt。

验收：

- [ ] “叫我 A”即时生效；无需摘要器。
- [ ] 私密内容永不进公开上下文。
- [ ] 同一事实在弹幕/私信一致。
- [ ] 记忆删除/撤回级联到摘要、向量、知识投影。

---

## A7. 目标自我与社会层

- [ ] `presence_interval` 记录在线/离线/原因/来源。
- [ ] 启动时检测 gap；写 gap report；必要时向 operator 询问原因。
- [ ] `self_state` 有界、可衰减、事件驱动。
- [ ] `self_narrative` 第一人称、可追溯、按场/按天生成。
- [ ] `relationship` 按用户维护；人格核心不可被单条消息改写。
- [ ] `commitment` 有状态、到期、履行/放弃。
- [ ] `boundary` 可撤回；查询层强制。
- [ ] `social_observation` 只做房间观点分布，不写用户事实。
- [ ] 称呼冲突：本人意愿 > 围观意见；平台规则 > 本人意愿；LLM 看原文 + 证据 + 硬约束。
- [ ] 事实检测：self-fact 查 presence/action/event 账本；返回 supported/contradicted/unknown。

验收：

- [ ] “你昨天为什么没上线”回答与 presence 账本一致。
- [ ] 观众起哄不改写本人称呼。
- [ ] 旁观争议只更新 social observation，不自动写用户侧写。
- [ ] 说错就纠正；不知道就说不知道。

---

## A8. 控制面、观测、容灾

- [ ] `operator`：主人 CLI/HTTP，支持问答、注入、审批、暂停、解释、查看状态。
- [ ] `account`：凭据/登录态/刷新/风控/限频；凭据不进 prompt/日志。
- [ ] `tool gateway`：风险等级、确认、限频、审计、幂等。
- [ ] 结构化日志：trace_id/event_id/action_id/thread_id/state_version。
- [ ] “为什么这样回复”：ContextManifest + memory ids + policy decisions + model + latency。
- [ ] metrics：事件率、队列、场景延迟、生成延迟、发送成功率、token、记忆召回、fact-guard 失败。
- [ ] 审计：主人操作、工具外发、凭据访问。
- [ ] crash-only：进程可随时死；场景/动作可从事件重建。
- [ ] outbox/DLQ、超时、重试、熔断、退避。
- [ ] DB 断连策略明确：退出+watchdog 或进程内重连；不能静默假死。
- [ ] 降级模式：normal/busy/text_only/read_only/offline。
- [ ] 备份/恢复演练；pgvector 可重建。

---

## A9. 分阶段任务清单

### Phase 0 · 基线与新架构决策

- [ ] 新建重构分支/工作区（例：`codex/cognitive-core-refactor`），不 push。
- [ ] 跑当前全量测试，保存基线；记录已知红项/环境限制。
- [ ] 盘点平台协议、人格、知识、测试等保留资产。
- [ ] 写 ADR：新架构、删除清单、非目标、验收标准。
- [ ] 建新的 dev database；不实现旧库迁移。
- [ ] 建场景回放 harness（A/B、旁观、离线、玩梗、事实检测、600/min）。

### Phase 1 · 新脊柱

- [ ] 建立新目录与端口/适配器骨架。
- [ ] 新配置 v2；删除旧 config 兼容。
- [ ] `event_log` + 幂等 + 全局 seq + repository。
- [ ] `action` / `delivery_attempt` / `receipt` 账本。
- [ ] `scene_snapshot` + `working_set` 版本。
- [ ] health/metrics/logging/trace 最小版。
- [ ] 用 fake channel + fake LLM + dry-run sender 跑通空转。

### Phase 2 · Scene + Attention + Live

- [ ] RoomActor/SceneActor；所有 live 事件入场景。
- [ ] 即时 alias/boundary/commitment 绑定。
- [ ] SceneDigest：话题、参与人、未回答问题、最近自我动作。
- [ ] Attention tick + ReplyOpportunity（0..N）。
- [ ] WorkerPool；per-user lock；action ledger。
- [ ] Live 通道接入；旧路径影子对比。
- [ ] 600/min 压测与背压策略。

### Phase 3 · Self + Presence + Operator

- [ ] 持久 presence_interval + gap report。
- [ ] self_state / self_narrative / growth_log。
- [ ] relationship / commitment / boundary。
- [ ] SelfCard 进入 ContextSnapshot。
- [ ] operator CLI/HTTP：问答、注入、审批、暂停、解释。
- [ ] 离线原因与公开解释分离。

### Phase 4 · Context + Memory

- [ ] ContextSnapshot providers + budget manifest。
- [ ] MemoryBrief 门面 + authority/scope/provenance。
- [ ] memory_item/summary/link/evidence + pgvector。
- [ ] 混合检索、MMR、重排、预算。
- [ ] 反思/摘要/embedding/遗忘 jobs。
- [ ] 观众侧写 stable/recent 模式迁入 social/relationship。

### Phase 5 · Channels + Tools

- [ ] `account` 模块：B站/QQ 登录态、刷新、健康、限频。
- [ ] B站 live/comment/DM、QQ 适配到新 `Channel` 端口。
- [ ] ToolGateway：read/write 风险等级、确认、限频、审计、幂等。
- [ ] 只保留真正需要的工具；删除旧 19 工具中的冗余。
- [ ] 私信/评论外发审批流。

### Phase 6 · Web + Observability + Resilience

- [ ] 新最小面板：概览、场景、消息、自我、动作、审批、日志、账号。
- [ ] “为什么这样回复”页面/API。
- [ ] metrics/trace/audit 串联。
- [ ] crash-only 恢复、outbox/DLQ、熔断、降级。
- [ ] DB 断连/凭据过期/平台限流/向量故障演练。

### Phase 7 · 删除旧世界

- [ ] 删除旧 scheduler 逐事件路径。
- [ ] 删除旧 brain/context 拼装。
- [ ] 删除旧 presence/window/conversation 兼容层。
- [ ] 删除旧 web 页面/旧 config/旧 migrations/旧测试。
- [ ] 删除旧 plans 中已失效实现说明，保留历史归档。
- [ ] 文档重写：README、architecture、presence、memory、context、operator、runbook。
- [ ] 全量测试/race/vet/lint/build。
- [ ] 场景回放/压测/故障注入通过。
- [ ] 最终报告：保留/删除/新增、指标、剩余风险。

---

## A10. 验收矩阵

| 场景 | 必须通过 |
|---|---|
| A/B 称呼 | A 让叫 A，B 问为什么，摘要器关闭也正确 |
| 旁观争议 | 只更新 social observation，不写用户事实 |
| 离线两天 | presence gap + owner reason + 自我卡一致 |
| 玩梗 | 先接梗，认真求证时切事实帧 |
| 事实检测 | supported/contradicted/unknown 与账本一致 |
| 隐私 | DM 不进入 live 上下文；查询层断言 |
| 重启 | scene/action 重建；不重复发送 |
| 600/min | 不无界积压；P50/P95 有基线对比 |
| 向量故障 | 结构化事实/称呼/承诺仍可用 |
| 工具外发 | 需确认或白名单；全程审计 |
| 人格 | 回归集达标；风格与安全分开报告 |
| 文档 | 目标态与当前态不混淆 |

---

## A11. 禁止事项

- ❌ 不引入 Redis/MQ/Milvus/K8s/微服务。
- ❌ 不保留旧 API/旧配置/旧 schema 兼容层。
- ❌ 不把“全局上下文”做成无限 history。
- ❌ 不让 LLM 直接决定隐私/权限/称呼权威。
- ❌ 不在 Scene/Self 成立前继续加工具、页面、多模态。
- ❌ 不调用真实平台/真实模型做破坏性测试；使用 fake/dry-run。
- ❌ 不把凭据、完整 prompt、消息正文写日志。
- ❌ 不在测试未过时宣称完成。

---

# Part B · Codex Goal 提示词

```text
你是我这个项目的首席工程师。现在要对 D:\CodeStudy\RaiseMyFish 做一次完整、激进、以认知核心为中心的重构。主人已明确授权：可以不考虑旧数据迁移、旧配置兼容、旧 API 兼容；可以删除、替换、推翻旧结构。不要做“包一层兼容”的渐进式修补。

先读：
- docs/design/companion-agent-blueprint.md
- docs/design/architecture-review-2026-11-25.md
- docs/design/refactor-plan-and-goal-prompt.md
- README.md、docs/02-architecture.md、docs/03-events.md、docs/04-scheduler.md、docs/05-brain.md、docs/06-memory.md、docs/09-data-model.md、docs/10-observability-cost.md、docs/14-decisions.md
- AGENTS.md
- 当前代码：cmd/、internal/、migrations/、contracts/

目标不是“让旧代码更整齐”，而是把它重构成：

一个主体
├─ Scene/WorkingSet：房间/线程级场景意识
├─ Self/Presence：持久自我状态、离线原因、自传、成长
├─ Memory：结构化事实 + 情景摘要 + 关系 + 承诺 + 边界 + pgvector
├─ ContextCompiler：统一 ContextSnapshot，不再由多个模块各拼一段 prompt
├─ Attention：场景级 ReplyOpportunity，不再每事件一个 Task
├─ ActionLedger：proposal→policy→send→receipt→memory
└─ Operator：主人直连控制面

核心运行链：
Channel Adapter → EventLog（幂等/全局 seq）→ SceneActor（始终更新场景）
→ Attention（1-2 秒评估）→ Worker（按用户/话题并行）
→ ContextCompiler → LLM/Reasoner → ActionProposal → Policy/Operator
→ ActionLedger → Sender → Receipt → Reflection/Memory/Self。

必须遵守的硬规则：
1. Go 1.25+；PostgreSQL 17+ + pgvector；GORM 为主，关键 SQL 用 Raw/Exec；zap；net/http；单进程/模块化单体。
2. 不引入 Redis、MQ、Milvus、服务发现、K8s、微服务。
3. core/domain 不 import adapters/GORM/HTTP；adapters 实现端口；cmd/fishd 只做装配。
4. events 是事实层；scene 是当前态；memory 是提炼层；action 是“我说了什么/做成了什么”；self 是“我是谁/我现在怎样”。
5. 关键事实同步写入：称呼、边界、承诺、纠正；长尾事实异步提炼。
6. 隐私在查询层强制；DM 不进公开上下文；不靠 prompt 自觉。
7. 发送必须“投递→确认→记账”；只有 ack 才算“说过”。
8. 事实检测必须查账本；人格不能高于事实；不知道就说不知道。
9. 所有外部调用有超时；所有 goroutine 有退出路径；所有动作幂等。
10. 不打印完整 prompt、消息正文、cookie/token；不读取 .env；不调用真实 B站/QQ/LLM 做破坏性测试；用 fake/dry-run。

重构方式：
- 新建干净的目标目录/模块，不要保留旧兼容层。
- 先建“新脊柱”：EventLog、Scene、ActionLedger、ContextCompiler、Operator、最小观测。
- 再把 live 通道接到新链路；用 fake LLM + dry-run sender 先跑通。
- 然后补 Self/Presence/Operator、Memory、其他通道、Web、容灾。
- 最后删除旧 world：旧 scheduler 逐事件路径、旧 brain/context、旧 presence/window、旧 web 页面、旧 config、旧 migrations、旧测试。
- 允许删除/替换旧代码；但平台协议客户端、人格内容、知识素材、有效隐私/安全测试要保留并迁入新适配器。
- 不要新增功能清单外的工具/页面/多模态；先把 Scene/Self 做成立。
- 新文件软上限 500 行；超过必须按职责拆分；禁止新的上帝文件。

分阶段执行，每阶段结束必须：
- gofmt -l . 无输出
- go vet ./...
- go test ./...
- go test -race ./internal/core/... ./internal/runtime/...
- go build ./...
- 记录测试证据、删除清单、剩余风险

必须通过的场景：
1. A 让叫“A”，B 问“为什么叫他 A”，摘要器关闭也能正确回答。
2. 房间争论 A 幽默/偏颇，只更新 social observation，不写用户事实。
3. 离线两天，问“为什么没上线”，回答与 presence 账本一致；主人可注入原因。
4. 先接梗，用户认真求证时切事实帧。
5. 用户说“你说你在直播”，查 action/presence 账本，返回 supported/contradicted/unknown。
6. DM 内容不出现在 live 上下文。
7. 进程重启后 scene/action 可重建，不重复发送。
8. 600 条/分钟同房间不再无界积压；给出 P50/P95/未完成数/重复数。
9. 向量故障时，结构化称呼/边界/承诺仍可用。
10. 工具外发需要确认或白名单，并有审计。

交付：
- 新架构代码与迁移（新库 baseline，不做旧库迁移）。
- 新 README/architecture/presence/memory/context/operator/runbook 文档。
- 场景回放/压测/故障注入证据。
- 最终重构报告：保留了什么、删除了什么、新增了什么、指标、剩余风险。

如果遇到不明确的地方：优先选择“一个主体 + 场景优先 + 结构化事实 + 查询层隐私 + 单进程模块化”的方案；把决策写进 ADR/重构日志，不要停下来问大量问题。只有涉及真实凭据、真实外发、破坏性数据库操作时才停下。
```

---

# Part C · 使用方式

1. 在 Codex 里新建 goal，粘贴 Part B。
2. 建议先让它完成 Phase 0-2，不要一上来要求所有通道/Web/多模态同时完成。
3. 每次阶段结束检查：
   - 是否真的删除了旧路径，而不是双跑。
   - 是否有场景回放证据。
   - 是否有 600/min 压测证据。
   - 是否有隐私/事实检测/重启证据。
4. 如果它开始继续加工具/页面，立即拉回：Scene/Self 优先。
