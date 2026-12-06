---
name: rmf-integrator
description: >-
  Use this skill when integrating reviewed task branches into a local integration branch,
  coordinating merge order and migration numbers, running post-merge regression verification,
  safely cleaning up and archiving worktrees, assembling a milestone-level GitHub PR, or enforcing
  production/development isolation and milestone release discipline.
---

# RaiseMyFish · 本地集成、Worktree 四道门回收与里程碑发布守则

本技能规范规划者/集成者在本地集成分支上的合并、回归、Worktree 归档、里程碑级远程 PR 交付以及生产/开发环境与发布边界。

## 1. 本地集成准入（缺一不可）

1. 任务 Worktree 工作区洁净，变更已全部提交；
2. 审查记录已签发 `APPROVE`（按 `R0–R3` 对应主体：R0 规划者检查通过；R1 规划者或独立 Reviewer；R2/R3 必须独立 Reviewer；Reviewer 依据合并前验收条件与阻塞项关闭情况签发 `APPROVE`），非阻塞建议已按需转记 Backlog，且审查绑定的 **40 位完整 Commit SHA** 与待合并分支 `HEAD` **逐字一致**；
3. `git diff --name-only <review_base_sha>..<reviewed_full_sha>` 无越权文件（未前向同步时 `<review_base_sha>` 为原派单基线 SHA；执行过前向合并时为所合入的 `<synced_integration_sha>`）；
4. 涉及 SQL 迁移时，`internal/adapters/postgres/schema/` 嵌入清单序号严格单调递增、无重号。

## 2. 合并顺序、SHA 保真与冲突处理

1. **合并顺序**：先宪法/Skills/契约/迁移/共享接口，再业务与工具模块，最后索引与状态页。
2. **强制按完整 SHA 执行 `--no-ff` 合并**：在本地集成分支 Worktree 中直接执行 `git merge --no-ff <reviewed_full_sha>`（**禁止使用可移动的分支名合并**），确保实际合入内容与已审 SHA 逐字节一致。
3. **冲突处理与历史改写红线**：
   - 若合并发生冲突，**禁止在集成分支的 merge commit 中直接落盘未经复审的人工解决代码**；须退回任务分支，优先前向合并最新集成分支（`git merge <integration_branch>`）在任务分支解决冲突并产生新 **40 位 SHA**，登记 `<synced_integration_sha>` 作为复审基线，增量复审签发新 `APPROVE` 后再合入。
   - **禁止擅自改写 Git 历史**：凡 `rebase` 等改写已有提交历史的操作均须主人明确授权，且新 SHA 必须重新复审后方可集成。
4. **合并后回归与任务完成登记**：每次合并关键代码/脚本/配置分支后，在集成分支执行对应回归（本地优先显式使用 `-WithPG -PgBackend local` 跑原生 PG17 隔离集成），确认通过后将实际集成 Commit 40 位 SHA 与实测口径登记进 Task Ledger，至此该任务达到完整任务级 DoD。

## 3. Worktree 安全回收四道门

必须**逐项通过四道门**后才允许归档 Worktree：
1. **当前 HEAD、集成与回归三重绑定**：
   - 核实任务 Worktree 当前 `git rev-parse HEAD` 精确等于已审且已集成的 40 位 `<reviewed_full_sha>`；
   - 核实 `git merge-base --is-ancestor <reviewed_full_sha> <integration_branch>` 返回 `0`；
   - 核实 Task Ledger 记录的合并后回归结果绑定到实际 `<integration_commit_sha>`，且其为 `<integration_branch>` 祖先；
2. **工作区与忽略资产盘点**：执行 `git -c core.quotepath=false status --porcelain --ignored=matching`，确认无未提交改动，且被忽略目录中无未备份的有效研究、夹具或配置资产；
3. **隔离资源回收成功**：运行 `powershell -NoProfile -ExecutionPolicy Bypass -File scripts/harness/worktree-cleanup.ps1` 并确认退出码为 `0`（无残留进程/容器与 `.worktree-tmp`）；
4. **归档工作区**：调用 Paseo `archive_workspace` 释放 Worktree，按需删除已合入的本地临时任务分支。

## 4. 里程碑级远程 PR 与生产发布守则

### 4.1 里程碑远程 PR 交付
1. **全量门禁**：在本地集成分支执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local`（原生 PG17 优先，因默认 `auto` 在 Docker 可用时会先选 Docker）与 `worktree-cleanup.ps1` 全部退出 `0`，核验 `.github/workflows/ci.yml` 的 `pull_request` 门禁齐备，并按真实口径更新 `docs/status.md`（发版时同步 `CHANGELOG.md`）。
2. **单里程碑 PR 聚合**：不为各子任务零散开远程 PR；获主人授权后推送集成分支并按 `.github/pull_request_template.md` 创建单一里程碑 PR。
3. **人工合入红线**：等待远程 GitHub CI 全绿 + 最终审查结论，**绝不擅自合并 `master`**，呈报主人授权后合入。

### 4.2 生产环境、开发环境与发布铁律
1. **权威生产库隔离**：Production 拥有唯一权威生产库；Development / Worktree Test 独立用库并用合成数据与确定性夹具，不要求同步生产库，**严禁将开发环境模拟记忆、关系与运行状态反向合入生产库**。
2. **记忆保护**：当前稳定版保留现有库与记忆，不主动开展历史记忆治理；历史记忆筛选、归并与重建留待新版认知架构阶段系统处理，**不得仅凭长度、访问频率等元数据淘汰真实记忆**。
3. **里程碑发布与迁移解耦**：普通开发不要求立即发版；无库表结构变更的更新不机械做全量迁移；凡涉及结构或数据语义变更的发布，必须在受控的生产数据副本上完成迁移演练、完整性验证与回滚评估。
4. **切换单写单发与目录隔离**：稳定运行目录与代码仓库、Paseo Worktree 及测试资源严格隔离；正式切换时确保同一时刻只有一个实例拥有真实平台外发及生产库写入权限，保护切换期新增的真实经历。
