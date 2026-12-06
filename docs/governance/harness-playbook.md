# RaiseMyFish · 多 Agent 工程运行手册（Harness Playbook）

> **状态**：`Active` · 与 [AGENTS.md](../../AGENTS.md) 及 `.agents/skills/*` 配套使用。  
> 本手册只保存可复用的标准模板、台账格式与边界细则，不重复复述 `AGENTS.md` 硬规则。

---

## 一、Task Contract（派单契约模板）

规划者每次向 Worker 派单时，必须携带以下结构化字段：

```markdown
### Task Contract · <TASK_ID>
- 基线分支与 SHA：<integration-branch> @ <sha>
- 任务分支与 Worktree：<branch-name> / <worktree-slug>
- 目标与验收标准：<清晰可验证目标 + Exit Criteria>
- 非目标边界：<明确禁止触碰的范围>
- 文件所有权（仅允许修改）：<路径列表>
- 风险等级：Low / Medium / High
- 先红后绿要求：是（Bug 修复）/ 否（新配置或纯文档）
- 必须执行的验证命令：<具体命令，含是否需要 Docker PG17>
- 停止点：完成本地 Commit、隐私自检与自证汇报即停，不推送远端、不合并集成分支
```

---

## 二、Task Ledger（本地优先任务台账格式）

任务台账无需强制绑定 GitHub PR 编号，通过本地 Git 与审查锚点闭环追踪：

| 字段 | 说明 |
|---|---|
| `Task ID` | 全局唯一任务编号（如 `R1-1`、`EF-01`、`QQ-02`） |
| `Branch / Worktree` | 对应本地任务分支与 Worktree slug |
| `Owner Files` | 独占修改路径或预分配的 SQL 迁移序号（如 `0011`） |
| `Dependencies` | 前置任务 ID |
| `Risk` | `Low` / `Medium` / `High` |
| `Status` | `queued` / `active` / `in_review` / `changes_requested` / `integrated` / `blocked` / `archived` |
| `Reviewed Commit` | 经独立审查签发 `APPROVE` 的精确 Commit SHA（7–40 位） |
| `Integration Commit` | 合并进入本地集成分支后的 Commit SHA |
| `Evidence` | 实测命令摘要（含 pass/fail/skip 计数与环境边界） |

---

## 三、Review Report（独立审查输出格式）

审查者在新独立上下文中针对具体 Commit SHA 执行 Defect-first 审查，结论固定包含：

```markdown
## Review · <TASK_ID>
- 分支与被审 Commit：<branch> @ <full-or-short-sha>（相对基线 <base-sha>）
- 风险等级：Low / Medium / High
- 结论：APPROVE / REQUEST_CHANGES / BLOCKED

### Findings（按 P0 → P1 → P2）
- [P0/P1/P2] `path/to/file:line` — 问题描述、触发条件与最小修复建议（无缺陷则写「未发现阻塞性缺陷」）

### Verification Audit
- 核对测试是否覆盖改动、有无伪绿/隐藏 skip、隐私预检是否通过、文档/Web 是否同步

### Residual Risks
- 尚未验证的环境或边界说明
```

---

## 四、Bootstrap Waiver 与规则切换衔接

当仓库需要修改工程宪法（`AGENTS.md`）或核心工作流时，为避免不同 Worktree 同时遵守互相冲突的规则：
1. 新宪法 PR/任务必须在本地集成分支中**最先完成审查并集成**。
2. 过渡期授权（Bootstrap Waiver）在新宪法集成到集成分支后，在集成分支内立即失效并切入正式规则；后续所有治理 Worktree 一律从已含新宪法的集成分支派生。
3. 若已有在途分支在旧规则下启动，必须先 `rebase` 或合并最新集成分支再继续交付，确保所有活跃 Worktree 始终受同一版 `AGENTS.md` 约束。
4. 涉及远程 `master` 分支的推送与合并，仍须等待包含新宪法的里程碑 PR 经远程 CI 与主人最终授权后合入。

---

## 五、Worktree 隔离与资源规范

每个 Paseo Worktree 必须保持运行时与测试资源互不干扰：
- **`GOTMPDIR` 隔离**：指向 `<worktree>/.worktree-tmp/go`，消除 Windows 下并发编译/测试文件锁冲突。
- **`GOCACHE` 策略**：默认使用独立或受控构建缓存目录，清理 Worktree 时一并回收临时产物。
- **独立 Docker PG17 测试库**：每个需跑集成测试的 Worktree 使用独立容器名与随机/哈希端口，以及含 `_test` 后缀的独立库名（如 `rmf_wt_<slug>_test`），严格满足基线迁移的库名安全守卫，绝不触碰主工作区的生产或 LIVE 实例。
- **标准命令**：
  - 初始化：`scripts/harness/worktree-init.ps1`
  - 标准化验证：`scripts/harness/verify.ps1`
  - 回收清理：`scripts/harness/worktree-cleanup.ps1`

---

## 六、长期运行与规划者换代检查清单

- **失败重试上限**：同一根因自动重试不超过 **2 次**；第 3 次仍失败立即停机标 `blocked` 升级规划者/主人。
- **禁止静默跳过**：单测或集成测试的 `SKIP` 数量必须在交付报告中明示，不得将全量 skip 记为「已验证」。
- **规划者换代交接**：在上下文变长或阶段里程碑前，更新 `docs/status.md` 与 `plans/roadmap.md`，记录最新集成分支 SHA、活跃 Worktree 列表、已批准但未开工队列与待主人裁决问题。
