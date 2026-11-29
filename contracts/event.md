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

## Ingestor

通道只依赖：

```go
Ingest(ctx, Event) (AppendResult, error)
```

ingest 成功才回 ack。
