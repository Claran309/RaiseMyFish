# RaiseMyFish · 多 Agent 工程运行手册（Harness Playbook）

> **状态**：`Active` · 与 [AGENTS.md](../../AGENTS.md) 及 `.agents/skills/*` 配套使用。
> 本手册承接具体模板、台账格式与过渡启用条件；强制规则与模型调度边界以 `AGENTS.md` 与 `rmf-planner`/`rmf-reviewer` Skills 为准。

---

## 一、Task Contract（派单契约模板）

```markdown
### Task Contract · <TASK_ID>
- 基线分支与完整 SHA：<integration-branch> @ <40-char-sha>
- 前置依赖：<前置 Task ID 或无>
- 任务分支、Worktree 与独立运行资源：<branch-name> / <worktree-slug> / GOTMPDIR=<path> / 端口=<port> / 隔离PG库=<db_name_test>
- 目标、背景与验收标准：<清晰可验证目标 + Exit Criteria>
- 非目标边界：<明确禁止触碰的范围>
- 文件所有权（仅允许修改）：<路径列表>
- 风险等级：R0 / R1 / R2 / R3
- 选定执行配置：<provider/model> · <thinking> · <mode>（附选择理由）
- 先红后绿要求：是（Bug 修复）/ 否
- 必须执行的验证命令：<具体命令，含是否需要隔离 PG17>
- 停止条件与失败处理：完成本地 Commit、隐私自检与自证汇报即停；同根因失败超 2 次标 blocked 上报
```

---

## 二、Task Ledger（本地优先任务台账格式）

任务台账不强制绑定远程 PR，通过本地完整 SHA、审查主体与算力表现记录闭环追踪：

| 字段 | 说明 |
|---|---|
| `Task ID` | 全局唯一任务编号（如 `R1-1`、`EF-01`、`QQ-02`） |
| `Branch / Worktree` | 本地任务分支与 Worktree slug |
| `Owner Files` | 独占修改路径或预分配的 SQL 迁移序号（如 `0011`） |
| `Dependencies` | 前置任务 ID |
| `Risk` | `R0` / `R1` / `R2` / `R3` |
| `Execution Config` | 选定模型、推理等级、选择理由及交付后实际表现评估 |
| `Status` | `queued` / `active` / `in_review` / `changes_requested` / `integrated` / `blocked` / `archived` |
| `Reviewer` | `Planner`（R0/部分 R1）或 `Independent Reviewer (<provider/model/thinking>)`（R1/R2/R3） |
| `Reviewed Commit` | 签发 `APPROVE` 绑定的 **40 位完整 Commit SHA**（rebase 后须复审更新） |
| `Integration Commit` | 合入本地集成分支后的 **40 位完整 Commit SHA** + 合并后回归结果 |
| `Evidence` | 实测命令摘要（含 pass/fail/skip 计数与未验证边界） |

---

## 三、Review Report（独立审查输出格式）

```markdown
## Review Header
- 任务：<TASK_ID>
- 分支：<branch>
- 被审 Commit：<40-char-sha>
- 基线 Commit：<40-char-base-sha>
- 风险级别：R0 / R1 / R2 / R3
- 结论：APPROVE / REQUEST_CHANGES / BLOCKED

## Findings（按 P0 → P1 → P2）
1. **[P0/P1/P2] 简要标题。** `path:line` — 缺陷机理、触发条件与最小修复建议。（无缺陷则写「未发现阻塞性缺陷」）

## Verification Audit
- 核对 HEAD SHA、工作区洁净度、文件所有权、测试有效性、隐藏 skip、增量隐私门禁与文档/Web 同步

## Residual Risks
- 尚未验证的环境、外部平台或遗留基线边界
```

---

## 四、Bootstrap Waiver、规则切换与过渡启用条件

为防止不同 Worktree 同时遵守互相冲突的规则，同时避免在治理工具尚未全部就绪前出现「规则悬空」：

1. **宪法优先集成**：`R1-1`（新版 `AGENTS.md` + `.agents/skills/*` + 本手册）在本地治理集成分支 `rehab/harness-v1` 中最先完成审查并集成。
2. **Waiver 收口**：`R1-1` 合入 `rehab/harness-v1` 后，过渡期旧规范豁免在集成分支内立即失效，后续所有治理 Worktree 一律从已含 `R1-1` 的 `rehab/harness-v1` 派生；若存在在途旧分支，须先同步最新集成分支再继续交付。涉及 `master` 的远程推送与合并仍须等待里程碑 PR 经远程 CI 与主人授权。
3. **治理阶段依赖启用表（过渡期明确回退入口）**：

| 正式机制 / 文件 | 落地任务 | 落地前过渡替代入口 |
|---|---|---|
| `docs/00-index.md` 纳入治理文档 | `R1-2` | 本阶段 `docs/governance/*` 已记录待接入清单，由 `R1-2` 独占更新 `docs/00-index.md`（不在 `R1-1` 越界改动） |
| `docs/status.md` 与 `plans/roadmap.md` | `R1-2` / `R3-1` | 落地前以 `plans/companion-experience-refactor.md`、`plans/engineering-foundation-backlog.md` 与当前治理 DAG 对账 |
| `scripts/harness/{worktree-init,verify,worktree-cleanup}.ps1` 与 `paseo.json` | `R2-2` | 落地前显式运行 `gofmt`/`go vet`/`go test` 与 UTF-8 过渡隐私自检（**禁用旧 `scripts/privacy-audit.ps1`**：提交前扫 `git -c core.quotepath=false diff --cached`，审查/集成扫 `<review_base_sha>..<head_full_sha>` 并计算被忽略已跟踪路径的**集合差集** `待审版本命中路径集合 − 基线命中路径集合`，外层脚本显式将敏感命中 > 0、差集非空或执行异常转为**非零退出码**且仅输出路径与计数）；并手工核验临时目录清理 |
| `.gitattributes` 统一 `.ps1` 为 LF | `R1-3` | 落地前当前基线 `.ps1` 检出为 CRLF |
| `.github/workflows/ci.yml` 增加 `pull_request` 触发 | `R2-3` | 作为里程碑 PR 交付的硬前置条件，未完成 `R2-3` 前不得发起最终里程碑 PR |
| `EF-09` 内部离线原因仅主人可见代码实现 | Stage 4 Track A | 已确立为不可违背的隐私目标政策；修复前严禁新增或扩展普通私聊读取内部原因的路径 |

---

## 五、Worktree 隔离与资源规范

- **`GOTMPDIR` 隔离**：指向 `<worktree>/.worktree-tmp/go`，消除 Windows 下并发 Go 编译/测试锁冲突。
- **隔离 PG17 测试后端**：优先采用本机原生 PG17 独立临时集群或独立 Docker PG17 容器，分配隔离端口与含 `_test` 后缀库名（如 `rmf_wt_<slug>_test`），严格满足基线迁移库名护栏，绝不触碰主工作区生产/LIVE 数据库。
- **失败与换代**：同一根因自动重试上限 **2 次**；不静默跳过测试；规划者换代前更新状态页与 Task Ledger（完整 SHA、活跃 Worktree、算力消耗与待裁决项）。
