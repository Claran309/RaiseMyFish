# 上下文与记忆注入审计（2026-11-26）

> 范围：重构后的新运行时、`ContextSnapshot`、Scene/Attention、Memory、Self 与通道适配。
> 结论：测试全绿不等于链路语义完整。本文最初记录了 **5 个 P0 级语义断点**；
> 后续修复完成了一轮接线，但 2026-11-26 的最终独立审计又发现了新的 P0/P1。
> **最新验收状态以 `docs/design/final-audit-2026-11-26.md` 为准。**

## 0. 修复状态（2026-11-26 晚）

本审计中的原始 P0/P1 已在后续 Goal 中完成第一轮修复：

| 项目 | 状态 | 证据 |
|---|---|---|
| P0-1 普通直呼 | 已修复 | adapter mention、Scene.Mention、Attention mustReply |
| P0-2 动态观众档案 | 已修复 | viewer_profile、ParticipantCard.Facts、DM scope |
| P0-3 长期提炼 | 已修复 | memory.extract、质量门、预算、evidence |
| P0-4 摘要回注 | 已修复 | MemoryBrief.Summaries |
| P0-5 gap 注入 | 已修复 | SelfCard.Gap + public/internal 隔离 |
| P1 ToolEvidence/ReAct | 已修复 | toolruntime + worker deep route |
| P1 Topics/Relationship/RecentActions | 已修复 | 文本 topic、关系分、SelfCard |
| P1 预算/manifest/panic | 已修复 | context budget、Degraded、perJob recover |
| 看播/ASR | 已硬化：默认主动运行、视觉/音频分路、工具级超时 | perception adapter + background watch + PG/fake tests |
| 旧数据迁移 | 已实现 dry-run/import | legacy importer + report |

详细修复证据见 `docs/design/context-injection-fix-report.md`。以下原文保留为第一轮修复前审计记录。

> 注意：这里说的是“原始审计项已接线”，不是“整个产品已验收”。
> 独立复核发现失败机会仍会永久沉默、看播工具仍可能被 6 秒超时切断、
> Episode 仍没有事件级证据，且称呼/关系/记忆仍主要按线程隔离。
> 这些新增问题见 `docs/design/final-audit-2026-11-26.md`，不能再用本表宣称全部收尾。

## 1. 先看结论

新架构的“统一上下文编译 + 场景 actor + 动作账本”方向是正确的，但当前实现有四个关键事实：

1. **旧 ReAct/工具循环已经不在主回复链路**。`worker` 只调用一次 `Reasoner`，没有工具调用循环；`ToolEvidence` 段没有生产者。
2. **动态观众档案与主动记忆基本消失**。旧 `viewer_profiles`/viewer summary/viewer recent 没有迁入新架构；`ParticipantCard.Facts` 从未填充。
3. **长期记忆只写入了称呼/边界/承诺**。没有新的记忆提炼 worker；偏好、事实、情景、关系摘要不会自动进入 `memory_item`。
4. **摘要生成与摘要注入断开了**。`memory.summary` job 会写 `memory_summary`，但普通上下文只读 `memory_item`，没有 provider 读取 summary。

这会导致“系统看起来更整洁、更耐压”，但在实际聊天里可能**不如旧系统认人、记偏好、接上下文**。

## 2. P0：会直接影响产品体感的断点

### P0-1 非问句直呼不会产生回复机会

证据：

- `internal/core/attention/attention.go:114`：fallback 只接受 `recent.Salience > 0`。
- `internal/adapters/bilibili/live.go:171`、`comment.go:147`、`dm.go:131`、`qq/onebot.go:204` 构造事件时没有设置 `Salience`、`Tags`、`AddresseeID`。
- `internal/core/scene/scene.go` 只有 `isQuestion` 通过时写入 `OpenQuestions`；普通“鱼你好”“@鱼 在吗”不是问句时没有 opportunity 路径。

影响：

- 非问句的直呼、打招呼、吐槽、点名互动不会触发回复。
- `Attention` 的高显著 fallback 实际不可达，因为采集器从未填 `Salience`。
- 直播会退化成“只回答问句”，而不是“会接话的陪伴体”。

建议：

- 适配器至少填 `AddresseeID`（从 @/reply Meta 映射）和基础 `Salience`。
- `Scene` 增加 mention/直呼路径，不要求必须是问句。
- 为 `@鱼 你好`、`鱼在吗`、普通点名补测试。

### P0-2 动态观众档案与主动记忆没有迁入

证据：

- 新代码中 `viewer`/`viewer_profiles`/`viewer_summary` 没有有效引用；旧 `internal/viewer` 已删除。
- `internal/core/context/context.go` 的 `ParticipantCard` 有 `Facts []string`，但 `internal/runtime/contextproviders/providers.go:323` 只填 `ActorID/DisplayName/Alias/Relationship`，没有填 Facts。
- `internal/runtime/room/actor.go` 的 `syncRelationship` 只更新熟悉度/互动次数，不写观众摘要或偏好。

影响：

- 鱼不知道常客的性格、偏好、口头禅、最近话题。
- “主动注入观众记忆”在普通回复中没有来源。
- `MemoryBrief` 只能检索 `memory_item`，而 `memory_item` 当前几乎没有观众偏好/事实。

建议：

- 新增 `viewer`/participant profile provider，至少注入：
  - 稳定偏好
  - 最近话题
  - 关系卡摘要
  - 与当前话题相关的观众记忆
- 把 `ParticipantCard.Facts` 真正填上。

### P0-3 长期记忆提炼没有新管线

证据：

- `internal/runtime/room/actor.go:183-223` 只对 alias/boundary/commitment 调 `Upsert`。
- `internal/app/jobs.go` 注册的是 embedding/summary/reflection/cleanup，没有 `memory.extract`。
- 旧 `internal/memory/extractworker` 已删除。

影响：

- 除称呼、边界、承诺外，用户偏好、事实、情景、关系摘要不会自动进入长期记忆。
- 向量检索的语料几乎为空，语义召回即使启用也没有足够内容。

建议：

- 恢复/新建 `memory.extract` job：从事件窗口提炼偏好、事实、情景、关系摘要。
- 保留旧提炼器的规则和证据约束，但接入新 `memory_item`。
- 增加“说喜欢猫 → 后续问猫 → MemoryBrief 能召回”的测试。

### P0-4 摘要写入了，但没有回注上下文

证据：

- `internal/app/narrative.go:126`、`:169` 写 `memory_summary`。
- `internal/runtime/contextproviders/memory_provider.go` 只调用 `memory.BuildBrief`，没有读取 `LatestSummaries`。
- `internal/core/context` 没有 summary 字段。

影响：

- `memory.summary` job 对普通回复没有实际作用。
- 日摘要/模型摘要只是数据库里的旁路数据，模型看不到。
- “最近发生了什么”只能靠原始 recent/叙事，而不是多分辨率摘要。

建议：

- 新增 `SummaryProvider` 或在 `MemoryBrief` 中加入最近 session/day summary。
- 明确摘要预算、scope、时间窗和来源。
- 增加“摘要写入后下一轮上下文能看到摘要”的断言。

### P0-5 主人注入的离线原因没有进入普通回复上下文

证据：

- `internal/app/app.go:68` 有 `StartupGap`，`:130` 设置它。
- `internal/runtime/contextproviders/providers.go:166` 构造 `SelfCard` 时没有填 `Gap`；`SelfCard.Gap` 在 `context.go:133` 定义但从未赋有效值。
- `operator.InjectPresenceReason` 更新 presence 记录，但普通 `selfProvider` 只读 `CurrentPresence`/`LatestNarrative`，不读取历史 gap 的公开解释。

影响：

- 主人能通过 Operator 问出离线原因，但鱼在直播/私信普通回复里不一定知道。
- 用户问“你这两天去哪了”时，模型可能只看到当前在线状态，而不是 gap + 公开解释。

建议：

- `SelfProvider` 读取最近 gap（或 `StartupGap` + presence history），填写 `SelfCard.Gap`。
- 明确 `internal_fact` / `public_text` 的注入边界。
- 私密原因只进 operator/DM 上下文，公开通道只注入公开解释。

## 3. P1：字段存在但没有接线

| 字段/能力 | 证据 | 影响 |
|---|---|---|
| `SelfCard.Gap` | `core/context/context.go:133`；provider 未填 | 自我卡没有离线缺口 |
| `SelfCard.RecentActions` | 定义在 `context.go:135`；provider 未填 | 结构化“最近做过什么”缺失 |
| `ParticipantCard.Facts` | `context.go:145`；provider 未填 | 观众事实/偏好无法进入关系卡 |
| `ToolEvidence` | `contextproviders/providers.go:36` 只接受静态 `Deps`；worker 不写入 | 工具证据段永远为空 |
| `Scene.Topics` | `scene.go:208` 只从 `e.Tags` 产生；适配器不填 Tags；`digest.go` 不输出 Topics | 场景话题意识基本不可用 |
| `Relationship.Summary` | `self.Relationship` 有字段；`syncRelationship` 不写 | 关系卡没有摘要 |
| `MemoryBrief` 的 relationship 分项 | `adapters/postgres/memory.go` 未设置 `Relationship`；`HybridScore` 中该项恒 0 | 关系权重不参与排序 |
| 摘要 provider | 无 provider 读取 `memory_summary` | 摘要 job 是空心链路 |
| 动态 viewer/profile | 新代码无有效引用 | 认人/常客记忆退化 |
| 多模态/主动看播 | `watch` 资产保留但新 `app` 未装配 | 主动看播、视觉/声音输入不在主链路 |
| 上下文预算 | `internal/core/context/context.go` 的 `truncateToTokens` 把 token 当 rune 数截断；截断后没有再次强制 `maxTokens` | 中文上下文可能超过预算，或裁剪结果不可预测 |
| provider 失败 | `internal/core/context/context.go:327` 非 mandatory provider 失败直接 `continue`，manifest 不记录失败段 | 自我/参与者/记忆段缺失时难以解释 |
| worker panic | `internal/runtime/worker/worker.go` 的 worker 没有 per-job recover；panic 会让 pending 计数/队列状态异常 | 单条坏任务可能拖住队列 |

## 4. P2：稳定性与可观测性问题

1. `internal/app/narrative.go:62` 每次刷新叙事都使用 `a.StartupGap`，没有过期/清理；长时间运行会反复说旧的离线缺口。
2. `RefreshNarrative` 只取 `Scenes.ListThreads(ctx, 1)`，多线程的承诺/问题不会聚合进自我叙事。
3. `internal/core/context/context.go` 对非 mandatory provider 错误直接 `continue`，manifest 没有记录“哪个 provider 失败”；自我/观众/记忆段缺失时不可解释。
4. `Pinned` 是 mandatory；自我/参与者/记忆不是。自我库短暂失败会导致自我卡静默消失，而 pinned 失败可能整轮失败，降级策略不一致。
5. 适配器没有统一填写 `AddresseeID`，导致直接 @、回复目标、点名关系在不同通道不一致。
6. `social` 只靠关键词（幽默/偏颇/过分）识别；真实争论、反讽、群体态度覆盖有限。
7. `scene.Topics` 的 topic 名称来自 `Tags`，不是从文本提炼；当前采集器不填 tags，等于没有 topic。
8. `ToolEvidence` 没有生产者；如果未来恢复工具循环，非 ReAct 单步路径无法复用工具查证结果。

## 5. 现有测试的盲区

当前 `go test ./...` 全绿，但覆盖不到上述断点：

- `TestScenarioAliasWithoutSummarizer` 只覆盖称呼/问题，不覆盖普通直呼。
- `TestScenarioDMDoesNotEnterLiveContext` 覆盖私密隔离，不覆盖观众档案注入。
- `TestScenarioVectorFailureKeepsPinnedAlias` 覆盖向量故障，不覆盖摘要回注。
- `TestPostgresRunStartupWarmRestoresScene` 覆盖场景 warm，不覆盖 `SelfCard.Gap` 或观众 Facts。
- 没有“观众偏好写入 → 下轮 MemoryBrief 注入”的端到端测试。
- 没有“摘要写入 → 下轮 ContextSnapshot 出现”的测试。
- 没有“普通 @/直呼非问句 → 产生 opportunity”的测试。
- 没有“owner 注入离线原因 → 普通直播上下文可见公开解释”的测试。

## 6. 建议修复顺序

1. **先修 P0-1**：适配器填 `AddresseeID`/`Salience`，Scene 增加 mention/直呼路径，补非问句测试。
2. **再修 P0-2/P0-3**：观众 profile provider + memory extract job，确保偏好/事实/情景能写入并召回。
3. **再修 P0-4**：SummaryProvider，把 `memory_summary` 接入 `ContextSnapshot`。
4. **再修 P0-5**：SelfProvider 注入最近 gap/public reason，并区分公私有。
5. **最后接 P1 字段**：ParticipantCard.Facts、SelfCard.RecentActions、Scene.Topics、Relationship.Summary、ToolEvidence。

## 7. 判定

这次重构的“框架”通过，但“认知内容”没有完全迁完。当前可以验收为：

> **新运行时骨架 + 最小结构化记忆 + 安全/动作账本通过；观众档案、长期提炼、摘要回注、普通直呼、自我离线原因仍未完成。**

这份清单应作为下一轮 Goal 的输入，而不是把当前状态直接当成产品完成。
