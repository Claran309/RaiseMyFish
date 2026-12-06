# AGENTS.md · RaiseMyFish 工程宪法（v2+）

> 本文件是 `RaiseMyFish` 仓库唯一顶层工程规范，适用于 Codex、Antigravity 等所有接入 Paseo 的开发、审查与规划 Agent。
> 详细运行模板见 `docs/governance/harness-playbook.md`；实时项目状态见 `docs/status.md`（`R1-2` 落地前参见 `plans/companion-experience-refactor.md`）；文档索引见 `docs/00-index.md`。

---

## 一、项目定位与当前真实架构

**一条 AI 肥鱼的多通道单主体陪伴系统**（B站直播弹幕、B站评论、B站私信、QQ）：同一主体共享场景、自我状态、长期记忆与动作账本，不是四个各自为政的机器人。

当前运行主链（V2 认知核心）：

```text
Channel Adapter → event_log (幂等+全局seq) → Room/Thread Actor (单写者更新Scene)
  → Attention (产出0..N ReplyOpportunity) → WorkerPool (同用户串行/跨用户并行)
  → ContextCompiler (唯一 ContextSnapshot) → Fast 单步 / ReAct ToolLoop
  → ActionProposal → Policy / Approval → ActionLedger → Sender → Verified Receipt
  → 场景动作事件 / Memory / Self Narrative
```

### 目录结构（V2 真实布局）

```text
cmd/
  fishd/                主服务入口（只依赖 internal/app）
  fishctl/              运维/主人 CLI
  mockllm/              离线/压测假模型服务
internal/
  core/                 纯领域层：event/scene/attention/context/action/policy/self/memory/persona/channel/reasoner/account/viewer/perception/social/id
  runtime/              运行时编排：room/worker/jobs/toolruntime/contextproviders
  adapters/             基础设施与通道适配：postgres(含 schema/0001+ 迁移)/inmem/llm/bilibili/qq/dryrun/embedding/knowledgefile/perception/legacy
  app/                  依赖装配与进程生命周期
  operator/             主人控制面、事实检测、工具网关
  obs/                  指标、用量账本、审计与 zap 日志
  web/                  最小运维面板与 API（HTML 由 pages.go 生成；static/ 为 JS/CSS 资源）
  config/               v2 配置加载（DisallowUnknownFields，不兼容旧 key）
  bili/ collector/ sender/ watch/ knowledge/ embedding/ conversation/ event/ llmmeta/ webtools/  # 外围复用资产
  personaeval/          离线人格/坏回复/反思/轨迹评测引擎
  watchdog/ logview/ trace/ gift/ skills/  # 待接入/可选离线运维与外围包
tools/bili-whale/       Node.js 直播弹幕采集与两阶段发送子进程及离线测试
contracts/              模块接口契约（改接口前先改契约）
docs/                   权威文档（00-index / status / 正式设计 / governance / research / evidence）
plans/                  现役路线、任务台账与缺陷清单
scripts/harness/        Worktree 隔离初始化、一键验证与资源清理脚本（R2-2 落地）
.agents/skills/         跨 Provider 可自动发现的项目级工程 Skills
```

---

## 二、锁定技术栈与不可违背的架构边界

| 项 | 锁定值 |
|---|---|
| 语言 | Go（`go.mod` 最低版本 `1.25.0`；当前 CI 与本机工具链固定 `1.27`） |
| 模块名 | `RaiseMyFish` |
| 存储 | PostgreSQL 17+（`pgvector` + `pg_trgm`），GORM（pgx）为主，幂等/状态机/锁用 `Raw`/`Exec` 手写 SQL |
| 日志与 HTTP | `zap`（不打印完整 prompt/cookie/token）；标准库 `net/http` |
| 部署 | 本地直跑 / 独立便携稳定包 / Docker Compose（单机模块化单体） |

### 架构与工程硬边界（违反即打回）

1. **领域纯净性**：`internal/core/*` 严禁 import `adapters`、GORM、pgx、`net/http` 或平台 SDK。
2. **适配器边界**：`internal/adapters/*` 只实现 `core` 端口及运行时存储端口（如 `runtime/jobs.Store`），不写认知决策；`cmd/fishd` 只调用 `internal/app`。
3. **分层不跨层**：调用方不直接写 SQL 绕过 repository；生产禁用 `AutoMigrate`，迁移只用递增编号 SQL 文件，且基线迁移强制校验数据库名包含 `_refactor` 或 `_test`。
4. **隐私在查询层强制**：`public / room / user_private / system` 隔离在 SQL/Repository 层落实，绝不靠 prompt 自觉。
   - **已裁决隐私政策（`EF-09`）**：内部离线原因默认限定为主人及授权控制面，不允许直接向普通私聊暴露。注：当前基线代码仍存在普通 DM 读取内部原因的既有行为（见 `plans/engineering-foundation-backlog.md#EF-09`），已排入后续地基止血任务修复；修复前严禁新增依赖普通私聊读取内部原因的功能或测试。
5. **动作幂等与回执真相**：外发必须「提案 → 策略/审批 → 账本 → 投递 → Verified Receipt → 记账」；结果 `unknown` 只做只读核验，绝不盲目重发。
6. **禁止引入重型中间件与内部协议化**：禁止引入 Redis、Kafka/RabbitMQ/NATS、Milvus、K8s、微服务拆分；内部模块调用绝不写成 MCP/HTTP/gRPC（MCP 仅限对外）。
7. **Web 面板同步跟进**：新增可观测数据（统计/状态/列表/开关）时同步更新 `internal/web` API 与页面，新 API 必配 `httptest`，页面改动必配页面内容断言测试。
8. **风格与错误处理**：中文注释与中文 commit message；`fmt.Errorf("...: %w", err)` 包装不吞错；构造函数注入（`NewXxx`），不用全局变量；每个外部调用设超时，每个 goroutine 有明确退出路径；新 Go 文件软上限 500 行。

---

## 三、混合 Git 工作流（Local-first · PR-optional · Milestone-based）

本项目采用**本地优先、PR 按需、里程碑级交付**的混合工作流。**风险等级（R0–R3）决定审查强度，交付规模与协作需求决定是否采用远程 PR**，二者不得混淆。

### 3.1 任务级开发（默认本地闭环）

1. 规划者按 DAG、依赖与文件所有权派发任务；独立开发任务原则上使用独立 **Branch + Paseo Worktree**。
2. 执行者在独立 Worktree 内完成实现、自证测试与本地 Commit（严禁 `git add .`，须逐路径确认暂存区）。
3. 按风险等级 `R0–R3` 执行规划者审查或独立上下文 Reviewer 审查（直接审查本地 Git Diff 与具体 Commit，审查结论强制绑定 **40 位完整 Commit SHA**）。
4. 审查通过后，由规划者按合并顺序直接基于已审 **40 位完整 Commit SHA** 以 `--no-ff` 集成至本地集成分支（避免使用可移动分支名；冲突须回任务分支前向解决并就新 SHA 增量复审，且严禁未经授权改写历史）并跑合并后回归。
5. 普通任务**无需**推送临时分支或创建 GitHub PR。
6. 规划者确认集成回归通过、被忽略/未跟踪有效资产已核查且隔离测试资源回收成功后，归档对应 Worktree。

### 3.2 里程碑级交付（远程 GitHub PR）

完整功能交付、阶段性工程治理、重大架构调整、需远程 CI 门禁的重要变更或多人协作，先在本地集成分支完成整体验收，再统一推送并开设一个有实质意义的 GitHub PR（须以 `pull_request` CI 触发已就绪为前置条件，见 `R2-3`），待远程 CI 全绿、最终独立审查通过并获主人授权后合入 `master`。

### 3.3 双层 Definition of Done

- **任务级 DoD**：符合任务契约与文件所有权 → 缺陷修复具备先红后绿证据 → 本地验证通过（`gofmt` / `go vet` / 受影响包测试 / 涉及存储时跑隔离 PG17）→ 同步受影响的 `contracts/`、`docs/` 与 Web 测试 → 增量隐私预检 0 命中（失败即返回非零）→ 满足 `R0–R3` 对应审查并绑定完整 Commit SHA → 成功集成至本地集成分支且合并回归绿。
- **里程碑级 DoD**：全部子任务达到任务级 DoD → 本地集成分支全量门禁通过（格式/静态检查/全仓 unit+race/Node 协议测试/隔离 PG17 全包/架构边界/迁移序号唯一性/全量隐私门禁）→ 更新 `docs/status.md`（发版时更新 `CHANGELOG.md`）→ 推送并创建里程碑 PR → 远程 CI 全绿 + 最终审查通过 + 主人明确授权合入 `master`。

---

## 四、模型资源调度与权限治理（强制边界）

详细调度流程、派单判断与 `R0–R3` 审查细则按需加载 `.agents/skills/rmf-planner/SKILL.md` 与 `rmf-reviewer/SKILL.md`。

### 4.1 算力与模型红线

- **常规模型池**：仅使用 **GPT-6.2 Sol** 与 **Gemini 4 Neon**，两者均不设僵化职责划分，由规划者结合任务适配度、风险、历史表现与剩余额度动态选择；不强制使用 Agent Profiles。
- **推理等级原则**：缺实现用 Medium，缺判断用 High，High 已有充分证据仍解不开再考虑升级；优先提高常规模型推理等级，再考虑换模型；Gemini 额度相对充裕可适度高一档，但严禁无必要挥霍。
- **硬审批红线**：启用任一模型实际支持的**最高推理档位**，或切换至 **GPT-6.2 Astra、Gemini 4 Carbon** 等非常规模型，**必须先获得主人明确确认**。

### 4.2 权限分层与安全红线

- **Worker 默认权限**：Codex Worker 默认 `auto-review`；Antigravity Worker 默认 `accept-edits`，由规划者核查并代审批任务边界内的普通开发/测试命令。
- **Worktree 不等同于安全沙箱**：共享宿主机网络、磁盘与环境变量，严禁以 Worktree 为由放宽凭据与高危操作约束。
- **必须人工授权**：破坏性 Git/磁盘操作（`reset --hard`、`clean`、`force-push`、重写 Git 历史）、访问真实凭据/账号/生产库/正在运行的 LIVE 实例、系统级安装与未授权联网下载、权限升级至 `full-access`、修改 GitHub 远端仓库设置、以及推送里程碑分支或合并 `master`。

---

## 五、仓库卫生、隐私红线与环境变量

- **绝不入仓**：`.env`、`config/fishd.toml`、`*.cookie`、`*.session`、`*.pem`、`*.key`、`personas/dafeiyu*`、`cards/`、`shots/`、`data/`、`state/`、`logs/`、`tmp/`、`.codex-attachments/`、真实观众昵称与聊天原文。
- **历史泄漏原则**：若扫描发现历史提交已含敏感信息，必须单独报告主人，**严禁擅自重写 Git 历史**。
- **关键环境变量（V2，见 `.env.example` 与 `docs/config.md`）**：
  - `FISH_REFACTOR_DSN`：PG17+pgvector 主数据库 DSN（基线迁移库名须含 `_refactor` 或 `_test`）
  - `FISH_BILI_REPLAY_TEST_DSN`：B 站跨天 PG 回放集成测试专用 DSN
  - `FISH_OPERATOR_TOKEN`：主人控制面 Token
  - `FISH_LLM_KEY` / `FISH_EMBED_KEY`：模型与向量密钥
  - `FISH_WEB_SEARCH_KEY`：只读搜索密钥（由配置 `[tools].web_search_key_env` 显式绑定，默认配置不启用）
  - `FISH_BILI_COOKIE` / `FISH_BILI_COOKIE_FILE`：B 站凭据；`FISH_QQ_TOKEN`：OneBot Token
- **行尾规范**：目标规范为除 `.bat` / `.cmd` 保留 CRLF 外，其余源码、脚本（含 `.ps1` / `.sh`）、配置、SQL 与 Markdown 统一 **LF**（由 `R1-3` 更新 `.gitattributes` 正式生效；生效前当前基线 `.ps1` 仍为 CRLF）。

---

## 六、项目级工程 Skills（按需加载）

以下 Skills 位于 `.agents/skills/`，可被 Antigravity 与 Codex 自动发现，按当前职责按需加载：

| Skill 名称 | 触发场景与角色 | 核心能力 |
|---|---|---|
| `rmf-planner` | 项目规划、DAG 调度、派单与权限代审批 | Roadmap/DAG/Task Ledger、Sol/Neon 动态选档与 Usage 检查、派单并行原则、权限审批、Worktree 生命周期与换代 |
| `rmf-worker` | 独立 Worktree 任务开发 | V2 边界、先红后绿自证、本地门禁、失败五分类与有限重试、任务级本地 Commit |
| `rmf-reviewer` | 独立上下文审查（本地 Diff/Commit 或 PR） | `R0–R3` 风险分级审查、40 位 Commit SHA 绑定、Defect-first 核查清单 |
| `rmf-integrator` | 本地集成、Worktree 回收与里程碑交付 | 合并准入、SHA 保真/rebase 复审、合并回归、四道门 Worktree 归档与里程碑 PR |
| `rmf-knowledge` | 知识治理、文档养护与持续改进 | 五层权威分级、`00-index`/`status`/`contracts` 养护、提案隔离与 `lessons.md` 沉淀 |
