# 测试与验收 v2

## 1. 门禁

```powershell
gofmt -l .
go vet ./...
go test ./...
go test -race ./internal/core/... ./internal/runtime/...
go build ./...
```

PostgreSQL 集成：

```powershell
$env:FISH_REFACTOR_DSN = "postgres://postgres@127.0.0.1:5433/raisemyfish_refactor?sslmode=disable"
go test ./internal/adapters/postgres ./internal/app -count=1
```

只允许 `_refactor` / `_test` 库做迁移。

## 2. 场景

| 场景 | 测试 |
|---|---|
| A 让叫 A，B 问为什么，摘要器关闭 | `TestScenarioAliasWithoutSummarizer` |
| 旁观争议只写 social observation | `TestScenarioSocialObservationNotUserFact` |
| 离线两天 + 主人注入原因 | `TestScenarioOfflineGapAndOwnerInjection` |
| 玩梗切事实帧 | `TestScenarioHumorThenFactFrame` |
| 事实检测三值 | `TestScenarioFactGuardVerdicts` |
| DM 不进公开上下文 | `TestScenarioDMDoesNotEnterLiveContext` |
| 重启重建不重发 | `TestScenarioRestartRebuildsWithoutDuplicateSend`、`TestPostgresRestartDoesNotResend` |
| 生产 Run 自动恢复（不手动 Warm） | `TestPostgresRunStartupWarmRestoresScene`、`TestAppRunWarmsSceneBeforeAttention` |
| 600/min 有界（真实 room+worker） | `TestLoad600UsesRealRoomManagerAndWorkerPool` |
| 向量故障结构化事实仍可用 | `TestScenarioVectorFailureKeepsPinnedAlias` |
| 工具外发审批与审计 | `TestScenarioToolApprovalAndAudit` |
| 普通 @/直呼非问句 | `TestDirectMentionNonQuestionSendsAndNoiseStaysSilent`、`TestDirectMentionNonQuestionBypassesSalienceGate` |
| 偏好提炼 → 下轮注入 | `TestPreferenceExtractionInjectedNextTurnAndIdempotent`、PG `TestPostgresViewerMemoryExtractAndContextInjection` |
| DM 档案隔离 | `TestDMViewerProfileDoesNotLeakToLive` |
| 摘要回注 | `TestSummaryInjectedIntoNextContext` |
| 离线 gap 公私分离 | `TestGapPublicAndInternalReasonsByScope` |
| ReAct 工具 + Evidence | `TestDeepDMUsesMemoryToolAndWritesToolEvidence` |
| 工具失败降级 | `TestToolFailureFallsBackWithOriginalReply`、`TestFallbackKeepsSuccessfulEvidence` |
| 看播/ASR 注入/失败 | `TestWatchObservationEntersPerceptionContext`、`TestWatchFailureDoesNotBlockTextReply` |
| 旧数据 dry-run/质量门 | `TestDryRunAndQualityGatedImport` |
| 中文预算/Provider 降级 manifest | `TestChineseBudgetNeverExceedsMaxTokens`、`TestProviderFailureVisibleInManifest` |
| worker panic 隔离 | `TestWorkerPanicIsIsolated` |
| LLM/上下文/快照临时失败重试原机会 | `TestTransientLLMFailureRetriesSameOpportunityAndAcksOnce`、`TestContextCompileTemporaryFailureRetriesSameOpportunity`、`TestSnapshotTemporaryFailureRetriesSameOpportunity` |
| 发送可确认未发送重试 / 结果未知只核验 | `TestRetryableSendFailureRetriesWithoutDuplicate`、`TestUnknownSendResumeNeverBlindResends` |
| 达到上限 dead 可见 | `TestPermanentExhaustionBecomesVisibleDead` |
| 启动 sending Resume 只补账 | `TestAppRunResumesSendingAndOnlyRecordsReceipt` |
| 默认后台看播/慢速 pipeline | `TestBackgroundWatchAutoObservesAndInjectsPerception`、`TestSlowWatchToolIsNotKilledBySixSecondConstant` |
| 视觉/音频分路 | `TestPipelineVisionOnlyDoesNotReadAudio`、`TestPipelineAudioOnlyDoesNotCallVision` |
| 触发绑定 A/B | `TestInterleavedUsersBindToolsAndContextToOwnTrigger` |
| 跨通道公开/私密记忆 | `TestPublicPreferenceCrossesChannelsWhilePrivateStaysScoped` |
| Episode 真实来源/证据 | `TestEpisodeKeepsRealSourceEventsAndEvidence` |
| native ReAct 多轮协议 | `TestNativeProtocolRoundTripCarriesToolCallIDsAndResults`、`TestNativeUnsupportedFallsBackToJSONReAct` |
| 围观称呼不覆盖本人授权 | `TestOwnerAliasWinsOverCrowdSuggestion` |
| 默认 watch 缺 ASR 降级 | `TestBuildWatchSourceDegradesByModalityWithoutFailingStartup` |
| 面板 retry/dead/watch/质量指标 | `TestWebPagesAndApprovalFlow` |
| `live:100` 读取房间 `100` 观察 | `TestBackgroundWatchAutoObservesAndInjectsPerception`、`TestWatchToolUsesLiveThreadMapping` |
| open 机会重启恢复 | `TestAppRunRecoversOpenOpportunityWithoutDuplicateSend` |
| 默认 ASR + 单路失败 | `TestDefaultWatchBuildAttemptsVisionAndAudio`、`TestPipelineSourceAudioFailureStillReturnsVision` |
| 审批/拒绝/恢复机会收口 | `TestApprovalRejectAndResumeKeepOpportunityAndPrivateScopeConsistent`、`TestAppRunResumesSendingAndOnlyRecordsReceipt` |
| 私密 alias 覆盖 global | `TestPrivateAliasBeatsNewerGlobalAlias`、`TestPrivateAliasOverridesNewerGlobalAlias` |
| Episode/claim 预算 | `TestEpisodeBudgetStopsUnboundedGrowth`、`TestClaimBudgetIsBoundedPerOwnerAndTopic` |

## 3. 其他关键测试

- `TestPostgresAppEndToEnd`：新 app + PG + dry-run 全链路。
- `TestWebPagesAndApprovalFlow`：页面包含断言、token、审批、解释 API。
- `TestOpenAICompatibleClient`：本地 httptest 验证兼容协议。
- `TestCommentSendPlatformAck`、`TestSendOneBot`：平台发送请求/回执。
- `TestLLMFailureDoesNotAck`、`TestSenderFailureDoesNotAck`：失败不冒充说过。
- `TestRunnerRetryAndDead`：任务重试与死信。
- `TestEmbeddingJobSuccessAndFailureRetryDead`：向量回填成功、重试、死信。
- `TestEmbeddingFailureDoesNotBlockReply`：向量失败不阻断结构化事实与回复。
- `TestSummaryAndReflectionJobs`：摘要/反思成功与失败保留旧叙事。
- `TestActorEvictionIsBoundedAndReentryRecovers`：actor 有界淘汰与重入恢复。
- `TestUserLocksEvictOnlyWhenIdle`：用户锁只在无引用时回收。
- `TestChannelFailureIsIsolatedAndReconnects`：单通道失败隔离与恢复审计。
- `TestDBReadinessFailureFailsFast`：DB 健康检查失败 fail fast。
- `TestAccountStateMachineLoginExpireRiskAndReauth`：账号本地状态机。
- `TestGrowthPendingApproveRejectWithAudit`：成长审批与审计。
- `TestRealPersonaLiveBudget`：真实人格在直播段 3000 token 内截断。

### 本轮硬化验收结果

已实际执行（2026-11-26）：

```text
gofmt -l .                                      无输出
go vet ./...                                    PASS
go test ./...                                   PASS
go test -race ./internal/core/... ./internal/runtime/... PASS
go build ./...                                  PASS
```

PostgreSQL（独立 `raisemyfish_refactor`，端口 5433）：

```text
TestPostgresEventSceneSelfActionMemory                 PASS
TestPostgresOpportunityRetryAndActionResume            PASS
TestPostgresAppEndToEnd                                PASS
TestPostgresRestartDoesNotResend                       PASS
TestPostgresRunStartupWarmRestoresScene                PASS
TestPostgresViewerMemoryExtractAndContextInjection     PASS
```

未验证项：真实 B站/QQ 外发、真实视觉/ASR/搜索、真实旧生产库导入，以及真实平台 SLA。

### 2026-11-27 真实闭环复核

本轮新增并通过：

```text
gofmt -l .                                         无输出
go vet ./...                                       PASS
go build ./...                                     PASS
go test ./... -count=1                             PASS
go test -race ./internal/core/... ./internal/runtime/... ./internal/app/... PASS
```

PostgreSQL 同一 `_refactor` 库连续运行：

```text
first  run: ./internal/adapters/postgres ./internal/app -run TestPostgres PASS
second run: 同一 DSN 重跑                                  PASS
```

本轮定向测试：

```text
TestBackgroundWatchAutoObservesAndInjectsPerception
TestWatchToolUsesLiveThreadMapping
TestPipelineSourceMapsNumericStreamToLiveThread
TestAppRunRecoversOpenOpportunityWithoutDuplicateSend
TestDefaultWatchBuildAttemptsVisionAndAudio
TestPipelineSourceVisionFailureStillReturnsAudio
TestPipelineSourceAudioFailureStillReturnsVision
TestApprovalRejectAndResumeKeepOpportunityAndPrivateScopeConsistent
TestPrivateAliasBeatsNewerGlobalAlias
TestPrivateAliasOverridesNewerGlobalAlias
TestReportedOrThirdPartyPreferenceIsNotCurrentUserPreference
TestEpisodeBudgetStopsUnboundedGrowth
TestClaimBudgetIsBoundedPerOwnerAndTopic
```
