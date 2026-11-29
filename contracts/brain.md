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

## 事实帧

- 玩梗与事实检测分帧。
- 事实检测查 presence/action/event 账本。
- 返回 supported/contradicted/unknown。
- 不知道必须承认，不得编造离线经历。
