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
ListUnsettledAcks
```

- `RecordAttempt` 的写入错误带动作 ID 和写点返回，同时继续保存可用的已验证回执或推进已分类的失败状态。调用方处理已返回的账本状态，投递重试只依据发送结果的安全分类。
- 平台 `Send` 返回后，尝试日志和回执或投递状态分别使用独立的写入超时。请求取消只影响外部调用和后续请求工作，账本结算在各自的超时内继续。
- `Resume` 按 `(created_at, id)` 升序分页处理未决投递与已到期的安全重试，游标是上一页最后一项的排他下界。未确认的结果走只读核验。结果和错误可同时返回，调用方仍须处理已经确认的动作。
- 启动时 `ListUnsettledAcks` 分批核对持久化的已验证回执，补齐缺失事件及尚未完成的关联机会。补账仅调用内部事件与机会存储。未完成的写点按动作 ID 返回错误，下一次启动可继续对账。
- 审批执行若已有已验证回执但内部写入失败，审批 API 在错误消息中保留投递已确认的事实及失败写点。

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
