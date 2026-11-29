# Codex Goal：修完上下文、记忆与自我注入缺口

你是本项目的首席工程师。当前项目已经完成一次新认知核心重构，但 `docs/design/context-injection-audit-2026-11-26.md` 记录了一批**测试未覆盖的语义断点**：普通直呼不回复、观众档案/主动记忆缺失、长期记忆提炼缺失、摘要未回注、主人离线原因未进入普通上下文、若干上下文字段是死字段。

现在执行一个**单 Goal 收尾修复任务**：不要重做架构，不要新增产品功能，不要停下来让主人做阶段决策。把下面列出的 P0/P1/P2 全部修完，补测试，更新文档，最后给出一份可复核报告。

## 1. 先读

- `docs/design/context-injection-audit-2026-11-26.md`
- `docs/design/refactor-before-after.md`
- `docs/design/refactor-adr.md`
- `docs/design/refactor-log.md`
- `docs/design/acceptance-gap-fix-report.md`
- `docs/design/final-report.md`
- `README.md`、`docs/02-architecture.md`、`docs/05-context.md`、`docs/06-memory.md`、`docs/presence.md`
- `internal/core/*`、`internal/runtime/*`、`internal/adapters/*`、`internal/app/*`、`internal/operator/*`、`internal/web/*`

本 Goal 以审计文档的 P0/P1 为准；文档与代码冲突时，先修代码和文档，不要保留“写着已实现但实际没接”的字段。

## 2. P0 必须修复

### P0-1 普通直呼/非问句也要产生机会

问题证据：

- `internal/core/attention/attention.go:114` 的普通事件 fallback 要求 `Salience > 0`。
- 各 `internal/adapters/*` 的事件构造没有填 `Salience`/`Tags`/`AddresseeID`。
- `internal/core/scene/scene.go` 只有 `isQuestion` 才写 `OpenQuestion`。

要求：

- 适配器把平台 @/回复目标映射到 `AddresseeID`，把必要的互动信号映射到 `Salience`/`Tags`。
- Scene 增加 mention/直呼路径：即使不是问句，直接点名鱼也应产生候选。
- Attention 不再依赖一个永远为 0 的 `Salience` 才能处理普通消息。
- 保持“不是每条都回”：普通消息仍要经过显著性和冷却，只是不能因为字段未填而全部丢失。
- 补测试：
  - `@鱼 你好`（非问句）产生 opportunity 并回复。
  - `鱼在吗` 产生 opportunity。
  - 纯噪音/无指向消息仍然不被回复。

### P0-2 动态观众档案与主动记忆

问题证据：

- 新架构没有有效的 `viewer`/`viewer_profiles`/`viewer_summary` 迁移。
- `ParticipantCard.Facts` 在 `internal/core/context/context.go:145` 定义，但 `internal/runtime/contextproviders/providers.go:323` 从未填充。
- `internal/runtime/room/actor.go` 的 `syncRelationship` 只更新熟悉度/互动次数。

要求：

- 用新架构实现动态观众档案，不要求恢复旧 `viewer` 包：
  - 稳定偏好/事实写入 `memory_item`（`OwnerID=uid`，带 scope/evidence）。
  - `relationship.Summary` 或等价字段保存稳定的关系摘要。
  - `ParticipantProvider` 读取当前被点名者/发言者的 profile facts，填入 `ParticipantCard.Facts`。
  - `MemoryProvider` 在用户 scoped query 中召回该用户相关记忆。
- 明确观众档案的写入来源：显式自述、重复出现的偏好、稳定关系陈述；不要把所有弹幕都写成档案。
- 隐私：DM 档案只进私密 scope；公开直播只读取 public/room scope。
- 补测试：
  - 用户说“我喜欢猫” → 提炼/写入 → 下一轮问“我喜欢什么” → 上下文包含该事实。
  - 用户说“叫我 A” → 下一轮别人问 A → 称呼和参与者 facts 都可用。
  - DM 档案不进入直播 ContextSnapshot。

### P0-3 长期记忆提炼 job

问题证据：

- `internal/runtime/room/actor.go:183-223` 只写 alias/boundary/commitment。
- `internal/app/jobs.go` 没有 `memory.extract`。
- 旧 `extractworker` 没有迁入新架构。

要求：

- 新增持久 `memory.extract` job/pipeline：
  - 从事件窗口提炼偏好、事实、情景、关系摘要。
  - 写入 `memory_item`，带 `source_event_ids`、evidence、confidence、scope、authority。
  - 幂等：同一事件/同一事实不重复写。
  - 失败重试/死信；不阻塞回复。
  - 不把模型幻觉当事实；用户声称存为 claim/低置信，稳定证据才升级。
- 与 `relationship.Summary`/viewer profile 打通。
- 补测试：
  - 偏好/事实/情景各一条写入。
  - 重复事件不重复写。
  - 提炼失败不阻塞下一轮 reply。

### P0-4 摘要回注

问题证据：

- `internal/app/narrative.go:126`、`:169` 写 `memory_summary`。
- `internal/runtime/contextproviders/memory_provider.go` 只读 `MemoryBrief`，没有读取 summary。
- `ContextSnapshot` 没有 summary 字段。

要求：

- 增加 `SummaryProvider` 或把最近 summary 并入 `MemoryBrief`，确保普通 `ContextSnapshot.Rendered` 能看到：
  - 最近 session/day summary；
  - 来源、时间窗、scope；
  - 预算与裁剪记录。
- 摘要必须有消费者，不能只写数据库。
- 补测试：summary job 写入后，下一轮 ContextSnapshot/Manifest 包含 summary；预算不足时按优先级裁剪并记录。

### P0-5 主人注入离线原因进入普通上下文

问题证据：

- `SelfCard.Gap` 在 `internal/core/context/context.go:133` 定义，但 `SelfProvider` 没填。
- `StartupGap` 只用于 `RefreshNarrative`，普通 reply 不读取历史 gap/public reason。
- owner 注入后，普通 self card 不更新。

要求：

- `SelfProvider` 读取最近 gap（或 startup gap + presence history），填充 `SelfCard.Gap`。
- 区分 `ReasonText`（内部）与 `PublicText`（公开）；公开上下文只用公开解释，私密上下文才可用内部原因。
- owner 注入后，之后普通上下文可见公开解释。
- `StartupGap` 不能永久重复：首次叙事/在有效期内注入，之后清理或降级为历史，不在每 10 分钟重复“我离线了 X 小时”。
- 补测试：
  - owner 注入 public reason → 普通 live ContextSnapshot 的 SelfCard.Gap 可见公开文本。
  - 私密 reason 不出现在公开上下文。
  - 长时间运行后旧 gap 不再重复进入当前 self card。

## 3. P1 必须修复

### P1-1 死字段/未接线字段

修复或删除以下字段，不允许“定义但永远为空”：

- `SelfCard.RecentActions`：从 `Scene.RecentActions` 或最近自行动事件填充。
- `ParticipantCard.Facts`：从用户 scoped memory/viewer profile 填充。
- `ToolEvidence`：接入可选 ToolRuntime；如果当前没有工具调用路径，删除空段与文档中的“已支持工具”表述，二选一，不能留空心段。
- `Scene.Topics`：从 Tags/文本关键词提炼；`SceneDigest` 输出热门 topic；不要只依赖采集器永远不填的 `Tags`。
- `Relationship.Summary`：由提炼/反思更新，不能永远为空。

### P1-2 关系与记忆排序

- `MemoryStore.Search` 当前 `Scored.Relationship` 恒为 0；接入 relationship 或 viewer affinity，至少让关系相关度参与排序/重排。
- 关系摘要/熟悉度/信任不能被淹没在普通 memory score 中；补测试。

### P1-3 ContextCompiler 预算与降级

- 修复 `truncateToTokens` 把 token 当 rune 数的问题；截断后必须再次检查 `EstimateTokens`，不能超过 max。
- 非 mandatory provider 失败时写入 manifest 的 `degraded/dropped` 记录，不能静默消失。
- `Self`/`Participants`/`Memory` 的降级策略要一致；重要自我段至少要有可观测的降级原因。
- 补测试：中文长上下文不超预算；provider 失败在 manifest 可见。

### P1-4 Worker 韧性

- worker 每个 job 增加 recover；panic 必须把 opportunity 标失败/释放，pending/队列计数不能坏。
- 补测试：故意 panic 的 handler 不拖死整个 pool。

### P1-5 多线程自我叙事

- `RefreshNarrative` 不能只取 `Scenes.ListThreads(...,1)`；至少聚合当前活跃线程的 commitments/open questions。
- 旧 `StartupGap` 清理/过期策略按 P0-5 处理。

### P1-6 工具/多模态边界

- 如果产品仍要求模型工具/看播/视觉/声音：
  - 增加可选 `ToolRuntime`/`PerceptionProvider`，把 ToolEvidence、Visual、Audio、LiveChat 注入 ContextSnapshot；
  - 不恢复旧 19 工具全量，只接当前配置需要的只读/受控工具。
- 如果本轮不恢复：
  - 删除 `ToolEvidence` 空段/旧文档误导；
  - 明确记录“当前主回复是单步，不含工具/看播”。
- 不允许一边宣称支持，一边实际永远为空。

## 4. P2 代码卫生

- `internal/web/server.go`、`internal/adapters/postgres/memory.go` 如被本轮触及，拆分到 500 行内。
- 更新 `README`、`docs/02-architecture.md`、`docs/05-context.md`、`docs/06-memory.md`、`docs/presence.md`，明确“当前已支持/仍不支持”。
- 所有新增/修改字段必须有真实生产者或删除，不允许死字段。
- `golangci-lint` 若不在 PATH，记录未独立执行；若可用，记录版本和结果。

## 5. 执行方式

- 这是一个单 Goal；内部按 P0-1 → P0-2/3 → P0-4 → P0-5 → P1 顺序推进，不要问主人先做哪个。
- 每修一项：写测试 → 跑测试 → 更新 `docs/design/refactor-log.md` → 再进下一项。
- 不新增产品功能；不接真实外发；不删除平台协议资产、人格、知识、有效安全/隐私测试。
- 不读取 `.env`；DB 只用 `FISH_REFACTOR_DSN`，破坏性操作只允许 `_refactor`/`_test` 库。
- 不自动 commit/push，除非主人明确授权。
- 不允许用“测试全绿”代替语义验收：每个 P0 必须有端到端场景证据。

## 6. 验收命令

```text
gofmt -l .
go vet ./...
go test ./...
go test -race ./internal/core/... ./internal/runtime/...
go build ./...
```

PostgreSQL：

```powershell
$env:FISH_REFACTOR_DSN = "postgres://postgres@127.0.0.1:5433/raisemyfish_refactor?sslmode=disable"
go test ./internal/adapters/postgres ./internal/app -count=1
```

如果 `golangci-lint` 不可用，记录未执行，不要声称 0 issues。

## 7. 必须新增/更新的验收场景

1. 普通直接点名（非问句）产生 opportunity 并发送。
2. `@鱼`、`鱼在吗`、普通招呼与噪音的分流正确。
3. 观众偏好写入 → 下一轮 ParticipantCard.Facts/MemoryBrief 可见。
4. DM 观众档案不进入公开上下文。
5. 新 `memory.extract` 写入偏好/事实/情景且幂等。
6. 摘要写入 → 下一轮 ContextSnapshot 可见。
7. owner 注入离线公开原因 → 普通 live 上下文可见；私密原因不泄漏。
8. 旧 StartupGap 不无限重复。
9. Topics 从文本/tags 进入 SceneDigest。
10. 关系摘要/关系分参与记忆排序。
11. 中文超长上下文不超预算，provider 失败在 manifest 可见。
12. worker panic 不拖死 pool。
13. 工具/多模态：要么有真实注入与测试，要么删除空心字段并明确文档。

## 8. 交付

- 代码修复与新增测试。
- 新 migrations（若需要 viewer profile/summary 字段）。
- 更新后的 `context-injection-audit` 状态、`refactor-log`、`final-report`、README/architecture/memory/context/presence 文档。
- 一份“上下文注入修复报告”：逐项列出修复前证据、修复后测试、仍未验证的真实平台项。

## 9. 停止条件

只有真实凭据/真实平台外发/非 `_refactor` `_test` 的破坏性数据库操作，或环境确实无法运行时才停。其余问题自己决策、自己修、自己补测试。
