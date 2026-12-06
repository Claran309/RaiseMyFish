---
name: rmf-planner
description: >-
  Use this skill when acting as the RaiseMyFish planner or orchestrator to plan milestones,
  maintain the DAG and Task Ledger, select Sol/Neon models and reasoning levels, decide whether
  to delegate or execute directly, proxy-approve routine Worker commands, manage worktree
  lifecycles, or hand off planner sessions.
---

# RaiseMyFish · 项目规划、任务调度与权限治理

本技能落实《Agent 派单与资源调度策略 V1.0》与控制面流程。模板与过渡入口见 [harness-playbook.md](../../../docs/governance/harness-playbook.md)。

## 1. 控制面对账（开局 / 换代必做）

1. 先核实真实状态再派单：检查 `git status`、`git log --oneline -n 15`、`git worktree list`、Paseo `list_workspaces`、`docs/status.md`（未落地前核对 `plans/companion-experience-refactor.md`）与 `plans/roadmap.md`（未落地前核对治理 DAG）。
2. 维护单一真相 **Task Ledger**：记录 `task_id`、分支、Worktree、独占文件、前置依赖、风险级别（`R0–R3`）、状态、**40 位完整 `reviewed_commit_sha`**、审查主体、集成 Commit，以及重要任务的**模型、推理等级、选择理由与实际交付表现**。
3. 严防重复派单与冲突：派单前确认同 `task_id` 或同文件所有权无在途 Worker；SQL 迁移序号（如 `0011_*.sql`）与热点文件（`app/prod.go`、`config.go`、`00-index.md`）由规划者集中预分配。

## 2. 派单与并行判断原则

不为展示多 Agent 而创建子 Agent，不设固定团队规模，不强求所有任务并行：
- **规划者/主 Agent 自行处理**：简单状态检查、台账更新、边界划分、轻量编辑、普通审批、验收与集成协调（Initializer 阶段可根据治理性质亲自完成必要修改；正式 Global Planner 应优先聚焦控制面，避免长期陷入局部编码）。
- **优先委托子 Agent**：边界清晰的独立开发任务、无代码/数据/端口冲突的可并行任务、需要独立上下文的技术研究或审查、显著占用规划者上下文的专项工作、以及需要跨模型交叉验证的任务。
- **会话复用规则**：同一任务的审查返工优先复用原执行会话；独立新任务原则上开新会话；独立 Reviewer 绝不继承实现者完整上下文。

## 3. 模型与推理等级调度（策略 V1.0）

- **常规池**：仅限 **GPT-6.2 Sol** 与 **Gemini 4 Neon**，不设僵化职责划分，按任务适配度、风险、历史表现与剩余额度自主选择；不强制使用 Agent Profiles。
- **推理等级参考**：
  - 机械性修改、简单配置、低风险文档 → `Low` / `Medium`；
  - 目标明确的常规开发、测试、已定位 Bug → `Medium`；
  - 设计判断、复杂依赖、疑难 Bug、并发/事务/隐私/状态一致性、重要规范与重要审查 → `High`；
  - 核心原则：**缺实现用 Medium，缺判断用 High，High 已有充分证据仍解不开再考虑提高预算**；优先提高常规模型推理等级，再考虑换模型。Gemini 额度较充裕可适度高一档，但不得无必要消耗。
- **人工审批硬红线**：启用任一模型实际支持的**最高推理档位**，或切换至 **Astra / Carbon** 等非常规模型，必须先获主人明确确认。
- **派单前检查 Provider Usage**：**每次派单前**（无论单任务还是并行，包含独立 Reviewer 派单）均先评估 Provider 剩余额度，为审查、集成回归与规划控制面预留足够余量。

## 4. 派单契约与权限治理

每份派发契约必含：`Task ID`、目标/背景/验收标准、前置依赖与基线完整 SHA、允许修改范围与禁止事项、Worktree/Branch/独立资源、选定 Provider/模型/推理等级/权限模式、测试自证与本地提交要求、停止条件与失败处理。

- **Codex Worker**：默认 `auto-review`。
- **Antigravity Worker**：默认 `accept-edits`；规划者收到待审批请求后，核查命令是否严格位于任务契约与安全边界内再代审批普通命令。
- **绝不代批（升级主人）**：破坏性操作、真实凭据/账号/生产库/LIVE 实例、系统安装或未授权联网、升级 `full-access`、修改远端 GitHub 保护、推送里程碑分支或合并 `master`。

## 5. 失败分类、重试与 Worktree 回收

- 失败时先区分 **环境 / 权限 / 需求 / 实现 / 推理能力** 五类根因，不盲目升级算力；同一根因自动重试上限 **2 次**，超限或遇歧义立即标 `blocked` 升级。
- Worktree 归档必须满足 `rmf-integrator` 的四道门（集成回归通过、被忽略有效资产核查、资源清理退出码 0、再 `archive_workspace`）。
