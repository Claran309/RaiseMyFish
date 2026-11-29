# Action / Sender 契约

## Proposal

```go
type Proposal struct {
    ID, IdempotencyKey string
    ThreadID string
    Channel event.Channel
    OpportunityID string
    ActorID, AddresseeID, ReplyToEventID string
    Text string
    Mode Mode
    ContextSnapshotID string
    EvidenceEventIDs []string
    Metadata json.RawMessage
}
```

`IdempotencyKey` 必填且唯一。默认使用 `reply:<thread>:<event ids>`。

## 状态机

```text
proposed → validated → committed → sending → acked
             ↘ rejected        ↘ failed
waiting_approval → committed/rejected
```

原子迁移必须使用条件更新；`acked` 不可回退。

## Ledger

```go
Propose
Get / GetByKey
Authorize
ClaimSend
RecordAttempt
RecordReceipt
Fail
Resume
```

## Sender

```go
Send(ctx, Action) (Receipt, error)
Verify(ctx, Action) (Receipt, error)
```

规则：

- 一次 `Send` 只做一次投递。
- 未知结果只允许 `Verify`，不能盲目重投。
- `Receipt.Verified=true` 才允许 `RecordReceipt` 置 acked。
- `platform ack` 可作为 verified 证据，但必须把证据类型写入 receipt。
- 失败只进入 failed/retry/dead，不得写“我说过”。

## 隐私

- `Metadata` 只放平台目标信息（comment root/type、QQ message_type 等）。
- 不放 cookie/token、完整 prompt、无关私密正文。
- 发送器日志只记录 action id、通道、安全错误码。
