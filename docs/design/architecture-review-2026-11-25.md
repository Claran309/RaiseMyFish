# 现有系统架构审查（2026-11-25）

> 范围：阅读 README、`docs/` 主线、`plans/` 关键计划与报告、`cmd/` 与 `internal/` 关键代码路径。
> 约束：本轮只审查与规划，不修改业务代码，不推翻既有契约。
> 参考蓝图：`docs/design/companion-agent-blueprint.md`

---

## 0. 结论摘要

这套系统不是“架构很烂”，而是**架构目标发生了漂移**：

- 工程上，它被优化成「高可靠、低延迟、多通道、逐事件处理」的消息系统。
- 产品上，它想要的是一条「持续存在、跨通道同一个人、会记得自己和生活」的 AI 陪伴体。

这两者在前者做得很扎实，在后者只完成了“共享记忆 + 人格包 + Presence 雏形”，缺少真正的**全局工作台、自我模型、关系/承诺、场景级注意力**。

一句话判断：

> **传输层、可靠性、隐私、账本可以保留；认知层需要重做，而不是继续在逐事件 prompt 上打补丁。**

---

## 1. 当前系统做得好的地方

这些是资产，不要重写：

1. **事件日志 + 幂等 + 租约 + 状态机**
   - 幂等键、`pending/queued/replying/sent/done/retry/dead`、租约版本、崩溃恢复。
   - 这是多通道一致性的地基。

2. **发送链路**
   - 发送计划、尝试、核验、`send_log`、`out` 事件、幂等与失败分类。
   - 已经接近“投递→确认→记账”的正确形态。

3. **调度器五道闸**
   - ACL、噪音、重复、节流、优先级、会话锁、配额。
   - 对单通道稳定运行非常有用。

4. **隐私与查询层隔离**
   - `Scope`、`private`、`DM` 过滤、查询层二次校验。
   - 这是必须保留的硬边界。

5. **记忆版本化与证据**
   - `valid_from/valid_to`、`superseded_by`、`event_ids`、`confidence`、`fact_key`、`evidence`。
   - 观众侧写的 stable/recent 分层、来源 CAS、证据片段，是很成熟的模式。

6. **可观测与运维**
   - trace、指标、日报、面板、watchdog、心跳、延迟分段。
   - 这部分比大多数个人项目强很多。

7. **人格包与回归**
   - persona pack、eval cases、score 版本、真实模型评测记录。
   - 方向正确，只是评测口径需要统一。

---

## 2. 主要架构偏差

### 2.1 产品目标 vs 运行模型：明确写着“无状态”

证据：

- `README.md:6`：单主体、多通道、**会话无状态**。
- `README.md:18`：会话无状态，**每次回复完即散**。
- `docs/02-architecture.md:134`：**每事件独立处理，无全局编排层**。
- `docs/conversation-state.md:4`：**直播保持无状态**。
- `internal/conversation/window.go:23`：直播短窗口按用户保留最近 3 条。
- `cmd/fishd/conversation.go:27`：直播不建持久会话，只有 30 秒内存短窗口。

后果：

- 直播间 A 说“以后叫我 A”，B 紧接着问“为什么叫他 A”，B 的上下文不一定包含 A 那句话。
- “同一时刻的直播间”没有成为一等对象；只有“某个用户的最近 3 条”。
- 鱼对“刚刚房间里发生了什么”的感知依赖 `CrossChannel` 的最近公共消息或记忆召回，而不是一个可靠的共享场景。

这不是偶发 bug，而是 P0 设计选择：为了低延迟、防串话、防私密泄漏，牺牲了全局现场感。现在产品目标升级，这一层必须补，但不是把直播会话简单改成“持久 history”。

### 2.2 Presence 还只是进程内标签，没有成为自我状态

证据：

- `internal/presence/presence.go:1`：**进程内状态；P0 不落库**。
- 代码只有 `watching/replying/sending/gift/editing` 几种标签，没有 visibility、没有持久化、没有事件回放。
- `cmd/fishd/recall.go:34` 明确说：**状态注入不看 Presence**，只看当前 live 采集房间。
- `docs/presence.md` 描述的是 PG `presence_states`、可见性、TTL、事件总线；代码实现的是内存旁路表。

后果：

- 无法回答“你这两天为什么没上线”“你最近在做什么”“你答应过谁什么”。
- 没有 energy/mood/social_battery 等自我状态，也没有自传/成长轨迹。
- Presence 目前更像运行状态展示，不是主体自我认知。

### 2.3 直播被当成“一个串行会话”，不是“一个多主体场景”

证据：

- `internal/scheduler/scheduler.go:415`：同一 `session(c.Event)` 忙，就 `deferClaim`。
- `internal/scheduler/rules.go:290`：直播没有 conversation 时，session 就是 `channel + room`。
- `docs/reports/2026-11-25-bottleneck-ranking.md`：600 条/分钟、同一直播间，P50 **203.7s**、P99 **415.7s**，最大 pending **1,730**。

后果：

- 所有观众共享一个房间级串行锁；一个 LLM 调用慢，整个房间都排队。
- 高负载时不是“少回几条”，而是“全部变慢、变旧、最后被 stale 丢掉”。
- 无法做“房间级注意力”：谁在问、话题是什么、该不该回、回哪一簇。

关键判断：

> **这不是加 goroutine 能解决的问题。** 需要把“感知/理解”和“生成/发送”拆开，把逐事件 Task 改成场景级 ReplyOpportunity。

### 2.4 上下文装配已经变成“功能堆积”，而不是“统一意识快照”

证据：

- `internal/brain/context.go` 约 1055 行。
- `cmd/fishd/context.go` 516 行，负责 viewer、roster、memory、injection、recent self 等多段拼装。
- `cmd/fishd/generate.go` 556 行、`cmd/fishd/react.go` 716 行、`cmd/fishd/serve.go` 792 行、`cmd/fishd/control.go` 1237 行、`cmd/fishd/main.go` 779 行。
- `internal/database/memories.go` 1215 行、`internal/database/viewers.go` 1045 行、`internal/viewer/summary.go` 1030 行、`internal/web/server.go` 1024 行。

后果：

- 很难回答“这一轮模型到底看到了什么、为什么看到、优先级是什么”。
- 每加一个能力就加一个字段/段落/分支，prompt 变成补丁集合。
- 现有 `ContextInput` 同时承载 Event、Persona、Memory、Shared、Knowledge、Evidence、State、Visual、Audio、LiveChat、LiveTitle、RecentSelf、Viewer、Injection、Soul、Conversation 等，语义层级不清。

这不是说当前装配没有测试，而是说**装配规则的所有权分散在多个文件里**，导致后续很难演进。

### 2.5 记忆很多，但“自我”和“关系”没有一等公民

当前已有：

- `events`
- `memory_records`
- `viewer_profiles`
- `knowledge`（memes/lore/viewers）
- `soul`（长期设定）
- `conversation_state`
- `context_injections`
- `presence`（内存）

缺少：

- `self_state`（energy/mood/social_battery/…）
- `self_narrative`（自传/最近章节）
- `commitments`（承诺的到期、履行、放弃）
- `boundaries`（明确边界与撤回）
- `relationships`（熟悉度、信任、好感、张力）
- `social_observations`（房间对某人的观点分布，而不是用户事实）
- `aliases` 的即时、房间级、可撤回绑定

现有“称呼”主要靠：

- `viewer_aliases.yaml`（人工确认）
- 7 天内重复提及达到阈值后写成 fact（`docs/06-memory.md` §2.1）

这对“以后叫我 A”这种即时请求太慢。它适合稳定别名，不适合即时社交事实。

另一个细节：

- `internal/database/viewers.go:168` 的 `TopViewers` 是**全库 hits 排行**，没有 room 维度；`cmd/fishd/context.go` 却把它当“房间最近活跃”注入。单房间时可能没问题，多房间/多通道时会串场。

### 2.6 外围智能很丰富，中心连续性不足

当前有：

- 19 个工具
- 默认 ReAct
- Reflection
- 视觉/ASR
- 送礼、点赞、关注、私信、动态
- 技能包
- MCP
- 9 页面板

但核心的“我是谁、我现在在哪、我刚做了什么、我答应过谁、我为什么不在”仍然靠：

- persona prompt
- 记忆召回
- 一个内存 Presence 标签

这是一种**外围能力过度开发、中心状态不足**的失衡。

真实效果也有迹象：

- 30 天报告：live 入向 22,822，回复 4,218（约 18.5%）；comment 入向 590，回复 175；DM 入向 902，回复 375。
- comment dead 405/590（68.6%），这是发送/补偿链路的真实缺陷，不是“人格问题”。
- live P90 在 30 天报表中经常是 15–30 秒，和“1 秒级”只适用于低负载短句。
- ReAct 降级 142 次，其中 parse 107 次；说明复杂协议/工具层本身也在消耗可靠性。

这些数字不能全部归因于架构，但说明“效果不够好”不是单一 prompt 问题。

### 2.7 文档与代码已经出现漂移

典型例子：

- `docs/presence.md` 描述 PG 状态表、可见性、事件回放；`internal/presence/presence.go` 是内存表。
- `cmd/fishd/main.go:1` 还写着“模型消费和发送尚未接入”，但实际已有完整消费/发送链路。
- 人格评测既有“15/35=42.9%”的历史结论，也有“35/35 安全通过、manual pending”的新报告；口径没有统一成“当前产品是否达标”。

后果：

- 新人/agent 无法判断哪份文档是当前真相。
- 重构时容易把“目标设计”误认为“已实现”。
- 评测数字容易被拿来做错误结论。

---

## 3. 根因分析

### 3.1 P0 的正确取舍，变成了 P1+ 的架构债

P0 的目标是：

- 不漏
- 不重
- 不崩
- 低延迟
- 私密不外泄

在这个目标下，“会话无状态、每事件独立、直播不建持久会话”是合理选择。它把复杂度压在事件/租约/发送链路上，快速得到了一个能跑的机器人。

但产品目标从“能回弹幕”升级为“像一个持续存在的人”后，原来的简化就变成了天花板：

- 没有场景，只有事件。
- 没有自我，只有 persona + memory。
- 没有注意力的取舍，只有逐事件准入。

### 3.2 缺少一个“认知领域”的明确所有权

当前包按技术/功能分：

- event
- scheduler
- brain
- memory
- collector
- sender
- web
- reasoning

但没有一个包拥有：

- 当前场景是什么
- 鱼此刻意识到什么
- 鱼自己是什么状态
- 鱼和每个人的关系是什么
- 鱼答应过什么

这些逻辑被分散在 `cmd/fishd/context.go`、`internal/brain/context.go`、`internal/memory`、`internal/presence`、`internal/viewer` 里。结果是“谁都能拼一点上下文，但没人拥有完整意识”。

### 3.3 逐事件链路导致“理解”和“表达”耦合

当前一个事件的生命周期是：

```text
event → schedule → generate → deliver → verify
```

同一个房间的事件在 schedule 阶段就因为 session lock 串行；生成也在同一个 active 槽里。结果是：

- 理解一个弹幕 = 生成一条回复。
- 没被回复的弹幕，除了进入 Recent/记忆，几乎不参与“场景理解”。
- 房间级话题、情绪、争议没有独立生命周期。

正确的拆分应该是：

```text
event → scene update（始终发生，便宜）
scene → attention（是否值得说、对谁说、说什么）
opportunity → generate（可并行，按用户/话题）
action → deliver（限流、核验、记账）
```

### 3.4 文档描述的是目标态，代码实现的是阶段态

`docs/presence.md` 是一份完整目标设计；代码是 P0 最小旁路。
这本身不一定错，但缺少“当前实现到哪一步”的显式标记，导致后续判断失真。

---

## 4. 建议保留什么，替换什么

### 4.1 保留

| 资产 | 原因 |
|---|---|
| events + 幂等 + 租约 + 状态机 | 多通道一致性的地基 |
| sender 的 plan/attempt/ack | 投递确认的正确方向 |
| scheduler 五道闸 | 限流、配额、噪音、ACL 仍然需要 |
| 隐私 Scope/查询层过滤 | 不能退回 prompt 自觉 |
| memory version/evidence/CAS | 长期记忆的正确工程基础 |
| viewer summary stable/recent | 可复用到 self narrative / room scene |
| trace/metrics/日报/面板 | 继续保留，补“为什么这样回复” |
| persona pack + eval | 人格资产，不要重写 |
| collector/sender adapters | 平台差异隔离得不错 |

### 4.2 替换/新增

| 现状 | 目标 |
|---|---|
| 内存 Presence 标签 | 持久 `self_state` + `presence` + `self_narrative` |
| 直播按用户 3 条窗口 | 房间级 `Scene` + 全局 `WorkingSet` |
| 每事件一个 Task | `ReplyOpportunity`（场景级注意力） |
| 多段 ad hoc ContextInput | 统一 `ContextSnapshot` + provider + budget manifest |
| 多套记忆各自注入 | `MemoryBrief` 统一门面 + 权威/Scope 元数据 |
| 称呼靠 YAML/7 天重复 | 即时 `alias` 绑定 + 可撤回 + 房间 Scope |
| 观众摘要只有单人 | 加 `social_observation`（房间观点分布） |
| 无主人直连 | `operator` 控制面：问答、注入、审批、暂停 |
| 上帝文件 | 按所有权拆模块（详见 §6） |

---

## 5. 目标架构增量

### 5.1 新增 `scene` / `workspace` 领域

最小模型：

```text
RoomScene
  RoomID
  Version
  AsOf
  RecentEvents[]        // 原始窗口，按时间
  Participants{}        // 当前/最近发言者
  Aliases{}             // 房间级称呼绑定
  ActiveTopics[]        // 话题、关键词、参与人
  OpenQuestions[]       // 未回答问题
  RecentSelfActions[]   // 鱼刚说过/做过什么
  SocialObservations[]  // 观点分布、争议、情绪
  Presence              // 鱼当前在做什么
```

关键：

- 所有事件先更新 Scene，**不要求生成回复**。
- Scene 是房间级、可重建、可持久化快照。
- A 的“叫我 A”是同步 alias 绑定；B 的问题在该 Scene 内立刻可见。
- “感知所有弹幕”不等于“每条都进 LLM”：Scene 更新用规则/小模型/批量聚合。

### 5.2 调度从“事件”改为“机会”

```text
Event → SceneActor（串行更新，便宜）
      → Attention（每 1-2 秒评估一次）
      → ReplyOpportunity（可能 0 条，也可能 1-2 条）
      → Worker（按用户/话题并行）
      → ActionLedger（全局串行提交）
      → Sender（房间级限流）
```

原则：

- 房间锁只保护 Scene 更新和“发言提交”，不保护 LLM 调用。
- 同用户仍可串行，避免自我插话；不同用户可并行。
- 一个话题簇只回一次，不逐条回。
- “沉默”是合法输出。

### 5.3 新增 `self` / `presence` 持久层

最小表/对象：

- `presence_interval`：online/offline/reason/source
- `self_state`：energy/mood/arousal/social_battery/engagement/stress/boredom
- `self_narrative`：最近章节、当前关注、未完成的事
- `commitment`：对谁、什么、何时、状态
- `relationship`：熟悉度、信任、好感、张力、边界
- `self_growth_log`：为什么变化，证据

自我卡由这些投影生成，不手写。

### 5.4 新增 `operator` 控制面

它不是普通私信：

- 主人问：“为什么昨天没上线？”
- 主人答：“环境压测，没性能。”
- 写 `presence_reason`，再生成公开解释。
- 主人可以审批私信/工具、暂停回复、注入临时设定、要求解释某条回复。

现有 `context_injections` 是好的种子，但只完成了单向注入；需要补双向问答、审批和审计。

### 5.5 统一 `ContextSnapshot`

建议由 `internal/context`（或 `internal/prompt`）拥有：

```text
ContextSnapshot
  SelfCard
  SceneDigest
  ParticipantCards
  PinnedFacts        // alias/boundary/commitment
  MemoryBrief
  KnowledgeBrief
  RecentTurns
  ToolEvidence
  PolicyHints
  BudgetManifest
```

Render 仍是纯函数；`cmd/fishd` 只做装配，不拼 prompt。

### 5.6 记忆统一门面

不要求立刻合并表，但要求统一读取入口：

```text
MemoryBrief
  Authority: persona > self ledger > structured facts > episodic > knowledge
  Scope: public/room/user_private/system
  Provenance: event ids / confidence / valid time
```

调用方不再分别拼 `Memory + Shared + Viewer + Soul + Injection + Conversation`；由门面决定“这轮该看到什么”。

---

## 6. 重构路线（Strangler，不大爆炸）

### R0 · 基线与行为刻画

- 保留当前全量测试基线；补充 characterization tests。
- 建立场景回放 harness：合成 A/B 交替、旁观讨论、离线两天、玩梗、事实检测、600/min。
- 标记文档/代码漂移清单；不改行为。

验收：现有测试不回归；场景 harness 可重复跑。

### R0.5 · 先止血（可与 R0 并行）

这些不是认知问题，但会直接掩盖认知改造的效果，必须先处理：

- comment dead 405/590（68.6%）：补 error_kind/stage 归因、重试策略、可重放路径。
- DB 断连无自愈：明确“进程内重连”还是“退出 + watchdog”，并做故障演练。
- kill -9 后孤儿租约默认 5 分钟：启动时主动 Recover 或缩短孤儿租约。
- dead 事件缺 error rows：保证新 dead 必须带 stage/error_kind。

验收：comment dead 率显著下降；DB 断连有明确恢复路径；重启后不出现长窗口“活着但不回”。

### R1 · Scene + Live Attention（最高优先）

- 新增 `internal/scene`，先影子运行：所有 live 事件同时写 Scene，但回复仍走旧链路。
- 对比 Scene 生成的机会与旧调度结果；只观测，不切流。
- 第二步：live 路由切到 `ReplyOpportunity`，保留旧链路 feature flag 回退。
- 修复同房间串行：Scene 更新串行，生成并行；per-user lock 保留。

验收：

- A/B 称呼场景必过（摘要器关闭也过）。
- 600/min 同房间 P50 显著下降，且不重复发送。
- 原有 1x–10x 容量不回归。

### R2 · Persistent Presence + Self + Operator

- 把 `presence` 从内存标签升级为持久 interval + reason。
- 增加 `self_state`、`self_narrative`、`commitment`、`relationship`。
- 加主人直连管线；离线 gap 由主人补原因。
- 自我卡进入 ContextSnapshot。

验收：

- “为什么没上线”回答与 presence 账本一致。
- 重启后自我状态不丢。
- 主人注入的原因可审计、可撤回。

### R3 · Context/Memory 统一

- 把 `cmd/fishd/context.go` 与 `internal/brain/context.go` 的装配规则迁到统一 `context` 模块。
- 引入 `MemoryBrief` 门面；现有表先不合并，只统一读取与权威排序。
- 把 alias/boundary/commitment 改成同步结构化写入，不再等 7 天重复。
- 观众 summary 的 stable/recent 模式复用到 self narrative。

验收：

- 同一事实在弹幕/私信一致。
- 私密内容不进入公开上下文。
- “为什么这样回复”能列出 scene/participant/memory/policy 来源。

### R4 · Social Observation + Multimodal

- 增加 `social_observation`：观点分布、争议、话题温度。
- 多模态作为 L1.5：Observation → Scene → 长期记忆；不让原始帧进 prompt。
- 看播作为只读工具/后台任务，动作进账本。

验收：

- 房间争议可见但不自动写成用户事实。
- 视觉/ASR 故障时文本降级。

### R5 · 清理与文档

- 拆 `cmd/fishd`：`app`（装配）、`runtime`（控制）、`handlers`（generate/deliver/verify）、`context`（适配）、`proactive`。
- 拆 `internal/brain/context.go`：section / render / budget / corrections。
- 拆 `internal/database/memories.go`：events / records / facts / viewer / conversation。
- 统一文档状态：目标态 vs 当前态分开写；加 ADR。

---

## 7. 前三个批次的具体建议

### Batch 1：Scene 骨架 + A/B 场景

文件：

- 新增 `internal/scene/scene.go`
- 新增 `internal/scene/actor.go`
- 新增 `internal/scene/alias.go`
- 新增测试 `internal/scene/alias_test.go`、`scene_test.go`

行为：

- 所有 live 入向事件写入 Scene。
- 检测“叫我 A/以后叫A/别叫X”等即时称呼，写入 alias 绑定。
- `Scene.Snapshot()` 提供最近事件、参与者、aliases。
- 暂不替换回复链路；只影子运行。

测试：

- A 说“叫我 A”，B 问“为什么叫他 A”，Scene 快照包含 alias 与原始事件。
- 摘要器关闭，仍能答。
- alias 撤回/改口后最新值生效。

### Batch 2：ReplyOpportunity + 取消房间级生成锁

文件：

- 新增 `internal/attention`（或 `internal/scene/attention.go`）
- 修改 scheduler：live 不再“每条事件都建 Task”，而是消费 opportunity
- 保留 per-user lock，移除/缩小 room lock

行为：

- 1-2 秒聚合窗口，按话题/用户/问题聚类。
- 一个机会可以关联多条事件；回复时引用代表事件。
- 无机会则事件进入 `observed/skipped`，不调用模型。

测试：

- 600/min 同房间不积压；P50 目标先定 <5s，后续再压。
- 不重复回复、不漏直接 @/问题。
- 与旧链路 shadow 对比，差异可解释。

### Batch 3：Persistent Presence + Owner Gap Reason

文件：

- 新增 `migrations/00xx_presence.sql`
- 新增 `internal/presence/store.go`（或 `internal/self/presence.go`）
- 新增 `internal/operator`（CLI/HTTP 控制面）
- 修改 startup：检测 gap → 写 `presence_gap` → 询问 owner

行为：

- 记录 online/offline interval、reason、source。
- owner 注入“环境压测/计划休息/故障”。
- 自我叙事生成“为什么不在”。

测试：

- 重启后 “为什么没上线” 与账本一致。
- owner 未回复时回答 unknown，不编。

---

## 8. 测试与验收补充

必须新增的场景测试：

1. **A/B 称呼**：A 让叫 A，B 问为什么，摘要器关闭也正确。
2. **旁观讨论**：房间争论 A 幽默/偏颇，只更新 social observation，不写用户事实。
3. **离线两天**：presence gap + owner reason + 自我卡。
4. **玩梗 + 事实帧**：先接梗，用户认真求证时切事实帧。
5. **事实检测**：用户说“你说你在直播”，账本核对 supported/contradicted/unknown。
6. **私信/直播隔离**：DM 内容不出现在公开上下文。
7. **重启恢复**：Scene/presence/action 可从事件重建。
8. **高负载**：600/min 同房间；P50/P99、未完成数、重复数。
9. **工具审批**：私信/外发必须确认或白名单。
10. **文档一致性**：presence/context 的当前态与目标态分开标注。

---

## 9. 不要做什么

- ❌ 不要大爆炸重写事件/发送/租约。
- ❌ 不要把“全局上下文”做成一份无限增长的 history。
- ❌ 不要继续加工具/页面/多模态，直到 Scene + Self 成立。
- ❌ 不要让主人/观众直接改写核心人格；成长走门槛与版本。
- ❌ 不要用更多 prompt 规则替代结构化状态。
- ❌ 不要把“回复率低”简单归因于模型；先看路由、dead、延迟、场景缺失。

---

## 10. 需要主人拍板

1. **直播回复延迟目标**：P50/P95 具体是多少？这决定 Scene 聚合窗口和模型档位。
2. **房间串行策略**：是否允许同一房间多用户并行生成、只串行提交/发送？
3. **人格可变性**：哪些字段可由成长改变，哪些必须人审？
4. **主人管线形态**：CLI / Web / IM 优先哪个？
5. **多模态优先级**：看播/ASR 是否在 Scene/Self 之前投入？
6. **旧链路保留期**：影子运行多久、什么指标达标后删除？

---

## 11. 最终判断

这套系统最值得保留的是它的**工程骨架**：事件、租约、状态机、发送核验、隐私、记忆版本、观测。

最需要重做的是它的**认知骨架**：

- 从“事件处理器”升级为“场景 + 自我 + 注意力”。
- 从“多段 prompt 拼装”升级为“统一上下文快照”。
- 从“逐事件回复”升级为“场景级机会”。
- 从“内存 Presence”升级为“持久自我与离线叙事”。

不建议推翻重写；建议用 Strangler，把新认知层包在旧传输层外面，先影子、再切流、最后删旧路径。
