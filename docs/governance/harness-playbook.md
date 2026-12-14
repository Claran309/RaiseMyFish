# RaiseMyFish · 多 Agent 工程运行手册（Harness Playbook）

> **状态**：`Active` · 与 [AGENTS.md](../../AGENTS.md) 及 `.agents/skills/*` 配套使用。
> 本手册承接具体模板、台账格式、环境发布细则、个人算力预留实操与治理阶段状态；强制红线以 `AGENTS.md` 与对应 Skills 为准。

---

## 一、Task Contract（派单契约模板）

```markdown
### Task Contract · <TASK_ID>
- 基线分支与完整 SHA：<integration-branch> @ <40-char-sha>
- 前置依赖：<前置 Task ID 或无>
- 任务分支、Worktree 与独立运行资源：<语义化 branch-name> / <语义化 worktree-slug> / <语义化 Agent 名称> / GOTMPDIR=<path> / 端口范围=56000..58999 / 隔离PG库=<db_name_test>（体现项目、任务编号与用途，避免随机动物名；不迁移已存在 Worktree）
- 自主通信与交付约定：Worker 修复完成后可经 Paseo MCP 点对点主动联系指定 Reviewer 组织增量复审（含报告正文、任务 ID、40 位 SHA、验证证据并确认回执）；**通信权限与自主派单权限严格分离**（禁止任意建子 Agent 或擅自扩范围）
- 目标、背景与验收标准：<清晰可验证目标 + Exit Criteria / DoD>
- 非目标边界：<明确禁止触碰的范围>
- 文件所有权（仅允许修改）：<路径列表>
- 风险等级：R0 / R1 / R2 / R3
- Review Focus（动态审查焦点，供执行自查与审查优先核对，不限制缺陷发现范围）：
  - <结合任务性质列出 2–5 条核心检查方向，如事务/幂等/并发、查询层隔离、门禁有效性、需求与回归覆盖>
- 选定执行配置：<provider/model> · <thinking> · <mode>（附选择理由与派单前额度余量核查结果）
- 先红后绿要求：是（Bug 修复）/ 否
- 必须执行的验证命令：<具体命令，如 scripts/harness/verify.ps1 或 -WithPG -PgBackend local>
- 停止条件与失败处理：完成本地 Commit、隐私自检与自证汇报即停；同根因失败超 2 次标 blocked 上报
```

---

## 二、Task Ledger（本地优先任务台账格式）

任务台账不强制绑定远程 PR，通过本地完整 SHA、审查主体与算力表现记录闭环追踪：

| 字段 | 说明 |
|---|---|
| `Task ID` | 全局唯一任务编号（如 `R1-1`、`EF-01`、`QQ-02`） |
| `Branch / Worktree` | 本地任务分支与 Worktree slug |
| `Owner Files` | 独占修改路径或预分配的 SQL 迁移序号（如 `0011`） |
| `Dependencies` | 前置任务 ID |
| `Risk` | `R0` / `R1` / `R2` / `R3` |
| `Review Focus` | 本任务动态审查焦点摘要 |
| `Execution Config` | 选定模型、推理等级、选择理由及交付后实际表现评估 |
| `Status` | `queued` / `active` / `in_review` / `changes_requested` / `integrated` / `blocked` / `archived` |
| `Reviewer` | `Planner`（R0/部分 R1）或 `Independent Reviewer (<provider/model/thinking>)`（R1/R2/R3） |
| `Reviewed Commit` | 签发 `APPROVE` 绑定的 **40 位完整 Commit SHA**（前向同步后须复审更新） |
| `Integration Commit` | 合入本地集成分支后的 **40 位完整 Commit SHA** + 合并后回归结果 |
| `Evidence` | 实测命令摘要（区分本地 PASS / SKIP-TOOL / 夹具 SKIP / 未验证边界） |

---

## 三、Review Report（独立审查输出格式与收敛口径）

```markdown
## Review Header
- 任务：<TASK_ID>
- 分支：<branch>
- 原始派单基线：<40-char-origin-base-sha>
- 本轮复审基线（如有前向同步）：<40-char-review-base-sha>
- 被审 Commit：<40-char-sha>（增量复审须附上一轮 SHA）
- 风险级别：R0 / R1 / R2 / R3
- Review Focus：<本轮优先核查方向摘要>
- 结论：APPROVE / REQUEST_CHANGES / BLOCKED

## Findings（阻塞项：P0 → P1 及影响当前验收标准的缺陷）
1. **[P0/P1] 简要标题。** `path:line`
   - 违反要求：<对应需求、契约或正确性要求>
   - 缺陷机制与触发场景：<具体机制与可达路径>
   - 实际影响：<后果与严重程度依据>
   - 证据：<源码分析 / 测试 / 复现或静态分析证据>
   - 为何必须本任务处理与最小修复建议：<闭环理由与最小改动>
（无阻塞缺陷则写「未发现阻塞性缺陷」）

## Non-blocking Notes / Backlog Candidates（非阻塞改进与超范围历史债）
- 仅记录不阻塞本轮交付的优化建议或既有历史技术债，供登记 Backlog，不强制本轮完成。

## Verification Audit
- 核对 HEAD SHA、工作区洁净度、文件所有权、测试有效性（区分 PASS / SKIP-TOOL / 夹具 SKIP）、隐私门禁与文档/Web 同步

## Residual Risks
- 尚未验证的环境、外部平台或遗留基线边界
```

### 审查焦点与收敛补充细则（模型无关）

- **按任务动态给出 Review Focus**（优先方向，而非排他范围）：
  - **数据库任务**：事务边界、幂等、并发锁、迁移单调性、状态一致性；
  - **隐私任务**：查询层隔离、权限绕过、缓存/日志/回退读泄漏；
  - **Harness / CI 任务**：门禁有效性、环境隔离、资源所有权、失败与部分启动恢复；
  - **常规开发任务**：需求符合性、行为正确性、异常处理、回归测试覆盖。
- **分级与增量复审**：首轮覆盖完整范围与相关影响面；后续复审优先聚焦原 Findings 关闭情况、修复 Diff 是否引入回归、受影响依赖及既定验收标准；仅当发生重大设计调整、审查基线失效、影响范围明显扩大或暴露新系统性风险时，重新开展更广泛审查。阻塞分级原则：**P0/P1 必须处理，P2 依据任务契约与实际影响决定，P3 原则上不阻塞交付**；无关或超范围问题登记 Backlog，不借审查无限扩张当前任务。
- **审查节流与封版纪律（防无效算力消耗）**：处于交互规划或资料分批交接期时实行「封版前零外部审查」（先在本地工作区攒批并做确定性脚本自检，待主人明确说「封版」后再一次性提交并触发审查）；审查进行中收到新补充一律先入缓冲不连环插队；纯 L2 局部文档增补以 Planner 自查+脚本校验为主，涉及 L0 的后续定向小范围增量复审**仅在该风险等级允许的档位范围内按实际难度降档（如 R2 可降档至 `Medium`；R3 仍须保持 `High`）**。
- **收敛判定与五类不收敛根因**：不设机械轮数或 Findings 数量上限；连续多轮未收敛时，由 Planner 按五类根因实证归类（已与 `AGENTS.md` §3.4 及 `rmf-planner` §4 完全对齐）——「**实际缺陷复杂 / 模型能力不足 / Worker 修复引入回归 / 任务契约不清晰 / 审查范围无依据扩张**」——并采取对应措施（调整契约、**及时升级模型或更换执行者**、补最小反例等；参考 `SR-01` 实证：DSH Flash 主实现、Neon High 独立审查，多轮安全返工未收口后由 Sol Medium 接手专项修复并直联原 Reviewer 复审，绝不将低成本模型的反复返工误认作节约算力）。达到全部**合并前验收条件**且无阻塞项即及时签发 `APPROVE`，随后由 Integrator 完成合入与合并后回归并登记完整任务级 DoD。

---

## 四、治理机制落地状态与遗留衔接表

| 正式机制 / 文件 | 归属任务 | 当前状态与现行入口 |
|---|---|---|
| `AGENTS.md`、`.agents/skills/*`、本手册 | `R1-1` + `R2-4` + `R3-1` | **已本地封版提交，独立 `R2` 最终增量复审收口中**（`R3-1` 含技术栈演进原则、四档模型正式准入、审查节流与五类归因同步） |
| `docs/00-index.md` 与 `docs/status.md` | `R1-2` + `R2-4` + `R3-1` | **已本地封版提交，独立 `R2` 最终增量复审收口中** |
| `.gitattributes` 统一 LF 与 32 份忽略文件停跟踪 | `R1-3` | **已落地**（`git ls-files -ci --exclude-standard` = `0`） |
| `internal/account` / `internal/metrics` 清理与 `EF-04`/`EF-05`/`gofmt` | `R1-4` / `R2-1` / `R2-1b` / `R2-1c` | **已落地**（本地全量单测 + 4 库 PG17 集成全绿） |
| `scripts/harness/{worktree-init,verify,worktree-cleanup}.ps1` 与 `paseo.json` | `R2-2` | **已落地**（旧 `scripts/privacy-audit.ps1` 与 `scripts/arch-check.sh` 已退役） |
| `.github/workflows/ci.yml` 增加 `pull_request` 触发与四库 PG17 | `R2-3` / `R2-5` | **已落地**（PR #7 远端四项 CI 全绿，采用 `golangci-lint v2.15.0` 棘轮门禁） |
| `docs/product/*`、`plans/roadmap.md`、`plans/global-planner-handoff.md`、`plans/bug-tracker.md` | Stage 3 · `R3-1` | **已本地封版提交，独立 `R2` 最终增量复审收口中**（待 `APPROVE` 并完成本地集成 + Global Planner 基础换代验收） |
| `EF-09` 内部离线原因仅主人可见代码实现 | Stage 4 Phase 1 | **待授权启动（`proposed`）**（目标政策已生效，待 `R3-1` 集成后由主人另行授权启动 Stage 4 Phase 1；修复前严禁新增普通私聊读取内部原因的路径） |

---

## 五、Worktree 隔离与本地数据库验证策略

- **临时目录与锁隔离**：`scripts/harness/worktree-init.ps1` 将 `GOTMPDIR`、`GOCACHE` 指向 `<worktree>/.worktree-tmp/{go,gocache}`，`verify.ps1` 同步隔离 `TMP`/`TEMP` 并在 `finally` 还原；Worktree 串行锁外置于 `$(git rev-parse --git-dir)/rmf-harness.lock`，完整覆盖初始化、验证与清理。
- **本地优先原生 PG17 + `pgvector`**：因本机 Docker 依赖 WSL2 与 Docker Desktop 启动成本较高，本地开发及集成测试**优先使用原生 PostgreSQL 17 + `pgvector` 独立临时集群**（端口范围 `56000..58999`，按运行分配独立目录与 4 个 `_test` 库，避开生产 `55432`）。本地首选命令为 `powershell -NoProfile -ExecutionPolicy Bypass -File scripts/harness/verify.ps1 -WithPG -PgBackend local`（因默认 `-PgBackend auto` 在 Docker daemon 可用时会先选 Docker，显式指定 `-PgBackend local` 可确保始终走原生 PG17）。
- **Docker 作为可选后端**：保留现有 Docker 支持与 CI 所需配置（`pgvector/pgvector:pg17`），但 Docker 不是产品运行或本地开发的强制依赖；当前如实标注 Docker 后端尚未完成实际启停与回收验证，不得宣称已验证。
- **不可削弱的安全护栏**：原生 PG 启动前核验端口响应的 `data_directory`/`port`/`postmaster.pid`，停库前强制钉住 `SafeHandle` 并核验运行记录、`ExecutablePath`、`StartTime`/CIM `CreationDate` 与命令行唯一 `-D` 精确路径；身份不明或停库失败一律保留状态并返回非零。

---

## 六、生产环境、开发环境与里程碑发布实操守则

对应 `AGENTS.md` 第五节 10 条正式原则，所有开发、集成与发版任务必须遵循：

1. **环境与数据隔离**：Production 拥有唯一权威生产库；Development / Worktree Test 仅使用独立测试库与合成数据/确定性夹具，不要求迁移或持续同步生产库；开发环境模拟记忆、关系与运行状态**绝不反向合入生产库**。
2. **记忆边界**：当前稳定版维持现有库与记忆现状，不做主动历史记忆治理；历史记忆污染、语义筛选、归并与重建留待新版认知架构阶段系统处理，**不得仅凭长度、访问频率等元数据淘汰真实记忆**。
3. **里程碑发布与迁移解耦**：日常开发不要求立即发版；无库表结构变更的更新不机械做全量迁移；涉及结构或数据语义变更时，须先在受控的生产数据副本上完成迁移演练、完整性校验与回滚评估。
4. **切流与目录隔离**：稳定运行目录与代码仓库、Paseo Worktree、测试目录严格分离；正式切换时确保单实例拥有真实平台外发与生产库写入权限，保护切换期新增真实经历。

---

## 七、个人算力预留与现役模型调度体系（2026-12-12 `GPT-6.3 Astra` 政策生效）

### 7.1 个人算力预留与自然观测实操（轻量规范，不建复杂预算系统）

- Codex 与 Gemini 额度独立核算，绝不跨 Provider 等价换算百分比；**Gemini Hydrogen 消耗共享的 Gemini 资源，不视为独立算力池**；DSH 属额外的经济型算力来源并继续独立核算；不预设固定的 Provider 派发比例，根据任务质量、额度和实际执行情况动态决策。
- **标准额度检查点（`paseo usage`）**：Global Planner 在**批次规划前、派单前及关键批次收口后**运行 `paseo usage` 核对各 Provider 实时 5 小时与周额度余量；查询失败或数据源未接入（如 DSH）时明确标记「未知」，严禁伪造实时数据。
- 各自默认预留完整周额度的 **15%**，**10%** 为不可越过的最低保护红线；未经主人授权不得主动消耗保留额度。
- 每次派单前按 **Worker + Reviewer + 返工 + 集成验证** 全链路成本与 5 小时短周期限流评估；低能力模型返工无法收敛时及时升级，不为省额度持续重复派单；若预计触及保留区，则收缩并行度、调剂至余量充裕资源（如 Neon/DSH）、延期或请示主人授权。
- **性价比自然观测**：在正常工程活动中逐步记录模型与推理档位、任务类型及复杂度、5 小时/周额度消耗、执行耗时、交付质量与返工次数、相较旧模型的实际效率；不将官方有效用量提升直接等同于固定成本倍率，也不得为收集数据额外执行无价值任务。

### 7.2 风险与推理分离原则、强制迁移规则与现役模型池（2026-12-12 主人批准更新）

- **非逐级试错原则**：模型能力分档**不是逐级试错机制**；派单前直接选择预计足以完成任务的最低合理能力档位，复杂任务直接选用 `GPT-6.3 Astra High`，不要求先经低能力模型试错。
- **强制迁移规则（调度政策，不代表已通过实验证明的模型能力等价关系）**：`GPT-6.2 Sol Low` 保持不变；`Sol Medium` / `Sol High` → `GPT-6.3 Astra Medium`；`Sol XHigh` → `GPT-6.3 Astra High` 或更高档位；`GPT-6.2 Astra` 全面迁移至 `GPT-6.3 Astra` 并移出现役调度池（历史记录、评测证据与审查报告保留原始模型名）。
- **风险等级与推理难度分离（已与 `rmf-reviewer` §1 对齐）**：`R0–R3` 决定工程审查、验证、隔离与授权要求，不机械决定模型推理等级。独立 Reviewer 选档规则：**`R3` 等原本要求 `High` 及以上的审查不得机械迁移至 `Medium`（仍保持 `GPT-6.3 Astra High` 或异构 `Gemini 4 Neon High`）**；**`R2` 按实际判断难度在 `Medium` / `High` 之间选择（不默认倾向 `High`）**；**`R1` 由 Planner 审查或按实际难度选择独立 Reviewer**；**`R0` 由 Planner 检查**；任何选档均不得降低既有审查与验收标准，且不因 Astra 能力增强自动扩大 Worker 权限。

| 层级 | 资源 / 模型 | 定位与适用场景 | 现行授权状态（2026-12-12 生效） |
|---|---|---|---|
| 确定性基线 | **确定性脚本** | 无需模型判断的校验、打包、构建、清洗与测试门禁 | **现役**（`scripts/harness/*`） |
| 经济档 | **DeepSeek V4.1 Flash（DSH） / Gemini Hydrogen** | 主动识别边界明确的局部实现、辅助脚本、测试夹具构建、源码梳理及文档治理等独立子任务；不设强制比例、不刻意拆碎、不逐级试错，综合能力/费用/通信与审查成本及返工风险选最低合理档位；保留 DSH 未验证边界但不形成永久偏见，通过低风险真实任务动态积累证据修正策略（Hydrogen **共享 Gemini 池**） | **现役经济档** |
| 轻量档 | **GPT-6.2 Sol Low** | 简单开发、局部分析及轻量 GPT 任务（`Sol Medium/High` 不再作默认主力） | **现役轻量档** |
| 核心主力档 | **GPT-6.3 Astra Medium** | 常规开发、工程实现、规划、分析与常规审查的默认主力 | **现役核心主力档** |
| 深度推理档 | **GPT-6.3 Astra High** | 复杂工程、架构设计、高风险任务及深度审查 | **现役深度推理档** |
| 调剂与异构协作档 | **Gemini 4 Neon** | 额度调剂、独立视角、多模态及具比较优势的任务（适当降低常规派发，按需动态调剂） | **现役调剂与异构协作档** |
| 受控升级档 | **GPT-6.3 Astra 更高推理档位 / Gemini 4 Carbon** | 极高复杂度任务受控升级 | **人工逐次明确授权** |

- **既有能力样本继承与未验证边界**：除仓内 `SR-01`（DSH Flash 主实现、Neon High 审查、Sol Medium 接管 F3、集成环境补跑原生 PG17 与 Node 52）外，继承三项外部独立工作区能力样本（不重复已完成验证、不复制无关私人资料）：① **`DSH × Paseo Baseline v1`**（验证 ACP 接入、会话恢复、基本工具、工作区权限与隔离并发）；② **`Hydrogen Medium H-001`**（最小配置补全 DSH MCP，验证 43 个 Paseo 工具挂载及 Worker/Reviewer 点对点通信）；③ **`DSH Flash Growing 任务`**（完成历史资产审查、冲突处理、知识工作区重构及 Git 接入——**明确边界：属文档与工程组织样本，不等价于复杂 Go 并发开发能力**）。仍须保留未验证边界：`v2.0.3` 一键启动脚本完整冷启动、生产长期无人值守运行、Docker PG17 测试后端、DSH 自主创建子 Agent 闭环能力、DSH 权限模式对等性（`modes: []`）/项目 Skills 自动发现/完整 Harness 沙箱运行/复杂 Go 与 PG 开发能力，以及 Global Planner 自动创建继任与在途交接完整闭环（完整策略见 [Global Planner 交接手册 §四](../../plans/global-planner-handoff.md#四模型调度规范2026-12-12-gpt-63-astra-主力模型池--受控升级档)）。
