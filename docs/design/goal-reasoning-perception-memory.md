# Codex Goal：上下文注入、ReAct、看播/ASR、观众档案与旧记忆迁移

> **状态说明（2026-11-26 后续）**：本 Goal 的第一轮执行已经完成接线，但独立复核
> 又发现了失败机会永久沉默、看播工具 6 秒超时、Episode 无来源证据、
> 跨通道主体记忆仍按线程隔离等问题。
> 如果现在重新发起 Goal，请使用 `docs/design/goal-final-hardening.md`；
> 本文保留为第一轮修复范围记录。

你是本项目的首席工程师。当前项目已完成新认知核心重构，但 `docs/design/context-injection-audit-2026-11-26.md` 记录了一批上下文/记忆注入断点，旧系统的 ReAct、工具、看播/ASR 与观众档案也没有完整迁回。

现在执行一个**单 Goal**：不要重做架构，不要把任务拆给主人，不要中途停下来问“先做哪个”。自己在内部按 P0 → P1 → P2 推进，修完、补测试、更新文档、给出可复核报告。

## 先读

- `docs/design/context-injection-audit-2026-11-26.md`
- `docs/design/refactor-before-after.md`
- `docs/design/refactor-adr.md`
- `docs/design/refactor-log.md`
- `docs/design/final-report.md`
- `README.md`、`docs/02-architecture.md`、`docs/05-context.md`、`docs/06-memory.md`、`docs/presence.md`
- `internal/core/*`、`internal/runtime/*`、`internal/adapters/*`、`internal/app/*`、`internal/operator/*`、`internal/web/*`
- 旧代码归档 `D:\CodeStudy\RaiseMyFish-legacy-archive`（只读参考）

## 已定决策

1. **关键环境事实必须被动注入**：自我状态、离线 gap、场景、称呼/边界/承诺、当前观众档案、最近摘要、最近原文，不能依赖模型自己想起或主动调用工具。
2. **ReAct/工具循环恢复，但不默认全量走**：
   - 直播简单短句：单步快回复。
   - 复杂问题、私信/评论、事实核验、看播/ASR、长期记忆深查：进入 ReAct/工具循环。
   - 反思只在高价值、长回复、用过工具或明确需要时执行；失败保留原稿。
3. **直接 @ 鱼/回复鱼必须产生机会**：
   - 不受普通显著性阈值拦截，不被注意力静默忽略。
   - 仍受暂停、封禁、重复刷屏、平台限频约束；限频时排队，不静默丢。
4. **模型看“案卷”**：原文 + 结构化事实 + 观众关系/记忆 + 工具证据 + 硬约束；表达交给模型，事实/权限/隐私由代码守住。
5. **观众档案按 scope 注入**：直播只读 public/room；DM 可读该 peer 的 private；私密内容绝不进入公开上下文。
6. **旧记忆可以迁移，但必须有质量门**：先 dry-run、去重、分级、标注来源；低质量/一次性/玩笑/无证据条目隔离或丢弃，不盲目复制。
7. **新长期记忆不能继续制造垃圾**：区分 claim/fact/preference/episode/summary/commitment/boundary；一句话不是永久事实；偏好、关系、承诺优先；每用户/主题有写入预算、衰减与归档。
8. **看播/ASR 用感知层和工具**：`Observation` 存摘要/OCR/ASR/实体/时间/置信度/media_ref；当前场景只注入最近相关观察；详细内容由工具按需取，不把原始帧塞 prompt。
9. 不引入 Redis/MQ/Milvus/K8s/微服务；继续 Go + PostgreSQL + pgvector + 模块化单体。
10. 不读取 `.env`；破坏性数据库操作只允许名字含 `_refactor`/`_test` 的库；不自动 commit/push。

## P0 上下文修复

### P0-1 普通直呼与非问句

- 各 `internal/adapters/*` 构造事件时映射 `AddresseeID`（平台 @/reply 元数据）；对直接点名、问题、复读、礼物、关键事件填基础 `Salience`/`Tags`。
- Scene 增加 mention/直呼路径；Attention 对直接 @/回复鱼建立 `mustReply` 候选，绕过普通显著性门槛。
- 保持“不是每条都回”：普通噪音仍不回复，直接 @ 不因不是问句被丢弃。
- 测试：`@鱼 你好`、`鱼在吗` 产生 opportunity 并发送；噪音不发送。

### P0-2 观众档案与主动记忆

- 用新架构实现动态 viewer profile（不要求恢复旧 `internal/viewer`）：
  - 稳定偏好/事实写入 `memory_item`，`OwnerID=uid`，带 scope/evidence/confidence。
  - `relationship.Summary` 或等价字段保存关系摘要。
  - `ParticipantProvider` 填充 `ParticipantCard.Facts`。
  - `MemoryProvider` 按当前用户/话题召回其相关记忆。
- 直播与 DM 分别按 scope 注入；DM 档案不进公开上下文。
- 测试：说“我喜欢猫” → 下一轮问“我喜欢什么”上下文可见；DM 档案不泄漏到 live。

### P0-3 长期记忆提炼与质量门

- 新增持久 `memory.extract` job/pipeline：从事件窗口提炼偏好/事实/情景/关系摘要，写 `memory_item`，带 source_event_ids、evidence、confidence、scope、authority。
- 幂等、重试、死信；失败不阻塞回复；事实 vs claim 分离；一次性玩笑/无证据推断/低价值闲聊不写长期事实；每用户/主题有写入预算与去重。
- 实现记忆价值评分：明确自述、重复出现、承诺/关系、情绪显著性、纠正、高置信来源优先；低分进候选/归档。
- 测试：偏好/事实/情景写入；重复不重复；垃圾闲聊不写；提炼失败不阻塞回复。

### P0-4 摘要回注

- 增加 `SummaryProvider` 或把最近 summary 并入 `MemoryBrief`，确保 ContextSnapshot 能看到 session/day summary。
- 摘要带 scope、时间窗、来源、预算记录；job 失败保留确定性结果。
- 测试：summary 写入 → 下一轮 ContextSnapshot 可见；预算不足可见裁剪。

### P0-5 离线 gap 与自我卡

- `SelfProvider` 读取最近 gap，填充 `SelfCard.Gap`；区分内部原因与公开解释。
- owner 注入公开原因后，普通 live/DM 上下文可见公开解释；私密原因只进私密 scope。
- `StartupGap` 不再永久重复：首次/有效期内使用，之后清理或降级为历史。
- `SelfCard.RecentActions` 从 Scene.RecentActions 或最近 self action 事件填充。
- 测试：owner 注入 → 普通 live 上下文可见公开原因；私密原因不泄漏；旧 gap 不无限重复。

### P0-6 失败机会与发送失败必须可恢复

现状：

- `internal/adapters/postgres/attention.go` 的 `EventIDs` 会返回所有机会关联过的事件，不区分 `open/claimed/completed/dropped`。
- `internal/runtime/worker/worker.go` 在 context/生成/发送失败或 panic 时把 Opportunity 标为 `dropped`。
- 结果：一次临时 LLM、上下文或发送失败后，事件仍然被 `EventIDs` 视为“已处理”，不会再生成机会，等同于永久丢回复。
- `internal/core/action/action.go` 的 `StatusFailed` 是 terminal；发送失败也没有 retry/dead 升级路径。

要求：

- 失败的机会必须可重试：`EventIDs` 只排除已 `completed/acked` 的事件；`dropped` 需要显式重试/释放策略。
- 生成失败、context 失败、工具失败、发送失败分别按可重试/不可重试处理；有上限、退避和 dead 记录。
- 重试必须幂等：同一机会/同一动作不能重复发送；发送结果未知时只核验，不盲目重投。
- 增加测试：
  - LLM 临时失败 → 下一 tick 能重新产生/处理同一事件并最终回复。
  - 发送临时失败 → 重试/核验路径，不重复发送。
  - 超过重试上限 → dead，事件不永久静默消失。

### P0-7 看播工具超时与主动观察

现状：

- `internal/runtime/toolruntime/toolruntime.go` 每个工具统一 `6s` 超时。
- `internal/watch` 的 `Pipeline.Run` 默认录制 `seconds=12`，再叠加视觉/ASR。
- 结果：真实 `watch_stream`/`transcribe_audio` 很可能在 6 秒被取消；现有测试只用了瞬时 fake source。
- 当前没有后台主动观察循环；除非模型调用 `watch_stream`，否则 `PerceptionProvider` 没有新观察可注入。

要求：

- 为看播工具设置独立超时（至少覆盖录制秒数 + 视觉/ASR 预算），或改成异步观察任务，工具只返回最近观察。
- `transcribe_audio` 与 `watch_stream` 的语义要区分，不能完全共用同一个全量 pipeline 行为。
- 启用 watch 时，视觉/ASR 单项失败应降级，不应导致 App 启动失败；ASR 未配置时允许视觉-only 或明确禁用。
- 增加真实 pipeline 的 fake 录制/视觉/ASR 测试，验证工具不会在 6 秒被误杀。

### P0-8 Episode 记忆的来源证据

- `memory.ExtractEpisodes` 的 `SourceEventID` 当前是 `thread|hour` 合成键。
- `memory_extract.go` 对含 `|` 的来源不写 `source_event_ids`，因此 episode 没有事件级 provenance/evidence。
- 要求：Episode 候选携带真实事件 ID 列表；`memory_item`/`memory_evidence` 可回溯到具体事件；补“episode → source events”测试。

## ReAct 与工具

- 增加 `ToolRuntime`/`ToolLoop`；OpenAI 兼容 provider 支持 native tool calling 时优先，否则提供 JSON ReAct fallback。
- 路由：简单直播短句单步 fast；复杂问题、DM/评论、事实核验、看播/ASR、搜索、长期记忆深查走 deep/tool loop。
- 工具步数、总超时、token 预算有上限；超限降级单步；工具结果进入 `ToolEvidence`，单步 fallback 仍保留证据。
- 至少接入：记忆深查、知识/梗、观众档案、presence/history、直播状态/看播、ASR、只读 web search。
- 工具权限 read/write/external 分级；写/外发走 policy/operator 审批；不得绕过隐私 scope。
- 测试：复杂问题主动查记忆/档案；工具结果进入 ToolEvidence；工具失败降级；单步 fallback 仍带证据。
- Reflection：仅长回复/用过工具/评论私信/高价值场景执行；不暴露原始思维链；失败保留原稿；记录延迟/token。

## 看播与 ASR

- 接回 `internal/watch` 的录音/截帧/视觉/ASR，但接入新 `Perception`，不恢复旧 `proactive` 大循环。
- 新增/接入 `Observation`：source、modality、thread/stream、time range、summary、entities、ocr_text、asr_text、confidence、salience、media_ref。
- 最近观察进入 Scene/Context 的 `Perception` 段；只注入摘要，不塞原始帧；详细内容由 `watch_stream`/`transcribe_audio` 工具按需取。
- 视觉/ASR 失败：文本照常回复，不声称“看到了/听到了”。
- 配置开关；默认不调用真实外部服务；用 fake vision/ASR 测试。

## 观众档案、私信与旧数据迁移

- DM 上下文读取 peer profile/relationship/memory；公开频道不读 private。
- 旧数据迁移：只读 `legacy-archive`，编写一次性 importer，先 dry-run；迁移旧 `memory_records`、viewer profile/summary、关系/实体（如存在）。
- 每条带 `legacy_import` provenance、原来源、原置信度、导入时间；去重、冲突处理、scope 修复、垃圾过滤；低质量条目进 quarantine/待审。
- 输出报告：导入/跳过/冲突/待审数量与原因；不迁移凭据、cookie、完整私信正文到公开表。
- 旧记忆体验修正：不把每条触发词事件都写长期事实；优先 episode summary + stable preference + commitment/relationship；每用户/主题预算；低价值衰减/归档。
- 测试：旧数据 dry-run 报告；高质量条目可召回；垃圾/一次性条目不进入长期事实；DM 迁移不泄漏。

## 其他 P1/P2

- `ParticipantCard.Facts`、`SelfCard.RecentActions`、`Scene.Topics`、`Relationship.Summary` 必须有生产者或删除。
- `Scene.Topics` 从文本关键词/tags 生成，`SceneDigest` 输出热门 topic。
- `MemoryStore.Search` 关系分不能恒为 0；关系/观众 affinity 参与排序。
- `ContextCompiler` 修复 token/rune 预算错误；非 mandatory provider 失败写 manifest degraded/dropped。
- worker 每个 job recover；panic 不拖死 pool；`RefreshNarrative` 聚合活跃线程，不只看第一个 thread。
- `ToolEvidence`、Visual/Audio/LiveChat 如果保留，必须有真实注入路径；否则删除空段并更新文档。
- 被触及的超 500 行文件拆分；README/docs 同步“已支持/仍不支持”。

## 执行与验收

- 单 Goal；每项先写测试再实现；每个 P0 必须有端到端场景证据，不以“全绿”代替语义验收。
- 不接真实外发；不读 `.env`；不调用真实平台/模型做破坏性测试；用 fake/httptest/dry-run。
- 不删除平台协议、人格、知识、有效安全/隐私测试；旧代码只读参考。
- 验收命令：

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

如果 `golangci-lint` 不在 PATH，记录未执行；可用则记录版本与 0 issues。

必须新增/更新验收：

1. `@鱼 你好` 非问句产生 opportunity 并发送。
2. 普通噪音/无指向消息仍不回复。
3. 观众说“我喜欢猫” → 提炼/写入 → 下一轮记忆可见。
4. DM 观众档案不进入公开上下文。
5. `memory.extract` 写入偏好/事实/情景，幂等，垃圾闲聊不写长期事实。
6. summary 写入 → 下一轮 ContextSnapshot 可见。
7. owner 注入离线公开原因 → 普通 live 上下文可见；私密原因不泄漏。
8. 旧 StartupGap 不无限重复。
9. ReAct 复杂问题调用记忆/档案工具，ToolEvidence 进入最终回复；工具失败降级。
10. Reflection 失败保留原稿，预算/延迟有记录。
11. 看播/ASR 观察进入 Perception；视觉/ASR 失败不阻塞文本回复。
12. 旧记忆 dry-run/import 报告；低质条目不进入长期事实。
13. Topics/关系分/RecentActions/ParticipantFacts 都有真实数据。
14. ContextCompiler 中文预算不超限；provider 失败在 manifest 可见。
15. worker panic 不拖死 pool。

## 交付

- 代码修复与新增测试。
- 新 migrations（viewer profile/summary/perception/legacy import 所需）。
- 迁移工具与 dry-run 报告。
- 更新后的 `context-injection-audit` 状态、`refactor-log`、`final-report`、README/architecture/memory/context/presence 文档。
- 最终报告：修复项、测试证据、旧数据迁移统计、真实平台未验证项、剩余风险。

只有真实凭据/真实平台外发/非 `_refactor` `_test` 的破坏性数据库操作，或环境确实无法运行时才停。其余问题自己决策、自己修、自己补测试。
