---
name: rmf-integrator
description: >-
  Use this skill when integrating reviewed task branches into a local integration branch,
  resolving merge order or migration-number conflicts, running post-merge regression verification,
  cleaning up and archiving worktrees, or assembling a milestone-level GitHub PR.
---

# RaiseMyFish · 本地集成、Worktree 回收与里程碑交付

本技能规范规划者/集成者在本地集成分支（如 `rehab/harness-v1` 或 `feat/<milestone>`）上的合并、回归、Worktree 清理及里程碑远程 PR 交付。

## 1. 本地集成准入检查

仅当待合并分支同时满足以下四项时才允许合并：
1. 任务分支工作区干净，所有变更已本地 Commit；
2. 存在明确审查结论 `APPROVE`，且审查记录绑定的 **Commit SHA 与当前分支 HEAD 完全一致**（若审查后有新提交，必须复审增量 Diff）；
3. 不存在越权修改的文件（核对 `git diff --name-only <base>..<branch>`）；
4. 涉及数据库迁移时，核实 `internal/adapters/postgres/schema/` 序号严格单调递增、无重复号。

## 2. 合并顺序与冲突处理

1. **先基础、后上层**：先合并宪法/契约/迁移/共享接口变更，再合并业务模块与外围测试，最后合并索引与状态页。
2. **合并方式**：在本地集成分支 Worktree 中优先使用 `--no-ff`（保留清晰任务边界）或按规划者约定线性 rebase；遇到非平凡代码冲突时，**不盲目猜测覆盖**，交回原任务 Worker 基于最新集成分支 rebase 并重跑自证与增量审查。
3. **合并后回归**：每次集成关键代码分支后，在集成分支 Worktree 运行对应回归（至少覆盖 `gofmt`、`go vet`、受影响包测试；触及存储/核心编排时跑隔离 Docker PG17 集成）。

## 3. Worktree 安全清理与归档

取消「必须等远程 PR 合并」的旧前提，改按以下安全三步执行：
1. 确认分支最新 Commit 已存在于本地集成分支历史中（`git merge-base --is-ancestor <task_branch> <integration_branch>` 返回 0）；
2. 确认任务 Worktree 无未提交或未跟踪有效资产（`git status --porcelain` 为空）；
3. 执行 `scripts/harness/worktree-cleanup.ps1` 回收该 Worktree 关联的隔离 Docker 测试库/临时缓存，随后通过 Paseo `archive_workspace` 归档工作区（可按需清理已合入的本地临时分支）。

## 4. 里程碑级远程 PR 交付

当集成分支完成全部子任务并准备交付里程碑时：
1. 运行**全量本地门禁**（`scripts/harness/verify.ps1`：fmt / vet / lint / 架构边界 / 迁移唯一性 / 隐私预检 / 全仓 unit+race / Node 协议测试 / 隔离 Docker PG17 全包）。
2. 确认隐私门禁 **0 命中**，且同步更新 `docs/status.md`（注明实测基线 SHA、通过项与未验证项）。
3. 取得主人或现行授权许可后，仅推送集成分支并开设一个清晰的里程碑 PR（遵循 `.github/pull_request_template.md`）。
4. 跟踪远程 GitHub CI 全绿 + 最终审查结论，**绝不擅自合并 `master`**，呈报主人授权后合入。
