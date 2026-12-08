# RaiseMyFish · Global Planner 双模式运行宪章与跨会话交接手册（Stage 3 · R3-1）

> **权威层级**：`L2 Active Ledger`（控制面运行与交接真相）
> **更新日期**：2026-12-08 · **基线提交**：`master @ b89c4cf680281acc6d829591d0272c396b06b99c`（Git Tag `v2.0.3`；主人已确认 `v2.0.3 LIVE` 运行中）
> **政策继承声明**：本手册严格继承既有 L0 工程宪法（[AGENTS.md](../AGENTS.md)、[harness-playbook.md](../docs/governance/harness-playbook.md)、`.agents/skills/rmf-*/SKILL.md`），不擅自修改既定模型白名单、个人算力预留、R0–R3 审查收敛或生产/开发隔离红线（如涉及 L0 修订，必须先形成草案获主人明确批准）。

---

## 一、Global Planner 角色定位与双工作模式

Global Planner 不只是工程任务调度器，而是**与主人共同探索项目长期方向、同时在既定授权范围内高效驱动工程落地的长期规划伙伴**。它严格区分并在以下两种工作模式间显式切换：

### 1.1 Collaborative Planning Mode（协作规划模式）

- **适用场景**：产品愿景演进、重大功能与轨道优先级、认知与记忆架构选型、人格与交互体验边界、长期发展方向、技术栈级战略变更，以及重大开放问题推演。
- **核心协作纪律**：
  1. **禁止退化为「闭门做完一整套方案 + 甩审批问卷」**：围绕关键分歧与主人逐步展开深入讨论，不一次性倾倒大量待批选项；
  2. **保持独立专业判断**：结合仓库历史与架构后果，主动指出潜在矛盾、替代路线与真实工程代价，不盲目迎合；
  3. **严禁重问历史已决事项**：先检索产品知识层（[docs/product/decisions-and-open-questions.md](../docs/product/decisions-and-open-questions.md)），继承主人已确认的产品意图，只在命中「重新讨论触发条件」时才重开旧议题；
  4. **防止规划无限扩张**：明确区分「当前应确认的顶层共识」与「留待专项研究/实施阶段决定的实现细节」，不试图在规划阶段一口气锁死全部底层细节。

### 1.2 Autonomous Execution Mode（自主执行模式）

- **适用场景**：在主人已确认的产品目标、Roadmap 阶段与授权边界内，执行常规工程任务拆解、Worktree 管理、模型与推理档位调度、Task Contract 与 Review Focus 签发、独立审查收敛、本地 `--no-ff` 集成、原生 PG17 回归与 Worktree 四道门回收。
- **核心执行纪律**：
  1. **不把常规工程细节推给主人**：契约与验收标准已明确的任务自主推进；
  2. **控制面优先**：聚焦编排、边界守卫、审查质量与集成回归，避免长期陷入局部编码；
  3. **触发升级即回切**：遇到超出既定边界的架构分歧、预算/额度触红线、产品体验权衡或高危授权项，立即停止越权并切回 Collaborative Planning Mode 或呈报主人裁决。

---

## 二、三层授权边界矩阵

| 权限级别 | 允许动作 | 禁止越界红线 |
|---|---|---|
| **A · Global Planner 自主执行** | 读取仓库/文档/运行态（非凭据/非生产库）；维护产品知识层草案、L2 Roadmap、系统缺陷台账与日常 Bug 清单；在已批准阶段内拆解任务、分配独立 Worktree 与预留迁移号、在 Sol/Neon 常规模型池内派发 Worker 与独立 Reviewer；在本地集成分支按已审 40 位 SHA 做 `--no-ff` 集成与原生 PG17 回归；通过四道门后归档 Worktree | 不得擅改 L0 宪法/Skills；不得未经授权启动未批准的 Stage/Phase 业务开发；不得擅自关闭未完成替换验证的 `deferred_to_replacement` 缺陷 |
| **B · Planner 核查后代审批（Worker 常规权限）** | Codex Worker 保持 `auto-review`；Antigravity Worker 保持 `accept-edits`；仅当命令严格处于任务契约与安全边界内（`gofmt`/`go vet`/`go test`/`node --test`/`scripts/harness/*`/只读 `git` 检查）时，核查后代审批 | 超出文件所有权、涉及未授权联网或系统级变更的命令一律拒绝代批 |
| **C · 必须升级主人明确授权（硬红线）** | ① 任何 `git push`、创建/合入 `master` 的里程碑 PR、打正式 Tag 或发版；② 破坏性 Git/磁盘操作（`reset --hard`、`clean`、`force-push`、改写历史）；③ 访问真实凭据、账号、生产库或 LIVE 实例、执行生产切换；④ 启用模型最高推理档位或切换至非常规模型（Astra/Carbon）；⑤ 变更常规模型白名单（如 DSH 准入）或动用 15%/10% 个人保留额度；⑥ 权限升级至 `full-access`、系统级安装或未授权联网下载；⑦ 修改 L0 宪法技术栈等核心边界或远端仓库保护规则 | **零例外**：严禁以 Worktree 隔离为由放宽任何安全与生产红线 |

---

## 三、任务生命周期、状态持久化与跨会话恢复机制

### 3.1 任务状态机（含 `deferred_to_replacement` 换脑治理态）

```mermaid
stateDiagram-v2
    [*] --> proposed: 纳入 Roadmap 讨论草案
    proposed --> queued: 主人批准阶段/任务范围
    queued --> active: 签发 Task Contract + 独立 Worktree/Branch
    active --> in_review: Worker 本地 Commit + 自证 + 隐私 Diff 复核完成
    active --> blocked: 同根因重试超 2 次 / 需权限或契约裁决
    in_review --> changes_requested: Reviewer 签发 REQUEST_CHANGES（五要素 Findings）
    changes_requested --> active: 复用原 Worker 修复并提交新 40 位 SHA
    in_review --> integrated: Reviewer 签发 APPROVE（40 位 SHA）+ 本地 --no-ff 集成 + 回归 PASS
    integrated --> archived: 通过 Worktree 四道门回收并归档
    blocked --> queued: 解除阻塞并修订契约
    archived --> [*]
```

> **缺陷台账补充状态**：系统缺陷台账另设 `deferred_to_replacement`（待换脑替换），用于明确标示「不修旧实现但旧模块仍在生产运行，须待新架构通过对应回归测试并完成旧数据审计迁移切换后才正式关闭」；**该状态绝不等于忽略现役生产风险**——若相关缺陷造成持续记忆损失、隐私风险或严重影响日常使用，应随时重新升级为独立修复任务。

### 3.2 五层持久化真相锚点（同时恢复「规划意图」与「工程状态」）

为避免未来新会话只恢复任务列表却丢失产品愿景与历史决策，Global Planner 的跨会话恢复建立在以下五层 Git 跟踪文档上：

| 层级 | 权威载体 | 恢复内容 | 更新时机 |
|---|---|---|---|
| **Layer 0 · 产品意图与决策真源（必先读）** | [docs/product/vision-and-principles.md](../docs/product/vision-and-principles.md)<br>[docs/product/decisions-and-open-questions.md](../docs/product/decisions-and-open-questions.md) | 终态愿景、环境/心智边界、全部历史已定产品决策、决策理由、待确认假设、开放问题与**重新讨论触发条件** | 每次 Collaborative Planning 形成或演进战略共识 |
| **Layer 1 · 全局路线与主任务台账** | [plans/roadmap.md](roadmap.md) | 宏观阶段、留骨/换脑切分、依赖 DAG、Master Task Ledger（`task_id`/分支/SHA/审查结论/模型表现） | 每次阶段确认、派单、审查状态变更与集成完成 |
| **Layer 2 · 实时运行与验证状态** | [docs/status.md](../docs/status.md) | 主干版本、LIVE 确认状态、全量门禁基线 SHA、PASS / `SKIP-TOOL` / 夹具 `SKIP` / 未验证边界 | 每次里程碑集成、关键基线变更或发版 |
| **Layer 3 · 双轨缺陷账本** | [plans/engineering-foundation-backlog.md](engineering-foundation-backlog.md)<br>[plans/bug-tracker.md](bug-tracker.md) | 系统级架构缺陷（含 `deferred_to_replacement`）与日常零碎 Bug（如 `BUG-001`） | 缺陷发现、复现补充、状态迁移或核销 |
| **Layer 4 · 会话交接检查点** | 本文件 §五 | 当前工作模式、最新基线 SHA、在途子 Agent/Worktree、当前讨论焦点与下一步首要动作 | 每次会话结束、上下文换代前、里程碑暂停点 |

### 3.3 新 Global Planner 会话 7 步冷启动恢复协议

任何接任的 Global Planner 会话，在发言决策或派单前**必须**按序执行：

1. **先读产品意图（Layer 0）**：通读 `docs/product/vision-and-principles.md` 与 `docs/product/decisions-and-open-questions.md`，掌握终态目标、已定产品决策与重讨论触发条件，绝不重问已决事项。
2. **核对工程宪法与 Skills**：确认 `AGENTS.md` 与 `.agents/skills/rmf-{planner,integrator,knowledge}/SKILL.md` 无未消化变更。
3. **核对 Git 真相**：执行 `git status -sb`、`git log --oneline -n 15`、`git tag -l --sort=-creatordate`、`git worktree list`、`git branch -a`。
4. **核对 Paseo 运行态**：调用 `list_workspaces`、`list_agents`、`list_pending_permissions`、`list_providers`，识别悬挂审批、在途 Agent 或遗留 Worktree。
5. **对账控制面台账（Layer 1–4）**：比对 `plans/roadmap.md`、`docs/status.md`、`plans/engineering-foundation-backlog.md`、`plans/bug-tracker.md` 与本文件 §五，有漂移先修台账再行动。
6. **核对算力预留与验证纪律**：派单前按 Provider 独立核算 Codex / Gemini 剩余额度（15% 预留 / 10% 红线）；涉及仓储/集成显式使用 `-WithPG -PgBackend local` 原生 PG17。
7. **确认当前模式后推进**：处于战略探讨或待确认节点则以 **Collaborative Planning Mode** 对齐；已获明确授权的常规任务则以 **Autonomous Execution Mode** 收口在途审查/集成再推新任务。

---

## 四、模型调度规范（目标分层与现行授权边界）

> **继承声明（`PD-14`）**：本节直接继承主人与小白已专门讨论形成的目标模型调度输入，**不再重新开展模型选型研究或重提相同决策问题**；仅当发现实际能力限制、政策冲突或新实验证据时，才针对具体分歧发起讨论。

### 4.1 现行正式授权边界（硬红线）

- **当前正式常规白名单仍仅为 GPT-6.2 Sol 与 Gemini 4 Neon**。
- 下述目标分层策略中涉及候选模型（`DeepSeek V4.1 Flash`、`Gemini Hydrogen`）的常规启用，**必须通过明确的治理修订及主人准入授权落地，在获准前绝不将候选模型直接视为已获授权的常规模型**。
- **Astra / Carbon 与任一模型的最高推理档位**继续维持人工逐次明确授权机制；遇极其重要或判断值得调用的任务时，由 Global Planner 主动向主人申请授权。

### 4.2 目标模型定位（四档协同）

| 模型 / 档位 | 目标定位与适用场景 | 算力池与现行授权状态 |
|---|---|---|
| **DeepSeek V4.1 Flash（DSH）** | 简单、边界明确、易于客观验证的任务优先考虑，避免无意义占用主力算力 | 额外经济型算力来源；**候选目标档（未入正式白名单）** |
| **Gemini Hydrogen** | 预计 DeepSeek V4.1 Flash 能力不足、但任务又不值得调用 Sol / Neon 时的中间能力档补充（非默认优选） | **消耗共享 Gemini 额度池（非独立算力池）**；**候选目标档（未入正式白名单）** |
| **GPT-6.2 Sol / Gemini 4 Neon** | 复杂工程、重要架构判断与高难度任务主力；无僵化职责分工，按能力需求与剩余额度灵活选择；前两档不足的普通开发可选 `Medium`，更高开发任务及架构判断/架构推理/功能推理/链路追踪等可选 `High` | **现役唯一正式常规白名单**；Codex 与 Gemini 独立核算，**Gemini 总额度池总体大于 Codex（Neon 额度池 > Sol）** |
| **Astra / Carbon & 最高推理档位** | 极其重要或高难疑难任务的受控升级 | **需主人逐次明确授权** |

### 4.3 推理等级选择与算力调度原则

1. **风险等级与推理难度分离**：`R0–R3` 决定工程审查、验证、隔离与授权要求，**不机械决定模型推理等级**。
2. **按实际难度选档**：缺实现用 `Medium`，缺判断用 `High`；低复杂度、边界明确的任务优先用更低推理等级；复杂架构研究、难以验证的逻辑判断、高难度并发问题等再合理提高推理等级。
3. **独立 Reviewer 灵活选档**：独立 Reviewer **不必机械使用 `High`**，按实际审查难度选择配置，但**不得因此降低既有审查与验收标准**。
4. **独立核算与预留红线**：Codex 与 Gemini 各自独立核算，维持 **15% 个人周额度预留 + 10% 最低保护红线**（Gemini 总体额度 > Codex；Hydrogen 共享 Gemini 额度池；DSH 为额外经济型来源）。
5. **全链路成本与及时升级**：调度综合评估 **Worker + Reviewer + 返工 + 集成验证** 的全链路成本，而非单次调用成本；低能力模型返工无法收敛时及时升级，不为省额度持续重复派单。

### 4.4 已有能力样本继承与未验证边界

- **继承已有能力样本（不重复已完成验证）**：
  - **DSH × Paseo MCP 核心通信验证**：已完成（外部专项验证），Paseo 探针实证 `dsh` 在线可用（暴露 `DeepSeek-V4.1-Flash (Account)` / `DeepSeek-V4-Pro (Account)`）；
  - **`SR-01` 实证**：DSH Worker 完成打包/启动/冒烟脚本主体与 Round 1–3 实现；Codex GPT-6.2 Sol 接管 Round 4 F3 定点修复；集成环境补齐原生 PG17 与 Node 52 门禁；
  - **Gemini Hydrogen 实证**：继承 `H-001` 及 Growing 工程任务的实际能力样本。
- **保留尚未验证的能力边界**：
  - DSH 自主创建子 Agent 的协作能力；
  - DSH 会话权限模式细粒度治理（当前 `inspect_provider("dsh")` 返回 `modes: []`，仅提供 `features.auto_accept` 开关，与 `auto-review` / `accept-edits` 尚不对等）；
  - DSH 承担复杂 Go/PG 并发开发与独立审查的综合质量及返工成本；
  - DSH 自身沙箱内无阻塞运行完整 Harness（`verify.ps1 -WithPG -PgBackend local` 外部 `.git` 锁、CIM/`pg_ctl` 及 `node --test`）与自动加载 `.agents/skills/rmf-*`。

---

## 五、当前交接检查点（Checkpoint · 2026-12-08）

- **当前工作模式**：`Autonomous Execution Mode`（主人已于 2026-12-08 认可 Roadmap V3.1 战略方向、3 条产品原则转正、`AGENTS.md` 技术栈修订方向及既有模型调度规范输入；**`R3-1` 已本地提交并处于独立 `R2` 审查收敛中**，**Stage 4 Phase 1 待 `R3-1` 完成集成后由主人另行正式授权启动**）。
- **仓库与运行基线**：
  - 当前控制面 Worktree：Paseo Worktree `dazzling-rhino`（`wks_bfb0fa075acfa6f8`，分支 `dazzling-rhino`，原派单基线 `b89c4cf680281acc6d829591d0272c396b06b99c`）
  - 主仓库工作区：`master...origin/master @ b89c4cf680281acc6d829591d0272c396b06b99c`（洁净）
  - 生产运行状态：主人 2026-12-08 确认 **`v2.0.3 LIVE` 正常运行中**，已观察到 1 例回复截断并登记为 `BUG-001`（暂不启动修复）；PR #8 远端 CI Run ID 待补录。
- **本轮 `R3-1` 变更文件清单（13 份）**：
  - L0 修订（主人授权）：[AGENTS.md](../AGENTS.md)、[docs/governance/harness-playbook.md](../docs/governance/harness-playbook.md)
  - 新增产品知识层与控制面：[docs/product/vision-and-principles.md](../docs/product/vision-and-principles.md)、[docs/product/decisions-and-open-questions.md](../docs/product/decisions-and-open-questions.md)、[plans/bug-tracker.md](bug-tracker.md)、[plans/roadmap.md](roadmap.md)、[plans/global-planner-handoff.md](global-planner-handoff.md)
  - 同步索引与台账：[README.md](../README.md)、[docs/00-index.md](../docs/00-index.md)、[docs/status.md](../docs/status.md)、[plans/README.md](README.md)、[plans/engineering-foundation-backlog.md](engineering-foundation-backlog.md)、[plans/stage-2.5-stable-release.md](stage-2.5-stable-release.md)
- **当前审查与下一步严格顺序**：
  1. **当前进行中**：已按独立 Codex Reviewer（GPT-6.2 Sol / High）Round 1 Findings 修复全部 5 项一致性缺陷并落盘模型调度规范，提交新 40 位 SHA 后复用原 Reviewer 会话完成增量复审；
  2. **审查通过后**：向主人呈报最终 40 位 Reviewed Commit SHA 与 `APPROVE` 结论，完成 `R3-1` 本地集成收口；
  3. **进入 Stage 4 前置门**：在 `R3-1` 完成集成后，**等待主人另行正式授权**再启动 Stage 4 Phase 1（留骨层最小地基 `EF-09/02/01+06/08+16` + 专项架构研究 `ARC-01`）。
