---
name: rmf-integrator
description: >-
  Use this skill when integrating reviewed task branches into a local integration branch,
  coordinating merge order and migration numbers, running post-merge regression verification,
  safely cleaning up and archiving worktrees, or assembling a milestone-level GitHub PR.
---

# RaiseMyFish · 本地集成、Worktree 四道门回收与里程碑交付

本技能规范规划者/集成者在本地集成分支上的合并、回归、Worktree 归档与里程碑级远程 PR 交付。

## 1. 本地集成准入（缺一不可）

1. 任务 Worktree 工作区洁净，变更已全部提交；
2. 审查记录已签发 `APPROVE`（按 `R0–R3` 对应主体：R0 规划者检查通过；R1 规划者或独立 Reviewer；R2/R3 必须独立 Reviewer），且审查绑定的 **40 位完整 Commit SHA** 与待合并分支 `HEAD` **逐字一致**；
3. `git diff --name-only <review_base_sha>..<reviewed_full_sha>` 无越权文件（未前向同步时 `<review_base_sha>` 为原派单基线 SHA；执行过前向合并时为所合入的 `<synced_integration_sha>`）；
4. 涉及 SQL 迁移时，`internal/adapters/postgres/schema/` 序号严格单调递增、无重号。

## 2. 合并顺序、SHA 保真与冲突处理

1. **合并顺序**：先宪法/Skills/契约/迁移/共享接口，再业务与工具模块，最后索引与状态页。
2. **强制按完整 SHA 执行 `--no-ff` 合并**：在本地集成分支 Worktree 中必须直接执行 `git merge --no-ff <reviewed_full_sha>`（**禁止使用可移动的分支名合并**），确保实际合入内容与已审 SHA 逐字节一致。
3. **冲突处理与历史改写红线**：
   - 若合并发生冲突，**禁止在集成分支的 merge commit 中直接落盘未经复审的人工解决代码**；须退回任务分支，优先通过前向合并最新集成分支（`git merge <integration_branch>`）在任务分支完成冲突解决，产生新的 **40 位完整 Commit SHA**；同时保留原派单基线并额外登记所合入的 40 位 `<synced_integration_sha>`，后续文件所有权核验与增量复审统一以 `<synced_integration_sha>` 为 `<review_base_sha>`，签发新 `APPROVE` 后再按新 SHA 合入集成分支。
   - **禁止擅自改写 Git 历史**：无论是已推送远端分支还是本地任务分支，凡 `rebase` 等改写已有提交历史的操作均受 `AGENTS.md` 人工授权红线约束；即便获授权改写，产生的新 SHA 也必须重新复审后方可集成。
4. **合并后回归**：每次合并关键代码/脚本/配置分支后，在集成分支 Worktree 执行对应回归（`gofmt`、`go vet`、受影响包测试；涉及存储/核心时跑隔离 PG17），并将**实际合并产生的集成 Commit 40 位 SHA 与回归结果**登记进 Task Ledger。

## 3. Worktree 安全回收四道门

取消「必须等远程 PR 合并」的旧前提，但必须**逐项通过四道门**后才允许归档 Worktree：
1. **当前 HEAD、集成与回归三重绑定**：
   - 核实任务 Worktree 当前 `git rev-parse HEAD` **精确等于** Task Ledger 中已审且已集成的 40 位 `<reviewed_full_sha>`（防止合入后又产生未集成新提交被误归档）；
   - 核实 `git merge-base --is-ancestor <reviewed_full_sha> <integration_branch>` 返回 `0`；
   - 核实 Task Ledger 记录的合并后回归结果绑定到实际 `<integration_commit_sha>`，且 `git merge-base --is-ancestor <integration_commit_sha> <integration_branch>` 返回 `0`；
2. **工作区与忽略资产盘点**：执行 `git -c core.quotepath=false status --porcelain --ignored=matching`，确认无未提交改动，**且逐项核查被忽略目录中无未备份的有效研究、夹具或配置资产**；
3. **隔离资源回收成功**：运行 `scripts/harness/worktree-cleanup.ps1`（`R2-2` 落地前手工核验无残留测试容器/进程与 `.worktree-tmp`）并确认退出码为 `0`；
4. **归档工作区**：调用 Paseo `archive_workspace` 释放 Worktree，按需删除已合入的本地临时任务分支。

## 4. 里程碑级远程 PR 交付

1. **前置门禁**：确认 `.github/workflows/ci.yml` 已接入 `pull_request` 触发（`R2-3`），且本地集成分支全量门禁通过（格式 / 静态检查 / 全仓 unit+race / Node 协议测试 / 隔离 PG17 全包 / 架构边界 / 迁移序号唯一性 / 全量 UTF-8 隐私门禁退出码 `0`）。
2. 更新 `docs/status.md`（发版时同步 `CHANGELOG.md`）。
3. 在既有授权或主人新授权下，推送集成分支并按 `.github/pull_request_template.md` 创建单一里程碑 PR。
4. 等待远程 GitHub CI 全绿 + 最终审查结论，**绝不擅自合并 `master`**，呈报主人授权后合入。
