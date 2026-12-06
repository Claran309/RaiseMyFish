# 全量重构最终报告

> **验收状态更正（2026-11-26）**：本文是重构交付报告，不是“产品已完成”的最终验收结论。
> 独立复核又发现了新的 P0/P1：失败机会可能永久沉默、看播工具被 6 秒超时切断、
> Episode 缺事件证据、跨通道主体记忆仍按线程隔离。
> 最新验收清单见 `docs/design/final-audit-2026-11-26.md`；
> 下一轮单 Goal 见 `docs/design/goal-final-hardening.md`。
>
> **2026-11-26 晚补充**：上述 P0/P1 已完成一轮代码/测试修复，当前状态改为
> “最终硬化验收通过（本地闭环）”。证据见 `docs/design/final-hardening-report.md`；
> 真实平台、真实模型/视觉/ASR/搜索与真实旧库迁移仍未验证。

> 日期：2026-11-26  
> 范围：`D:\CodeStudy\RaiseMyFish`  
> 真源：`docs/design/goal-refactor.md`

## 1. 结论

新认知脊柱已完成并在 fake LLM + dry-run + 独立 PostgreSQL `_refactor` 库上通过验收。
旧认知层、旧入口、旧配置、旧迁移与旧页面已移出主模块；平台协议、人格、知识、
安全/隐私测试与可用外围资产保留。

2026-11-26 独立验收缺口已收尾：生产启动有界恢复、真实 job runner、embedding
回填与查询、通道故障隔离、actor/锁淘汰、账号本地状态机、成长审批均已接线；
逐项证据见 `docs/design/acceptance-gap-fix-report.md`。

同日晚间上下文注入审计已完成：普通直呼、动态观众档案、长期记忆提炼、摘要回注、
gap/RecentActions、ReAct/ToolEvidence、看播/ASR、旧数据 dry-run 导入均已接线；
逐项证据见 `docs/design/context-injection-fix-report.md`。

## 2. 新增

### 核心

- `internal/core/event`：事件、Scope/Audience、全局 seq、EventLog 端口。
- `internal/core/scene`：Room/Thread Scene、参与者、称呼、边界、承诺、问题、社会观察。
- `internal/core/attention`：场景级 ReplyOpportunity、合并、过载取舍。
- `internal/core/context`：ContextSnapshot、provider、预算、manifest、渲染。
- `internal/core/action`：Proposal、Ledger、状态机、Receipt、Dispatcher。
- `internal/core/policy`：称呼仲裁、隐私、事实帧、动作/工具权限。
- `internal/core/self`：Presence、SelfState、Narrative、Relationship、Growth、FactGuard。
- `internal/core/memory`：MemoryItem、Brief、检索、MMR、摘要、遗忘。
- `internal/core/persona`：人格包加载。
- `internal/core/channel`、`core/reasoner`、`core/social`、`core/perception`。

### 运行时

- `runtime/room`：每线程 actor、场景乐观版本、注意力 tick。
- `runtime/worker`：同用户串行/跨用户并行、ContextSnapshot、动作提交。
- `runtime/jobs`：任务领取、重试、死信；embedding/summary/reflection/cleanup 已接线。
- `runtime/toolruntime`：native tool calling 优先、JSON ReAct fallback、Evidence 保留。
- `core/viewer`、`core/perception`：观众档案与多模态 Observation。
- `runtime/contextproviders`：Persona/Self/Scene/Pinned/Participant/Memory/Knowledge/Recent/Tools/Policy。

### 适配器与外围

- `adapters/postgres`：baseline migration、EventLog、Scene、Self、Memory、Action、
  Opportunity、Context、Operator、Audit、Jobs。
- `adapters/inmem`：场景/测试全端口。
- `adapters/llm`：OpenAI 兼容 + fake。
- `adapters/bilibili`：live/comment/DM。
- `adapters/qq`：OneBot 11。
- `adapters/dryrun`：不触网发送器。
- `operator`：主人控制面、事实检测、ToolGateway。
- `web`：最小面板、审批、解释、审计、账号健康。
- `obs`：指标、trace 上下文、审计、JSON 日志。
- `config`：v2 配置。
- `adapters/legacy`：旧记忆/观众档案 dry-run/import 与质量门。

## 3. 保留

- `internal/bili`：B站 HTTP/凭据/私信/消息中心/WBI。
- `internal/collector/*`：直播/评论/私信采集协议与 ack 语义。
- `internal/sender` + `sender/live`：NodeTransport 协议 DTO。
- `personas/`：人格包、知识、梗库、eval cases。
- `internal/personaeval`、`internal/knowledge`、`internal/embedding`。
- `internal/watch`、`internal/watchdog`、`internal/gift`、`internal/skills`、
  `internal/webtools`、`internal/trace`、`internal/metrics`、`internal/logview`。
- `tools/bili-whale` 协议脚本与测试。
- 安全/隐私/凭据/注入有效测试。
- `internal/event` / `internal/conversation` 仅保留平台协议 DTO 与会话键；
  不再承载 Claim/Bus/Status 调度语义。

## 4. 删除

- `internal/scheduler`、`brain`、`reasoning`、`presence`、`proactive`、`viewer`、
  `store`、`database`、`diary`、`observe`、`mcp`、旧 `channel`、旧 `web`、
  旧 `infra`、旧 `config`、旧 `persona`。
- 旧 `conversation` window/rollout；仅保留 thread key。
- 旧 `cmd/fishd`、`cmd/fishctl` 逐事件大文件与旧测试。
- 旧 32 个 migrations 与 seed。
- 旧 9 页面板、旧 prompt 装配、旧工具循环、旧内存 presence。

归档位置（工作区外，不参与构建）：

```text
D:\CodeStudy\RaiseMyFish-legacy-archive
```

## 5. 验收证据

### 命令

```text
gofmt -l .                无输出
go vet ./...              PASS
go test ./...             PASS（知识包约 314s，其余全绿）
go test -race ./internal/core/... ./internal/runtime/... PASS
go build ./...            PASS
golangci-lint run ./...   0 issues
```

`cmd/fishd` 实启动（独立端口 8090）：

```text
/healthz → 200 {"status":"ok"}
/readyz  → 200 {"status":"ready"}
/api/overview → 200（metrics 可读）
/metrics → 200（含 fish_llm_calls_total/token）
```

### PostgreSQL

- 独立集群 `tmp/pg-refactor`，端口 5433，trust。
- 数据库 `raisemyfish_refactor`。
- `Migrate` + `Ready` 通过。
- `TestPostgresEventSceneSelfActionMemory`、`TestPostgresAppEndToEnd`、
  `TestPostgresRestartDoesNotResend`、`TestPostgresRunStartupWarmRestoresScene`、
  `TestPostgresViewerMemoryExtractAndContextInjection` 通过。
- PostgreSQL 集成同时覆盖 embedding pending/update 与成长审批落库。
- PostgreSQL 集成同时覆盖 viewer_profile、perception_observation、memory cursor、
  legacy provenance 和观众偏好提炼回注。

### 十个场景

| 场景 | 结果 |
|---|---|
| A 让叫 A，B 问原因，摘要器关闭 | PASS |
| 旁观争议只写 social observation | PASS |
| 离线两天 + 主人注入原因 | PASS |
| 玩梗切事实帧 | PASS |
| 事实检测 supported/contradicted/unknown | PASS |
| DM 不进公开上下文 | PASS |
| 重启重建、不重复发送 | PASS（内存 + PG） |
| 600/min 同房间有界 | PASS |
| 向量故障结构化事实仍可用 | PASS |
| 工具外发审批与审计 | PASS |

### 600/min

fake LLM + dry-run，本机一次实测：

```text
elapsed≈82ms
sent=60
duplicated=0
opportunities=60
busy=268
deferred=968
dropped=0
max_queue=4
reply p50≈3.92ms
reply p95≈7.69ms
```

该测试显式使用 `room.Manager + worker.Pool + fake reasoner + dry-run sender`，
验证同用户串行、跨用户并行、有界队列、不重复发送与 P50/P95。它不是生产 SLA，
也不包含真实模型或平台延迟。

### 上下文/ReAct 场景

| 场景 | 结果 |
|---|---|
| @鱼 你好 非问句 | PASS |
| 普通噪音不回复 | PASS |
| 喜欢猫 → 提炼 → 下轮可见 | PASS（inmem + PG） |
| DM 档案不进 live | PASS |
| summary → 下一轮 ContextSnapshot | PASS |
| owner 公开原因进 live、内部原因只进私密 | PASS |
| 复杂问题查记忆/档案，ToolEvidence 入快照 | PASS |
| 工具失败降级、反思失败保原稿 | PASS |
| 看播/ASR 观察注入、失败不阻塞文本 | PASS |
| 旧数据 dry-run/质量门/隔离 | PASS |

最终门禁（上下文注入轮）：

```text
gofmt -l .                 无输出
go vet ./...               PASS
go test ./...              PASS
go test -race ./internal/core/... ./internal/runtime/... PASS
go build ./...             PASS
golangci-lint v2.15.0 run ./...  0 issues
```

## 6. 安全与隐私

- 未读取 `.env`；数据库只使用 `FISH_REFACTOR_DSN`。
- 未调用真实 B站/QQ/LLM 做自动化测试。
- 真实发送与模型调用使用 fake/httptest/dry-run。
- 迁移只允许数据库名含 `_refactor` / `_test`。
- 日志不打印完整 prompt、消息正文、cookie/token。
- DM 私密内容不进入公开 ContextSnapshot。
- 失败/未知发送不产生 acked，不写“我说过”。

## 7. 剩余风险

1. 真实平台/模型未在 CI 或本轮自动化中联调；协议有本地测试，上线仍需小流量 dry-run。
2. comment/DM 的本地游标文件是效率缓存；丢失最多重复拉取，由事件幂等兜底。
3. comment/DM 发送没有安全只读回读，平台接受回执作为 verified 证据；崩溃后不盲目重投。
4. QQ OneBot webhook/发送只做本地 httptest，未接真实协议端。
5. `internal/event` / `internal/conversation` 作为平台协议 DTO/会话键保留；
   不含旧认知调度语义，但目录名仍是历史名称。
6. 当前部署数据库名需含 `_refactor`/`_test`；生产改名要主人显式放宽迁移保护。
7. `golangci-lint v2.15.0` 已安装并跑通 0 issues；对保留的平台历史资产按路径排除旧 lint 债。
8. Docker daemon 本轮未启动，Compose 只做静态更新，未做容器实跑。
9. `fishd` 已用真实 PG + 示例配置实启动并通过 health/ready/overview；
   通道均为 disabled，未触发真实平台连接。
10. account 已有本地 `logged_out → logging_in → active → expired/risk_control → reauth`
    状态机与健康事件，但真实扫码、验证码、自动刷新仍未联调；`/api/accounts` 仍只展示通道健康。
11. 摘要/反思 job 已接线；模型摘要/反思失败会保留确定性结果/旧叙事，
    真实模型的语气质量与多分辨率摘要生成仍需线上评估。
12. 成长审批已接 Operator/Web/CLI 并写审计；人格实际应用（把 approved 候选写入 persona 版本）
    仍需单独的设计与回滚流程。
13. `outbox` 表与死代码已删除；外发一致性由 ActionLedger + job/dead_letter 承担。
14. actor/用户锁已有安全 idle TTL，但默认不是硬性数量配额；极大量唯一 DM/线程
    在 TTL 窗口内仍会按“速率 × TTL”增长，需要生产压测后再定硬上限。
15. 通道 supervisor 只处理启动失败与退避重连，不自动刷新凭据、不绕过平台验证码/风控；
    账号状态机也尚未驱动真实登录流程。
16. 真实视觉模型、ASR 服务、ffmpeg 录制与搜索源未联调；watch 默认关闭。
17. 真实模型 native tool calling 的供应商兼容性/费用未做线上压测；JSON fallback 已测。
18. 旧生产库未连接；importer 逻辑与 dry-run 报告已测，实际迁移数量仍未知。
    synthetic fixture：memory 4 条（keep 2 / duplicate 1 / quarantined 1）、
    viewer 2 条、relation 1 条；详见 `docs/design/legacy-import-dry-run-report.md`。

## 8. 运行

```powershell
Copy-Item config/fishd.example.toml config/fishd.toml
$env:FISH_REFACTOR_DSN = "postgres://user@127.0.0.1:5432/fish_refactor?sslmode=disable"
go run ./cmd/fishd -config config/fishd.toml migrate
go run ./cmd/fishd -config config/fishd.toml run
```

详见 `docs/runbook.md`。
