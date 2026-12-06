---
name: rmf-worker
description: >-
  Use this skill when executing a scoped RaiseMyFish development or maintenance task inside a dedicated
  worktree: implementing changes within file ownership, self-checking against Review Focus, writing
  red-to-green proofs, running local verification gates (with native PG17 priority), classifying
  failures, converging cleanly on review feedback, and producing clean local commits.
---

# RaiseMyFish · 任务开发、自证与失败恢复

本技能面向独立执行任务的 Worker。所有普通任务在独立 Branch + Worktree 中完成本地 Commit 与自证即停，**不推送远端、不开 PR、不合并集成分支**。

## 1. 开工前核验

1. 核实分支名、基线完整 SHA 与洁净工作区（`git branch --show-current`、`git rev-parse HEAD`、`git status --short`）。
2. 读取本 Worktree 内的 `AGENTS.md`、对应 `contracts/*.md` 及任务契约中的 **`Review Focus`**，严格限定改动在文件所有权与目标范围内。
3. 执行 `scripts/harness/worktree-init.ps1` 初始化隔离临时目录（`.worktree-tmp/{go,gocache}`），防止 Windows 并发编译锁冲突；绝不触碰主工作区生产库或 LIVE 实例。

## 2. 开发纪律、Review Focus 自查与本地验证

1. **硬边界**：`internal/core/*` 零基础设施依赖；调用方不绕过 repository 写 SQL；隐私在查询层强制；新增可观测数据同步更新 `internal/web` API、`httptest` 与页面断言；严禁触碰 `.env`、`config/fishd.toml`、真实账号及主工作区 LIVE 实例；日常开发默认使用合成数据与确定性测试夹具，严禁引入真实房间号/UID/观众 PII。
2. **先红后绿**：缺陷修复必先写最小复现失败测试并留存失败输出，再做最小修复使其转绿。
3. **按 Review Focus 自查**：提交前逐条对照任务契约的 `Review Focus` 自检高风险路径（如事务/幂等、查询层隔离、门禁有效性、边界反例与资源回收），降低返工轮次。
4. **本地验证与显式增量隐私门禁（原生 PG17 优先）**：
   - 常规任务运行 `powershell -NoProfile -ExecutionPolicy Bypass -File scripts/harness/verify.ps1`；
   - 涉及仓储、迁移、应用集成或跨天回放时，优先显式使用原生 PG17 后端：`powershell -NoProfile -ExecutionPolicy Bypass -File scripts/harness/verify.ps1 -WithPG -PgBackend local`（自动覆盖 `adapters/postgres`、`internal/app` 含 `FISH_CONTINUITY_TEST_DSN`、`adapters/bilibili` 四个 `_test` 库；注：默认 `-PgBackend auto` 会在 Docker daemon 可用时先选 Docker，显式传 `-PgBackend local` 可确保走本机原生 PG17）；
   - **强制增量隐私自检（自动脚本 + 人工/显式 Diff 复核缺一不可）**：
     - 路径与凭据自动化检查：运行 `verify.ps1`（对相对基线增量的忽略路径集合差集校验可显式传 `-BaseRef <review_base_sha>`，脚本自动扫描索引与未暂存改动中的凭据模式并检验忽略路径差集，命中或异常即返非零）；
     - 真实标识与 PII 显式 Diff 自检（弥补纯凭据正则对普通测试夹具/文案中真实房间号、UID、观众昵称、本机隐私路径的盲区）：提交前必须核查 `git -c core.quotepath=false diff --cached`，提交后自证核查 `git -c core.quotepath=false diff <review_base_sha>..<head_full_sha>`，确认**零真实房间号、零真实 UID、零观众 PII、零未授权本机路径**；
   - 涉及 `tools/bili-whale/` 确保不跳过 Node 离线测试（52/52）。

## 3. 审查返工收敛与失败五分类

- **返工收敛纪律**：收到 `REQUEST_CHANGES` 后，优先彻底解决全部阻塞性 Findings 并补齐对应反例/回归测试，检查修复 Diff 是否引入新回归或偏离既定契约；对非阻塞改进建议不擅自扩大本轮改动范围，由规划者登记 Backlog；修复完成并重新自证后提交新 Commit，将完整 **40 位 SHA** 交回复审。
- **失败五分类与有限恢复**：失败先定位根因，同一根因最多自主尝试 **2 轮** 修复，绝不盲目升级算力：

| 类别 | 特征 | 处理动作 |
|---|---|---|
| **环境** | PG 启动异常、端口冲突、文件锁、网络瞬断 | 清理并重建隔离资源后重试 1 次；仍失败报环境阻塞 |
| **权限** | 需系统安装、未授权联网、高危命令或访问受限文件 | 立即停止，列明最小需求回报规划者/主人 |
| **需求/契约** | 文档冲突、边界不明、需修改所有权外文件 | 立即停止修改，回报规划者裁决 |
| **实现** | 编译错、断言/race/lint 失败、逻辑边界遗漏 | 最小修复后重跑完整受影响验证 |
| **推理能力** | 充分证据与排查后仍无法收敛根因 | 汇总已排除假设与最小反例，回报规划者评估是否提档 |

## 4. 本地提交与自证交付

1. 禁止 `git add .`；逐路径暂存并核对 `git diff --cached --name-only` 与 `git diff --cached --check`。
2. 中文提交信息：`type(scope): 做了什么（验证方式）`。
3. 交付汇报必含：分支与 **40 位完整 Commit SHA**、实际改动清单、真实执行命令与明确区分的验证计数（`PASS` / `FAIL` / `SKIP-TOOL` / 夹具 `SKIP`，绝不把 skip 算通过）、先红后绿证据（如适用）、尚未验证项与残余风险。
