# 重构前后对照：功能、链路与体感

> 对照基线：重构前的逐事件实现（旧 scheduler/brain/reasoner/viewer）  
> 对照对象：当前新认知核心（`internal/core` + `internal/runtime` + `internal/adapters`）

> **2026-11-26 更新**：下文“重构后没有/尚未迁完”的观众档案、长期提炼、摘要回注、
> 普通直呼、ReAct/工具、看播/ASR 与 gap 注入已经在第一轮 Goal 中接线。
> 但独立复核又发现了失败机会永久沉默、看播 6 秒超时、Episode 无事件证据、
> 跨通道记忆/称呼仍按线程隔离等关键问题。
>
> 本文保留为“重构当时”的前后对照；当前真实验收状态和下一轮目标见
> `docs/design/final-audit-2026-11-26.md`。不要把这里的“已接线”理解为“已验收”。

## 1. 一句话对照

| 维度 | 重构前 | 重构后 |
|---|---|---|
| 运行模型 | 一条事件对应一次生成尝试 | 事件先进入场景，注意力决定是否产生机会 |
| 全局状态 | 主要靠 recent/记忆 RAG | Scene + Self + Memory + ActionLedger 统一 |
| 并发 | 同房间/同会话串行，容易排队 | 场景 actor 串行更新，生成 worker 并行 |
| 工具 | ReAct 多步循环，19 个工具 | 主回复单步；Operator ToolGateway 只服务控制面 |
| 观众档案 | viewer_profiles + viewer summary + viewer recent | 新架构没有等价动态档案，关系只有熟悉度/信任 |
| 记忆 | events + memory_records + viewer_profiles + knowledge + soul + 注入 | memory_item + memory_summary + self/relationship，提炼管线尚未迁完 |
| 摘要 | 旧 summary/会话摘要 | job 会写 summary，但普通上下文未读取 |
| 人格 | Persona pack | Persona pack 保留 |
| 发送 | 发送器 + 核验 + send_log | ActionLedger + Receipt + 发送器，只有 acked 才算说过 |
| 观测 | 日志/日报/面板/trace | 新 obs + explain + 最小面板 |
| 多模态/主动看播 | watch/vision/ASR + proactive 管线 | 资产保留，但新 app 未装配主动看播链路 |

## 2. 功能与链路变化

### 2.1 事件到回复

**重构前**

```text
Collector → Event Bus → Scheduler 五道闸
→ Brain（persona + memory + viewer + knowledge + recent）
→ ReAct/工具循环（可选）
→ Sender → 核验 → 记账
```

特点：

- 每个事件都可能生成 Task。
- 同 session/room 串行；高负载时整个房间排队。
- Brain 逻辑集中在 `brain/context.go` 和 `cmd/fishd/context.go`。
- ReAct 是可选的，但主链路具备工具查证能力。

**重构后**

```text
Channel Adapter → EventLog
→ SceneActor（更新场景，不调用 LLM）
→ Attention（1-2 秒评估，产出 0..N 个 Opportunity）
→ WorkerPool（同用户串行/跨用户并行）
→ ContextCompiler（11 段 ContextSnapshot）
→ Reasoner（单次生成）
→ ActionProposal → Policy → ActionLedger
→ Sender → Receipt → 场景动作事件
→ Jobs（embedding/summary/reflection/cleanup）
```

特点：

- 事件不等于回复；没有 opportunity 就沉默。
- 房间串行只发生在场景更新和动作提交，不包住 LLM。
- 上下文统一由 provider 拼接，理论上更可解释、可预算。
- **主回复链路不再有 ReAct/工具循环**。

### 2.2 上下文

**重构前**

- Persona、soul、rules、samples、context。
- Memory 召回：Recent、Focus、CrossChannel、Records、Facts。
- Viewer 段：当前观众档案、观众相关记忆、被问到的观众、房间活跃名单。
- RecentSelf、LiveChat、Visual、Audio、LiveTitle、Injection、Conversation。
- 工具证据可在 ReAct 降级时复用。

**重构后**

- `ContextSnapshot` 固定 11 段：
  - Safety
  - Persona
  - Self
  - Scene
  - Pinned（alias/boundary/commitment）
  - Participants
  - Memory
  - Knowledge
  - Recent
  - Tools
  - Policy
- `SceneDigest` 包含参与者、称呼、边界、承诺、未回答问题、社会观察。
- `Recent` 注入最近 14 条原文。
- `Memory` 注入 `MemoryBrief`。
- `Self` 注入状态、当前在线、叙事、承诺。
- `Participants` 只有关系卡；**没有动态观众 profile/facts**。
- `Tools` 段存在，但没有生产者；**当前没有模型工具循环**。
- `Topics` 不作为正式上下文段。

### 2.3 记忆

**重构前**

- `events`：事实层。
- `memory_records`：偏好/承诺/事实/摘要。
- `viewer_profiles`：观众档案、最近发言、侧写。
- viewer summary jobs：稳定层/近期层、证据、CAS。
- `knowledge`：梗/设定/观众静态知识。
- `soul`：长期设定。
- `conversation_state`：DM/评论摘要。
- 记忆提炼 worker 从事件中抽取偏好/事实/承诺。

**重构后**

- `memory_item`：统一长期记忆模型，带 scope/authority/evidence/embedding。
- `memory_summary`：摘要。
- `relationship`：熟悉度/信任/好感/张力。
- `presence_interval` / `self_state` / `self_narrative`。
- 当前实际写入 `memory_item` 的主要是 alias/boundary/commitment；
  **没有新的偏好/事实/情景提炼 worker**。
- `memory_summary` 会由 job 写入，但普通 reply 的 ContextSnapshot 不读取 summary。
- 动态 viewer profile 没有迁入。

### 2.4 工具与 ReAct

**重构前**

- 默认 ReAct，多步工具调用。
- 19 个工具：记忆、知识、档案、搜索、看直播、送礼、关注、点赞、私信、动态、技能等。
- 工具结果可在降级时作为 evidence 注入单步生成。

**重构后**

- 主回复只调用一次 `Reasoner`。
- `operator.ToolGateway` 是控制面工具网关，供主人/审批使用，不在模型回复循环里。
- `ToolEvidence` 类型存在，但 worker 没有工具循环，也没有生产者。
- 如果产品仍要求“鱼自己查资料/看直播/搜索”，这是**功能回退**，不是单纯重构。
- `internal/watch`、vision/ASR 资产仍在，但新的 `app` 没有把主动看播接回主循环；当前主回复也不会收到 Visual/Audio/LiveChat。

### 2.5 自我与离线

**重构前**

- Presence 主要是进程内 watching/replying/sending 标签。
- 没有持久 gap 原因、关系卡、承诺、边界。

**重构后**

- `presence_interval` 持久化，启动检测 gap。
- `self_state`、`self_narrative`、`relationship`、`commitment`、`boundary` 是一等对象。
- Operator 可注入内部原因 + 公开解释。
- 但普通 `SelfProvider` 没填 `SelfCard.Gap`；owner 注入原因不一定进入普通回复上下文。

### 2.6 调度与性能

**重构前**

- 五道闸、会话锁、令牌桶、优先级。
- 同房间串行；600/min 同房间实测 P50 200s+。

**重构后**

- SceneActor 串行更新，Attention 产出机会。
- WorkerPool 同用户串行、跨用户并行。
- 600/min fake LLM + dry-run 实测 p50≈3.9ms / p95≈7.7ms，队列有界。
- 这是调度/账本上界，不是真实平台/模型 SLA。

## 3. 使用上的体感变化

### 3.1 直播

**变好的地方**

- 同房间不再因为一条慢回复把所有弹幕卡住。
- 场景能保留 A 的称呼、边界、承诺、未回答问题。
- 动作只有 verified receipt 才算“说过”，减少假发送。
- 过载时会有明确的 defer/drop，而不是无界积压。

**可能变差的地方**

- 目前只有问句/未回答问题会形成 opportunity；普通“鱼你好”“@鱼”如果不是问句，可能完全不回。
- 没有动态观众档案，常客的偏好、口头禅、最近话题不容易进入上下文。
- 没有模型工具循环，不能主动搜索/查资料/看直播（除非后续重新接回）。
- 日摘要写了但普通回复看不到。
- 自我叙事可能反复提旧的启动 gap。

### 3.2 私信 / 评论

**变好的地方**

- 统一走 ActionLedger，审批/审计更清晰。
- 账号状态机、Operator 控制面、growth 审批有落点。
- 私密 scope 在查询层过滤，DM 不进公开上下文。

**可能变差的地方**

- 私信缺少观众档案注入，长对话容易“只记得当前 Scene，不记得这个人”。
- 记忆提炼没有迁完，偏好/事实不会自动进入长期记忆。
- 没有模型工具/ReAct，复杂查证能力下降。

### 3.3 主人 / 运维

**变好的地方**

- `fishctl status/ask/pause/resume/approve/reject/explain/accounts` 有统一控制面。
- “为什么这样回复”有 ContextSnapshot manifest。
- jobs/actors/locks 有 TTL、重试、dead letter。

**仍需注意**

- `golangci-lint` 在部分环境不在 PATH，验收要做路径/CI 明确。
- 真实平台、真实模型、真实扫码/风控仍未联调。
- `RefreshNarrative` 的 gap 清理、跨 thread 聚合仍不完整。

## 4. 总体判断

这次重构最重要的变化不是“回复更快”，而是**有了一个真正的场景/自我/动作账本骨架**。代价是：

- 旧 ReAct/工具能力被拿掉；
- 旧 viewer profile / memory extraction / summary 注入没有完全迁完；
- 非问句直呼、观众记忆、摘要回注、离线原因仍存在断点。

所以更准确的产品判断是：

> **新架构更适合长期演进，但当前功能覆盖还不如旧系统完整；先把“认人、记偏好、普通直呼、摘要回注、离线原因”补齐，再谈生产上线。**

## 5. 2026-11-26 后记：本文撰写后的变化

上面的结论是“第一轮重构当时”的判断。随后已经接回：

- 普通直呼/非问句 `mustReply`；
- 动态观众档案与 `ParticipantCard.Facts`；
- `memory.extract`、摘要回注、`SelfCard.Gap`/`RecentActions`；
- ReAct/工具循环与 `ToolEvidence`；
- watch/ASR 感知端口；
- 旧数据 dry-run/import。

所以“当前是不是还不如旧系统”这个问题已经不能按本文直接回答。最新判断是：

- **骨架和大部分认知内容已经补回**；
- 但失败机会会永久沉默、真实看播会被 6 秒超时切断、Episode 无事件证据、
  跨通道主体记忆仍按线程隔离；
- 因而仍不能称为产品验收完成。

最新功能/体感前后对照与验收顺序，见 `docs/design/final-audit-2026-11-26.md`。

## 6. 2026-11-26 晚最终硬化后

当前新增链路已补齐：

- Opportunity 失败重试/死信与 Action sending/unknown Resume；
- 默认后台看播、视觉/音频分路、慢速 pipeline 工具预算；
- “本轮触发”固定段与 A/B 交错绑定；
- 主体级公开记忆、DM 私密隔离、全局 alias/relationship；
- Episode 真实 source_event_ids + memory_evidence；
- native ReAct 多轮消息回环与 JSON fallback；
- `/api/status`、overview、explain、面板 retry/dead/watch/记忆质量指标。

因此当前可标为“最终硬化验收通过（本地闭环）”；真实平台/模型/ASR/搜索与真实旧库迁移仍未验证。
完整逐项证据见 `docs/design/final-hardening-report.md`。
