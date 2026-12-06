# AGENTS.md · RaiseMyFish 工程宪法（v2+）

> 本文件是 `RaiseMyFish` 仓库唯一顶层工程规范，适用于 Codex、Antigravity 等所有接入 Paseo 的开发、审查与规划 Agent。  
> 详细运行模板见 `docs/governance/harness-playbook.md`；当前版本状态见 `docs/status.md`；文档权威索引见 `docs/00-index.md`。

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
  web/                  最小运维面板与 API（static/*.html, *.js）
  config/               v2 配置加载（DisallowUnknownFields，不兼容旧 key）
  bili/ collector/ sender/ watch/ knowledge/ embedding/ conversation/ event/ llmmeta/ webtools/  # 外围复用资产
  personaeval/          离线人格/坏回复/反思/轨迹评测引擎
  watchdog/ logview/ trace/ gift/ skills/  # 待接入/可选离线运维与外围包
tools/bili-whale/       Node.js 直播弹幕采集与两阶段发送子进程及离线测试
contracts/              模块接口契约（改接口前先改契约）
docs/                   权威文档（00-index / status / 正式设计 / governance / research / evidence）
plans/                  现役路线、任务台账与缺陷清单
scripts/harness/        Worktree 隔离初始化、一键验证与资源清理脚本
.agents/skills/         跨 Provider 可自动发现的项目级工程 Skills
```

---

## 二、锁定技术栈与不可违背的架构边界

| 项 | 锁定值 |
|---|---|
| 语言 | Go **1.25+**（本机/CI 对齐版本见 `go.mod` 与 `.github/workflows/ci.yml`） |
| 模块名 | `RaiseMyFish` |
| 存储 | PostgreSQL 17+（`pgvector` + `pg_trgm`），GORM（pgx）为主，幂等/状态机/锁用 `Raw`/`Exec` 手写 SQL |
| 日志与 HTTP | `zap`（不打印完整 prompt/cookie/token）；标准库 `net/http` |
| 部署 | 本地直跑 / 便携稳定包 / Docker Compose（单机模块化单体） |

### 架构与工程硬边界（违反即打回）

1. **领域纯净性**：`internal/core/*` 严禁 import `adapters`、GORM、pgx、`net/http` 或平台 SDK。
2. **适配器边界**：`internal/adapters/*` 只实现 `core` 端口，不写认知决策；`cmd/fishd` 只调用 `internal/app`。
3. **分层不跨层**：调用方不直接写 SQL 绕过 repository；生产禁用 `AutoMigrate`，迁移只用递增编号 SQL 文件，且基线迁移强制校验数据库名包含 `_refactor` 或 `_test`。
4. **隐私在查询层强制**：`public / room / user_private / system` 隔离在 SQL/Repository 层落实，绝不靠 prompt 自觉；内部离线原因默认仅主人及授权控制面可见。
5. **动作幂等与回执真相**：外发必须「提案 → 策略/审批 → 账本 → 投递 → Verified Receipt → 记账」；结果 `unknown` 只做只读核验，绝不盲目重发。
6. **禁止引入重型中间件与内部协议化**：禁止引入 Redis、Kafka/RabbitMQ/NATS、Milvus、K8s、微服务拆分；内部模块调用绝不写成 MCP/HTTP/gRPC（MCP 仅限对外）。
7. **Web 面板同步跟进**：新增可观测数据（统计/状态/列表/开关）时同步更新 `internal/web` API 与页面，新 API 必配 `httptest`，页面改动必配页面内容断言测试。
8. **风格与错误处理**：中文注释与中文 commit message；`fmt.Errorf("...: %w", err)` 包装不吞错；构造函数注入（`NewXxx`），不用全局变量；每个外部调用设超时，每个 goroutine 有明确退出路径；新 Go 文件软上限 500 行。

---

## 三、混合 Git 工作流（Local-first · PR-optional · Milestone-based）

本项目采用**本地优先、PR 按需、里程碑级交付**的混合工作流。**风险等级决定审查强度，交付规模与协作需求决定是否采用远程 PR**，二者不可混淆。

### 3.1 任务级开发（默认本地闭环）

1. 由规划者按 DAG、依赖与文件所有权派发任务；独立任务原则上在独立 **Branch + Paseo Worktree** 中开发。
2. 执行者在独立 Worktree 内完成实现、自证测试与本地 Git Commit（严禁 `git add .`，须逐文件确认暂存内容）。
3. 按任务风险等级执行规划者审查或独立上下文 Reviewer 审查（直接审查本地 Git Diff 与具体 Commit，审查结论强制绑定 Commit SHA）。
4. 审查通过后，由规划者按既定合并顺序统一集成至本地集成分支（如 `rehab/harness-v1` 或 `feat/<milestone>`）并执行合并后回归。
5. 普通任务**无需**推送临时任务分支或开设零碎 GitHub PR。
6. 规划者确认成果已集成、无未提交改动且测试容器/临时目录已清理后，归档该任务 Worktree。

### 3.2 里程碑级交付（远程 GitHub PR）

以下场景采用 GitHub PR：完整功能交付（如 QQ V2 接入）、阶段性工程成果（如本次 Repository Rehabilitation）、重大架构调整、需要远程 CI 门禁的重要变更、或真实多人协作。多个内部任务先在本地集成分支完成整体验收，再统一推送并创建一个有实质意义的远程 PR，待 CI 与最终审查通过并获主人授权后合入 `master`。

### 3.3 双层 Definition of Done

- **任务级 DoD**：满足任务契约边界 → 缺陷修复具备先红后绿证据 → 本地验证门禁通过（`gofmt` / `go vet` / 目标与受影响包测试 / 涉及存储时跑隔离 PG17）→ 同步受影响的 `contracts/`、`docs/` 或 Web 测试 → 推送/提交前隐私自检 0 命中 → 风险对应级别审查通过（绑定 Commit SHA）→ 成功集成至本地集成分支且集成回归绿。
- **里程碑级 DoD**：全部子任务达到任务级 DoD → 本地集成分支全量验证门禁通过（含 `race`、Node 协议测试、隔离 PG17 全包、架构与隐私检查）→ 更新 `docs/status.md` 与 `CHANGELOG.md`（若发版）→ 发起远程 PR → GitHub CI 全绿 + 最终独立审查通过 + 主人明确授权合入 `master`。

---

## 四、模型资源调度与权限治理

### 4.1 算力与模型边界

- 常规开发、规划与审查**仅使用 GPT-6.2 Sol 与 Gemini 4 Neon**，不强制使用 Agent Profiles。
- 推理等级按任务动态选择：**缺实现用 Medium，缺判断用 High，High 已有充分证据仍解不开再考虑升级**。Gemini 额度相对充裕可适度提高思考等级，但不得无节制消耗。
- **硬审批红线**：启用任一模型的**最高推理档位**，或切换至 **Astra、Carbon** 等非常规模型，**必须先获得主人明确确认**。

### 4.2 权限分层与安全警示

- **Worker 默认权限**：Codex Worker 默认 `auto-review`；Antigravity Worker 默认 `accept-edits`，由规划者核查并代审批任务边界内的普通开发/验证命令。
- **Worktree 不等同于安全沙箱**：共享宿主机网络、磁盘与环境变量，严禁以 Worktree 为由放宽凭据与高危操作限制。
- **不可越过的人工授权边界**：高风险或破坏性操作（`reset --hard`、`clean`、`force-push`、重写 Git 历史）、敏感凭据/真实账号/生产数据库与正在运行的 LIVE 进程、系统级安装或未授权联网下载、权限模式升级至 `full-access`、修改 GitHub 远端仓库保护设置、以及推送里程碑分支或合并 `master`。

---

## 五、仓库卫生、隐私红线与环境变量

- **绝不入仓**：`.env`、`config/fishd.toml`、`*.cookie`、`*.session`、`*.pem`、`*.key`、`personas/dafeiyu*`、`cards/`、`shots/`、`data/`、`state/`、`logs/`、`tmp/`、`.codex-attachments/`、真实观众昵称与聊天原文。
- **历史泄漏原则**：若扫描发现历史提交已存在敏感信息，必须单独报告主人，**严禁擅自重写 Git 历史**。
- **关键环境变量（V2，见 `.env.example` 与 `docs/config.md`）**：
  - `FISH_REFACTOR_DSN`：PG17+pgvector 数据库 DSN（基线迁移库名必须含 `_refactor` 或 `_test`）
  - `FISH_OPERATOR_TOKEN`：主人控制面 Token
  - `FISH_LLM_KEY` / `FISH_EMBED_KEY` / `FISH_WEB_SEARCH_KEY`：模型与检索密钥
  - `FISH_BILI_COOKIE` / `FISH_BILI_COOKIE_FILE`：B 站凭据；`FISH_QQ_TOKEN`：OneBot Token
- **行尾规范（`.gitattributes`）**：除 `.bat` / `.cmd` 保留 CRLF 外，其余源码、脚本（含 `.ps1` / `.sh`）、配置、SQL 与 Markdown 统一使用 **LF**。

---

## 六、项目级工程 Skills（按需加载）

以下项目级 Skills 位于 `.agents/skills/`，可被 Antigravity 与 Codex 自动发现；按当前承担的角色按需加载，不机械全量塞入上下文：

| Skill 名称 | 适用角色与触发时机 | 覆盖核心能力 |
|---|---|---|
| `rmf-planner` | 全局规划者 / 调度者 | Roadmap 与 DAG、Task Ledger、模型选档、权限代审批、Worktree 生命周期与会话换代 |
| `rmf-worker` | 独立执行 Worker | Worktree 开发纪律、V2 边界、先红后绿自证、失败四分类与有限重试、任务级 Commit |
| `rmf-reviewer` | 独立审查者 | Low/Medium/High 风险分级审查、本地 Diff/Commit SHA 绑定、Defect-first 清单 |
| `rmf-integrator` | 集成与交付负责人 | 本地集成分支合并、迁移序号与共享文件协调、合并回归、Worktree 清理、里程碑 PR |
| `rmf-knowledge` | 知识与文档维护 | 五层权威分级、`00-index`/`status`/`contracts` 养护、提案隔离与 `lessons.md` 沉淀 |
