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

- **公屏显式 `@她` / 直接点名优先通道**：真实通道适配器（B 站直播/评论、QQ OneBot）与 `IsDirectMention` 严格区分显式 `@她`/直接点名提问与泛聊及指向他人的消息（平台 `AddresseeID` / `reply_to_id` / `[CQ:at,qq=...]` 精确匹配优先，禁止将 `@他人` 或第三人称提及误判为点名）。公屏显式点名走独立优先配额（`DirectBudget`），跳过 Wait-and-Yield 与 `PeerResolved`，放宽普通冷却、房间令牌桶、连发上限与轻微 `room_seq` 滚动过期（`<= DirectMaxSeqDrift`）；保留单用户恶意连 `@` 独立限流（`direct_user_rate_limit`）及严重过期拦截（超 `DirectMaxSeqDrift` 或超 `DirectMaxStaleAge` 仍命中 `optimistic_drop / stale_context`）。`Store.RecordDirect` 在 PG17 与 `inmem` 对称记录直呼发言时间与水位供泛聊感知，不受普通冷却与令牌桶阻断。私聊继续保留代价倒置（不经公屏冷却/CAPA 拦截，仅自然收尾静默）。
- **CAPA 场景软加权**：取消“无新命题/纯附和一律 SILENT”的一刀切硬规则，改为 `ParseWithContext` 场景软加权。高密刷屏公屏或刚连发后抬高门槛并对纯附和施加重惩罚；熟人倾诉（`familiar_vent`）、抛梗玩梗（`banter`）、冷场暖场（`cold_warmup`）与私聊（`private_companion`）降低门槛并允许自然短情绪共鸣；保留 10 分钟环缓冲（`Echo`）与近期确认发言防机械复读。
