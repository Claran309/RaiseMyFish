---
name: rmf-worker
description: >-
  Use this skill when executing a scoped RaiseMyFish development or maintenance task inside a dedicated
  worktree: implementing changes within file ownership, writing red-to-green proofs, running local
  verification gates, classifying and recovering from failures, and producing clean local commits.
---

# RaiseMyFish · 任务开发、自证与失败恢复

本技能面向独立执行任务的 Worker。所有任务默认在独立 Branch + Worktree 中闭环交付本地 Commit，除非任务契约明确要求，否则**不推送远端分支、不创建 PR、不合并集成分支**。

## 1. 开工前核验

1. 核对当前分支、基线 Commit SHA 与工作区洁净度（`git branch --show-current`、`git rev-parse --short HEAD`、`git status --short`）。
2. 确认自己读取的是本 Worktree 内的 `AGENTS.md` 与对应 `contracts/*.md`，绝不越界修改文件所有权之外的文件。
3. 若任务涉及测试或 Go 编译，先确保使用隔离的 `GOTMPDIR`（通过 `scripts/harness/worktree-init.ps1` 或独立临时目录）避免 Windows 文件锁冲突。

## 2. 开发与先红后绿自证

1. **边界纪律**：
   - `internal/core/*` 绝不 import `adapters`、GORM、pgx、`net/http` 或平台 SDK。
   - 严禁绕过 repository 直接写 SQL；严禁把隐私隔离交给 prompt。
   - 新增可观测数据/面板接口必须同步更新 `internal/web` API + `httptest` + 页面内容断言。
   - 严禁读取 `.env`、`config/fishd.toml`、真实 cookie 或触碰主工作区正在 LIVE 运行的实例。
2. **先红后绿（缺陷修复必做）**：
   - 修复任何 Bug（如 `EF-*`、`R2-F*`）前，先编写最小可复现失败测试并记录失败输出，再实施最小修复使其转绿。
3. **本地验证门禁**：
   - 变更 Go 代码必跑：`gofmt -l <changed>`、`go vet ./...`、受影响包 `go test -count=1`；触及 `core`/`runtime`/并发必加 `-race`。
   - 触及 PG/迁移/仓储必跑隔离 Docker PG17 集成测试（数据库名必须含 `_test` 或 `_refactor`）。
   - 触及 `tools/bili-whale/` 必跑 `node --test tools/bili-whale/*.test.mjs`。
   - 若项目已存在 `scripts/harness/verify.ps1`，优先通过它执行标准化检查。

## 3. 失败分类与有限恢复

遇到验证失败时先归类，再决定行动（同一根因最多自主尝试 **2 轮** 修复）：

| 失败类别 | 特征 | 处理动作 |
|---|---|---|
| **A · 环境/瞬断** | Docker 容器未起、端口占用、临时锁、网络抖动 | 重置隔离资源后重试 1 次；仍失败则报环境阻塞 |
| **B · 实现缺陷** | 编译错、断言失败、race、lint 报错 | 定位根因做最小修复并重跑完整受影响验证 |
| **C · 契约/需求歧义** | 文档互相矛盾、边界未定义、发现越出文件所有权的联动改动 | **立即停止修改**，回报规划者裁决，不自行发明需求 |
| **D · 权限/安全阻塞** | 需要安装系统工具、联网拉取、访问敏感文件或高危命令 | **立即停止**，列明最小需求并回报规划者/主人审批 |

## 4. 本地提交与自证交付（任务级 DoD）

1. **禁止 `git add .`**：逐路径检查 `git status` 与 `git diff --cached`，确保无未授权文件、临时产物或敏感信息（cookie/token/真实房间号/UID/本机绝对路径）。
2. 提交信息用中文：`type: 做了什么（验证方式）`。
3. 交付汇报必须实事求是，包含五项：
   - 分支名与最终 Commit SHA；
   - 实际修改文件清单与改动摘要；
   - 实际运行的命令与真实结果（含 pass/fail/skip 数量，不把 skip 当通过）；
   - 先红后绿证据（如适用）；
   - 尚未验证事项与遗留风险。
