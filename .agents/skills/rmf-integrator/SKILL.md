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
3. `git diff --name-only <base>..<branch>` 无越权文件；
4. 涉及 SQL 迁移时，`internal/adapters/postgres/schema/` 序号严格单调递增、无重号。

## 2. 合并顺序、SHA 保真与冲突处理

1. **合并顺序**：先宪法/Skills/契约/迁移/共享接口，再业务与工具模块，最后索引与状态页。
2. **默认 `--no-ff` 保真合并**：优先在本地集成分支 Worktree 执行 `git merge --no-ff <task_branch>`，完整保留已审 Commit SHA 与任务边界。
3. **Rebase 复审红线**：仅在确需解决冲突或整理线性历史时允许在未推送本地任务分支执行 rebase；凡 rebase 或冲突解决**改变了待集成 Commit SHA**，原 `APPROVE` 自动失效，必须对**新的 40 位 SHA 执行增量复审**后再集成。严禁对已推送至远端的分支擅自改写历史。
4. **合并后回归**：每次合并关键代码/脚本/配置分支后，在集成分支 Worktree 执行对应回归（`gofmt`、`go vet`、受影响包测试；涉及存储/核心时跑隔离 PG17），并将**集成 Commit SHA 与回归结果**登记进 Task Ledger。

## 3. Worktree 安全回收四道门

取消「必须等远程 PR 合并」的旧前提，但必须**逐项通过四道门**后才允许归档 Worktree：
1. **集成与回归已落账**：`git merge-base --is-ancestor <reviewed_full_sha> <integration_branch>` 返回 0，**且** Task Ledger 已记录该集成 Commit 的合并后回归通过；
2. **工作区与忽略资产盘点**：执行 `git -c core.quotepath=false status --porcelain --ignored=matching`，确认无未提交改动，**且逐项核查被忽略目录中无未备份的有效研究、夹具或配置资产**；
3. **隔离资源回收成功**：运行 `scripts/harness/worktree-cleanup.ps1`（`R2-2` 落地前手工核验无残留测试容器/进程与 `.worktree-tmp`）并确认退出码为 `0`；
4. **归档工作区**：调用 Paseo `archive_workspace` 释放 Worktree，按需删除已合入的本地临时任务分支。

## 4. 里程碑级远程 PR 交付

1. **前置门禁**：确认 `.github/workflows/ci.yml` 已接入 `pull_request` 触发（`R2-3`），且本地集成分支全量门禁通过（格式 / 静态检查 / 全仓 unit+race / Node 协议测试 / 隔离 PG17 全包 / 架构边界 / 迁移序号唯一性 / 全量 UTF-8 隐私门禁退出码 `0`）。
2. 更新 `docs/status.md`（发版时同步 `CHANGELOG.md`）。
3. 在既有授权或主人新授权下，推送集成分支并按 `.github/pull_request_template.md` 创建单一里程碑 PR。
4. 等待远程 GitHub CI 全绿 + 最终审查结论，**绝不擅自合并 `master`**，呈报主人授权后合入。
