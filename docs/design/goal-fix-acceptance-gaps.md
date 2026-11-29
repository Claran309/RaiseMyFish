# Codex Goal：修复重构验收缺口

你是本项目的首席工程师。刚完成的全量重构已经有新认知骨架，但独立验收发现了若干生产接线和证据缺口。现在执行一个**单 Goal 收尾修复任务**：不要重做架构，不要新增产品功能，把下面列出的缺口全部修完、补测试、更新文档，最后给出一份可复核的收尾报告。

## 1. 先读

- `docs/design/goal-refactor.md`
- `docs/design/refactor-adr.md`
- `docs/design/refactor-log.md`
- `docs/design/final-report.md`
- `docs/design/architecture-review-2026-11-25.md`
- `README.md`、`docs/02-architecture.md`、`docs/05-context.md`、`docs/06-memory.md`、`docs/presence.md`、`docs/operator.md`、`docs/runbook.md`
- `cmd/`、`internal/core/`、`internal/runtime/`、`internal/adapters/`、`internal/app/`、`internal/operator/`、`internal/web/`

本 Goal 的优先级高于上述文档中的“已完成”表述。发现文档与代码不一致时，以本 Goal 的修复要求为准，并同步修正文档。

## 2. 必须修复的 P0

### P0-1 生产启动恢复场景

现状：

- `internal/app/app.go` 的 `App.Run` 没有调用 `internal/runtime/room` 的 `Warm`。
- `Room.Warm` 目前只在 `internal/app/postgres_integration_test.go` 和 `scenario_recovery_tools_test.go` 里被手动调用。
- 结果：重启后旧场景、旧 open question、旧 alias/boundary/commitment 不会主动进入 actor；只有新事件到达对应线程时才 lazy load。

要求：

- 在新进程启动、开始 attention tick 之前，恢复活跃场景。
- 不要简单全量加载所有线程 × 所有事件；实现有界 warm：按最近时间窗、活跃线程、未结清承诺/问题优先。
- 失败策略明确：数据库错误可 fail fast；单个线程损坏记录记录错误并跳过，不拖垮全部恢复。
- 增加生产路径测试：先写入事件，关闭 App，再启动新 App，不手动调用 `Room.Warm`，也能看到旧场景/旧称呼/旧问题。
- 评估并限制 warm 的时间/内存；不要用 10k 线程 × 10k 事件的无界循环。

### P0-2 异步任务、embedding 与 outbox 真正接线

现状：

- `internal/runtime/jobs` 有 `Runner`/`Handler`，但 `internal/app` 没有启动它。
- `outbox` 表存在，但没有 worker。
- `internal/runtime/contextproviders/providers.go` 调 `memory.BuildBrief(..., nil, ...)`，没有 embedder。
- 结果：pgvector schema/查询代码存在，但语义召回没有真正运行；摘要/反思/清理任务只有骨架。

要求：

- 在 `App` 中启动 `jobs.Runner`，实现并注册：
  - `embedding`：为 memory item 生成/更新 embedding；失败可重试，不阻塞回复。
  - `summary`：至少把确定性日摘要接入 job；有模型时补模型摘要，模型失败保留确定性结果。
  - `reflection`：用 `Reasoner` 做一次受预算约束的自我反思，失败保留旧叙事；没有模型时明确跳过，不伪造。
  - `cleanup`：记忆衰减/归档/过期清理。
  - `outbox`：要么真正消费 outbox，要么删除未使用表和死代码；不要留“看似有、实际没有”的组件。
- 增加 embedder adapter（可复用现有 embedding 客户端），接入 memory 写入与查询；embedding 失败时结构化/文本检索仍可用。
- 增加 jobs 的 claim/retry/dead 测试，以及“embedding 失败不阻塞回复”的测试。
- 更新 `docs/design/final-report.md` 与 `docs/design/refactor-log.md`，不要继续把“schema 存在”写成“语义召回已运行”。

## 3. 必须修复的 P1

### P1-1 actor 与锁的长期增长

- `internal/runtime/room/room.go` 的 `actors` map 没有空闲淘汰。
- `internal/runtime/worker/worker.go` 的 `userLock` map 没有回收。
- 为 idle actor/lock 增加 TTL/引用计数/安全淘汰；不能在仍有 goroutine/等待者时删除。
- 增加测试：大量 DM/线程后 actor/lock 数量有界；淘汰后重新进入可正常恢复场景。

### P1-2 通道故障与 DB 故障策略

- `internal/app/app.go` 当前任一通道 `Start` 失败或 DB readiness 失败会退出整个进程。
- 明确并实现：
  - 单通道失败不应拖垮其他通道；标记 degraded、记录错误、按退避重连。
  - DB 不可用时可以 fail fast，但必须有明确 supervisor 策略；如果保留外部 Docker restart，文档写清楚；如果恢复 `fishwatchdog`，补上真实启动与健康检查。
  - 不要声称“进程内自愈”但实际没有。
- 增加故障测试：单通道失败、DB 健康检查失败、恢复后的行为。

### P1-3 测试与证据补强

- 给 `internal/runtime/room`、`internal/runtime/worker`、`internal/operator`、`internal/core/social` 增加直接测试。
- 600/min 场景不能只用 inmem shortcut；至少用真实 `room.Manager + worker.Pool + fake reasoner + dry-run sender` 验证：
  - 同用户串行、跨用户并行；
  - 队列满时明确 defer/drop，不无界积压；
  - 不重复发送；
  - P50/P95 有记录，但不冒充真实平台 SLA。
- PG 集成测试必须覆盖生产 `App.Run` 启动恢复，不只测试手动 `Room.Warm`。

### P1-4 账号与成长控制面

- `account` 目前只是 `credential_ref` + 通道健康。
- 至少补齐本地状态机：`logged_out → logging_in → active → expired/risk_control → reauth`，以及健康事件。
- 如果真实扫码/验证码链路需要凭据或平台接口，允许保留为“本地状态机 + fake 测试”，但要在文档中明确未联调，不得伪造真实登录。
- `self_growth_log` 已有门槛，但 Operator/Web 没有审批入口；补最小 `list pending / approve / reject` API 与页面/CLI。

### P1-5 代码卫生与文档

- `internal/core/scene/scene.go`、`internal/runtime/room/room.go`、`internal/runtime/contextproviders/providers.go` 超过 500 行软上限；如本 Goal 触及这些文件，按职责拆分，保持行为不变。
- 修正 README 中面板端口 `8090` 与示例配置 `18090` 的不一致。
- 修正所有“已完成/已实现”但与代码不符的表述。
- 更新 `docs/design/final-report.md` 的剩余风险，写清真实平台、账号、反思、outbox 状态。

## 4. 执行方式

- 这是一个单 Goal；自己在内部按 P0 → P1 顺序推进，不要问主人“先做哪个”。
- 每修一项：写测试 → 跑测试 → 更新 refactor-log → 再进下一项。
- 不新增产品功能；不接真实外发；不删除平台协议资产、人格、知识、有效安全/隐私测试。
- 不读取 `.env`；DB 只用 `FISH_REFACTOR_DSN`，破坏性操作只允许 `_refactor`/`_test` 库。
- 不自动 commit/push，除非主人明确授权。

## 5. 验收命令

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

如果 `golangci-lint` 不在 PATH，记录“未能独立执行”，不要声称 0 issues；如果可用，运行并记录版本与结果。

## 6. 必须新增的验收场景

1. **生产重启恢复**：不手动 `Room.Warm`，启动后旧场景/旧称呼/旧 open question 仍可用。
2. **embedding job**：新记忆生成 embedding；embedding 失败时结构化称呼/边界/承诺仍可用。
3. **summary/reflection job**：job 成功、失败重试、死信；模型失败不覆盖旧叙事。
4. **outbox**：有 worker 或明确删除；不能留空心组件。
5. **actor 淘汰**：大量线程后 actor 数量有界；淘汰后重新进入可恢复。
6. **通道故障隔离**：单通道失败不杀其他通道；恢复后继续。
7. **账号状态机**：fake 登录/过期/风控/reauth 通过。
8. **成长审批**：pending → approve/reject，带审计。
9. **600/min**：真实 room/worker 路径，队列有界、无重复、延迟有记录。

## 7. 交付

- 代码修复与新增测试。
- 更新后的 `refactor-log.md`、`final-report.md`、README 和 runbook。
- 一份“验收缺口修复报告”：逐项列出修复前证据、修复后测试、仍未验证的真实平台项。
- 结束时只汇报结果，不要停在中间问主人“是否继续”。

## 8. 停止条件

只有真实凭据/真实平台外发/非 `_refactor` `_test` 的破坏性数据库操作，或环境确实无法运行时才停。其余问题自己决策、自己修、自己补测试。
