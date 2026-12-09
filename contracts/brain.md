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

## Provider

```go
Section() Section
Provide(context.Context, Request) (SectionData, error)
```

- Provider 只通过端口聚合数据，不写 SQL。
- `ContextCompiler` 只做排序、预算、渲染、manifest。
- 固定段不可裁；动态段按优先级裁剪。
- Persona 在直播段最多 3000 tokens，其它通道最多 6000 tokens。
- `Request` 携带 `OwnerIDs`，通过 `Request.CanReadInternalPresence()` 强制系统级内部离线原因（`PresenceInterval.ReasonText` / `self.Gap.InternalText`）的受众隔离：仅授权控制面（`operator`）与已认证的主人私聊（`dm`/`qq` 且 `Private=true` 且 `ActorID` 严格命中 `OwnerIDs`）可见；公开通道、普通私聊与后台共享（含 `system` 或空通道）一律不可见。隔离同时在查询层（`self.ScopedPresenceReader` / `CurrentPresenceFor` / `ListPresenceFor`，PG SQL 使用 `CASE WHEN` 屏蔽 `reason_text`）、Provider、工具（`presence_history`）与 `Compiler`（写入 `Snapshot.SelfCard` 前兜底脱敏）四层闭合。

## 事实帧

- 玩梗与事实检测分帧。
- 事实检测查 presence/action/event 账本。
- 返回 supported/contradicted/unknown。
- 不知道必须承认，不得编造离线经历。
