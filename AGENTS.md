# AGENTS.md · RaiseMyFish 工程宪法（v2+）

> 本文件是 `RaiseMyFish` 仓库唯一顶层工程规范，适用于 Codex、Antigravity 等所有接入 Paseo 的开发、审查与规划 Agent。
> 详细运行模板见 `docs/governance/harness-playbook.md`；实时项目状态见 `docs/status.md`；文档索引见 `docs/00-index.md`。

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
docs/                   权威文档（00-index / product 产品知识层 / status / 正式设计 / governance / research / evidence）
plans/                  现役路线（roadmap）、Global Planner 交接、系统缺陷台账与日常 Bug 清单
scripts/harness/        Worktree 隔离初始化、一键验证与资源清理脚本
.agents/skills/         跨 Provider 可自动发现的项目级工程 Skills
```

---

## 二、基线技术栈、演进原则与不可违背的架构边界

> **技术栈演进原则（2026-12-08 主人批准）**：技术栈为产品目标服务，不再永久死锁。核心运行主干保持 **Go**，允许围绕产品需求按需引入其他语言组件或基于实证评估演进/替换存储与前端栈，同时严守单机轻运维与架构评审护栏。

| 项 | 当前基线与演进说明 |
|---|---|
| 核心语言 | **Go**（`go.mod` 最低版本 `1.25.0`；当前 CI 与本机工具链 `1.27`）；允许按需引入其他语言组件（如现代前端、Node.js/Python 独立子进程等） |
| 模块名 | `RaiseMyFish` |
| 主存储 | PostgreSQL 17+（`pgvector` + `pg_trgm`），GORM（pgx）为主，幂等/状态机/锁用 `Raw`/`Exec` 手写 SQL；后续认知架构可经专项研究评估演进或补充存储栈 |
| 日志与 HTTP | `zap`（不打印完整 prompt/cookie/token）；核心服务标准库 `net/http`（未来新版 WebUI 可独立选型合适前端技术栈） |
| 部署 | 本地直跑 / 独立便携稳定包 / Docker Compose（保持个人电脑单机可维护、低运维负担） |

### 架构与工程硬边界（违反即打回）

1. **领域纯净性**：`internal/core/*` 严禁 import `adapters`、GORM、pgx、`net/http` 或平台 SDK（CI 与本地门禁按 `go list std` 白名单校验，仅允许标准库（除 `net/http*`）、`RaiseMyFish/internal/core/*` 与 `go.yaml.in/yaml/v3`）。
2. **适配器边界**：`internal/adapters/*` 只实现 `core` 端口及运行时存储端口（如 `runtime/jobs.Store`），不写认知决策；`cmd/fishd` 只依赖标准库与 `internal/app`。
3. **分层不跨层**：调用方不直接写 SQL 绕过 repository；生产禁用 `AutoMigrate`，迁移只用递增编号 SQL 文件，且基线迁移校验数据库名包含 `_refactor` 或 `_test`（作为纵深防御之一，须与进程/数据目录所有权及环境隔离共同生效）。
4. **隐私在查询层强制**：`public / room / user_private / system` 隔离在 SQL/Repository 层落实，绝不靠 prompt 自觉。
   - **已裁决隐私政策（`EF-09`）**：内部离线原因默认限定为主人及授权控制面，不允许直接向普通私聊暴露。注：当前基线代码仍存在普通 DM 读取内部原因的既有行为（见 `plans/engineering-foundation-backlog.md#EF-09`），已排入 Stage 4 Phase 1 留骨层优先修复；修复前严禁新增依赖普通私聊读取内部原因的功能或测试。
5. **动作幂等与回执真相**：外发必须「提案 → 策略/审批 → 账本 → 投递 → Verified Receipt → 记账」；结果 `unknown` 只做只读核验，绝不盲目重发。
6. **技术栈演进纪律与单机轻运维护栏**：保持单机个人电脑可维护、低运维负担，不演变为重型分布式集群或无必要的微服务拆分；进程内核心模块调用不写成 MCP/HTTP/gRPC（MCP 仅限对外）。**引入新语言、新存储或替换核心基础设施属于 `R2/R3` 架构级变更**，必须经专项调研、ADR 论证与主人明确批准，严禁普通开发任务擅自引入。
7. **可观测与 Web 面板同步跟进**：现役 V2 面板新增可观测数据（统计/状态/列表/开关）时同步更新 `internal/web` API 与页面，新 API 必配 `httptest`，页面改动必配页面内容断言测试；后续新认知架构按「先建 API/CLI 观测接口 → 原型设计 → 领域模型稳定后重构前端」三阶段推进。
8. **风格与错误处理**：中文注释与中文 commit message；`fmt.Errorf("...: %w", err)` 包装不吞错；构造函数注入（`NewXxx`），不用全局变量；每个外部调用设超时，每个 goroutine 有明确退出路径；新 Go 文件软上限 500 行。

---

## 三、混合 Git 工作流与审查收敛机制

本项目采用**本地优先、PR 按需、里程碑级交付**的混合工作流。**风险等级（R0–R3）决定审查强度，交付规模与协作需求决定是否采用远程 PR**，二者不得混淆。

### 3.1 任务级开发（默认本地闭环）

1. 规划者按 DAG、依赖与文件所有权派发任务；独立开发任务原则上使用独立 **Branch + Paseo Worktree**。
2. 执行者在独立 Worktree 内完成实现、自证测试与本地 Commit（严禁 `git add .`，须逐路径确认暂存区）。
3. 按风险等级 `R0–R3` 执行规划者审查或独立上下文 Reviewer 审查（直接审查本地 Git Diff 与具体 Commit，审查结论强制绑定 **40 位完整 Commit SHA**）。
4. 审查通过后，由规划者按合并顺序直接基于已审 **40 位完整 Commit SHA** 以 `--no-ff` 集成至本地集成分支（避免使用可移动分支名；冲突须回任务分支前向解决并就新 SHA 增量复审，且严禁未经授权改写历史）并跑合并后回归。
5. 普通任务**无需**推送临时分支或创建 GitHub PR。
6. 规划者确认集成回归通过、被忽略/未跟踪有效资产已核查且隔离测试资源回收成功后，归档对应 Worktree。

### 3.2 里程碑级交付（远程 GitHub PR）

完整功能交付、阶段性工程治理、重大架构调整、需远程 CI 门禁的重要变更或多人协作，先在本地集成分支完成整体验收，再统一推送并开设一个有实质意义的 GitHub PR，待远程 CI 全绿、最终独立审查通过并获主人授权后合入 `master`。

### 3.3 双层 Definition of Done

- **任务级 DoD**：符合任务契约与文件所有权 → 缺陷修复具备先红后绿证据 → 本地验证通过（`gofmt` / `go vet` / 受影响包测试 / 涉及存储时跑隔离 PG17）→ 同步受影响的 `contracts/`、`docs/` 与 Web 测试 → 增量隐私预检 0 命中（失败即返回非零）→ 满足 `R0–R3` 对应审查并绑定完整 Commit SHA → 成功集成至本地集成分支且合并回归绿。
- **里程碑级 DoD**：全部子任务达到任务级 DoD → 本地集成分支全量门禁通过（格式/静态检查/全仓 unit+race/Node 协议测试/隔离 PG17 全包/架构边界/迁移序号唯一性/全量隐私门禁）→ 更新 `docs/status.md`（发版时更新 `CHANGELOG.md`）→ 推送并创建里程碑 PR → 远程 CI 全绿 + 最终审查通过 + 主人明确授权合入 `master`。

### 3.4 审查焦点与收敛机制（模型无关）

适用于所有 Planner、Worker、Reviewer 与 Integrator（不绑定特定模型家族），目标是在**绝不降低工程质量、缺陷发现能力与既定验收标准**的前提下减少无价值重复迭代：

- **动态 Review Focus**：Planner 按任务性质、风险与验收契约提供优先审查焦点；焦点用于引导优先检查方向，**绝不限制** Reviewer 沿相关依赖发现潜在缺陷，禁止以焦点为由忽略实际风险。
- **Findings 质量与分级**：阻塞性 Finding 须明确违反的契约/正确性、缺陷机制与可达触发场景、实际影响与严重程度、充分证据（源码/测试/复现/静态分析）以及为何必须在本任务处理；不强制全部提供可执行复现，但禁止将缺少合理依据的理论担忧列为阻塞项。严格区分阻塞缺陷（P0/P1 实质缺陷及影响当前验收标准的缺陷）、非阻塞改进（登记 Backlog）与超范围历史技术债。
- **增量复审与收敛**：首轮覆盖完整范围与影响面；后续复审优先聚焦原 Findings 关闭、修复 Diff 回归、受影响依赖与既定合并前验收标准，仅在重大设计调整、基线失效、影响面明显扩大或出现新系统性风险时扩审。不设机械轮数或 Findings 数量上限；连续多轮不收敛时，由 Planner 按五类根因实证归类——「**缺陷复杂 / 模型能力不足 / 修复引入回归 / 契约不清 / 验收范围无依据扩张**」——并采取对应处置（如修订契约、及时升级模型或更换执行者，绝不将低成本模型反复返工误认作节约算力）；**独立审查达到全部合并前验收条件且无阻塞项即及时签发 `APPROVE`，再由 Integrator 完成合并与合并后回归后登记完整任务级 DoD**。
- **审查节流与封版纪律（防无效算力消耗）**：处于交互规划或资料分批交接期时实行「封版前零外部审查」（先在本地工作区攒批并用确定性脚本自检，待主人明确确认封版后一次性提交并审查）；审查进行中收到新补充一律先入缓冲不连环插队；纯 L2 局部文档增补以 Planner 自查+脚本校验为主，涉及 L0 的后续定向小范围复审**仅在该风险等级允许的推理档位范围内按实际难度降档（如 R2 可降档至 `Medium`；R3 仍须保持 `High`）**。

---

## 四、模型资源调度、个人算力预留与权限治理

详细调度流程、派单判断与 `R0–R3` 审查细则按需加载 `.agents/skills/rmf-planner/SKILL.md` 与 `rmf-reviewer/SKILL.md`。

### 4.1 算力模型池与个人算力预留

- **现役模型池与职责定位（2026-12-12 主人批准更新，替换 2026-12-08 旧分层）**：
  - **经济档 · DeepSeek V4.1 Flash（DSH） / Gemini Hydrogen**：任务拆解与调度时应**主动识别**适合经济模型的独立子任务（边界明确的局部实现、辅助脚本、测试夹具构建、源码梳理、文档治理等）；不设强制派发比例、不为使用经济模型刻意拆碎任务、不采用逐级试错，综合能力/额度/费用/通信与审查成本及返工风险在满足质量前提下选最低合理档位；保留 DSH 现有未验证边界，但不形成永久偏见，通过适当低风险真实工程任务逐步积累能力证据并动态修正策略（Hydrogen **消耗共享 Gemini 额度池，非独立算力池**）。
  - **轻量档 · GPT-6.2 Sol Low**：简单开发、局部分析及轻量 GPT 任务（`GPT-6.2 Sol Medium` / `High` 不再作为默认主力；`GPT-6.2 Astra` 正式移出现役调度池，但历史执行记录、评测证据与审查报告中的原始模型名称必须保留）。
  - **核心主力档 · GPT-6.3 Astra Medium**：常规开发、工程实现、规划、分析与常规审查的**默认主力**。
  - **深度推理档 · GPT-6.3 Astra High**：复杂工程、架构设计、高风险任务及深度审查；复杂任务直接选择 `Astra High`，不要求先经过低能力模型试错。
  - **调剂与异构协作档 · Gemini 4 Neon**：额度调剂、独立视角、多模态及具备比较优势的任务；适当降低常规派发比例，仅在 GPT 额度消耗过快、存在明显多模态优势或需要异构独立审查时增加分配，不为多样性而无意义平均派发，不预设固定 Provider 派发比例。
  - **受控升级档 · GPT-6.3 Astra 更高推理档位（如 XHigh 及以上） / Gemini 4 Carbon**：极高复杂度任务，**必须先获得主人明确确认**。
- **强制迁移规则与政策边界（2026-12-12）**：
  - `GPT-6.2 Sol Low` 保持不变；`Sol Medium` / `Sol High` → `GPT-6.3 Astra Medium`；`Sol XHigh` → `GPT-6.3 Astra High` 或更高档位；`GPT-6.2 Astra` 全面迁移至 `GPT-6.3 Astra` 并按任务要求选档。以上映射属于主人明确制定的调度政策，**不代表已经通过实验证明的模型能力等价关系**。
- **选档与风险解耦原则（工程治理约束不变）**：
  - **非逐级试错**：派单前直接选择预计足以完成任务的最低合理能力档位；低能力模型返工无法收敛时及时升级。
  - **风险等级与推理难度分离**：`R0–R3` 决定工程审查、验证、隔离与授权要求，**不机械决定模型推理等级**；独立审查中 **`R2` 按实际判断难度在 `Medium` / `High` 之间选择（不默认倾向 `High`）**，**`R3` 等原本要求 `High` 或更高推理等级的审查不得因迁移表机械降档至 `Medium`（仍保持 `GPT-6.3 Astra High` 或异构 `Gemini 4 Neon High`）**，且绝不降低既有审查与验收标准。
- **硬审批红线**：启用任一模型实际支持的**最高推理档位**、使用 **GPT-6.3 Astra 更高推理档位**，或切换至 **Gemini 4 Carbon** 等受控升级档模型，**必须先获得主人明确确认**（遇极其重要或判断值得调用的任务时，Planner 可主动向主人申请授权）。不因 Astra 能力增强而自动扩大 Worker 权限。
- **个人算力预留与性价比观测机制**：
  - **按 Provider 独立核算与 `paseo usage` 标准检查**：Codex 与 Gemini 各自独立计算额度，**严禁**将不同 Provider 的剩余百分比视为等价算力；Gemini Hydrogen 计入共享 Gemini 额度池，DSH 独立核算。Global Planner 须在**批次规划前、派单前及关键批次收口后**通过 `paseo usage` 核对实时额度，查询失败时明确标注未知并采取保守策略。
  - **预留与红线**：默认预留各自完整周额度的 **15%**；**10%** 为最低保护红线；**未经主人明确授权，严禁主动消耗个人保留额度**。
  - **全链路成本估算与自然观测**：派单前须计入 Worker、Reviewer、返工及集成验证的全链路成本与 5 小时短周期限制；在正常工程活动中逐步记录模型/推理档位、任务类型与复杂度、5 小时/周额度消耗、耗时、交付质量与返工次数，不将官方有效用量提升直接等同于固定成本倍率，也不得为收集数据额外执行无价值任务。
  - **触及保留区处置**：若预计完成后将侵入保留区，必须减少派单、切换合适资源（如调剂至 Neon/DSH）、延期或向主人申请授权；额度数据不可用或不可靠时，采取保守策略并明确说明。

### 4.2 权限分层与安全红线

- **Worker 默认权限**：Codex Worker 默认 `auto-review`；Antigravity Worker 默认 `accept-edits`，由规划者核查并代审批任务边界内的普通开发/测试命令。
- **Worktree 不等同于安全沙箱**：共享宿主机网络、磁盘与环境变量，严禁以 Worktree 为由放宽凭据与高危操作约束。
- **必须人工授权**：破坏性 Git/磁盘操作（`reset --hard`、`clean`、`force-push`、重写 Git 历史）、访问真实凭据/账号/生产库/正在运行的 LIVE 实例、系统级安装与未授权联网下载、权限升级至 `full-access`、修改 GitHub 远端仓库设置、以及推送里程碑分支或合并 `master`。

---

## 五、生产环境、开发环境、本地验证与发布策略

### 5.1 生产环境、开发环境与发布原则（10 条正式准则）

1. **生产库唯一权威**：Production 为真实运行环境，拥有唯一权威的生产数据库，持续保存魔鱼真实经历、记忆、关系与运行状态。
2. **开发与测试独立用库**：Development 与 Worktree Test 使用独立数据库，日常开发默认使用合成数据和确定性测试夹具，不要求迁移或持续同步生产数据库。
3. **禁止模拟数据回流生产**：开发环境产生的模拟记忆、关系与运行状态，**严禁**反向合入生产数据库。
4. **当前稳定版记忆保持现状**：当前稳定版保留现有数据库与记忆，不主动进行历史记忆质量治理。
5. **历史记忆治理归属新认知阶段**：历史记忆污染、语义筛选、归并与长期记忆重建，留待新版认知架构阶段系统处理；**不得仅凭长度、访问频率等元数据淘汰真实记忆**。
6. **里程碑级发布策略**：普通开发不要求立即发版；完整功能、重要修复及重大架构成果按需交付发布。
7. **发布与数据迁移解耦**：程序发布与数据库迁移解耦；无数据库结构变化的更新不应机械执行全量数据迁移。
8. **结构/语义变更必做副本演练**：涉及数据库结构或数据语义变更的发布，必须在受控的生产数据副本上完成迁移演练、完整性验证及回滚评估。
9. **切换期单写单发护栏**：正式部署切换时确保只有一个实例拥有真实平台外发及生产数据写入权限，保护切换期间新增的真实经历。
10. **稳定运行目录严格隔离**：稳定运行目录与代码仓库、Paseo Worktree 及测试资源严格隔离。

### 5.2 本地数据库验证策略

- 本机 Docker 依赖 WSL2 与 Docker Desktop 启动，运行成本较高；因此本地开发及集成测试**优先使用原生 PostgreSQL 17 + `pgvector` 独立临时集群**，本地首选命令为 `scripts/harness/verify.ps1 -WithPG -PgBackend local`（注：默认 `-PgBackend auto` 会先探测 Docker daemon，不可用时回退至 `local`，故本地要求原生 PG17 时须显式传 `-PgBackend local`）。
- Docker 仅作为可选测试后端，非产品运行或本地开发的强制依赖；保留现有 Docker 支持与 CI 所需配置，但不得将未实跑的 Docker 后端宣称为已验证。
- 严禁削弱原生 PG 测试的环境隔离、进程/数据目录所有权验证（`SafeHandle` + `-D` 精确匹配 + `data_directory`/`port` 就绪校验）及失败保留状态清理护栏。

---

## 六、仓库卫生、隐私红线与环境变量

- **绝不入仓**：`.env`、`config/fishd.toml`、`*.cookie`、`*.session`、`*.pem`、`*.key`、`personas/dafeiyu*`、`cards/`、`shots/`、`data/`、`state/`、`logs/`、`tmp/`、`.codex-attachments/`、`.worktree-tmp/`、真实观众昵称与聊天原文。
- **历史泄漏原则**：若扫描发现历史提交已含敏感信息，必须单独报告主人，**严禁擅自重写 Git 历史**；现役文档与测试中的非必要真实标识（如房间号）采用最小范围脱敏并保留证据与测试语义。
- **关键环境变量（V2，见 `.env.example` 与 `docs/config.md`）**：
  - `FISH_REFACTOR_DSN`：PG17+pgvector 主数据库 DSN（基线迁移库名须含 `_refactor` 或 `_test`）
  - `FISH_CONTINUITY_TEST_DSN`：离线连续性端到端 PG 回归专用 DSN（须含 `_test` 且指向本机）
  - `FISH_BILI_REPLAY_TEST_DSN`：B 站跨天 PG 回放集成测试专用 DSN
  - `FISH_OPERATOR_TOKEN`：主人控制面 Token
  - `FISH_LLM_KEY` / `FISH_EMBED_KEY`：模型与向量密钥
  - `FISH_WEB_SEARCH_KEY`：只读搜索密钥（由配置 `[tools].web_search_key_env` 显式绑定，默认配置不启用）
  - `FISH_BILI_COOKIE` / `FISH_BILI_COOKIE_FILE`：B 站凭据；`FISH_QQ_TOKEN`：OneBot Token
- **行尾规范**：除 `.bat` / `.cmd` 保留 CRLF 外，其余源码、脚本（含 `.ps1` / `.sh`）、配置、SQL 与 Markdown 统一 **LF**（已由 `.gitattributes` 正式生效）。

---

## 七、项目级工程 Skills（按需加载）

以下 Skills 位于 `.agents/skills/`，可被 Antigravity 与 Codex 自动发现，按当前职责按需加载：

| Skill 名称 | 触发场景与角色 | 核心能力 |
|---|---|---|
| `rmf-planner` | 项目规划、DAG 调度、派单与权限代审批 | Roadmap/DAG/Task Ledger、动态 Review Focus 与收敛归因、GPT-6.3 Astra 主力模型池选档与个人算力预留（15%/10%）、权限审批、Worktree 生命周期与换代 |
| `rmf-worker` | 独立 Worktree 任务开发 | V2 边界、按 Review Focus 自查与先红后绿自证、本地门禁与原生 PG17 集成、失败五分类与收敛返工、任务级本地 Commit |
| `rmf-reviewer` | 独立上下文审查（本地 Diff/Commit 或 PR） | `R0–R3` 风险分级、40 位 Commit SHA 绑定、Review Focus 优先检查、Findings 质量五要素与增量复审收敛 |
| `rmf-integrator` | 本地集成、Worktree 回收与里程碑交付 | 合并准入、SHA 保真/前向复审、合并回归、四道门 Worktree 归档、生产/开发与里程碑发布守则 |
| `rmf-knowledge` | 知识治理、文档养护与持续改进 | 五层权威分级、`00-index`/`status`/`contracts` 养护、验证口径区分、提案隔离与 `lessons.md` 沉淀 |
