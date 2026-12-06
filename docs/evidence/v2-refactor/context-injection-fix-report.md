# 上下文注入与 ReAct 恢复修复报告

> 日期：2026-11-26  
> 输入：`docs/design/context-injection-audit-2026-11-26.md`  
> 原则：不接真实平台外发；不读取 `.env`；旧代码只读；所有新能力先有测试。
>
> **后续状态说明**：本报告记录的是第一轮上下文/工具接线，不是最终验收。
> 2026-11-26 的独立复核发现失败机会仍可能永久沉默、看播工具仍会被 6 秒超时切断、
> Episode 仍缺事件级证据、跨通道主体记忆仍按线程隔离。最新结论见
> `docs/design/final-audit-2026-11-26.md`；下一轮修复提示词见
> `docs/design/goal-final-hardening.md`。

## 1. P0 修复

| 项目 | 修复 | 证据 |
|---|---|---|
| 普通直呼 | 适配器填 AddresseeID/Salience/Tags；Scene 增加 Mention；Attention 生成 mustReply 候选 | `TestAdaptersMapMentionAndSalience`、`TestDirectMentionIsSceneFact`、`TestDirectMentionNonQuestionSendsAndNoiseStaysSilent` |
| 观众档案 | 新增 `viewer_profile`、viewer.Store、ParticipantCard.Facts、按 scope 查询 | `TestPreferenceExtractionInjectedNextTurnAndIdempotent`、`TestDMViewerProfileDoesNotLeakToLive`、PG `TestPostgresViewerMemoryExtractAndContextInjection` |
| 长期提炼 | 新增 `memory.extract`、规则质量门、claim/fact 分离、去重、预算、游标、provenance evidence | `TestExtractEventPreferenceFactAndClaim`、`TestExtractionGarbageDoesNotWriteLongTermFact`、`TestExtractionFailureDoesNotBlockReply` |
| 摘要回注 | `MemoryBrief.Summaries` 读取 `memory_summary`，进入 Memory 段与 snapshot | `TestSummaryInjectedIntoNextContext` |
| 离线 gap | SelfProvider 读最近 gap；公开/内部原因按 audience 隔离；叙事 24h TTL | `TestGapPublicAndInternalReasonsByScope`、`TestOldStartupGapIsNotRepeatedInNarrative` |

## 2. ReAct 与工具

- 新增 `toolruntime`：native tool calling 优先；否则 JSON `{action,args,final}` fallback。
- 工具循环限制 3 步、总超时 15 秒；工具失败不终止，最终降级单步并保留 Evidence。
- worker 路由：
  - 简单直播短句单步 fast；
  - DM/评论/QQ、长文本、事实核验/看播/记忆深查走 deep。
- 已注册只读工具：
  - `memory_search`
  - `viewer_profile`
  - `presence_history`
  - `live_status`
  - `history_search`
  - `perception_recent`
  - `knowledge_search`（启用知识时）
  - `watch_stream` / `transcribe_audio`（启用 watch 时）
  - `web_search`（未配置搜索源时明确返回未配置，不伪造联网）
- write/external 工具在只读循环内直接拒绝，不能绕过 Operator 审批。
- 最终 ContextSnapshot 保存 ToolEvidence；`/api/explain` 可回查。
- Reflection 只对工具用过、评论/私信或长回复执行；失败保留原稿；记录延迟与 token。

证据：

```text
TestSimpleLiveShortReplyStaysSingleStep
TestDeepDMUsesMemoryToolAndWritesToolEvidence
TestToolFailureFallsBackWithOriginalReply
TestFallbackKeepsSuccessfulEvidence
TestWriteOrExternalToolCannotBypassApproval
TestReflectionFailureKeepsDraftAndRecordsLatency
TestOpenAINativeToolCalling
```

## 3. 看播与 ASR

- `internal/watch` 的录制/抽帧/视觉/ASR 流水线通过 `perceptionadapter.PipelineSource` 接回。
- Observation 持久化到 `perception_observation`，只注入最近摘要；原始帧不进入 prompt。
- 视觉/ASR 都失败时返回错误，不声称“看到了/听到了”；文本回复继续。
- watch 默认关闭；启用时才构造真实录制/视觉/ASR 客户端。

证据：

```text
TestPipelineSourceSummarizesDescription
TestPipelineSourceDoesNotClaimWhenNoData
TestWatchObservationEntersPerceptionContext
TestWatchFailureDoesNotBlockTextReply
```

## 4. 旧数据迁移

新增 `fishd import-legacy`：

```powershell
$env:FISH_LEGACY_DSN = "postgres://readonly@legacy/raisemyfish"
go run ./cmd/fishd -config config/fishd.toml import-legacy -dry-run -report state/legacy-import-report.json
```

- 只读旧 `memory_records`、`viewer_profiles`，存在 `memory_entities/memory_relations` 时导入关系事实。
- 质量门：archived/空/无稳定信号/一次性玩笑/无证据条目不进入长期事实，记 quarantine。
- scope 修复：private 必须带 thread；DM 不写公开 scope。
- 去重、冲突计数、legacy provenance、原置信度、导入时间均落 `legacy_import_record`。
- dry-run 不写业务表，只输出统计与样本 ID。

证据：

```text
TestDryRunAndQualityGatedImport
PG integration: NewLegacySource 对无旧表返回空数据
```

## 5. P1/P2 修复

- `Scene.Topics` 从 tags + 文本关键词生成，Digest 输出热门话题。
- `Relationship.Summary` 由记忆提炼更新；PG/inmem Memory Search 的 relationship 分不再恒为 0。
- `SelfCard.RecentActions` 从 Scene.RecentActions 注入。
- `ParticipantCard.Facts` 来自 profile + 当前用户可见记忆。
- Context token 截断改为按 `EstimateTokens` 二分裁剪，并预留渲染开销；中文预算测试不超限。
- 非 mandatory provider 失败写 `Manifest.Degraded`，不会静默消失。
- worker per-job recover；panic 后 worker pool 继续处理后续任务。
- `RefreshNarrative` 聚合最近 20 个线程的问题/承诺，不再只看第一个线程。

## 6. 未验证项

- 真实 B站/QQ 外发、真实扫码/验证码/风控。
- 真实视觉模型、真实 ASR 服务与真实直播录制。
- 真实搜索源与外部服务质量。
- 真实模型 native tool calling 的供应商差异与费用。
- 旧生产库实际迁移数量；本轮只验证 importer 逻辑与 dry-run 报告。
- 真实平台 P50/P95、封禁/限频/争议处理 SLA。
