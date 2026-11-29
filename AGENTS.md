# AGENTS.md · RaiseMyFish 项目开发规则

> 本文件适用于整个 RaiseMyFish 仓库，由 Codex、Antigravity（AGY）、Claude Code 等开发 Agent 共用。
> 当前任务和工作状态见根目录的 `HANDOFF.md`。

---

## 一、项目概况

一条 AI 肥鱼的多通道陪伴系统，事件驱动：

```
采集(Collector) → 事件总线(Event Bus) → 调度(Scheduler) → 记忆/大脑(Memory/Brain) → 发送(Sender)
```

目标：无人值守下持续在 B站直播弹幕、B站评论、B站私信、QQ 上互动，
**是同一条鱼**（共享人格与记忆），而不是四个机器人。

先读：`README.md` → `docs/02-architecture.md` → `contracts/` → 当前 Phase 计划。

## 二、技术栈（锁定）

| 项 | 值 |
|---|---|
| 语言 | Go **1.25+** |
| 模块名 | `RaiseMyFish`（与 ClaranAIM / ClaranCloudDisk 一致，直接项目名） |
| 数据库 | PostgreSQL 17+（pgvector 备用） |
| 数据访问 | **GORM 为主**（参数化查询）+ pgx 驱动；幂等/状态机/锁用 `Raw`/`Exec` 手写 SQL |
| 日志 | zap（跟随既有项目习惯；JSON，落文件 + stderr） |
| HTTP | 标准库 `net/http`（P5 面板之前不需要 HTTP 框架） |
| WebSocket | P3 QQ 通道需要时再选型（可参考 lanmei 的 `lxzan/gws`），P0 不锁 |
| LLM 编排 | **P0 自写 OpenAI 兼容客户端 + Provider 抽象**；换模型只改配置；eino 按需引入（ADR-0016） |
| 部署 | Docker Compose |

**禁止引入**：Redis、Kafka/RabbitMQ/NATS、Milvus、服务发现、K8s、微服务拆分。
详见 `docs/14-decisions.md`。

## 三、目录结构

```
cmd/
  fishd/             主服务入口
  fishctl/           运维 CLI
internal/
  event/             事件模型与总线
  scheduler/         调度器
  brain/             大脑接口与实现
  memory/            记忆系统
  collector/         采集器（bili-live / bili-comment / bili-dm / qq）
  sender/            发送器
  persona/           人格包加载与回归
  gateway/           QQ 协议端网关（OneBot 11/12）
  infra/             基础设施统一管理（PG、协议端连接，Setup/Close）
  model/             数据模型
  store/             repository 接口
  database/          GORM 初始化与迁移（repository 实现）
  config/            配置加载
pkg/                 可复用包（如 OneBot 客户端）
docs/                设计文档
contracts/           接口契约
plans/               阶段计划
scripts/             开发脚本（dev.ps1 等）
deployment/          docker-compose 等交付物
```

## 四、约定（沿用主人既有项目风格）

- **语言**：代码注释、文档、commit message 用中文
- **数据库表名/字段**：英文蛇形（snake_case）
- **Go 导出符号**：大驼峰
- **错误处理**：`fmt.Errorf` 带 `%w` 包装，zap 记录，不吞错
- **SQL 安全**：GORM 参数化查询，绝不拼接用户输入；幂等用 `clause.OnConflict`，状态机用条件更新，`FOR UPDATE SKIP LOCKED` 用 `Raw`/`Exec`
- **依赖注入**：构造函数注入（`NewXxx`），不用全局变量
- **基础设施**：统一放 `internal/infra/`，`Setup()/Close()` 生命周期
- **日志**：zap；不打印完整 prompt、cookie、token
- **并发**：每个 goroutine 有明确退出路径；共享状态用 channel 或 mutex
- **超时**：所有外部调用（B站、LLM、协议端）必须设超时
- **重试**：指数退避 + 上限，重试必须幂等

## 五、架构边界（违反即打回）

1. **分层不跨层**：handler/scheduler 不直接写 SQL，走 repository
2. **依赖接口**：内部模块不 import 具体实现，`cmd/fishd` 统一装配
3. **内部调用不用 MCP**：MCP 只对外
4. **不提前抽象**：Phase 0 不实现 Phase 2 的功能
5. **事件必须幂等**：消费前查重（`contracts/event.md`）
6. **发送必须「投递→确认→记账」**
7. **公开/私密隔离在查询层**：不靠 prompt 自觉

## 六、跨 Agent 开发与任务接力

### 任务开始前

1. 阅读根目录的 `AGENTS.md` 和 `HANDOFF.md`（若存在），以及当前任务对应的架构、契约和计划。若本机有 `plans/assignment.md` 或 `plans/coordination.md`，可补查本轮分工。
2. 用 `git branch --show-current`、`git status`、`git diff` 和 `git diff --cached` 检查当前分支、未跟踪文件、未暂存及已暂存的改动。
3. 对照代码、差异和可用的测试结果核实上一位 Agent 的进度。优先接续用户当前授权范围内的未完成工作，沿用已经确定的设计。

### 开发过程中

- 同一工作目录同一时间只由一位 Agent 写入。接手前确认上一位已停止写入。如需并行，使用不同的工作目录。
- 每完成一个实质性阶段就更新根目录的 `HANDOFF.md`，让下一位 Agent 能从最近一个检查点接手。
- 保留已有未提交的改动。交接时指出接力文件所在的工作目录或工作树，并说明有哪些未提交变更需要接续。
- 依照当前任务范围工作，遵守已确定的架构决策，避免重复实现或无故推翻现有设计。

### HANDOFF.md 内容要求

记录更新日期、当前分支、任务状态（进行中、待接力或已完成），并包含以下八项。

- 当前任务目标
- 已完成事项
- 关键设计决策及原因
- 主要修改文件
- 测试执行情况及实际结果
- 未完成事项
- 已知问题与风险
- 下一步具体操作

`HANDOFF.md` 仅保留当前任务的最新状态。新任务开始时更新为新任务的记录。测试项写明实际命令、通过或失败的结果，以及尚未执行的验证。交付达到验收条件后标为「已完成」。

### 安全约束

- 所有开发 Agent 均执行只读 Git 检查。未经用户明确授权，不执行 commit 或 push。
- 禁止擅自执行会丢失工作或改写历史的 Git 操作，包括 `reset --hard`、`clean` 和强制推送。
- 未经验证的功能保持待验收。交接记录和日志使用脱敏信息。

### 项目工作方式

- 每次只做一个 Phase 内的任务；跨 Phase 需用户明确授权
- 开始前读当前 Phase 计划，完成后勾掉任务、写一句结果
- 实现与文档冲突：以文档为准，或先改文档并说明原因
- 设计缺口：记在计划文档「待定」区，不自行发明方向
- 不修改 `docs/14-decisions.md` 既有决策，除非用户明确要求

## 七、测试与验收

功能开发任务完成前必须：

1. 对应单元测试通过（`go test ./...`）
2. 关键路径集成测试（真实 PG）
3. 该 Phase 退出标准逐条满足
4. 更新计划任务状态

**没有测试的功能视为未完成。**

## 八、硬性禁止清单

- ❌ 引入 Redis / MQ / Milvus / 分布式中间件
- ❌ 内部模块调用写成 MCP / HTTP / gRPC
- ❌ 靠 prompt 做隐私隔离
- ❌ 调用方直接写 SQL 绕过 repository
- ❌ 提前实现后续 Phase
- ❌ 无测试交付
- ❌ 凭据写进代码或日志
- ❌ 强制 PR 流程（单人项目直接 push）

## 九、环境变量

见 `.env.example`。关键项：

| 变量 | 说明 |
|---|---|
| `FISH_DB_DSN` | PostgreSQL 连接串 |
| `FISH_LLM_KEY` | LLM API Key |
| `FISH_BILI_COOKIE` / `_FILE` | B站凭据 |
| `FISH_QQ_TOKEN` | QQ 协议端 token |
| `FISH_LOG_LEVEL` | 日志级别 |

## 十、仓库卫生与 Git 约定（2026-11-23 主人新增）

> 目标：仓库只保留**源码、测试、契约、设计文档、构建配置**；不把工作区垃圾、私人记忆、协作过程文件传到远端。

### 10.1 可以提交什么

- `cmd/`、`internal/`、`pkg/`、`migrations/`、`contracts/`、`docs/`、`deployment/`、`scripts/` 等源码与文档
- 可复现的测试、示例配置（`config/*.toml` 的脱敏示例、`.env.example`）
- `README`、`CHANGELOG`、`SECURITY`、`Makefile`、`go.mod`/`go.sum` 等工程文件
- 根目录的 `AGENTS.md` 是共享项目规则，可随仓库同步
- 计划文档（`plans/*.md`，不含协作看板与个人报告）

### 10.2 不要提交什么

- **Agent 本地规则**：`CLAUDE.md`
- **本地接力和协作记录**：根目录 `HANDOFF.md`、`plans/coordination.md`、`plans/assignment.md`、`plans/reports/`、`prompts/`
- **临时产物**：根目录 `tmp*`、`*.log`、`in*.txt`、`out*.txt`、`la*.txt`、`result*.txt`、`missing.txt`、`replymeta.txt`、`.chk*.txt`
- **构建产物**：`bin/`、`dist/`、`*.exe`、`fishd-stable*.zip`
- **本地配置/凭据**：`.env`、`config.local.*`、`*.cookie`、`*.session`、`*.pem`、`*.key`
- **运行时数据**：`data/`、`state/`、`logs/`、`tmp/`、`*.db`、`*.sqlite`
- 真实观众昵称、聊天原文、弹幕导出、记忆/档案导出等隐私数据

### 10.3 Git 操作规范

- 用户授权提交或推送时，按授权的操作和目标分支执行。项目默认使用直接提交与推送流程。
- 一次提交只做一件事，提交前先 `git status` 核对；**禁止 `git add .`** 把无关文件混进来。
- commit message 用中文：`type: 做了什么（验证方式）`，例如 `feat: 原生 tool calling 第一批（provider+reasoning 测试通过）`。
- 提交前跑对应测试；全仓测试有既有红项时，必须在提交说明/回复里写清「既有失败，不是本次引入」。
- 发现本地文件已被跟踪时，记录受影响路径。获用户授权后，可用 `git rm --cached -- <路径>` 配合 `.gitignore` 停止跟踪，同时保留本地文件。
- 发现凭据误入代码/日志：立即停止提交，先清理并在本地轮换密钥，再报告主人。

### 10.4 根目录标准

根目录只留：`cmd/`、`internal/`、`pkg/`、`migrations/`、`contracts/`、`docs/`、`deployment/`、`scripts/`、`plans/`（计划）、`personas/`、`config/`、`skills/`、`tools/`、`agents/`、`cards/`、`shots/`、`bin/`、`dist/`、`data/`、`state/`、`logs/`、`tmp/`（按需使用及忽略）+ 工程文件（含 `AGENTS.md` 和 `HANDOFF.md`）。根目录不再新增 `in1.txt`、`out1.txt`、`la_result.txt` 这类临时文件。

## 十一、变更记录

- 2026-10-31：初版，吸收 ClaranAIM / lanmei-dream / ClaranCloudDisk 的**码风**（中文注释、构造函数注入、`%w` 错误包装、zap 日志、infra 统一、目录结构、Makefile）。
- 2026-10-31：提交改为直接 push，不走 PR 流程（个人项目）。
- 2026-10-31：明确「码风参考，不照搬选型」——数据访问用 GORM（关键 SQL 手写），LLM 编排 P0 自写，WS 库与 eino 按需再评估。
- 2026-11-04：**Web 面板（`internal/web`）必须随功能跟进**——新增可观测数据（统计/状态/列表）时同步更新面板页面与 API（`/api/*` + `static/*.html`），新 API 必须配 httptest；页面改动必须配「页面包含 X」断言（纯前端无编译期保护）。
- 2026-11-23：新增仓库卫生、授权后直推及本地过程文件约定。
- 2026-11-28：根目录 `AGENTS.md` 改为跨 Agent 共用规则，新增根目录 `HANDOFF.md` 接力流程。
