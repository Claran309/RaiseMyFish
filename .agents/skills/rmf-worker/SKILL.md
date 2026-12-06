---
name: rmf-worker
description: >-
  Use this skill when executing a scoped RaiseMyFish development or maintenance task inside a dedicated
  worktree: implementing changes within file ownership, writing red-to-green proofs, running local
  verification gates, classifying and recovering from failures, and producing clean local commits.
---

# RaiseMyFish · 任务开发、自证与失败恢复

本技能面向独立执行任务的 Worker。所有普通任务在独立 Branch + Worktree 中完成本地 Commit 与自证即停，**不推送远端、不开 PR、不合并集成分支**。

## 1. 开工前核验

1. 核实分支名、基线完整 SHA 与洁净工作区（`git branch --show-current`、`git rev-parse HEAD`、`git status --short`）。
2. 读取本 Worktree 内的 `AGENTS.md` 与对应 `contracts/*.md`，严格限定改动在任务契约的允许修改范围内。
3. 设置隔离临时目录 `GOTMPDIR`（`scripts/harness/worktree-init.ps1` 就绪后优先调用它，未就绪前使用 `<worktree>/.worktree-tmp/go`）防止 Windows 编译锁冲突。

## 2. 开发纪律与先红后绿自证

1. **硬边界**：`internal/core/*` 零基础设施依赖；调用方不绕过 repository 写 SQL；隐私在查询层强制；新增可观测数据同步更新 `internal/web` API、`httptest` 与页面断言；严禁触碰 `.env`、`config/fishd.toml`、真实账号及主工作区 LIVE 实例。
2. **先红后绿**：缺陷修复必先写最小复现失败测试并留存失败输出，再做最小修复使其转绿。
3. **本地验证门禁**：
   - `scripts/harness/verify.ps1` 就绪后优先运行它；未就绪前显式执行：
     - `gofmt -l <changed>`、`go vet ./...`、受影响包 `go test -count=1`（并发/核心加 `-race`）；
     - 涉及仓储/迁移时跑隔离 PG17 集成测试（库名必须含 `_test` 或 `_refactor`，B 站回放另配 `FISH_BILI_REPLAY_TEST_DSN`）；
     - 涉及 `tools/bili-whale/` 跑 `node --test tools/bili-whale/*.test.mjs`；
     - UTF-8 过渡隐私自检（禁用旧 `scripts/privacy-audit.ps1`）：
       - **提交前**：扫描 `git -c core.quotepath=false diff --cached`（零凭据/真实房间号/UID/本机路径）并检查本次新增暂存路径中无命中 `.gitignore` 的忽略文件；
       - **提交后自证 / 审查核验**：扫描 `git -c core.quotepath=false diff <review_base_sha>..<head_full_sha>`，并计算被忽略已跟踪路径的**集合差集**（`待审版本命中路径集合 − 基线命中路径集合`，绝不按总数相减），差集非空即失败；
       - 执行脚本/命令外层须将「命中数 > 0 或任一检查命令异常」显式转换为**非零退出码**，仅输出路径与计数，不回显疑似凭据原文。

## 3. 失败五分类与有限恢复

失败先定位根因，同一根因最多自主尝试 **2 轮** 修复，绝不盲目升级算力：

| 类别 | 特征 | 处理动作 |
|---|---|---|
| **环境** | PG 容器/服务未起、端口占用、文件锁、网络瞬断 | 清理并重建隔离资源后重试 1 次；仍失败报环境阻塞 |
| **权限** | 需系统安装、未授权联网、高危命令或访问受限文件 | 立即停止，列明最小需求回报规划者/主人 |
| **需求/契约** | 文档冲突、边界不明、需修改所有权外文件 | 立即停止修改，回报规划者裁决 |
| **实现** | 编译错、断言/race/lint 失败、逻辑边界遗漏 | 最小修复后重跑完整受影响验证 |
| **推理能力** | 充分证据与排查后仍无法收敛根因 | 汇总已排除假设与最小反例，回报规划者评估是否提档 |

## 4. 本地提交与自证交付

1. 禁止 `git add .`；逐路径暂存并核对 `git diff --cached --name-only` 与 `git diff --cached --check`。
2. 中文提交信息：`type(scope): 做了什么（验证方式）`。
3. 交付汇报必含：分支与 **40 位完整 Commit SHA**、实际改动清单、真实执行命令与 pass/fail/skip 计数（不把 skip 算通过）、先红后绿证据（如适用）、尚未验证项与残余风险。
