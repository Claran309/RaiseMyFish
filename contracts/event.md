# Event 契约

## Event

```go
type Event struct {
    ID, DedupeKey, Source string
    Channel Channel
    ThreadID string
    ActorID, ActorName, AddresseeID, ReplyTo string
    Kind Kind
    Text string
    Scope Scope
    Salience float64
    Tags []string
    Payload json.RawMessage
    OccurredAt, ReceivedAt time.Time
}
```

约束：

- `ThreadID` 必须非空且全局稳定。
- `DedupeKey` 全局唯一；空时由适配器生成。
- `Text`/`Payload` 可能含隐私，禁止直接写日志。
- `OccurredAt` 是平台时间；`ReceivedAt` 是进程收到时间。

## Scope

```text
public / room / user_private / system
```

`Audience`：

```go
type Audience struct {
    Channel Channel
    ThreadID string
    ActorID string
    Private bool
}
```

`event.Visible` 只是纯函数二次检查；repository SQL 必须执行同样的过滤。

## EventLog

```go
Append(ctx, Event) (AppendResult, error)
Get(ctx, id) (Event, error)
List(ctx, Query) ([]Event, error)
LastSeq(ctx) (int64, error)
ThreadIDs(ctx, limit) ([]string, error)
```

`Append`：

- 按 `dedupe_key` 幂等；
- 分配全局递增 `seq`；
- 重复写入返回原事件且 `Inserted=false`；
- 只有 `Inserted=true` 才可以推进采集游标。
- `List` 按序号升序返回，`AfterSeq` 为排他下界，`ThroughSeq` 为包含上界。同一线程的追加须在分配序号前串行化，使已可见的序号之前不存在仍未提交的同线程事件。

## Ingestor

通道只依赖：

```go
Ingest(ctx, Event) (AppendResult, error)
```

ingest 成功才回 ack。

正常投递、审批和恢复都从账本中的已确认动作生成经历事件。去重键为 `action-acked:<action id>`，来源为 `action_ledger`，发生时间取持久化的回执时间。动作保留账本身份、线程、接收者和被回复事件，私信与 QQ 使用 `user_private`，直播与评论使用 `room`。

## 场景与投影提交

- 事件日志先落盘。场景通知携带该线程的消费上界，actor 从已提交的 `LastSeq` 分页读取并按序投影。重复追加或通知可重新唤醒消费，已提交的事件幂等跳过。
- `CommitProjection` 以场景版本做并发比较，在一次提交内发布场景与结构化事实、自我状态、事实记忆和精确线程关系增量。失败保留原水位。自我状态用事件接收时间计算新鲜度和衰减，跨线程状态转移按共享状态行的锁顺序串行。
- 入站回复账本是需登记事件的场景投影前置条件，仅历史标签只描述回复资格。等待账本时保留线程水位，账本落盘后的通知可继续推进。超出 14 天补录窗的待投影前缀按原有账本证据补录，缺少自动回复确认的事件进入待核对并在场景中按历史处理。
- 启动预热固定日志上界，优先恢复活跃场景，再按页补齐其余积压。投影失败有限退避重试，耗尽后向启动方返回错误。接收在线通知的 actor 保留至常规空闲回收。已有快照水位作为历史起点。
- 全局关系回退只用于同一人物的展示读取。互动写入按事件的线程和人物精确增量，摘要写入按显式线程和人物更新摘要字段。私聊摘要只写所属线程。

## V4 四域与后台队列

PostgreSQL 的 QueuedLog.AppendQueued 在同一事务中追加事实并对新事件调用 Enqueue，任一步失败均回滚。既有 V2 Append 不隐式启动影子消费。

- Domain 为 conversation（兼容空值）、account、system、environment。Severity 取 1–3，对话默认 2，其他默认 1。Kind 保持独立。CoalesceKey、WindowSeconds、AfterSeconds 描述折叠。RawPayload 只允许 system 后台审计，事件日志只保留投影，PublicSummary 由 Kind 和有界整数 Delta 重新生成。未知非对话类型拒绝公开。原始载荷不参与 JSON 序列化。
- V4 显式入口 Enqueue 按 DedupeKey 幂等。房间、主人、可见范围、域、类型、聚合键和参数共同隔离窗口。以入队时间对齐固定窗，防抖最长一分钟，私聊消息最长十秒。Claim 租约到期可接管，Finish 必须匹配租约令牌。消费至少一次，后续提案沿用稳定事件键去重。
- 后台队列、冷却和审计均不授予 companion_app 直接访问权。受众读取仍走 WithScopedTx。通知只携带短事件 ID，禁止把原文、账号或凭据编码进 ID。

## V4-M3.5 自身与时间感知一等公民事件与双游标隔离

- 新增 15 类一等公民事件类型（与既有 M3 事件类型并存、100% 向后兼容）：
  - `system`：`system.restart_recovered`、`system.channel_disconnected`、`system.channel_reconnected`、`system.routing_degraded`、`system.routing_recovered`、`system.capability_changed`；
  - `environment`：`environment.time_segment_changed`、`environment.new_day_started`、`environment.channel_idle_milestone`；
  - `account`（M3.5-2）：`account.profile_changed`、`account.follower_delta_summary`、`account.live_started`、`account.live_ended`、`account.risk_control_triggered`、`account.auth_expired`。
- **Sanitized Projector 闭集白名单**：全部 M3.5 事件经 `Event.Normalize` 重新生成 `PublicSummary` 并清空 `RawPayload`/`Payload`/`Tags`；`system.capability_changed` 与 `account.profile_changed` 仅允许封闭白名单标签，任意内部 Go 包名/路由/供应商名/URL/HTTP 码/USD 成本/堆栈/Cookie/Token 一律丢弃并受 `ValidatePublicSummary` 二次阻断；重复 `Normalize`（如 Outbox Claim 复验）保持幂等且不可伪造。时间段闭集编码保留既有 `morning(1)/早上`（06:00–11:59）、`noon(2)/中午`（12:00–13:59）、`evening(3)/傍晚`（18:00–19:59）、`late_night(4)/深夜`（23:00–05:59）向后兼容，并扩展 `afternoon(5)/下午`（14:00–17:59）与 `night(6)/晚上`（20:00–22:59），由 `SegmentForLocalTime` 统一映射。
- **默认 Context-Only 红线**：`IsContextOnlySelfKind` 标记的 M3.5 事件在 `event_outbox` 中初始 `status='done'` 且在 `silence.Gate.Evaluate` 中强制命中 `stay_silent(context_only)`，绝不绕过沉默门控主动向公屏或私聊发言。
- **Outbox 多域双游标隔离（`SelfQueue` / `DomainQueue`）**：`0021` 在 `event_outbox` 上增设 `self_status` / `self_lease_token` / `self_lease_until` 独立游标列（升级时对存量 `conversation` 及 `done`/`dead` 行回填 `self_status='skipped'`）；`conversation` 初始 `self_status='skipped'`，`SelfExperienceIngestor` 通过 `ClaimSelf` / `FinishSelf` / `NextDueSelf` 仅消费 `Domain IN ('system','account','environment')`，与 `silence.Gate` 的 `status` 游标物理隔离，互不抢占、互不干扰且不丢消息。PostgreSQL 侧 `event_log`、`event_outbox` 与 `self_state_snapshot` 读写统一遵循 `WithSimNow` / `rmf_now()` 虚拟时钟链。`Batch.Merge` 合并时完整保留首事件 `(ID, DedupeKey, Seq)` 身份对齐 `event_log`；非对话事件追加时不得覆盖既有会话 `thread.private` / `kind` / `peer_id` 属性。
