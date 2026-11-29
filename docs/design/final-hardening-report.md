# 最终硬化报告（2026-11-26）

> 结论：**最终硬化验收通过（本地可复现闭环）**。本地 fake/httptest/in-memory 与独立
> `raisemyfish_refactor` PostgreSQL 已完成验证；真实平台、真实模型、真实视觉/ASR/搜索
> 与真实旧生产库迁移仍未验证，不能据此宣称真实环境已联调通过。

> **2026-11-27 真实闭环补充**：已完成 `stream_id=100 -> thread_id=live:100`
> 看播映射、open/claimed 启动恢复、默认尝试 ASR、审批/拒绝/Resume 与 Opportunity
> 同生命周收口、DM 动作 private scope、私密 alias 覆盖 global alias、记忆主语与
> Episode/claim 预算，以及 PostgreSQL 连续两次运行和 `go test -race ./internal/app`。
> 当前区分如下：
>
> - **接线完成**：上一轮已完成的端口/字段/基础路径；
> - **真实闭环完成**：本报告第 1、2 节中本地 fake/httptest/in-memory 与
>   `_refactor` PostgreSQL 可复现证明的路径；
> - **仍未验证**：第 3、4 节列出的真实平台/模型/视觉/ASR/搜索/旧生产库/SLA。

## 1. 已修复

### 回复生命周期与发送幂等

- Opportunity 状态：`open/claimed/retry_wait/completed/dead/expired/rejected`。
- 机会先持久化再提交 worker；提交失败回到 `retry_wait`，启动恢复遗留 `claimed`。
- 机会持久化触发事件顺序、文本、发送者、目标与合并原因。
- Action 状态增加 `retry_wait/unknown/dead` 与 attempts/next_retry_at/last_error。
- 可确认未发送的发送错误退避重试；结果未知只调用 Verify，不盲目重投。
- `App.Run` 调用 `Dispatcher.Resume`；已确认回执只补账/写动作事件，不重发。
- 生成、上下文编译、快照保存、空输出与发送失败均有重试/死信路径。

### 看播/ASR

- 示例配置与默认配置均为 `watch.enabled=true`、`auto_start=true`、
  `vision_enabled=true`、`audio_enabled=true`。
- 后台 supervisor 启动后立即观察，再按 `watch.interval_seconds`（默认 60s）运行；
  失败指数退避、WatchStatus 可见，不阻塞文本回复。
- 视觉与音频独立 Observation；`watch_stream` 只看画面，`transcribe_audio` 只听音频。
- 工具级超时；慢速 fake recorder 覆盖 7.2 秒，验证不再被旧 6 秒常量切断。
- 缺 room/cookie/ASR 只降级 watch，不阻断 App、直播/评论/私信/QQ 文本链路。
- Observation 进入 PerceptionProvider，受 `observation_ttl_seconds` 限制。

### 触发绑定

- ContextSnapshot 新增不可裁 `本轮触发` 段，位于最近原文之前。
- `useTools`、工具 Question、工具默认查询、回复目标从当前 Opportunity 解析。
- A/B 同 tick 交错测试证明 A 的工具查询不会拿 B 的文本。

### 记忆

- Episode `SourceEventIDs []string` 使用真实事件 ID；每条来源写 `memory_evidence`。
- Episode 内容包含参与者、话题、引用片段与冲突/承诺/情绪显著点，不再是纯统计句。
- 稳定公开偏好/事实使用主体级 `thread_id=''`；线程 episode 保持线程级；
  DM 私密事实严格留在对应 peer 的 private scope。
- alias 支持全局公开绑定 + 线程/私密覆盖；围观称呼建议只写 social observation。
- claim 使用 `AuthorityClaim`，注入带“未核实/可能只是听说”标签。
- 玩梗语气不误杀稳定偏好；标点/空白/语气词归一化去重。

### ReAct

- reasoner 协议保留 system/user/assistant(tool_calls)/tool(tool_call_id)。
- native 一轮多 tool call 全部执行，结果按 tool_call_id 回填后继续下一轮。
- 未知工具/工具失败作为 tool result 回填；provider 不支持或协议失败明确降级 JSON。
- 工具有步数、调用数、超时、结果长度与 schema 数量上限；Evidence 进入最终快照。

### 可观测性

- `/api/overview`、`/api/status`、`/api/actions`、explain 与面板可见
  opportunity retry/dead、action retry/unknown/dead/resume、watch 状态/模态/失败、
  memory extracted/budgeted/skipped/episodes。
- `internal/web/server.go` 已拆分到 500 行以内。

## 2. 新增测试与真实执行结果

关键新测试：

```text
TestTransientLLMFailureRetriesSameOpportunityAndAcksOnce
TestContextCompileTemporaryFailureRetriesSameOpportunity
TestSnapshotTemporaryFailureRetriesSameOpportunity
TestRetryableSendFailureRetriesWithoutDuplicate
TestUnknownSendResumeNeverBlindResends
TestPermanentExhaustionBecomesVisibleDead
TestAppRunResumesSendingAndOnlyRecordsReceipt
TestBackgroundWatchAutoObservesAndInjectsPerception
TestSlowWatchToolIsNotKilledBySixSecondConstant
TestBackgroundWatchFailureDegradesWithoutStoppingText
TestPipelineVisionOnlyDoesNotReadAudio
TestPipelineAudioOnlyDoesNotCallVision
TestPipelineSourceVisionFailureStillReturnsAudio
TestBuildWatchSourceDegradesByModalityWithoutFailingStartup
TestInterleavedUsersBindToolsAndContextToOwnTrigger
TestPublicPreferenceCrossesChannelsWhilePrivateStaysScoped
TestEpisodeKeepsRealSourceEventsAndEvidence
TestNativeProtocolRoundTripCarriesToolCallIDsAndResults
TestNativeUnsupportedFallsBackToJSONReAct
TestOwnerAliasWinsOverCrowdSuggestion
```

本机执行结果：

```text
gofmt -l .                                     无输出
go vet ./...                                   PASS
go build ./...                                 PASS
go test ./...                                  PASS（2026-11-26）
go test -race ./internal/core/... ./internal/runtime/... PASS
```

`golangci-lint` 当前不在 PATH，本轮记录为“未执行”，不伪称 0 issues。

PostgreSQL（独立 `raisemyfish_refactor`，端口 5433）：

```text
TestPostgresEventSceneSelfActionMemory                 PASS
TestPostgresOpportunityRetryAndActionResume            PASS
TestPostgresAppEndToEnd                                PASS
TestPostgresRestartDoesNotResend                       PASS
TestPostgresRunStartupWarmRestoresScene                PASS
TestPostgresViewerMemoryExtractAndContextInjection     PASS
```

真实进程冒烟（示例配置、watch 缺 room/cookie、dry-run）：

```text
/healthz       200
/readyz        200
/api/overview  200
/api/status    200（watch=degraded，opportunity/action retry/dead 字段可见）
/metrics       200
```

## 3. 真实旧库迁移结果

本机 `FISH_LEGACY_DSN` **未设置**。因此：

- 未连接真实旧生产库；
- 未执行真实 dry-run/import；
- 只用 synthetic fixture 验证 importer 质量门、scope、去重、provenance 与 schema 报告；
- `LegacySource` 已支持探测旧表 columns，缺表/缺字段写 `report.schema.tables[*].missing`；
- 最终迁移数量、冲突与真实字段覆盖仍未知。

详见 `docs/design/legacy-import-dry-run-report.md`。真实旧库迁移不得据此报告声称完成。

## 4. 真实平台/模型/视觉/ASR/搜索未验证项

- 真实 B站直播/评论/私信发送与登录、风控、刷新；
- 真实 QQ OneBot 外发与 webhook；
- 真实 LLM native tool calling 的供应商兼容性；
- 真实视觉模型、真实 ASR 服务、真实搜索源；
- 真实平台 600/min SLA 与限频行为。

以上只通过 fake、httptest、dry-run 或本地构造响应验证；上线前仍需小流量 dry-run。

## 5. 剩余风险与接受理由

- **真实平台未知结果**：已强制 unknown 只核验，避免重复外发；仍需人工按平台回执处理。
- **后台看播双路各录一次**：当前保证模态语义与降级正确，真实成本可能高于共享录像；
  真实环境应先小流量观察，不应把 fake 预算当生产 SLA。
- **Episode deterministic 摘要**：可审计优先于文采；模型批量总结可在后续版本接入。
- **真实旧库字段漂移**：现在会显式报告缺字段，不静默跳过；需要在真实只读副本上复核。
- **golangci-lint 未执行**：环境没有 PATH；已用 gofmt/vet/build/test/race 作为本地门禁。

## 6. 2026-11-27 本轮新增闭环证据

- `live:100` + 房间 `100`：`TestBackgroundWatchAutoObservesAndInjectsPerception`、
  `TestWatchToolUsesLiveThreadMapping`、`TestPipelineSourceMapsNumericStreamToLiveThread`。
- 遗留 `open`：`TestAppRunRecoversOpenOpportunityWithoutDuplicateSend`。
- 默认 ASR：`TestDefaultWatchBuildAttemptsVisionAndAudio`、`TestWatchDefaultsActiveAndAllowsVisionOnly`；
  单路失败：`TestPipelineSourceVisionFailureStillReturnsAudio`、
  `TestPipelineSourceAudioFailureStillReturnsVision`、
  `TestBackgroundWatchAudioUnavailableKeepsVisionObservation`。
- 审批/拒绝/Resume：`TestApprovalRejectAndResumeKeepOpportunityAndPrivateScopeConsistent`、
  `TestAppRunResumesSendingAndOnlyRecordsReceipt`。
- alias 优先级：`TestPrivateAliasBeatsNewerGlobalAlias`、
  `TestPrivateAliasOverridesNewerGlobalAlias`。
- 记忆主语/预算：`TestReportedOrThirdPartyPreferenceIsNotCurrentUserPreference`、
  `TestEpisodeBudgetStopsUnboundedGrowth`、`TestClaimBudgetIsBoundedPerOwnerAndTopic`。
- API 映射：`TestWebPagesAndApprovalFlow` 断言 `/api/status` 与 `/api/overview`
  同时出现 `stream_id=100`、`thread_id=live:100`。

验收状态：上述本地闭环项通过；真实环境项仍未验证，不能写成“真实平台验收通过”。

当前门禁实测（2026-11-27）：

```text
gofmt -l .                                          无输出
go vet ./...                                        PASS
go build ./...                                      PASS
go test ./... -count=1                              PASS
go test -race ./internal/core/... ./internal/runtime/... ./internal/app/... PASS
```

`raisemyfish_refactor` 同一 DSN 连续两次运行：

```text
go test -count=1 ./internal/adapters/postgres ./internal/app -run TestPostgres
first run  PASS
second run PASS
```
