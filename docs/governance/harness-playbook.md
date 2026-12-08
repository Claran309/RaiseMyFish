# RaiseMyFish · 多 Agent 工程运行手册（Harness Playbook）

> **状态**：`Active` · 与 [AGENTS.md](../../AGENTS.md) 及 `.agents/skills/*` 配套使用。
> 本手册承接具体模板、台账格式、环境发布细则、个人算力预留实操与治理阶段状态；强制红线以 `AGENTS.md` 与对应 Skills 为准。

---

## 一、Task Contract（派单契约模板）

```markdown
### Task Contract · <TASK_ID>
- 基线分支与完整 SHA：<integration-branch> @ <40-char-sha>
- 前置依赖：<前置 Task ID 或无>
- 任务分支、Worktree 与独立运行资源：<branch-name> / <worktree-slug> / GOTMPDIR=<path> / 端口范围=56000..58999 / 隔离PG库=<db_name_test>
- 目标、背景与验收标准：<清晰可验证目标 + Exit Criteria / DoD>
- 非目标边界：<明确禁止触碰的范围>
- 文件所有权（仅允许修改）：<路径列表>
- 风险等级：R0 / R1 / R2 / R3
- Review Focus（动态审查焦点，供执行自查与审查优先核对，不限制缺陷发现范围）：
  - <结合任务性质列出 2–5 条核心检查方向，如事务/幂等/并发、查询层隔离、门禁有效性、需求与回归覆盖>
- 选定执行配置：<provider/model> · <thinking> · <mode>（附选择理由与派单前额度余量核查结果）
- 先红后绿要求：是（Bug 修复）/ 否
- 必须执行的验证命令：<具体命令，如 scripts/harness/verify.ps1 或 -WithPG -PgBackend local>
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
| `Review Focus` | 本任务动态审查焦点摘要 |
| `Execution Config` | 选定模型、推理等级、选择理由及交付后实际表现评估 |
| `Status` | `queued` / `active` / `in_review` / `changes_requested` / `integrated` / `blocked` / `archived` |
| `Reviewer` | `Planner`（R0/部分 R1）或 `Independent Reviewer (<provider/model/thinking>)`（R1/R2/R3） |
| `Reviewed Commit` | 签发 `APPROVE` 绑定的 **40 位完整 Commit SHA**（前向同步后须复审更新） |
| `Integration Commit` | 合入本地集成分支后的 **40 位完整 Commit SHA** + 合并后回归结果 |
| `Evidence` | 实测命令摘要（区分本地 PASS / SKIP-TOOL / 夹具 SKIP / 未验证边界） |

---

## 三、Review Report（独立审查输出格式与收敛口径）

```markdown
## Review Header
- 任务：<TASK_ID>
- 分支：<branch>
- 原始派单基线：<40-char-origin-base-sha>
- 本轮复审基线（如有前向同步）：<40-char-review-base-sha>
- 被审 Commit：<40-char-sha>（增量复审须附上一轮 SHA）
- 风险级别：R0 / R1 / R2 / R3
- Review Focus：<本轮优先核查方向摘要>
- 结论：APPROVE / REQUEST_CHANGES / BLOCKED

## Findings（阻塞项：P0 → P1 及影响当前验收标准的缺陷）
1. **[P0/P1] 简要标题。** `path:line`
   - 违反要求：<对应需求、契约或正确性要求>
   - 缺陷机制与触发场景：<具体机制与可达路径>
   - 实际影响：<后果与严重程度依据>
   - 证据：<源码分析 / 测试 / 复现或静态分析证据>
   - 为何必须本任务处理与最小修复建议：<闭环理由与最小改动>
（无阻塞缺陷则写「未发现阻塞性缺陷」）

## Non-blocking Notes / Backlog Candidates（非阻塞改进与超范围历史债）
- 仅记录不阻塞本轮交付的优化建议或既有历史技术债，供登记 Backlog，不强制本轮完成。

## Verification Audit
- 核对 HEAD SHA、工作区洁净度、文件所有权、测试有效性（区分 PASS / SKIP-TOOL / 夹具 SKIP）、隐私门禁与文档/Web 同步

## Residual Risks
- 尚未验证的环境、外部平台或遗留基线边界
```

### 审查焦点与收敛补充细则（模型无关）

- **按任务动态给出 Review Focus**（优先方向，而非排他范围）：
  - **数据库任务**：事务边界、幂等、并发锁、迁移单调性、状态一致性；
  - **隐私任务**：查询层隔离、权限绕过、缓存/日志/回退读泄漏；
  - **Harness / CI 任务**：门禁有效性、环境隔离、资源所有权、失败与部分启动恢复；
  - **常规开发任务**：需求符合性、行为正确性、异常处理、回归测试覆盖。
- **增量复审**：首轮覆盖完整范围与相关影响面；后续复审优先聚焦原 Findings 关闭情况、修复 Diff 是否引入回归、受影响依赖及既定验收标准；仅当发生重大设计调整、审查基线失效、影响范围明显扩大或暴露新系统性风险时，重新开展更广泛审查。
- **收敛判定**：不设机械轮数或 Findings 数量上限；连续多轮未收敛时，由 Planner 判定主因属「实际缺陷复杂 / Worker 修复引入回归 / 任务契约不清晰 / 验收范围无依据扩张」并采取对应措施；达到全部**合并前验收条件**且无阻塞项即及时签发 `APPROVE`（不以理论上的绝对完美作为交付门槛），随后由 Integrator 完成合入与合并后回归并登记完整任务级 DoD。

---

## 四、治理机制落地状态与遗留衔接表

| 正式机制 / 文件 | 归属任务 | 当前状态与现行入口 |
|---|---|---|
| `AGENTS.md`、`.agents/skills/*`、本手册 | `R1-1` + `R2-4` | **已落地**（`rehab/harness-v1`，`R2-4` `00d55578` 经 Codex 审查 `APPROVE` 并合入 `c6d37971`） |
| `docs/00-index.md` 与 `docs/status.md` | `R1-2` + `R2-4` | **已落地**（63 份治理文档 0 断链，`c6d37971` 全量原生 PG17 验收通过） |
| `.gitattributes` 统一 LF 与 32 份忽略文件停跟踪 | `R1-3` | **已落地**（`git ls-files -ci --exclude-standard` = `0`） |
| `internal/account` / `internal/metrics` 清理与 `EF-04`/`EF-05`/`gofmt` | `R1-4` / `R2-1` / `R2-1b` / `R2-1c` | **已落地**（本地全量单测 + 4 库 PG17 集成全绿） |
| `scripts/harness/{worktree-init,verify,worktree-cleanup}.ps1` 与 `paseo.json` | `R2-2` | **已落地**（旧 `scripts/privacy-audit.ps1` 与 `scripts/arch-check.sh` 已退役） |
| `.github/workflows/ci.yml` 增加 `pull_request` 触发与四库 PG17 | `R2-3` / `R2-5` | **已落地**（PR #7 远端四项 CI 全绿，采用 `golangci-lint v2.15.0` 棘轮门禁） |
| `docs/product/*`、`plans/roadmap.md`、`plans/global-planner-handoff.md`、`plans/bug-tracker.md` | Stage 3 · `R3-1` | **已落地**（产品知识层 + 双模式 Global Planner + Roadmap V3.1 + 日常 Bug 清单，2026-12-08 获主人批准） |
| `EF-09` 内部离线原因仅主人可见代码实现 | Stage 4 Phase 1 | **待授权启动（`proposed`）**（目标政策已生效，待 `R3-1` 集成后由主人另行授权启动 Stage 4 Phase 1；修复前严禁新增普通私聊读取内部原因的路径） |

---

## 五、Worktree 隔离与本地数据库验证策略

- **临时目录与锁隔离**：`scripts/harness/worktree-init.ps1` 将 `GOTMPDIR`、`GOCACHE` 指向 `<worktree>/.worktree-tmp/{go,gocache}`，`verify.ps1` 同步隔离 `TMP`/`TEMP` 并在 `finally` 还原；Worktree 串行锁外置于 `$(git rev-parse --git-dir)/rmf-harness.lock`，完整覆盖初始化、验证与清理。
- **本地优先原生 PG17 + `pgvector`**：因本机 Docker 依赖 WSL2 与 Docker Desktop 启动成本较高，本地开发及集成测试**优先使用原生 PostgreSQL 17 + `pgvector` 独立临时集群**（端口范围 `56000..58999`，按运行分配独立目录与 4 个 `_test` 库，避开生产 `55432`）。本地首选命令为 `powershell -NoProfile -ExecutionPolicy Bypass -File scripts/harness/verify.ps1 -WithPG -PgBackend local`（因默认 `-PgBackend auto` 在 Docker daemon 可用时会先选 Docker，显式指定 `-PgBackend local` 可确保始终走原生 PG17）。
- **Docker 作为可选后端**：保留现有 Docker 支持与 CI 所需配置（`pgvector/pgvector:pg17`），但 Docker 不是产品运行或本地开发的强制依赖；当前如实标注 Docker 后端尚未完成实际启停与回收验证，不得宣称已验证。
- **不可削弱的安全护栏**：原生 PG 启动前核验端口响应的 `data_directory`/`port`/`postmaster.pid`，停库前强制钉住 `SafeHandle` 并核验运行记录、`ExecutablePath`、`StartTime`/CIM `CreationDate` 与命令行唯一 `-D` 精确路径；身份不明或停库失败一律保留状态并返回非零。

---

## 六、生产环境、开发环境与里程碑发布实操守则

对应 `AGENTS.md` 第五节 10 条正式原则，所有开发、集成与发版任务必须遵循：

1. **环境与数据隔离**：Production 拥有唯一权威生产库；Development / Worktree Test 仅使用独立测试库与合成数据/确定性夹具，不要求迁移或持续同步生产库；开发环境模拟记忆、关系与运行状态**绝不反向合入生产库**。
2. **记忆边界**：当前稳定版维持现有库与记忆现状，不做主动历史记忆治理；历史记忆污染、语义筛选、归并与重建留待新版认知架构阶段系统处理，**不得仅凭长度、访问频率等元数据淘汰真实记忆**。
3. **里程碑发布与迁移解耦**：日常开发不要求立即发版；无库表结构变更的更新不机械做全量迁移；涉及结构或数据语义变更时，须先在受控的生产数据副本上完成迁移演练、完整性校验与回滚评估。
4. **切流与目录隔离**：稳定运行目录与代码仓库、Paseo Worktree、测试目录严格分离；正式切换时确保单实例拥有真实平台外发与生产库写入权限，保护切换期新增真实经历。

---

## 七、个人算力预留与候选资源分层（含 DSH 后续接入计划）

### 7.1 个人算力预留实操（轻量规范，不建复杂预算系统）

- Codex 与 Gemini 额度独立核算，绝不跨 Provider 等价换算百分比。
- 各自默认预留完整周额度的 **15%**，**10%** 为不可越过的最低保护红线；未经主人授权不得主动消耗保留额度。
- 每次派单前估算当前在途任务、后续独立审查、集成回归与合理返工成本，并兼顾短周期限流窗口；若预计触及保留区，则收缩并行度、切换余量充裕的常规资源、延期或请示主人授权；若无法获取可靠额度数据，则显式说明并采取保守派单策略。

### 7.2 候选资源分层与 DSH 独立实验登记（未启用，不改当前白名单）

| 层级 | 候选资源 | 定位与适用场景 | 当前状态 |
|---|---|---|---|
| L1 | **确定性脚本** | 无需模型判断的校验、打包、构建、清洗与测试门禁 | **现役**（`scripts/harness/*`） |
| L2 | **DSH（DeepSeek Harness）** | 低判断难度、高执行工作量、易客观验证的机械/批处理任务 | **规划中独立实验（未入常规白名单）** |
| L3 | **GPT-6.2 Sol / Gemini 4 Neon** | 常规实现、复杂判断、架构设计与独立审查（按需 Medium/High） | **现役常规模型池** |
| L4 | **非常规模型 / 最高推理档位** | 高风险难解问题的受控升级 | **人工逐次授权** |

- **DSH 后续接入实验计划**：本轮治理交付完成后，计划优先开展独立的 **DeepSeek Harness 接入 Paseo** 验证实验，重点评估 Provider 兼容性、原生插件、Skills 加载、权限隔离、Task Contract 遵循度、交付质量及综合返工成本。实验通过后再尝试由 DSH 主导稳定版打包；若接入遇到实际阻塞，则回退至独立 DSH 打包方案。**实验通过并获主人批准前，不修改当前 Sol / Neon 常规模型白名单，不提前安装插件或启动实验。**
