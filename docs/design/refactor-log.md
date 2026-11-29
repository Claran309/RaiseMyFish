# 认知核心重构日志

> 记录原则：只写有证据的结论；测试未过不得写“完成”。

## 2026-11-25 · Phase 0 基线与边界

### 已完成

- 阅读重构目标、执行手册、蓝图、架构审查与现有主线文档。
- 确认当前仓库为成熟逐事件实现，不是空壳；采用新脊柱并行、最终删旧世界的路线。
- 建立新架构 ADR：`docs/design/refactor-adr.md`。
- 盘点现有大文件：旧 `cmd/fishd`、`internal/brain/context.go`、
  `internal/database/memories.go`、`internal/scheduler` 等，均列入最终删除或替换范围。
- 确认本机 Go 版本为 `go1.27.0 windows/amd64`，满足 Go 1.25+。
- 确认 Docker CLI 存在但当前 daemon 未运行；PostgreSQL 客户端不在 PATH。

### 基线命令

| 命令 | 结果 | 说明 |
|---|---|---|
| `go vet ./...` | 通过 | 2026-11-25 本地执行 |
| `go build ./...` | 通过 | 2026-11-25 本地执行 |
| `gofmt -l .` | 有既有输出 | 旧代码与 `tmp/` 中已有未格式化文件，非本次引入 |
| `go test -timeout 20m ./...` | 运行中 | 结果见下一节 |

既有 `gofmt` 输出（基线，不得假称本次引入）：

- `internal/bili/dm.go`
- `internal/brain/context_test.go`
- `internal/collector/dm/bili_test.go`
- `internal/collector/dm/dm_image_test.go`
- `internal/collector/dm/switch_test.go`
- `internal/database/privacy_integration_test.go`
- `internal/database/web_cleanup_integration_test.go`
- `internal/liveview/liveview.go`
- `internal/memory/extract_test.go`
- `internal/memory/extractor.go`
- `internal/memory/extractor_test.go`
- `internal/memory/extractworker/jobs_test.go`
- `internal/proactive/proactive.go`
- `internal/proactive/vision.go`
- `internal/store/usage.go`
- `internal/watch/recorder.go`
- `internal/watch/watch.go`
- `internal/web/memory_write.go`
- `tmp/archive-2026-11-23-root/tmp_memory_report.go`
- `tmp/review-20261110/contextbudget/main.go`
- `tmp/review-20261110-reproduction/contextbudget/main.go`
- `tmp/statsprobe/main.go`

### 环境与数据库

- 未读取 `.env`。
- 未发现已设置的 `FISH_REFACTOR_DSN` / `FISH_TEST_DSN`。
- Docker daemon 未运行，暂不能启动本地 PG 容器；新架构先用 in-memory adapter
  完成单元/场景验收，PG 集成测试在环境可用后补跑。
- 所有破坏性数据库操作必须校验库名包含 `_refactor` 或 `_test`。

### 风险

- 旧全量测试耗时较长，且包含依赖外部环境的集成测试；必须区分真实失败与跳过。
- 旧代码存在基线 `gofmt` 未格式化项；最终阶段统一格式化新代码，旧世界删除后再要求全仓无输出。
- 真实 B站/QQ 外发不在安全测试范围；使用 fake/dry-run 验证协议与账本。

## 后续阶段

| 阶段 | 状态 | 证据 |
|---|---|---|
| Phase 1 新脊柱 | 完成 | 新 core/event/scene/action/context、PG baseline、fake/dry-run 全链路 |
| Phase 2 Scene/Attention/Live | 完成 | RoomActor、Attention、WorkerPool、600/min 证据 |
| Phase 3 Self/Presence/Operator | 完成 | presence gap、reason 注入、narrative、fact guard、operator HTTP/CLI |
| Phase 4 Context/Memory | 完成 | ContextSnapshot（后续新增 Perception 段）、MemoryBrief、pgvector 混合检索、MMR、遗忘、摘要 |
| Phase 5 Channels/Tools | 完成 | B站 live/comment/DM、QQ OneBot、ToolGateway、审批/审计 |
| Phase 6 Web/Obs/Resilience | 完成 | 最小面板、explain、指标、健康、暂停/降级、故障测试 |
| Phase 7 删除旧世界 | 完成 | 旧认知层/入口/迁移移出主模块；平台资产保留 |

## 2026-11-26 · Phase 1-6 实现证据

### 新代码

- `internal/core/*`：事件、场景、自我、记忆、上下文、注意力、动作、策略、人格、
  社交、感知、模型端口。
- `internal/runtime/*`：room / worker / jobs / contextproviders。
- `internal/adapters/*`：postgres、inmem、llm、bilibili、qq、dryrun。
- `internal/app`：生产装配、demo 装配、`Main`、`CtlMain`。
- `internal/operator`：主人控制面、事实检测、工具网关。
- `internal/obs`：指标、trace 上下文、审计、zap JSON 日志。
- `internal/web`：最小面板与 API。
- `internal/config`：新配置，不兼容旧 key。

### 测试结果

```text
go test ./internal/core/... ./internal/runtime/... ./internal/operator/... \
  ./internal/app ./internal/web ./internal/config ./internal/adapters/...
→ 全部 PASS

go test -race ./internal/core/... ./internal/runtime/...
→ 全部 PASS

go vet（新架构包）
→ PASS
```

PostgreSQL：

- 独立 cluster：`tmp/pg-refactor`，端口 5433，本地 trust。
- 数据库：`raisemyfish_refactor`（仅 `_refactor`）。
- `Migrate` + `Ready` 通过。
- `TestPostgresEventSceneSelfActionMemory` 通过。
- `TestPostgresAppEndToEnd` 通过。
- `TestPostgresRestartDoesNotResend` 通过。

### 十个验收场景

全部通过：

```text
TestScenarioAliasWithoutSummarizer
TestScenarioSocialObservationNotUserFact
TestScenarioOfflineGapAndOwnerInjection
TestScenarioHumorThenFactFrame
TestScenarioFactGuardVerdicts
TestScenarioDMDoesNotEnterLiveContext
TestScenarioRestartRebuildsWithoutDuplicateSend
TestScenario600PerMinuteBounded
TestScenarioVectorFailureKeepsPinnedAlias
TestScenarioToolApprovalAndAudit
```

600/min 本机实测（fake LLM + dry-run）：

```text
elapsed≈29ms, sent=40, duplicated=0, opportunities=40,
deferred=80, dropped=0,
reply p50≈514µs, p95≈1.06ms
```

说明：这是 fake LLM 的调度/账本上限，不是生产 SLA。

### 安全/隐私

- 未读取 `.env`。
- 真实平台与真实 LLM 未被自动化测试调用。
- 发送/模型/工具失败测试均断言不产生 acked。
- DM 私密记忆未进入直播 ContextSnapshot。
- B站/QQ发送测试使用 httptest 与 fake 回执。

## 2026-11-26 · 删除旧世界

并发写入者停止后完成最终切换：

- `cmd/fishd` / `cmd/fishctl` 已替换为新入口；
- 旧 scheduler/brain/reasoning/presence/proactive/viewer/store/database、
  旧 conversation window、旧 web 页面、旧 config、旧 migrations 已移出主模块；
- 旧代码归档到工作区外的 `D:\CodeStudy\RaiseMyFish-legacy-archive`；
- 保留平台协议（bili/collector/sender）、人格、知识、安全/隐私测试、
  personaeval、watchdog、skills、webtools、trace/metrics/logview 等资产；
- `internal/event` / `internal/conversation` 仅保留平台协议 DTO 与会话键；
- 根目录临时文件、`fishd.exe`、旧启动脚本已清理；
- 全仓 `gofmt -l .` 无输出。

最终门禁：

```text
go test ./...                  PASS
go vet ./...                   PASS
go test -race ./internal/core/... ./internal/runtime/... PASS
go build ./...                 PASS
golangci-lint run ./...        0 issues
```

新 `cmd/fishd` 实启动：

```text
/healthz 200
/readyz 200
/api/overview 200
/metrics 200（含 fish_llm_calls_total/token）
```

全仓 `go test ./...` 实测：`internal/knowledge` 约 376s，其余包全部 PASS。

## 2026-11-26 · 独立验收缺口修复

### P0

- `App.Run` 在 attention 前执行 `Room.WarmRecent`。默认扫描上限 512 线程、
  恢复 32 个，优先未结问题/承诺，单线程最多补 500 条快照后事件；
  单线程损坏跳过并记录，顶层 DB 错误 fail fast。
- App 启动持久 job runner，注册 `memory.embedding`、`memory.summary`、
  `self.reflection`、`memory.cleanup`。
- 新增 embedding adapter、pending/update 仓储与查询 embedding；
  embedding 失败回退文本/trigram/结构化事实，不阻断回复。
- 删除无消费者的 `outbox` 表。

### P1

- room actor 与 worker 用户锁加入 refs/idle TTL 安全淘汰；
  有引用、排队或处理中时不删除。
- 通道启动改为独立 supervisor：单通道 degraded + 指数退避；
  恢复写审计。DB readiness 仍 fail fast，文档明确外部 supervisor。
- 新增 room/worker/operator/social 直接测试。
- 新增显式 `room.Manager + worker.Pool + fake reasoner + dry-run` 600/min 测试。
- 新增账号本地状态机（fake 登录/过期/风控/reauth）。
- 成长候选接入 Operator/Web/CLI，`pending → approved/rejected` 全程审计。
- 拆分 `room.go` 与 `providers.go` 到 500 行内。

### 新增/关键测试

```text
TestPostgresRunStartupWarmRestoresScene
TestAppRunWarmsSceneBeforeAttention
TestWarmSkipsCorruptThread
TestActorEvictionIsBoundedAndReentryRecovers
TestUserLocksEvictOnlyWhenIdle
TestEmbeddingJobSuccessAndFailureRetryDead
TestEmbeddingFailureDoesNotBlockReply
TestSummaryAndReflectionJobs
TestModelSummaryFailureKeepsDeterministicResult
TestChannelFailureIsIsolatedAndReconnects
TestDBReadinessFailureFailsFast
TestAccountStateMachineLoginExpireRiskAndReauth
TestGrowthPendingApproveRejectWithAudit
TestLoad600UsesRealRoomManagerAndWorkerPool
```

600/min 显式真实 runtime 路径本机数据：

```text
elapsed≈82ms, sent=60, duplicate=0, opportunities=60,
busy=268, deferred=968, dropped=0, max_queue=4,
reply p50≈3.92ms, p95≈7.69ms
```

该数据只证明 fake reasoner + dry-run 下的有界调度，不是平台 SLA。
逐项修复前/后证据与未验证真实平台项见
`docs/design/acceptance-gap-fix-report.md`。

### 本轮最终门禁

```text
gofmt -l .                 无输出
go vet ./...               PASS
go test ./...              PASS
go test -race ./internal/core/... ./internal/runtime/... PASS
go build ./...             PASS
golangci-lint v2.15.0 run ./...  0 issues
```

PostgreSQL（`raisemyfish_refactor`，端口 5433）：

```text
go test ./internal/adapters/postgres ./internal/app -count=1
→ PASS
```

真实进程冒烟（通道 disabled、dry-run、独立 PG）：

```text
/healthz 200 {"status":"ok"}
/readyz  200 {"status":"ready"}
/api/overview 200
```

## 2026-11-26 · 上下文注入与 ReAct 收尾

### 上下文

- adapters 统一映射 mention/Salience/Tags；Scene 增加 Mention，Attention 增加 mustReply。
- `memory.extract` 接入事件游标、质量门、claim/fact 分离、去重、预算与 evidence。
- `viewer_profile` 接入 ParticipantCard.Facts；live/DM 分 scope。
- 最近 summary 通过 MemoryBrief.Summaries 回注。
- SelfCard.Gap/RecentActions 接线；gap 公私有原因分离，旧 gap 24h TTL。
- Scene.Topics 从文本+tags 生成；relationship 分参与检索；narrative 聚合多线程。

### ReAct / 看播

- 新增 toolruntime：native tool calling 优先，JSON ReAct fallback。
- worker 路由 fast/deep；工具 Evidence 进入最终 ContextSnapshot。
- 工具失败降级单步；reflection 失败保留原稿；记录延迟/token。
- worker per-job recover。
- internal/watch 通过 perception adapter 接回；默认关闭。

### 迁移

- 新增 viewer/profile、perception、提炼游标、legacy import provenance schema。
- `fishd import-legacy -dry-run` 只读旧库，质量门与隔离报告。

详见 `docs/design/context-injection-fix-report.md`。

### 上下文注入轮最终门禁

```text
gofmt -l .                 无输出
go vet ./...               PASS
go test ./...              PASS
go test -race ./internal/core/... ./internal/runtime/... PASS
go build ./...             PASS
golangci-lint v2.15.0 run ./...  0 issues
```

PostgreSQL：

```text
go test ./internal/adapters/postgres ./internal/app -count=1
→ PASS
```

真实进程冒烟（watch=false、通道 disabled、dry-run）：

```text
/healthz 200
/readyz 200
/api/overview 200
```

## 2026-11-26 · 最终硬化（默认看播/ASR + 完整 ReAct）

### 生命周期

- Opportunity 增加 trigger 投影、attempts、next_retry_at、last_error；
  `open → claimed → retry_wait → completed/dead/expired|rejected`，不再用 dropped 吞临时失败。
- Room 先保存机会再提交 worker；提交失败回到 retry_wait；启动恢复 claimed。
- Action 增加 attempts/next_retry_at/last_error 与 retry_wait/unknown/dead；
  发送未知只核验，启动调用 `Dispatcher.Resume`；成功发送但记账失败不会重发。
- 新增 LLM/上下文/快照临时失败、发送可重试/未知、dead、Resume、@失败终达测试。

### 看播/ASR

- `[watch]` 默认 enabled/auto_start；后台 supervisor 立即观察并按 interval 运行；
  失败指数退避、WatchStatus 可见、异常不拖死主循环。
- 视觉与音频独立 Observation；watch_stream/transcribe_audio 语义拆分；
  工具级超时覆盖录制+视觉/ASR；7.2s 慢速 fake recorder 测试通过。
- 缺 ASR 允许 vision-only，缺视觉允许 audio-only，两路不可用文本照常。

### 上下文/记忆

- Opportunity 持久化触发事件顺序/文本/发送者/目标与合并原因；
  ContextSnapshot 新增不可裁“本轮触发”段；工具 Query 与 reply target 绑定当前机会。
- 公开稳定偏好/事实使用主体级 thread_id=''；DM 私密 scope 保持隔离；
  alias 支持全局公开绑定 + 线程覆盖，围观建议只进 social_observation。
- Episode 使用真实 source_event_ids，每条来源写 memory_evidence；
  claim 注入带未核实标签；语气归一化去重，玩梗不误杀稳定偏好。

### ReAct

- reasoner.Message 保留 system/user/assistant(tool_calls)/tool(tool_call_id)。
- 一轮多个 tool call 全部执行，未知/失败作为 tool result 回填；native 优先，
  协议失败/不支持明确降级 JSON；httptest 断言第二轮消息与 tool schema 预算。

### 运维

- `/api/status` 与 overview 增加 opportunity/action retry/dead/unknown、WatchStatus、
  记忆质量指标；explain 返回关联 Opportunity。
- `server.go` 拆分状态聚合到 `status.go`，保持 500 行内。

最终门禁与 `_refactor` PostgreSQL 结果见 `docs/design/final-hardening-report.md`。
