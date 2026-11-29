# RaiseMyFish · 单主体陪伴 Agent

一条 AI 肥鱼的多通道陪伴系统。B站直播、评论、私信与 QQ 是同一主体的感官和口舌，
共享场景、自我状态、长期记忆与动作账本，不是四个各自为政的机器人。

> 当前状态：**最终硬化验收通过（本地可复现闭环）**。真实平台/模型/视觉/ASR/搜索
> 与真实旧生产库仍未验证；测试仅使用 fake、httptest、dry-run 与 `_refactor` PG。

## 核心模型

```text
Channel Adapter
  → EventLog（幂等 + 全局 seq）
  → SceneActor（房间/线程当前态，单写者）
  → Attention（产出 0..N 个 ReplyOpportunity）
  → WorkerPool（同用户串行，跨用户并行）
  → ContextCompiler（唯一 ContextSnapshot）
  → Fast 单步 或 ReAct/ToolLoop（native tool / JSON fallback）
  → ActionProposal → Policy / Approval
  → ActionLedger → Sender → Receipt
  → Reflection / Memory Extract / Self
```

关键约束：

- 事件不等于回复；沉默是合法输出。
- 直接 @/回复鱼是 mustReply；普通噪音仍沉默，暂停/重复限频仍生效。
- 房间锁只保护场景更新与动作提交，不包住 LLM 调用。
- 上下文只有一个入口：`SelfCard + SceneDigest + PinnedFacts + MemoryBrief + ...`。
- 称呼、边界、承诺、关系是结构化一等对象，不靠 prompt 临时记忆。
- 隐私在 repository/SQL 层强制：DM 不进公开上下文。
- 只有 verified receipt 才算“说过”；失败不会写进自传。
- 事实检测查 presence/action/event 账本，返回 supported/contradicted/unknown。
- 启动时做有界 warm：只恢复最近窗口/未结事项相关线程，不扫描全部事件。
- 观众档案按 scope 注入：live 只读 public/room，DM 只读该 peer 的 private。
- `memory.extract` 把稳定偏好/事实/情景写入长期记忆，垃圾闲聊与无证据推断不写。
- 最近 summary、观众 Facts、Relationship.Summary、SelfCard.Gap/RecentActions 被动注入。
- 复杂问题/私信/评论/事实核验/看播走 ReAct 工具循环；简单直播短句单步快回复。
- 看播/ASR 只把 Observation 摘要注入上下文；原始帧不塞 prompt。
- 看播默认主动运行；`auto_start=true` 时后台按间隔观察，视觉/音频分路失败只降级该模态。
- 单通道失败只标记 degraded 并退避重连；数据库 readiness 失败则 fail fast，交给外部 supervisor。
- embedding、摘要、反思、清理由持久 job runner 执行；向量失败不阻断文本/结构化检索。
- 回复机会有 `open/claimed/retry_wait/completed/dead/expired|rejected` 状态；
  临时生成/上下文/发送失败在原机会上退避重试，超限进入可见 dead。
- 发送结果 unknown 只做只读核验；启动时 `Dispatcher.Resume` 恢复 sending/unknown，
  已确认回执只补记账，不重发。
- ContextSnapshot 固定包含“本轮触发”段，工具查询与回复目标绑定当前 Opportunity，
  不从整个 scene 猜测。

## 目录

```text
cmd/fishd             主服务入口（只依赖 internal/app）
cmd/fishctl           运维/主人 CLI

internal/core/        纯领域：event/scene/self/memory/context/attention/action/policy...
internal/runtime/     room actor、worker、jobs、context providers
internal/adapters/    postgres、llm、bilibili、qq、dryrun、inmem
internal/app/         装配与生命周期
internal/operator/    主人控制面、事实检测、工具网关
internal/obs/         指标、审计、zap 日志
internal/web/         最小运维面板与 API
internal/config/      新配置（不兼容旧 key）
```

平台协议资产保留在 `internal/bili`、`internal/collector`、`internal/sender`；
人格/评测/知识素材保留在 `personas/`。

## 快速启动

前置：Go 1.25+、PostgreSQL 17 + pgvector + pg_trgm、Node（仅直播通道）。

```powershell
Copy-Item config/fishd.example.toml config/fishd.toml
$env:FISH_REFACTOR_DSN = "postgres://user@127.0.0.1:5432/fish_refactor?sslmode=disable"
$env:FISH_OPERATOR_TOKEN = "change-me"

go run ./cmd/fishd -config config/fishd.toml migrate
go run ./cmd/fishd -config config/fishd.toml run
```

旧数据 dry-run：

```powershell
$env:FISH_LEGACY_DSN = "postgres://readonly@legacy/raisemyfish"
go run ./cmd/fishd -config config/fishd.toml import-legacy -dry-run -report state/legacy-import-report.json
```

面板：`http://127.0.0.1:8090`
健康：`/healthz`、`/readyz`、`/metrics`

> baseline migration 只允许数据库名包含 `_refactor` 或 `_test`。
> 不做旧表/旧配置/旧 API 迁移。

## 通道

| 通道 | 采集 | 发送 |
|---|---|---|
| B站直播 | Node 子进程 WS | NodeTransport prepare→permit→commit→result |
| B站评论 | 消息中心增量，ack 后提交游标 | 评论接口 POST，记录平台 rpid |
| B站私信 | 会话轮询，逐条 ack 后推进水位 | 私信接口 SendMessage，记录 msg_key |
| QQ | OneBot 11 webhook | OneBot 11 HTTP API |

真实外发未在自动化测试中调用；测试只使用 fake、httptest 与 dry-run。

## 主人控制面

```powershell
fishctl status
fishctl ask "你昨天为什么没上线"
fishctl pause "维护"
fishctl resume
fishctl approve <action-id> "同意"
fishctl explain <snapshot-id>
fishctl growth
fishctl growth-approve <growth-id> "证据充分"
fishctl growth-reject <growth-id> "证据不足"
```

“为什么这样回复”由 `ContextSnapshot.Manifest + budget + policy hints + action` 回答。
成长候选只做 `pending → approved/rejected`，批准/拒绝都写审计。

## 测试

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

十五个硬化验收场景与证据见 [`docs/testing.md`](docs/testing.md)、
[`docs/design/refactor-log.md`](docs/design/refactor-log.md)。

## 已支持 / 未验证

已支持（本地 fake/httptest/_refactor PG 已验证）：

- 机会重试/死信、动作 unknown 核验、启动恢复；
- 默认后台看播、视觉/音频分路、慢速 pipeline 工具预算；
- 触发消息绑定、跨公开通道主体事实、DM 私密隔离；
- Episode source_event_ids + memory_evidence；
- native tool call 多轮完整消息回环与 JSON ReAct 降级；
- 面板/API 的 retry/dead/watch/记忆质量指标。

未验证（不得写成已通过）：

- 真实 B站/QQ 外发与真实登录/风控；
- 真实视觉模型、真实 ASR、真实搜索源；
- 真实旧生产库迁移（本机无 `FISH_LEGACY_DSN`，仅有 synthetic fixture）；
- 真实平台上的 600/min SLA。

## 文档

| 文档 | 内容 |
|---|---|
| [`docs/02-architecture.md`](docs/02-architecture.md) | 新架构、边界、一致性 |
| [`docs/05-context.md`](docs/05-context.md) | ContextSnapshot、预算、manifest |
| [`docs/06-memory.md`](docs/06-memory.md) | 权威层级、混合检索、遗忘 |
| [`docs/presence.md`](docs/presence.md) | 在场、自我、关系、承诺、事实检测 |
| [`docs/operator.md`](docs/operator.md) | 主人 API/CLI、审批、审计 |
| [`docs/config.md`](docs/config.md) | 配置与环境变量 |
| [`docs/runbook.md`](docs/runbook.md) | 启动、故障、恢复 |
| [`docs/design/context-injection-fix-report.md`](docs/design/context-injection-fix-report.md) | 上下文注入/ReAct/看播/迁移修复证据 |
| [`contracts/`](contracts/) | 新接口契约 |

## License

MIT，见 [`LICENSE`](LICENSE)。
