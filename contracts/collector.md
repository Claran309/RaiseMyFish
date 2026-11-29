# Channel / Collector 契约

## Channel

```go
type Channel interface {
    Name() event.Channel
    Start(context.Context, event.Ingestor) error
    Send(context.Context, action.Action) (action.Receipt, error)
    Verify(context.Context, action.Action) (action.Receipt, error)
    Health() channel.Health
    Close() error
}
```

## 入站

- 适配器把平台 DTO 折叠成 `core/event.Event`。
- `ingestor.Ingest` 返回成功后才回平台 ack / 推进游标。
- ack 失败或 ingestor 失败时，不得提交水位。
- 重启可以重复拉到同一消息，依赖 `dedupe_key` 幂等。
- 事件正文、cookie/token 不写日志。

## 游标

- 直播无持久游标，依赖消息幂等。
- DM/评论的临时游标文件只是效率缓存；事件日志是真相。
- 游标丢失最多导致重复拉取，不得导致丢事件。
- 任何平台错误分类不得包含响应正文或凭据。

## Health

```go
type Health struct {
    OK, Running, Offline bool
    LastEventAt time.Time
    LastError string
    Reconnects int
}
```

`LastError` 只放安全错误码/固定文案。

## 当前适配器

- `adapters/bilibili`：live / comment / DM。
- `adapters/qq`：OneBot 11。
- `adapters/dryrun`：发送替身。
- `adapters/inmem`：场景测试。
