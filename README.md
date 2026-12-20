# RaiseMyFish · 单主体陪伴 Agent

一条 AI 肥鱼的多通道陪伴系统。B站直播、评论、私信与 QQ 是同一主体的感官和口舌，
共享场景、自我状态、长期记忆与动作账本，不是四个各自为政的机器人。

> 当前版本与实时验证状态见 **[`docs/status.md`](docs/status.md)**（单一真相页，避免多处状态漂移）。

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

- 事件不等于回复；沉默是合法输出；直接 @/回复鱼是 mustReply，普通噪音仍沉默。
- 房间锁只保护场景更新与动作提交，不包住 LLM 调用。
- 上下文只有一个入口：`SelfCard + SceneDigest + PinnedFacts + MemoryBrief + ...`（含不可裁「本轮触发」段）。
- 称呼、边界、承诺、关系是结构化一等对象，不靠 prompt 临时记忆。
- 隐私在 repository/SQL 层强制：DM 不进公开上下文。
- 只有 verified receipt 才算「说过」；发送结果 `unknown` 只做只读核验，启动 `Dispatcher.Resume` 绝不盲目重发。
- 事实检测查 presence/action/event 账本，返回 `supported/contradicted/unknown`。
- 看播/ASR 默认主动运行且视觉/音频分路降级，仅将 Observation 摘要注入上下文，原始帧不塞 prompt。
- 单通道失败只标记 degraded 并退避重连；数据库 readiness 失败则 fail fast。
- 回复机会完整状态机：`open/claimed/retry_wait/completed/dead/expired|rejected`。

## 目录

```text
cmd/fishd             主服务入口（只依赖 internal/app）
cmd/fishctl           运维/主人 CLI
cmd/mockllm           离线与压测假模型服务

internal/core/        纯领域：event/scene/self/memory/context/attention/action/policy...
internal/runtime/     room actor、worker、jobs、toolruntime、context providers
internal/adapters/    postgres、llm、bilibili、qq、dryrun、inmem、perception、legacy
internal/app/         装配与生命周期
internal/operator/    主人控制面、事实检测、工具网关
internal/obs/         指标、用量账本、审计、zap 日志
internal/web/         最小运维面板与 API
internal/config/      新配置 v2（不兼容旧 key）
```

平台协议与外围资产位于 `internal/bili`、`internal/collector`、`internal/sender`、`internal/watch`、`tools/bili-whale/` 等；离线人格评测位于 `internal/personaeval/`；项目级工程 Skills 位于 `.agents/skills/`。

## 快速启动

需要 Go 1.25+（当前工具链 1.27）、PostgreSQL 17、`pgvector`、`pg_trgm`、`btree_gist` 和 Node 24（仅直播通道）。
数据库的 `LC_CTYPE` 必须为 `C.UTF-8` 或 `zh_CN.UTF-8`。已有库可用 `SELECT datctype FROM pg_database WHERE datname=current_database()` 检查。变更初始化参数只影响新库。旧库不兼容时请先在隔离副本演练迁移，保留原库。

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

面板：`http://127.0.0.1:8090` · 健康：`/healthz`、`/readyz`、`/metrics`

> baseline migration 只允许数据库名包含 `_refactor` 或 `_test`。不做旧表/旧配置/旧 API 兼容。

## 通道

| 通道 | 采集 | 发送 |
|---|---|---|
| B站直播 | Node 子进程 WS (`tools/bili-whale/`) | NodeTransport `prepare→permit→commit→result` |
| B站评论 | 自有视频/动态分页增量，ack 后推进水位 | 评论接口 POST，记录平台 rpid |
| B站私信 | 会话轮询与 `end_seqno` 翻页，逐条 ack 推进水位 | 私信接口 `SendMessage`，记录 `msg_key` |
| QQ | OneBot 11 webhook（待补齐离线/身份能力） | OneBot 11 HTTP API |

真实外发不在自动化测试中调用；测试仅使用 fake、httptest、dry-run 与隔离 `_test`/`_refactor` PG17 库。

## 记住偏好和设置提醒

请单独发送一条完整指令，用空格分隔各项。普通聊天、引用和模型生成的文字不会自动写入状态或承诺。私聊需要账号已获私聊信任。群聊或直播间的提醒会在原会话出现，请勿填写私密信息。

| 你可以发送 | 效果 |
| --- | --- |
| `长期偏好 drink 喜欢红茶` | 保存长期偏好，同一项用相同的名字更新 |
| `硬约束 diet.allergy 花生过敏` | 记录硬边界。出现矛盾时保留原值，标记冲突 |
| `更正硬约束 diet.allergy 对花生不过敏` | 明确纠正这一项 |
| `提醒我 2030-01-02 08:30 喝水` | 按北京时间设置未来提醒，投递仍受通道模式和审批限制 |

定时提醒可在 QQ 和直播间使用。B 站私信和评论沿用单次回复限制。提醒只接受一项本人活动，支持喝水、吃饭、吃药、起床、睡觉、休息、运动、散步、读书、阅读、复习、学习、上课、写作业、交作业、开会、交稿、取快递、出门、打卡、洗衣服、浇花、关灯、拉伸、看书、吃早餐、吃午饭、吃晚饭、跑步、写报告、提交报告。
相对时间、玩笑、假设、未定协商、代别人承诺、转账和下单等请求不会创建提醒。没有本轮成功回执时，请勿将聊天回复视为设置成功。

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

## 开发与验证

```powershell
gofmt -l cmd internal
go vet ./...
go test -count=1 ./...
go test -race ./internal/core/... ./internal/runtime/...
node --test tools/bili-whale/protocol.test.mjs tools/bili-whale/sender.test.mjs tools/bili-whale/gift.test.mjs
go build ./...
```

PostgreSQL 集成（使用独立空 `_test`/`_refactor` 库）：

```powershell
$env:FISH_REFACTOR_DSN = "postgres://postgres@127.0.0.1:5433/raisemyfish_refactor?sslmode=disable"
go test -count=1 ./internal/adapters/postgres ./internal/app
```

多 Agent 工程规范、混合工作流与模型调度见 [`AGENTS.md`](AGENTS.md)。

## 文档导航

完整五层权威索引见 **[`docs/00-index.md`](docs/00-index.md)**：

| 文档 | 内容 |
|---|---|
| [`docs/product/vision-and-principles.md`](docs/product/vision-and-principles.md) | 产品知识层：最终产品形态、环境/心智边界与已确认产品决策 |
| [`docs/status.md`](docs/status.md) | 实时版本、验证基线与已/未验证边界 |
| [`docs/02-architecture.md`](docs/02-architecture.md) | 认知核心 V2 架构、边界与一致性 |
| [`docs/design/refactor-adr.md`](docs/design/refactor-adr.md) | V2 正式架构决策（D1–D12） |
| [`docs/05-context.md`](docs/05-context.md) / [`docs/06-memory.md`](docs/06-memory.md) | ContextSnapshot 与长期记忆 |
| [`docs/presence.md`](docs/presence.md) / [`docs/operator.md`](docs/operator.md) | 在场/自我/事实检测与主人控制面 |
| [`docs/config.md`](docs/config.md) / [`docs/runbook.md`](docs/runbook.md) / [`docs/testing.md`](docs/testing.md) | 配置 v2、运行手册与验收场景 |
| [`contracts/README.md`](contracts/README.md) | 模块接口契约 |
| [`plans/README.md`](plans/README.md) | 现役计划、开放缺陷台账与研究提案入口 |

## License

MIT，见 [`LICENSE`](LICENSE)。
