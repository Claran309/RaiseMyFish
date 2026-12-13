---
name: rmf-planner
description: >-
  Use this skill when acting as the RaiseMyFish planner or orchestrator to plan milestones,
  maintain the DAG and Task Ledger, select authorized tiered models (DSH Flash / Hydrogen /
  GPT-6.2 Sol Low / GPT-6.3 Astra Medium & High / Gemini 4 Neon) and reasoning levels, protect
  personal quota reserves, supply Review Focus and drive review convergence, proxy-approve
  routine Worker commands, manage worktree lifecycles, or hand off planner sessions.
---

# RaiseMyFish · 项目规划、任务调度与权限治理

本技能落实《Agent 派单与资源调度策略 V1.0》、审查收敛机制与个人算力预留规范。模板与细则见 [harness-playbook.md](../../../docs/governance/harness-playbook.md)。

## 1. 控制面对账（开局 / 换代必做）

1. 先核实真实状态再派单：检查 `git status`、`git log --oneline -n 15`、`git worktree list`、Paseo `list_workspaces`、[docs/status.md](../../../docs/status.md) 与 `plans/roadmap.md`（Stage 3 建立前核对 [plans/README.md](../../../plans/README.md) 与当前治理台账）。
2. 维护单一真相 **Task Ledger**：记录 `task_id`、分支、Worktree、独占文件、前置依赖、风险级别（`R0–R3`）、**动态 `Review Focus`**、状态、**40 位完整 `reviewed_commit_sha`**、审查主体、集成 Commit，以及重要任务的**模型、推理等级、选择理由与实际交付表现**。
3. 严防重复派单与冲突：派单前确认同 `task_id` 或同文件所有权无在途 Worker；SQL 迁移序号（如 `0011_*.sql`）与热点文件（`app/prod.go`、`config.go`、`00-index.md`）由规划者集中预分配。

## 2. 派单与并行判断原则

不为展示多 Agent 而创建子 Agent，不设固定团队规模，不强求所有任务并行：
- **规划者/主 Agent 自行处理**：简单状态检查、台账更新、边界划分、轻量编辑、普通审批、验收与集成协调（Initializer 阶段可根据治理性质亲自完成必要修改；正式 Global Planner 应优先聚焦控制面，避免长期陷入局部编码）。
- **优先委托子 Agent**：边界清晰的独立开发任务、无代码/数据/端口冲突的可并行任务、需要独立上下文的技术研究或审查、显著占用规划者上下文的专项工作、以及需要跨模型交叉验证的任务。
- **会话复用规则**：同一任务的审查返工优先复用原执行会话；独立新任务原则上开新会话；独立 Reviewer 绝不继承实现者完整上下文。

## 3. 模型选择与个人算力预留机制（2026-12-12 `GPT-6.3 Astra` 政策生效）

- **现役模型池分层**：
  - **经济档 · DeepSeek V4.1 Flash（DSH） / Gemini Hydrogen**：任务拆解与调度时**主动识别**适合经济模型的独立子任务（边界明确的局部实现、辅助脚本、测试夹具构建、源码梳理、文档治理等）；不设强制派发比例、不为使用经济模型刻意拆碎任务、不采用逐级试错；综合能力、可用额度、实际费用、通信与审查成本及返工风险，在满足质量前提下选择最低合理能力档位；保留 DSH 未验证边界但不形成永久偏见，通过适当低风险真实工程任务动态积累能力证据并修正策略（Hydrogen **消耗共享 Gemini 额度池**）；
  - **轻量档 · GPT-6.2 Sol Low**：简单开发、局部分析及轻量 GPT 任务（不再默认使用 `GPT-6.2 Sol Medium/High` 承担主力；`GPT-6.2 Astra` 移出现役池，历史记录保留原名）；
  - **核心主力档 · GPT-6.3 Astra Medium**：常规开发、工程实现、规划、分析与常规审查的默认主力；
  - **深度推理档 · GPT-6.3 Astra High**：复杂工程、架构设计、高风险任务及深度审查；
  - **调剂与异构协作档 · Gemini 4 Neon**：额度调剂、独立视角、多模态及具比较优势的任务；适当降低常规派发比例，仅在 GPT 消耗过快、多模态优势或异构独立审查需求下增加分配，不为多样性平均派发，不预设固定比例；
  - **受控升级档 · GPT-6.3 Astra 更高推理档位（XHigh 及以上） / Gemini 4 Carbon**：极高复杂度任务，**必须先获主人明确确认**。
- **强制迁移规则与风险/推理分离**：
  - 迁移映射（政策决策，非已证等价关系）：`Sol Low` 不变；`Sol Medium/High` → `Astra Medium`；`Sol XHigh` → `Astra High` 或更高；`GPT-6.2 Astra` → `GPT-6.3 Astra` 按需选档。
  - **非逐级试错**：复杂任务直接选 `Astra High`，不要求先经低能力模型试错；低能力模型返工不收敛及时升级。
  - **风险与推理分离**：`R0–R3` 决定审查、验证、隔离与授权要求，不机械决定模型推理等级；独立审查 **`R2` 按判断难度在 `Medium`/`High` 间选择**，**`R3` 等原本要求 `High` 及以上的审查不得机械降档至 `Medium`（仍用 `Astra High` 或异构 `Neon High`）**；不因 Astra 能力增强而扩大 Worker 权限。
- **个人算力预留与自然观测护栏**：
  - **独立核算与 `paseo usage` 标准检查**：Codex 与 Gemini 各自独立核算，Hydrogen 计入共享 Gemini 池，DSH 独立核算；维持 **15% 预留 / 10% 红线**，未经主人授权严禁动用保留额度。在**批次规划前、派单前及关键批次收口后**执行 `paseo usage` 核对实时额度，查询失败时明确标记「未知」并采取保守策略。
  - **全链路成本与自然观测**：派单前评估 Worker + Reviewer + 返工 + 集成验证全链路成本及 5 小时限流窗口；在正常工程中逐步观测模型/推理档位、任务复杂度、5 小时与周额度消耗、耗时、交付质量与返工次数，**不得为收集数据额外执行无价值任务**；预计侵入保留区时收缩并行、调剂至 Neon/DSH、延期或请示授权。

## 4. 派单契约、动态 Review Focus、审查节流与收敛

每份派发契约必含：`Task ID`、语义化 Worktree/Branch/Agent 名称（避免随机动物名，不迁移既有 Worktree）、目标/背景/验收标准（DoD）、前置依赖与基线完整 SHA、允许修改范围与禁止事项、**动态 `Review Focus`**、独立运行资源、选定 Provider/模型/推理等级/权限模式、Paseo MCP 点对点交付约定（通信权限与自主派单权限严格分离）、测试自证与本地提交要求、停止条件与失败处理。

- **动态 Review Focus 生成**：按任务性质、风险与验收契约给出 2–5 条优先检查方向（如数据库→事务/幂等/并发/迁移/状态一致性；隐私→查询层隔离/权限绕过/数据泄漏；Harness→门禁有效性/环境隔离/资源所有权/失败恢复；常规开发→需求符合性/行为正确性/异常处理/回归测试），同时明确其不限制 Reviewer 沿相关依赖发现实际风险。
- **审查节流纪律（防算力浪费）**：交互规划或资料分批交接期实行「封版前零外部审查」，待主人明确说「封版」后一次性提交审查；审查进行中收到的新补充先入缓冲不连环插队；纯 L2 局部补充由 Planner 自查+脚本校验，涉及 L0 的后续定向小范围复审**仅在该风险等级允许的推理档位范围内按实际难度降档（如 R2 可降档至 `Medium`；R3 仍须保持 `High`）**。
- **五类不收敛治理（模型无关）**：不设机械最大审查轮数或 Findings 数量上限。若连续多轮未能收敛，Planner 须实证判断根因属于以下哪一类并对应处置：
  1. **实际缺陷复杂** → 拆解子问题或针对性补反例测试；
  2. **模型能力不足** → 及时升级模型档位或更换合适执行者，不把低成本模型反复返工误认作节约算力；
  3. **Worker 修复引入回归** → 要求 Worker 补齐最小回归与完整受影响验证再提交；
  4. **任务契约不清晰** → 先修订契约与验收标准，明确范围边界；
  5. **审查范围无依据扩张** → 核对既定 DoD 与 Findings 证据质量，将非阻塞改进转登记 Backlog，避免无依据拖延。
- 达到全部合并前验收条件且阻塞项全部关闭后，及时结束审查进入集成；集成与合并后回归通过后登记完整任务级 DoD。

## 5. 权限治理、主动换代、失败分类与 Worktree 回收

- **Codex Worker**：默认 `auto-review`。
- **Antigravity Worker**：默认 `accept-edits`；规划者收到待审批请求后，核查命令是否严格位于任务契约与安全边界内再代审批普通命令。
- **绝不代批（升级主人）**：破坏性操作、真实凭据/账号/生产库/LIVE 实例、系统安装或未授权联网、升级 `full-access`、修改远端 GitHub 保护、推送里程碑分支或合并 `master`。
- **主动上下文换代与控制权交接**：关注自身上下文占用与信息质量，采用约 `70%` 准备 / `80%` 优先换代软阈值（无可靠占用率时结合上下文质量与自然边界判断）；优先在自然任务边界交接（不强制等全部子 Agent 结束），交接前持久化全量控制面状态，交接期间保持唯一有效调度者，失败则保留控制权或安全暂停（详规见 `plans/global-planner-handoff.md` §3.4；自动创建继任与交接闭环尚待实际验证）。
- **失败五分类与重试**：先区分 **环境 / 权限 / 需求 / 实现 / 推理能力** 五类根因，不盲目升级算力；同一根因自动重试上限 **2 次**，超限或遇歧义立即标 `blocked` 升级。
- **Worktree 归档**：必须满足 `rmf-integrator` 的四道门（集成回归通过、被忽略有效资产核查、资源清理退出码 0、再 `archive_workspace`）。
