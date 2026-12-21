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
