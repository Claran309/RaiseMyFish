# Reasoner / Context 契约

## Reasoner

```go
type Reasoner interface {
    Generate(context.Context, Request) (Response, error)
}
```

Request 包含 system/user/model/max tokens/temperature/purpose/trace id。
Prompt 不写日志；错误只带安全 code。

## ContextSnapshot

固定包含：

```text
SelfCard
SceneDigest
ParticipantCards
PinnedFacts
MemoryBrief
KnowledgeBrief
RecentTurns
ToolEvidence
PolicyHints
BudgetManifest
Manifest
Rendered
```

- Worker 每次领取机会并开始编译时分配独立的 `ctx-<随机标识>`。同次工具二次编译追加 `-final`。通过 `Manifest.Opportunity` 查找机会。
- 快照按 ID 只写一次。保存同一 ID 时返回 `context.ErrSnapshotExists`，保留原记录。
- 初编快照保存成功后才调用回复模型。工具循环产出证据时，最终快照必须编译并保存成功，才能继续生成或提交动作。失败按原机会的预算退避重试。最终编译或保存失败分别记录 `final_context_failed` 或 `final_snapshot_save_failed`。
- Explain 按快照 ID 精确读取，历史 `ctx-<opID>` 与 `ctx-<opID>-final` 仍可查询。传入动作 ID 时使用账本记录的快照，若同时指定快照 ID，则两者必须匹配。

## Provider

```go
Section() Section
Provide(context.Context, Request) (SectionData, error)
```

- Provider 只通过端口聚合数据，不写 SQL。
- `ContextCompiler` 只做排序、预算、渲染、manifest。
- 同一通道配置和工具集的静态前缀按 Safety → Constitution（可选 L0 输入）→ Persona → Tool Schemas 渲染。工具定义来自实际启用的工具注册表。
- 渲染位置与预算独立。必需段优先，其次保障策略与本轮工具证据，先舍弃知识、陈旧原文和低分记忆。
- Persona 在直播段最多 3000 tokens，其它通道最多 6000 tokens。
- `Request` 携带 `OwnerIDs`，通过 `Request.CanReadInternalPresence()` 强制系统级内部离线原因（`PresenceInterval.ReasonText` / `self.Gap.InternalText`）的受众隔离：仅授权控制面（`operator`）与已认证的主人私聊（`dm`/`qq` 且 `Private=true` 且 `ActorID` 严格命中 `OwnerIDs`）可见；公开通道、普通私聊与后台共享（含 `system` 或空通道）一律不可见。隔离同时在查询层（`self.ScopedPresenceReader` / `CurrentPresenceFor` / `ListPresenceFor`，PG SQL 使用 `CASE WHEN` 屏蔽 `reason_text`）、Provider、工具（`presence_history`）与 `Compiler`（写入 `Snapshot.SelfCard` 前兜底脱敏）四层闭合。

## 事实帧

- 玩梗与事实检测分帧。
- 事实检测查 presence/action/event 账本。
- 返回 supported/contradicted/unknown。
- 不知道必须承认，不得编造离线经历。

## V4-M0-2 宪法预算

SectionConstitution 优先采用人格包宪法，缺省沿用静态输入。Safety 优先，完整宪法占总预算，不占 L1 局部预算。已截断或剩余预算不足时 Compile 返回错误。

## V4 沉默门控

V4 独立管道以最新受众隔离快照和已脱敏事件为输入。快照提供静态 System、动态上下文、水位、点名、他人已答证据及场景软加权信号（`SceneKind`、`HighDensitySpam`、`Familiar`、`ColdRoom`）。Fast 仅评估非点名公共候选，输出 action、proposition、silence_reason、utility_score（0–1，可选 `emotion_score` 与 `scene`）。Strong 仅在动态尾部接收要点或共鸣任务。Reconsider 最多延迟复评一次，重新取快照。Shadow 默认开启，只记录决策。主动模式只交付候选（如经 `App.SubmitSilenceDecision` 提交幂等 `action.Proposal`），仍须经过原策略、审批、账本、通道发送门控（`dmSendGuard`）与回执链路。反馈端口记录确认发言后的承接或负反馈。日志队列满时拒收并计数，关闭后拒收，关闭报告持久化错误。

### V4-M3.6 陪伴感校准（BL-01..04）

- **主动模式正规装配与唯一回复归属**：沉默门控默认保持 `ShadowMode=true`（不改写既有 V2 行为）；仅当显式配置 `Enabled=true && ShadowMode=false` 且具备 `Dispatcher` 时，正规构造路径（`prod.go`/`demo.go`）自动将 `SilenceSubmit` 接入受控提案链 `App.SubmitSilenceDecision`。主动模式仅接管公屏/群聊对话入站（`live` 与 QQ 群聊），V2 房间注意力对这部分由主动门控托管的线程跳过重复机会生成，且 `SubmitSilenceDecision` 复用与 V2 一致的回复幂等键 `reply:<thread>:<event_id>` 并经 `Dispatcher → Policy/Approval → ActionLedger → dmSendGuard → Sender` 落账回执，防止 V2 `reply:` 与 `silence:` 双发；私聊（B 站 DM / QQ 私聊）、评论区与非目标/Context-Only 事件继续保持原归属，绝不吞掉其他通道或扩大外发权限；缺失依赖（`SilenceSubmit` / `Reasoner` / `Dispatcher`）仍安全拒绝启动。
- **主动模式显式写入与承诺回执防伪（F5）**：主动沉默门控每轮生成独立 `SnapshotID`（`ctx-<随机标识>`）。仅在主动模式（`Enabled && !ShadowMode`）且命中归属公屏/群聊的真正直呼目标（`Direct=true` 且非自发/非他人目标）时，才在 Strong 生成前经可信入站端口复用 `toolruntime.ExecuteExplicit` 执行显式指令（如合法 `提醒我` 定时承诺与幂等去重）；严禁从模型输出推导写授权，严禁在 Shadow、非目标或公屏泛聊（`Direct=false`）中新增任何写入副作用。所有 `speak` 输出在 Strong 后与 `SubmitSilenceDecision` 提交前均须通过 `toolruntime.VerifyCommitmentReply(text, snapshotID, trace)` 核验本轮 `SnapshotID` 与真实内部回执（`writeTurn`），彻底杜绝无回执/伪造回执成功声明与代主人承诺。
- **直播主动接话运行时准入与水位防积压（F6）**：主动沉默门控严格继承 V2 `LiveDirectOnly` 与 `LiveRoomProactive` 运行时开关及防补发水位，明确区分直播真正直呼（`Direct=true`，保留 `AddresseeID`/`ReplyToEventID`）与直播主动接话/普通泛聊（`Direct=false`，必须保持 `AddresseeID=""` 与 `ReplyToEventID=""` 并写入携带原始事件触发时间的 `action.LiveRoomReplyMetadata`）。直播主动接话在生成前、生成中切换后（提交前）、`SubmitSilenceDecision` 及最终发送门控（`dmSendGuard` / `makeLiveProactiveActionCheck`）均受 `LiveRoomProactive` 开关与启动/重新启用水位约束，禁止关闭期间或重启前旧积压借重启或重新开启放行；关闭主动接话时直播泛聊零发送，真正直呼仍正常回复。
- **公屏显式 `@她` / 直接点名优先通道与同房真实水位**：`app/silence_gate.go` 按通道可信配置解析自身账号（优先通道专属 `Channels.QQ/Live/Comment/DM.SelfID`，仅在通道未单独配置时回退 `Identity.SelfID`，避免跨通道账号混用或误判他人）。真实通道适配器与 `IsDirectMention` 严格限定为可信平台目标（显式他人优先否决）、显式 `@`、明确呼格或直接问句，禁止将昵称加普通时间词/动词的第三人称陈述（如「魔鱼今天又迟到了」「魔鱼刚才说得对」「魔鱼喜欢吃什么我也不知道」）误判为点名。公屏显式点名走独立优先配额（`DirectBudget`），跳过 Wait-and-Yield 与 `PeerResolved`，放宽普通冷却、房间令牌桶、连发上限；过期校验使用**同房真实水位/计数**（`TriggerRoomSeq` / `RoomSeq`，不受跨房全局 `event_log.seq` 干扰）贯通「入队 → 首次评估 → 生成提交」全阶段，容忍同房轻微滚动（`<= DirectMaxSeqDrift`），对同房严重滚动（`> DirectMaxSeqDrift`）、水位倒退或超 `DirectMaxStaleAge` 仍命中 `optimistic_drop / stale_context`；保留单用户恶意连 `@` 独立限流（`direct_user_rate_limit`）。`Store.RecordDirect` 在 PG17 与 `inmem` 对称记录直呼发言时间与水位供泛聊感知，不受普通冷却与令牌桶阻断。私聊继续保留代价倒置（不经公屏冷却/CAPA 拦截，仅自然收尾静默）。
- **CAPA 场景软加权**：取消“无新命题/纯附和一律 SILENT”的一刀切硬规则，改为 `ParseWithContext` 场景软加权。高密刷屏公屏或刚连发后抬高门槛并对纯附和施加重惩罚（客观信号压倒模型自报场景）；熟人倾诉（`familiar_vent`）、抛梗玩梗（`banter`）、冷场暖场（`cold_warmup`）与私聊（`private_companion`）降低门槛并允许自然短情绪共鸣，且 Fast 生效的陪伴场景（经 `EffectiveCAPAContext` 计算，绝不覆盖高密刷屏或刚连发）贯穿 Strong 后置空话检查；保留 10 分钟环缓冲（`Echo`）与近期确认发言防机械复读。

### V4-M4.6 投递可靠化、未发送原因码与承诺护栏校准

- **直播弹幕长度平滑适配（消除公屏定向 `@mention` 超长误丢弃）**：
  - Worker 在 `ChannelLive` 场景下提示模型控制字数，并通过 `fitLiveReply` 按「句末标点（`。！？!?`）→ 分句/停顿或柔尾边界（`～~…，,；;、：:— `）→ 有界省略号裁剪（`MaxLiveRunes`）」平滑适配超长有效回复，不再将无句末标点的合法长句误判为 `empty_reply` 静默丢入重试；真正空输出（`empty_reply`）与非法控制字符/全引号清空（`invalid_reply_text`）保持明确区分。
  - 主动沉默门控（`internal/runtime/silence`）在直播对话场景同样执行安全长度适配，防止合法长回复在下游策略层被 `live_too_long` 误拒；保留 `OutputTruncated`（`live_reply_truncated`）、安全/禁用词、审批、冷却、幂等与主动沉默全部真实边界。
- **全链路结构化未发送原因码与脱敏可观测**：
  - `attention.Evaluate` 输出可选结构化 `Skips`（如 `actor_cooldown`、`max_opportunities_reached`、`overloaded_low_salience`、`live_optional_expired`、`low_question_score`、`before_auto_reply_since`、`stale_dm`）。
  - `room.Manager` 与 `worker.Pool` 在每次未进入已确认发送（`StatusAcked`）的路径上，必须将安全原因码写入机会 `LastError`（含 `StatusDead`/`StatusRejected`/`StatusUnknown` 终态与 `StatusWaitingApproval` 策略码），并通过 `obs.Metrics.RecordNonDelivery` 记录脱敏聚合计数（`non_delivery_reasons`）与有界最近记录（`recent_non_deliveries`，仅含 `stage`/`reason`/`channel`/`action_id`/`at`，严禁包含消息正文、模型原文、用户名或任何 PII）。未发送日志、最近事件与最新重试、死亡摘要和非直播过期摘要均省略线程和机会标识，因为机会 ID 也会内嵌会话双方账号。
  - 运维面板同步暴露未发送原因观测：`/api/status` 与 `/api/overview` 在 `retry_dead` 与 `metrics` 中提供 `non_delivery_reasons`、`recent_non_deliveries` 及最近重试/死信/过期机会原因码，`/metrics` 导出 `fish_non_delivery_total{reason=...}`，概览页展示未发送原因分布。
- **`VerifyCommitmentReply` 工具动作精确护栏**：
  - 代他人承诺护栏保持最高优先级且独立于本轮工具回执校验（命中即返回 `"我不能替别人作出承诺。"`）。
  - 无本轮 `create_commitment` 真实内部写回执（`writeTurn == turn`）时，仅对声称已设置/创建/安排定时提醒、日程、闹钟、待办等工具动作或到期准时提醒承诺的回复执行硬回退；放行日常社交口头约定、暗号与玩梗表达（如设个暗号、记下梗、咱俩私下玩）。

### V4-M4.9 私聊主回复保真

- Worker 对 B 站私信与 QQ 私聊，在直接生成、降级与工具循环的本轮任务中标明一对一私聊，绑定当前触发消息。此标记不改变历史访问权限。
- 合规私聊主回复（含工具终答和多消息合并）不再请求 reflection，避免截短的上下文摘要覆盖本轮回答。仍检查截断、超长、空文本、NUL 与工具承诺，并经原策略、审批、账本和回执流程。直播与评论保留原反思条件。QQ 群不因渠道或合并消息触发反思，仅保留工具证据和长文复核。
- Worker 只去掉明确包裹整句的一层成对引号，保留句首、句尾及多段引文。

### V4-M4.7 私聊预算与截断防线、结构化任务关闭 thinking

- **私聊（B 站私信 `dm` 与 QQ 私聊）输出预算提升与截断禁交付**：
  - 公屏/直播等既有 `max_tokens`（默认 `300`）、`MaxLiveRunes`（默认 `40`）与 `live_reply_truncated` 边界保持不变；私聊回复（B 站 `ChannelDM` 及 QQ 私聊，覆盖直接/降级 Fast、工具循环 `native`/`JSON ReAct`/`fallback` 及 `silence.Gate` 私聊路径）独立使用更高输出预算（默认 `private_max_tokens = 1024`，且不低于 `[llm].max_tokens`）。
  - 私聊生成或工具终答在提交前规范化，超过 `MaxDeepRunes`（默认 500 字）即按 `private_reply_truncated` 拒收，即使返回 `stop` 也禁止硬切。凡命中 `reasoner.OutputTruncated`（`finish_reason="length"|"max_tokens"` 或无原因满额消耗 `max_tokens`）的私聊生成与工具终答，一律阻断交付（Worker 记录脱敏原因码 `private_reply_truncated`，首次尝试按既有机制重试、后续失败落终态；`silence.Gate` 私聊命中截断返回 `stay_silent` / `private_reply_truncated` 不发声）。
- **结构化 JSON 任务默认显式关闭 thinking（可配置）**：
  - `llm.OpenAI` 对结构化 JSON 任务（`gate_fast`、`tool_react` 等）支持可配置 `structured_thinking`（默认 `auto`，可选 `disabled`/`enabled`/`omit`）：`auto` 仅对支持的 DeepSeek / OpenAI 兼容接口发送 `"thinking":{"type":"disabled"}`，避免不支持该字段的接口收到未知参数。

### R1 回合与会话边界

- QQ 群的普通未点名问句不产生回复。关闭门控或影子模式由 Attention 独占机会生成，主动模式只由 Silence Gate 处理，非直呼群问句在模型评估前静默。直接回复、@ 与称呼由可信入站目标及点名识别判定，沿用同一回复幂等键。
- 入站持有用户锁及租约，TurnRuntime 只产出受检草稿，出站独占提案及回执。原生工具只随有序 tools 数组发送。assistant_attempt 只记审计库中的机会与原因，不进入 event_log 或历史。
- 会话压缩按线程合并后台请求。event.Query.HistoryAudience 在仓储层限定通道、线程、可见范围与私聊双方，按序仅取消息与已发送动作。压缩只追加快照，摘要、侧向约束与原文分开，连续三次释放不足两成停止自动压缩。工具产物的范围从运行时 Scope 解析，私聊每次核验账号授权。
