# 最终审计：从“接线完成”到“可验收的全局陪伴体”

> **2026-11-27 硬化结果**：本文列出的 4 个 P0 与关键 P1 已完成代码修复、
> 定向测试与 `_refactor` PostgreSQL 连续两次验收。当前仓库状态可标为
> **“最终硬化验收通过（本地闭环）”**，但仍不是“真实平台已完成联调”。
>
> 已修复证据：
>
> - P0-1：机会 `retry_wait/dead/rejected`、动作 `retry_wait/unknown/dead`、
>   先持久化再提交、`Dispatcher.Resume`、崩溃/未知结果安全核验；
> - P0-2：watch 默认主动开启、后台 supervisor、视觉/音频分路、工具级超时、
>   7.2 秒慢速 fake recorder、失败退避与 WatchStatus；
> - P0-3：Episode 真实 `source_event_ids`、逐事件 `memory_evidence`、质量门与预算；
> - P0-4/P1-1/P1-2：主体级公开记忆、跨通道 viewer/relationship/alias、
>   trigger 固定段、native assistant/tool 消息回环与 JSON fallback。
>
> 复核入口：`docs/design/final-hardening-report.md`、`docs/testing.md`。
> 仍未验证：真实 B站/QQ、真实视觉/ASR/搜索、真实旧生产库迁移、真实平台 SLA。
>
> **2026-11-27 补充**：`stream_id`/`thread_id` 映射、open 恢复、默认 ASR、
> 审批/Reject/Resume 机会收口、DM 动作 scope、私密 alias 优先级与 Episode/claim
> 预算已补上并有定向测试；真实环境仍未验证。

> 审计对象：`D:\CodeStudy\RaiseMyFish` 当前工作区（含未提交重构）
> 审计方式：代码路径核对 + 定向测试 + PostgreSQL 集成测试
> 结论：上一轮里程碑确实完成了大量“接线”，但还不能称为功能验收完成。当前仍有 4 个 P0 级语义断点，以及若干会破坏“同一条鱼、全局态、活人感”的 P1 问题。

## 1. 独立核验结果

### 1.1 已通过

```text
gofmt -l .                         无输出
go vet ./...                       PASS
go build ./...                     PASS
go test ./internal/core/...        PASS
go test ./internal/runtime/...     PASS
go test ./internal/adapters/...    PASS
go test ./internal/app/...         PASS
go test ./internal/operator/...    PASS
go test ./internal/web/...         PASS
go test -race ./internal/core/... ./internal/runtime/...   PASS
```

PostgreSQL 集成测试（`FISH_REFACTOR_DSN` 指向本地 `_refactor` 库）：

```text
TestPostgresEventSceneSelfActionMemory                 PASS
TestPostgresAppEndToEnd                                PASS
TestPostgresRestartDoesNotResend                       PASS
TestPostgresRunStartupWarmRestoresScene                PASS
TestPostgresViewerMemoryExtractAndContextInjection     PASS
```

已验证成立的部分：

- 普通直呼、非问句直呼会进入 `Scene.Mention` 并产生 `mustReply` 机会。
- 动态观众档案、观众事实、DM/公开 scope 已有基础实现。
- `memory.extract` 已存在，偏好/事实/claim 有基本质量门和去重。
- 摘要已能通过 `MemoryBrief.Summaries` 回注下一次上下文。
- `SelfCard.Gap` 已按公开/私密 scope 区分。
- 工具循环和 `ToolEvidence` 已有接线；复杂路由会尝试工具。
- 看播/感知有端口和 fake 测试。

### 1.2 不能作为独立验收证据

- 截图中的 `golangci-lint v2.15.0: 0 issues`：本机当前找不到 `golangci-lint`，本次无法独立复核。
- 截图中的真实 `fishd` `/healthz`、`/readyz`、`/api/overview`、`/metrics` 冒烟：本次没有重新启动真实进程，不能把截图当作独立证据。
- 真实 B站/QQ 外发、真实视频流、真实视觉模型、真实 ASR、真实搜索源仍未联调。
- 旧库 `import-legacy` 仍只有 synthetic dry-run；没有真实旧生产 DSN 的迁移证据。

## 2. P0：会让产品直接“失手”的问题

### P0-1 一次瞬时失败会让一条消息永久沉默

证据：

- `internal/adapters/postgres/attention.go` 的 `EventIDs()` 查询所有
  `reply_opportunity_event`，不按 opportunity 状态过滤。
- `internal/adapters/inmem/attention.go` 同样把所有进入过机会的事件视为“已处理”。
- `internal/runtime/worker/worker.go` 在上下文失败、快照保存失败、模型失败、空回复、
  动作失败和 panic 时，把机会标为 `dropped`。
- `internal/runtime/room/room.go` 把 `EventIDs()` 作为 `ExistingEventIDs`，
  `internal/core/attention/attention.go` 会跳过这些事件。
- `internal/core/action/action.go` 中 `StatusFailed` 是终态；发送失败没有重试/死信升级。

后果：

- 一次临时 LLM 超时、一次数据库写失败、一次发送网络错误，就可能让用户永远收不到回复。
- `@鱼` 虽然能产生 `mustReply`，但并不能保证“最终送达”；失败机会仍会静默消失。
- 发送已经成功、只差回执/记账的边界情况没有可靠的幂等恢复路径。

这不是“容量问题”，而是**回复生命周期状态机不完整**。

必须修复：

- 机会状态拆成可重试失败、等待重试、已完成、死信/人工处理，不允许 `dropped` 吞掉事件。
- `ExistingEventIDs` 只阻止已经完成或明确进入死信的机会；可重试机会必须能再次评估。
- 生成失败、上下文失败、发送失败分别分类；有上限、退避、错误码和 dead 记录。
- 动作账本支持安全重试；发送结果未知时先核验，不能盲目重投。
- 发送成功与机会完成之间要有幂等收口，避免“发了但记不上账”导致下一次重发。

### P0-2 当前“看播/ASR”默认关闭，而且真实链路会被 6 秒超时切断

证据：

- `config/fishd.example.toml` 的 `[watch] enabled = false`，这是默认状态。
- `internal/app/prod.go` 只在启动时构造 `perception.Source`；没有后台主动观察循环。
- `internal/core/perception` 的 `SaveObservation` 生产者只有
  `internal/app/tools.go` 里的 `watch_stream` / `transcribe_audio`。
- `internal/runtime/toolruntime/toolruntime.go` 对每个工具固定使用 `6s` 超时。
- `internal/watch/pipeline.go` 默认录制 `seconds = 12`，视觉超时默认 30s，ASR 超时默认 30s。
- `watch_stream` 和 `transcribe_audio` 当前共用同一个完整 pipeline：都会录制、抽帧、视觉、抽音频、ASR。
- `internal/config/config.go` 在 `watch.enabled=true` 时强制要求 `vision_model` 和
  `asr_endpoint` 都非空，因此不能做“视觉-only”。

后果：

- 不启用 `[watch]` 时，系统确实不会主动看直播或听 ASR。
- 启用后，普通工具调用通常先卡在 12 秒录制，而工具运行时只有 6 秒，几乎必然被取消。
- 15 秒的整个工具循环上限也覆盖不了“12 秒录制 + 视觉 + ASR”。
- 没有后台观察，模型不调用工具时 `Perception` 里永远没有新东西。
- ASR 服务没启动时，启用 watch 可能在装配阶段直接失败，而不是视觉降级。

现有 fake 测试只使用瞬时 fake source，所以全绿并不代表真实录制链路可用。

必须修复：

- 看播采用独立超时，或改成异步感知任务；工具只读最近观察，不能用一个 6 秒常量套所有工具。
- `watch_stream` 与 `transcribe_audio` 语义拆开：一个看画面，一个只听音频。
- 增加后台观察调度、节流、预算、失败退避和观察 TTL。
- ASR 可选；视觉/ASR 任一失败都应降级为文本回复，不伪造“看到了/听到了”。
- 用会阻塞 7–15 秒的 fake recorder 写测试，专门证明不会被 6 秒误杀。

### P0-3 Episode 记忆没有事件级来源，且内容质量偏低

证据：

- `internal/core/memory/extract.go` 的 `ExtractEpisodes()` 把
  `SourceEventID` 设为合成的 `thread|hour`。
- `internal/app/memory_extract.go` 对含 `|` 的来源不写 `source_event_ids`。
- 因此 episode 写入 `memory_item` 后没有 `memory_evidence`，无法回溯到具体事件。
- Episode 内容是“本时段 N 条可见消息，M 位参与者”的统计句，不是可供回忆的情景摘要。
- Episode 调用 `persistExtraction(..., nil)`，不受偏好/事实同一套预算限制。

后果：

- 记忆看起来“有条目”，但无法审计“这句话从哪来”。
- 低信息量的统计句会占据长期记忆，和用户之前抱怨的“杂项长期记忆”属于同类问题。
- 后续如果做语义召回，会召回大量没有情境价值的条目。

必须修复：

- Episode 候选携带真实 `SourceEventIDs []string`，落 `memory_evidence`，可回溯原事件。
- Episode 必须有价值门：足够的信息量、参与者变化、话题/冲突/承诺/情绪显著事件。
- Episode 也要纳入每用户/主题预算、去重、衰减和归档。
- 区分“事件摘要”和“统计计数”；计数最多作为元数据，不能冒充情景记忆。

### P0-4 “全局态”目前仍是“线程态”

证据：

- `memory_item` 写入时使用事件的 `ThreadID`；PostgreSQL 检索要求
  `thread_id = '' OR thread_id = 当前线程`。
- `viewer_profile` 和 `relationship` 也按 `thread_id` 存储。
- `alias_binding` 的查询和 `self.ActiveFor` 都按 `ThreadID` 精确匹配。
- 因此直播里形成的公开偏好、称呼、关系，不会自动进入评论或私信；评论里的事实也不会进入直播。

后果：

- 用户看到的不是“同一条鱼”，而是“每条通道各自记住一点的鱼”。
- 观众在直播里说“以后叫我叉叉”，到了私信可能又变回陌生人。
- 观众在评论里说过“我喜欢猫”，直播里问“我喜欢什么”可能完全查不到。

这不要求把私密内容全局化。正确边界应是：

- 公开/房间可见的主体事实可以跨公开通道；
- 私密事实仍然只在对应 peer 的私密 scope 中；
- 当前线程的 episode 可以只在本线程召回。

必须修复：

- 给长期记忆增加主体级/全局可见维度，区分“主体卡事实”和“线程情景”。
- viewer profile、relationship、alias 至少要有明确的 scope 语义，不能默认全部按 thread 隔离。
- 检索时合并“主体级公开记忆 + 当前线程情景 + 当前私密 scope”，而不是只查当前 thread。
- 补一条跨 live/comment/DM 的端到端测试，证明同一条鱼能认人但不会泄漏私密内容。

## 3. P1：会显著降低智能感或可运维性

### P1-1 多用户同时提问时，工具循环拿错“当前问题”

`internal/runtime/worker/worker.go` 把 `latestWorkerText(sc, selfID)` 作为工具循环的
`Question`；它取的是整个 `Scene.Recent` 的最后一条非自己消息，不是当前
`Opportunity.EventIDs` 对应的消息。

当 A、B 在同一 tick 各自产生机会时，两份 worker 拿到同一个 scene 快照。
A 的工具循环可能拿 B 的问题去查记忆/看播。普通回复上下文虽然包含最近原文，
但没有一个强制的“本轮触发消息”段，也可能答偏。

修复方向：

- 机会保存 `TriggerText` 或完整的触发事件投影。
- 上下文固定增加“本轮触发”段，明确当前要回应用户/事件/合并范围。
- `useTools`、工具默认查询、`Question` 全部从当前机会解析，不能从 scene 猜。
- 用 A/B 交错消息测试 A 的回复不会回答 B 的问题。

### P1-2 原生工具调用没有真正的多轮协议回环

`internal/adapters/llm/openai.go` 的 `GenerateTools()` 每次只发送
system + user + 扁平化的 observations；没有把上一轮 assistant 的 `tool_calls`
和 tool 的 `tool_call_id` 原样放回消息数组，而且只消费第一个 tool call。

后果：

- 对真实 OpenAI-compatible 供应商，工具调用可能被当成普通文本或被忽略。
- 并行工具调用、工具失败重试、工具调用参数校验都无法可靠闭环。
- 现有测试主要覆盖 fake JSON ReAct，不能证明真实 native tool calling 可用。

修复方向：

- 扩展 reasoner 协议，保存 tool call id、assistant tool_calls、tool result message。
- 支持一轮多个 tool calls，并在下一轮按 `tool_call_id` 回填。
- provider 不支持时明确降级 JSON ReAct，而不是假装 native。
- 用 httptest 断言第二次请求真的包含上一轮 tool_calls 和 tool 结果。

### P1-3 发送恢复只在代码里存在，启动时没有调用

`action.Dispatcher.Resume()` 和 PostgreSQL `ActionStore.Resume()` 已实现，
但生产装配/启动流程没有调用它。进程在 `sending` 状态崩溃后，动作可能永远停在
`sending`，除非下一次相同幂等键的提案恰好再次触发。

修复方向：

- App 启动时执行一次 `Dispatcher.Resume`。
- 对 `sending`、`unknown`、`failed` 的动作分别定义核验/重试/死信策略。
- 补重启测试：平台已接受但回执未写入时，重启只能核验，不能重复发送。

### P1-4 旧记忆导入与质量门还不能证明“真实迁移可用”

- 当前报告明确是 synthetic fixture，没有真实旧库 DSN 的导入统计。
- 旧 `memory_records`、viewer summary、实体/关系的真实字段覆盖仍需抽样验收。
- 新规则仍会把“我喜欢猫”和“我喜欢猫啊”当成两个不同内容；episode 仍可能产生低价值条目。
- claim 虽然不写结构化事实，但仍可能以 episode authority 进入召回，需要在注入层明确标注“未核实”。

修复方向：

- 在真实旧库只读副本上跑 dry-run，输出导入/跳过/冲突/隔离样本。
- 迁移前后做质量抽样：稳定偏好、关系、承诺优先；一次性玩笑、无证据推断不进入长期事实。
- 对 claim、episode、summary 做不同的召回策略和可见标签。
- 没有真实 DSN 时必须标记“未验收”，不能再用 synthetic 报告代替迁移完成。

### P1-5 结构化 @/回复目标仍未完全统一

- 直播的 `AddresseeID` 主要来自文本分类和 `reply_to_name`，不是所有平台结构化 mention。
- 评论的 `mapCommentEvent` 只用文本分类，没有把评论 `root/parent` 等结构化回复目标映射到 `AddresseeID`。
- 私信的 `AddresseeID` 使用 session，能满足当前实现，但需要和真实平台字段对齐。

这会让“直接 @ 必回”在部分真实消息形态下失效。应优先使用平台结构化字段，文本分类只做 fallback。

## 4. 改之前与改之后：功能与链路

这里的“改之前”指旧系统，“当前”指这次重构已经落地的状态，“目标”指下一轮单 Goal 完成后应达到的状态。

| 维度 | 旧系统 | 当前 | 目标 |
|---|---|---|---|
| 事件处理 | 一条事件一次尝试，失败容易丢 | Scene → Attention → Opportunity，骨架正确 | Opportunity 有完整重试/死信/完成状态，不静默丢 |
| 并发 | 同房间串行，慢回复拖全局 | 场景 actor + worker pool | 保留并发，同时按机会绑定触发消息 |
| 上下文 | 单次 prompt 拼接，包含较多旧模块 | 固定段 ContextSnapshot | 增加“本轮触发”段，关键事实被动注入 |
| ReAct | 默认多步工具 | 复杂路由有工具循环，简单短句单步 | native 多轮 tool protocol + JSON fallback，均可审计 |
| 记忆 | events + records + viewer + summary | memory_item + evidence + summary | 主体级公开记忆 + 线程情景 + 私密 scope 分层 |
| 观众档案 | viewer profile/summary | profile 基础恢复 | 跨公开通道认人，DM 私有档案不泄漏 |
| 看播/ASR | 旧 proactive 大循环 | 仅工具按需触发，默认关闭，6s 超时 | 后台异步观察 + 独立视觉/音频工具 + 降级 |
| 发送 | sender + verify + send_log | ActionLedger + receipt，只有 acked 算说过 | 失败可恢复、未知结果只核验、重启可续跑 |
| 自我状态 | 主要是进程内状态 | presence gap + self narrative | gap、动作、承诺、关系稳定进入自我卡 |
| 可观测性 | 旧 trace/日志 | manifest + explain + metrics | retry/dead/watch 超时都可见，面板同步 |
| 多通道一致性 | 各自 bot 化风险 | 统一入口，但 thread 隔离过强 | 公开主体事实跨通道，私密内容严格隔离 |

## 5. 改进后的使用体感

### 5.1 直播

- 以前：一条慢回复会把整个房间拖住；或者普通 `@鱼 你好` 不回复。
- 当前：直呼能产生机会，复杂问题能走工具，但一次临时失败可能永久沉默；看播几乎不可用。
- 目标：直呼必须最终送达；高并发下仍能说“这是 A 的问题”，不会把 B 的弹幕当成当前任务。

### 5.2 私信

- 以前：只记得当前会话，或者把私信内容混进公开上下文。
- 当前：profile、关系、私密 scope 已有基础，但跨通道身份弱。
- 目标：私信能认人、能接上公开场合的共同记忆；私密内容绝不进入直播/评论。

### 5.3 看播

- 以前：可能主动看，但旧 proactive 循环臃肿。
- 当前：默认关闭；启用后工具超时与录制时长不匹配；没有新观察时上下文看不到画面/声音。
- 目标：鱼能在不阻塞弹幕的前提下定时看一眼、听一段；观察以摘要进入上下文，详细内容按需查。

### 5.4 记忆与人格

- 以前：容易把触发词、玩笑、一次性发言写成长期事实。
- 当前：有质量门，但 episode 无来源、跨通道隔离、claim 仍可能污染召回。
- 目标：稳定偏好/关系/承诺优先，episode 可追溯，低价值内容衰减/归档，不把“统计句”当记忆。

## 6. 最终判定

当前版本可以验收为：

> 新认知核心、统一上下文、场景/机会/动作账本、基础工具循环和旧数据导入工具已经成形；
> 但“失败后仍能回复”“真实看播/ASR”“跨通道同一条鱼”“Episode 可追溯”还没有达到产品验收标准。

下一轮应只做一次**单 Goal 硬化**，不要继续分散加功能。优先顺序必须是：

1. 回复生命周期与发送幂等（P0-1）。
2. 看播/ASR 独立超时与异步观察（P0-2）。
3. 触发消息绑定与跨通道主体记忆（P0-4、P1-1）。
4. Episode provenance 与记忆质量（P0-3、P1-4）。
5. native tool calling 协议回环（P1-2）。
6. 真实迁移/真实平台的“未验证”收口。
