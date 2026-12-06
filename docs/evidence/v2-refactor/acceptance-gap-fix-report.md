# 验收缺口修复报告

> 日期：2026-11-26  
> 范围：独立验收指出的生产接线与证据缺口  
> 约束：未接真实平台外发；未读取 `.env`；破坏性数据库操作只发生在
> `raisemyfish_refactor`。

## 1. P0-1 生产启动恢复

**修复前证据**

- `App.Run` 不调用 `Room.Warm`；旧测试手动调用 `Room.Warm`。
- 原 `Warm` 扫描最多 10,000 个线程 × 每线程 10,000 条事件。

**修复后**

- `App.Run` 在 attention tick 前调用 `WarmRecent`。
- 默认扫描最近线程至多 512 个、恢复最多 32 个；优先未结问题/承诺，
  单线程只补快照后最多 500 条事件。
- 顶层 DB 错误返回；单个快照损坏记录后跳过。
- actor 默认空闲 30 分钟淘汰，不删除有引用/排队/处理中 actor。

**验证**

- `TestPostgresRunStartupWarmRestoresScene`：生产 `App.Run` 自动恢复旧称呼与 open question，
  不手动调用 `Room.Warm`。
- `TestAppRunWarmsSceneBeforeAttention`：内存装配同样验证。
- `TestWarmSkipsCorruptThread`、`TestWarmPrioritizesOpenQuestionWithinBound`。
- `TestActorEvictionIsBoundedAndReentryRecovers`。

## 2. P0-2 jobs / embedding / outbox

**修复前证据**

- `jobs.Runner` 未在 App 启动；embedding、summary、reflection、cleanup 无 handler。
- Context provider 调用 `BuildBrief(..., nil, ...)`。
- `outbox` 表存在但没有消费者。

**修复后**

- App 启动持久 job runner，注册：
  - `memory.embedding`
  - `memory.summary`
  - `self.reflection`
  - `memory.cleanup`
- 新增 OpenAI-compatible embedding adapter；记忆仓储支持 pending/update。
- Context 查询生成 query embedding；失败静默回退文本/trigram/结构化检索。
- 确定性 `day` 摘要先写入，模型摘要写 `day_model`；模型失败保留确定性结果。
- 无模型时 reflection 明确跳过；模型失败不覆盖旧叙事。
- 删除未使用 `outbox` 表与 ADR 中对应引用。

**验证**

- `TestEmbeddingJobSuccessAndFailureRetryDead`
- `TestEmbeddingFailureDoesNotBlockReply`
- `TestSummaryAndReflectionJobs`
- `TestModelSummaryFailureKeepsDeterministicResult`
- `TestMemoryProviderUsesEmbeddingAndFallsBackOnFailure`
- PostgreSQL `PendingEmbeddings/UpdateEmbedding` 集成断言
- `TestRunnerRetryAndDead`

## 3. P1-1 actor 与锁长期增长

**修复前证据**

- `room.Manager.actors` 与 `worker.Pool.locks` 只增不减。

**修复后**

- actor 使用 refs + pending + processing + idle TTL；只在完全空闲时淘汰。
- 用户锁使用 refs + idle TTL；有持有者/等待者时不删除。
- 重新进入 actor 时从持久化 scene 恢复。

**验证**

- `TestActorEvictionIsBoundedAndReentryRecovers`
- `TestUserLocksSerializeSameKeyAndAllowDifferentKeys`
- `TestUserLocksEvictOnlyWhenIdle`

## 4. P1-2 通道与 DB 故障

**修复后**

- 每个通道独立 supervisor：失败标 `degraded`、审计 `channel_failed`、
  指数退避重连；恢复写 `channel_recovered`。其他通道与主进程继续。
- DB readiness 失败仍 fail fast；Compose 使用 `restart: unless-stopped`，
  非 Docker 部署由外部 supervisor 拉起。

**验证**

- `TestChannelFailureIsIsolatedAndReconnects`
- `TestDBReadinessFailureFailsFast`

## 5. P1-3 直接测试与 600/min

新增直接测试：

- `internal/runtime/room/room_test.go`
- `internal/runtime/worker/worker_test.go`
- `internal/operator/operator_test.go`
- `internal/core/social/social_test.go`

`TestLoad600UsesRealRoomManagerAndWorkerPool` 显式使用真实 `room.Manager`、
`worker.Pool`、 fake reasoner、dry-run sender：

```text
输入=600
sent=60
duplicate=0
opportunities=60
busy=268
deferred=968
dropped=0
max_queue=4
reply p50≈3.92ms
reply p95≈7.69ms
```

该结果验证有界队列、同用户串行、跨用户并行、不重复发送和延迟样本；
不代表真实模型/平台 SLA。

## 6. P1-4 账号与成长控制面

- 新增 `internal/core/account` 本地状态机：
  `logged_out → logging_in → active → expired/risk_control → reauth`，
  健康事件有界 100 条，不含凭据。
- 成长审批接 Operator、`/api/growth/pending|approve|reject`、Web 页面与
  `fishctl growth*`；只允许 `pending → approved/rejected`，全程审计。

**验证**

- `TestAccountStateMachineLoginExpireRiskAndReauth`
- `TestHealthEventsAreBounded`
- `TestGrowthPendingApproveRejectWithAudit`
- `TestWebPagesAndApprovalFlow`
- `TestCtlGrowthCommands`

## 7. 仍未验证的真实平台项

- 真实 B站扫码/验证码/登录态刷新与风控恢复。
- 真实 B站直播/评论/私信发送与平台 429/风控。
- 真实 QQ OneBot 协议端。
- 真实 embedding/LLM 服务质量、限频与费用。
- 真实平台 P50/P95/SLA。
- 通过 approved 成长候选自动生成/启用新人格版本与回滚。

这些项目需要凭据或真实外部副作用，本轮按要求没有伪造验证。
