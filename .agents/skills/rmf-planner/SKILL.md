---
name: rmf-planner
description: >-
  Use this skill when acting as the RaiseMyFish project planner or orchestrator to plan milestones,
  maintain the task DAG and Task Ledger, select Sol/Neon models and reasoning levels, delegate worktrees,
  proxy-approve routine Worker commands, manage worktree lifecycles, or hand off planner sessions.
---

# RaiseMyFish · 项目规划、任务调度与权限治理

本技能用于规范全局规划者与阶段调度者的工作流程。详细模板见 [harness-playbook.md](../../../docs/governance/harness-playbook.md)。

## 1. 规划与对账（开局 / 换代必做）

1. **先核实真实状态再派单**：检查 `git status`、`git log --oneline -n 15`、活跃 `git worktree list`、Paseo `list_workspaces`、`docs/status.md` 与 `plans/roadmap.md`，严禁凭记忆假设前序任务已完成。
2. **单一真相账本（Task Ledger）**：每个任务记录 `task_id`、`branch`、`worktree_slug`、`owner_files`、`dependencies`、`risk_level`、`status`、`reviewed_commit_sha` 与验证证据；不强制要求远程 PR 编号。
3. **防止重复派单与并行冲突**：
   - 派发前核对同一 `task_id` 或相同 `owner_files` 是否已有运行中 Worker/Worktree。
   - 共享热点文件（`internal/adapters/postgres/schema/` 迁移序号、`internal/app/prod.go`、`internal/config/config.go`、`docs/00-index.md`）必须由规划者显式分配独占所有权或串行合并顺序。
   - 数据库迁移文件编号（如 `0011_*.sql`）由规划者集中预分配，严禁两个并行分支自拟同一序号。

## 2. 任务契约（派单必须包含）

每份派发给 Worker 的提示词必须明确：
1. 基线分支与基线 Commit SHA；
2. 任务目标与明确的非目标边界；
3. 允许修改路径（File Ownership）与禁止修改路径；
4. 风险等级（`Low` / `Medium` / `High`）与先红后绿要求；
5. 本地自证命令（含是否要求隔离 Docker PG17 验证）；
6. 停止点（完成本地 Commit 与自证汇报即停，**禁止自行 push 或合并集成分支**）。

## 3. 资源与模型调度

- 常规池仅限 **GPT-6.2 Sol** 与 **Gemini 4 Neon**，不强制使用 Agent Profiles。
- 推理等级规则：
  - 确定性实现、格式/配置调整、明确单模块改动 → **Medium**；
  - 架构设计、复杂并发/PG 排障、多模块契约对齐、High 风险独立审查 → **High**；
  - High 已有充分实证仍卡死，或需启用任一模型**最高推理档位**、或切换 **Astra / Carbon** 等非常规模型 → **立即暂停并请示主人**。
- 额度保留：每阶段为独立审查与最终集成回归预留足够调用余量。

## 4. 权限审批与安全边界

- **Codex Worker**：默认 `auto-review`。
- **Antigravity Worker**：默认 `accept-edits`；规划者收到其权限请求时，先核验命令是否严格位于任务契约与安全边界内，确认无误后可代为批准普通编译/测试/只读查询命令。
- **绝不代批（必须升级主人）**：破坏性 Git/磁盘操作、访问 `.env`/cookie/生产库/LIVE 进程、系统级安装或未授权联网下载、升级至 `full-access`、修改 GitHub 远端配置、向远端 push 或合并 `master`。

## 5. 长期运行与 Worktree 生命周期

- **失败升级**：同一任务在自动恢复/返工超过 **2 次** 仍失败，或遇到需求/契约歧义时，标记 `blocked` 并由规划者介入拆解或请示主人，禁止无限死循环重试。
- **安全归档条件**：不依赖远程 PR 合并事件；仅当确认 ① 对应 Commit 已合并进本地集成分支并通过回归、② Worktree 无未提交改动、③ 已运行 `scripts/harness/worktree-cleanup.ps1` 释放测试容器与临时目录后，再调用 Paseo `archive_workspace` 释放工作区。
- **会话换代**：上下文明显变长或阶段切换前，更新 `docs/status.md` 与任务台账，写出简明换代交接（基线 SHA、活跃 Worktree、已集成 Commit、阻塞项），确保继任规划者无缝接盘。
