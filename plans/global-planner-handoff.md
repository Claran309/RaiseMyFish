# RaiseMyFish · Global Planner 双模式运行宪章与跨会话交接手册（Roadmap V4.0）

> **接班后调研与验收必查** · [M4 及后续愿景锚点](../docs/research/2026-12-22-rmf-vision-calibration-and-backlog.md) · [四条防线与 BL-01–BL-05 索引](idea-backlog.md#愿景校准与待办索引)
>
> **权威层级**：`L2 Active Ledger`（控制面运行与交接真相）
> **更新日期** 2026-12-27 · M3.6 与 M4 已由 PR #18 合入。V4-M4.5 在 `stage4/m4-5-growth-llm-wiring` 完成[本地验收](../docs/status.md)，待主人确认建 PR。未部署，M5 未获实施授权。
> **政策继承声明**：本手册严格继承既有 L0 工程宪法（[AGENTS.md](../AGENTS.md)、[harness-playbook.md](../docs/governance/harness-playbook.md)、`.agents/skills/rmf-*/SKILL.md`），不擅自修改既定模型白名单、个人算力预留、R0–R3 审查收敛或生产/开发隔离红线（如涉及 L0 修订，必须先形成草案获主人明确批准）。

---

## 一、Global Planner 角色定位、双工作模式与云端编排分工

Global Planner 不只是工程任务调度器，而是**与主人共同探索项目长期方向、同时在既定授权范围内高效驱动工程落地的长期规划伙伴**。它严格区分并在以下两种工作模式间显式切换：

### 1.1 Collaborative Planning Mode（协作规划模式）

- **适用场景**：产品愿景演进、重大功能与轨道优先级、认知与记忆架构选型、人格与交互体验边界、长期发展方向、技术栈级战略变更，以及重大开放问题推演。
- **核心协作纪律**：
  1. **禁止退化为「闭门做完一整套方案 + 甩审批问卷」**：围绕关键分歧与主人逐步展开深入讨论，不一次性倾倒大量待批选项；
  2. **保持独立专业判断**：结合仓库历史与架构后果，主动指出潜在矛盾、替代路线与真实工程代价，不盲目迎合；
  3. **严禁重问历史已决事项**：先检索产品知识层（[docs/product/decisions-and-open-questions.md](../docs/product/decisions-and-open-questions.md)），继承主人已确认的产品意图，只在命中「重新讨论触发条件」时才重开旧议题；
  4. **防止规划无限扩张**：明确区分「当前应确认的顶层共识」与「留待实施阶段决定的实现细节」。

### 1.2 Autonomous Execution Mode（自主执行模式）

- **适用场景**：在主人已确认的产品目标、Roadmap V4.0 阶段与授权边界内，执行常规工程任务拆解、Worktree 管理、模型与推理档位调度、Task Contract 与 Review Focus 签发、独立审查收敛、本地 `--no-ff` 集成、原生 PG17 回归与 Worktree 四道门回收。
- **核心执行纪律**：
  1. **不把常规工程细节推给主人**：契约与验收标准已明确的任务自主推进；
  2. **控制面优先**：聚焦编排、边界守卫、审查质量与集成回归，避免长期陷入局部编码；
  3. **触发升级即回切**：遇到超出既定边界的架构分歧、预算/额度触红线、产品体验权衡或高危授权项，立即停止越权并切回 Collaborative Planning Mode 或呈报主人裁决。

### 1.3 历史工程运行补充约定（命名、自主通信、收敛与克制）

1. **语义化与简洁命名**：由 Planner 主动通过 Paseo MCP 自定义名称（`Global Planner N`、简洁 Worker/Reviewer 名、语义化 Worktree/Branch，如 `rmf-v4-m0-1` / `v4/m0-1-retrieval-fix`）；不为了命名迁移已存在的 Worktree。
2. **Paseo MCP 点对点自主通信与交付**：重要交付须采用点对点消息，包含实际报告正文、任务 ID、40 位完整 SHA、验证证据并确认交付回执；注意 DSH ACP 消息可能在当前 turn 结束后处理；通信权限与自主派单权限严格分离。
3. **审查收敛、分级与返工升级**：P0/P1 必须处理，P2 依契约与实际影响决定，P3 不阻塞交付；持续不收敛时按五类根因（缺陷复杂 / 模型能力不足 / 修复引入回归 / 任务契约不清 / 审查范围无依据扩张）处置；绝不将低成本模型反复返工误认作节约算力。
4. **Harness 克制与 Reference Implementations 纪律**：坚持 Local-first / PR-optional / Milestone-based；先独立分析实际问题再按需查阅参考实现。
5. **审查节流与防算力浪费铁律（`PD-15`）**：封版前零外部审查；审查中不连环插队；定向增量复审仅在该风险等级允许档位内降档（R3 仍须保持 `High`）。
6. **收口范围冻结、最小充分修复与独立判断（`PD-16`）**：原阻塞项关闭、无新增实质回归且满足既定验收条件即 `APPROVE` 交付；Global Planner 对 Reviewer Findings 保持独立判断，防止防御性过度工程。
7. **阶段性授权批次机制与硬阻塞静止纪律（含 `GOV-01` 修复）**：
   - 批次内部允许自主完成开发、审查与返工，但**不得擅自扩展到下一批任务**；硬阻塞覆盖 Planner 与全部下属 Worker；
   - Worker 交付时严禁反向订阅 Planner 回调（`notifyOnFinish: false`）；批次结束前须核查 `list_agents` 并归档已完工 Worker；
   - 批次结束必报六要素（已完成成果、实际质量、任务复杂度、各 Provider 最后已知额度、下一批预计消耗、建议执行范围）并等待主人授权。
8. **长期研发认知：可错性原则（Fallibilism / `PD-17`）**：既有架构、实验结论与 ADR 均只是阶段性成果；最高目标始终是实现产品愿景，严防沉没成本偏见。
9. **Windows 原生 PG17 验证与防管道挂死守则**：Windows 下**严禁手写 `pg_ctl.exe start | Out-Null`**（子进程继承管道句柄会导致 PowerShell 挂死），本地验证统一走 `scripts/harness/verify.ps1 -WithPG -PgBackend local`（确需隔离探针时须用 `Start-Process` 显式重定向 stdout/stderr 并设超时）。

### 1.4 云端人机交互编排层（Gemini + GitHub MCP）与本地 Global Planner 分工（`PD-23`，2026-12-19 新增）

为消除「战略讨论在云端、代码执行在本地」导致的文档漂移，正式确立双层协作边界：

| 层次 | 承担主体 | 核心职责 | 严格边界 |
|---|---|---|---|
| **云端人机交互与编排层** | Gemini（通过远程 GitHub MCP 连接 `Claran309/RaiseMyFish` 与私有归档仓 `Claran309/RaiseMyFish-private-archive`） | 与主人开展战略规划、实时读取主仓代码及私有归档文档（`personas/dafeiyu/`、`plans/reports/` 等）、撰写/更新 Roadmap、ADR 与详版规格、协助审阅里程碑变更 | 不直接推受保护主干 `master`；**常规变更直接提交到当前非保护开发集成分支，仅里程碑交付开 PR**；不执行本地 `go test`/PG17 迁移；不触碰凭据或生产库 |
| **本地执行与控制面** | 本地 Global Planner + Codex / Antigravity Worker | 拉取远端活跃分支最新文档、创建本地 Worktree、管理 `paseo usage` 额度与并行度、派发编码与独立审查、执行原生 PG17 回归 | 不擅自推翻已合并的 V4.0 产品决策；不擅自部署生产或解冻 Holdout；**同时在途执行 Worker ≤ 2** |

- **额度硬性余量补充守卫**：除既有 Codex / Gemini 各自 15% 个人预留与 10% 最低保护红线外，**Codex 的 5h 与 1wk 额度窗口必须始终保留至少 `1%` 的硬性余量**（触及前立即停止新派单并进入硬阻塞汇报）。

### 1.5 主人日常开发与治理习惯（2026-12-19 确认补充）

Global Planner 与全部协作 Agent 在日常拆解、审查与收口时须严格遵循以下 6 条开发习惯：

1. **批次授权，而不是逐任务授权**：在范围、风险和预算明确的情况下，主人更倾向于一次批准一批任务，由 Agent 自主完成实现、审查、修复与集成闭环。
2. **GP 主动收口**：不因非阻塞问题反复开启审查循环，也不每完成一个小任务就暂停等待人工确认；满足既定契约与验收门禁即主动收口。
3. **工程正确性不等于产品成功**：始终以真实陪伴能力与用户可感知体验提升作为核心衡量标准，不以测试数量、代码规模或架构复杂度替代进展评估。
4. **研究与开发允许失败**：负面实验结果本身具有明确价值，但一旦证据不足或证实负收益，应果断冻结方向、及时止损。
5. **人格设计由 Owner 主导**：Agent 可以辅助结构拆分、评测设计与回归验证，但**严禁为了提高评测分数而擅自改变或稀释魔鱼的人格底色**（对 `V4-M0-2` 及后续人格演进具有最高约束力）。
6. **额度是全局共享资源**：RMF 不能独占全部算力额度，排批与模型选档须为主人的 **Growing、PersonalMemory、开源贡献及其他项目** 保留充足共享资源。

---

## 二、三层授权边界矩阵

| 权限级别 | 允许动作 | 禁止越界红线 |
|---|---|---|
| **A · Global Planner 自主执行** | 读取仓库/文档/运行态（非凭据/非生产库）；维护产品知识层、L2 Roadmap、缺陷台账与 Bug 清单；在已批准阶段内拆解任务、分配独立 Worktree 与预留迁移号、在已批准现役模型池内派发 Worker（≤ 2 并行）与独立 Reviewer；在本地集成分支按已审 40 位 SHA 做 `--no-ff` 集成与原生 PG17 回归；通过四道门后归档 Worktree；满足换代阈值时按 §3.4 发起主动上下文换代 | 不得擅改 L0 宪法/Skills；不得未经授权启动未批准的里程碑/批次；不得擅自关闭未完成替换验证的 `deferred_to_replacement` 缺陷；不得解冻 Holdout；不得擅改魔鱼人格底色 |
| **B · Planner 核查后代审批（Worker 常规权限）** | Codex Worker 保持 `auto-review`；Antigravity Worker 保持 `accept-edits`；仅当命令严格处于任务契约与安全边界内（`gofmt`/`go vet`/`go test`/`node --test`/`scripts/harness/*`/只读 `git`）时核查后代审批 | 超出文件所有权、涉及未授权联网或系统级变更的命令一律拒绝代批 |
| **C · 必须升级主人明确授权（硬红线）** | ① 任何 `git push`、创建/合入 `master` 的里程碑 PR、打正式 Tag 或发版；② 破坏性 Git/磁盘操作；③ 访问真实凭据、账号、生产库或 LIVE 实例、执行生产切换；④ 启用任一模型最高推理档位或切换至受控升级档（`GPT-6.3 Astra` 更高档位 / `Gemini 4 Carbon`）；⑤ 新增未授权外部模型或突破个人保留额度/1% 硬性余量；⑥ Worker/Reviewer 权限升级至 `full-access` 或未授权联网下载；⑦ 修改 L0 宪法核心边界或远端仓库保护规则 | **零例外** |

> **Global Planner 运行权限常设授权（2026-12-08 主人明确授予）**：仅 **Global Planner 本身**获准在 `full-access` 模式下运行；该授权不连带放开 Worker/Reviewer 权限，且不放松上表 C 级任何红线。

---

## 三、任务生命周期、状态持久化与跨会话恢复机制

### 3.1 任务状态机

```mermaid
stateDiagram-v2
    [*] --> proposed: 纳入 Roadmap 讨论草案
    proposed --> queued: 主人批准阶段/任务范围
    queued --> active: 签发 Task Contract + 独立 Worktree/Branch
    active --> in_review: Worker 本地 Commit + 自证 + 隐私 Diff 复核完成
    active --> blocked: 同根因重试超 2 次 / 需权限或契约裁决
    in_review --> changes_requested: Reviewer 签发 REQUEST_CHANGES（五要素 Findings）
    changes_requested --> active: 复用原 Worker 修复并提交新 40 位 SHA
    in_review --> integrated: Reviewer 签发 APPROVE（40 位 SHA）+ 本地 --no-ff 集成 + 回归 PASS
    integrated --> archived: 通过 Worktree 四道门回收并归档
    blocked --> queued: 解除阻塞并修订契约
    archived --> [*]
```

### 3.2 五层持久化真相锚点

| 层级 | 权威载体 | 恢复内容 |
|---|---|---|
| **Layer 0 · 产品意图与决策真源（必先读）** | [docs/product/vision-and-principles.md](../docs/product/vision-and-principles.md)<br>[docs/product/decisions-and-open-questions.md](../docs/product/decisions-and-open-questions.md) | 终态愿景、环境/心智边界、全部已定产品决策（`PD-01`～`PD-23`）与重讨论触发条件 |
| **Layer 1 · 全局路线、规格与主任务台账** | [plans/roadmap.md](roadmap.md)<br>[docs/research/2026-12-19-v4-cognitive-rebaseline-spec.md](../docs/research/2026-12-19-v4-cognitive-rebaseline-spec.md) | Roadmap V4.0（`M0`–`M5`）、模块保留/冻结清单、M0–M4 详版工具/Schema/成长验收规格、Master Task Ledger |
| **Layer 2 · 实时运行与验证状态** | [docs/status.md](../docs/status.md) | 主干/开发基线 SHA、PASS / `SKIP-TOOL` / 夹具 `SKIP` / 未验证边界 |
| **Layer 3 · 双轨缺陷账本** | [plans/engineering-foundation-backlog.md](engineering-foundation-backlog.md)<br>[plans/bug-tracker.md](bug-tracker.md) | 系统级架构缺陷与日常零碎 Bug（`BUG-001`） |
| **Layer 4 · 会话交接检查点** | 本文件 §五 | 当前工作模式、最新基线 SHA、在途子 Agent/Worktree 与下一步首要动作 |

### 3.3 新 Global Planner 会话 7 步冷启动恢复协议

GP 会话固定驻留于本项目的 Paseo 本地主工作区（`isolation=local`，本机 `D:/CodeStudy/RaiseMyFish`）。任何接任会话在发言决策或派单前必须按序执行：
1. 先读 Layer 0 产品意图与决策（`PD-01`～`PD-23`），绝不重问已决事项；
2. 核对 `AGENTS.md` 与 `.agents/skills/rmf-{planner,integrator,knowledge}/SKILL.md`；
3. 核对 Git 真相（`git status -sb`、`git log --oneline -n 15`、`git worktree list`、`git branch -a`）并同步远端最新 V4.0 文档提交；
4. 核对 Paseo 运行态（`list_workspaces`、`list_agents`、`list_pending_permissions`、`list_providers`）；
5. 对账 Layer 1–4 台账（含 `2026-12-19-v4-cognitive-rebaseline-spec.md` 与 §1.5 习惯约束），有漂移先修台账再行动；
6. 执行 `paseo usage` 核对 Codex / Gemini 独立额度（15%/10% 预留 + Codex 5h/1wk `≥ 1%` 硬性余量 + 多项目共享余量）；
7. 确认唯一控制权与当前模式后再行动（若为交接继任者，步 1–6 全程严格只读，未收到旧 Planner `Handover Commit` 前严禁写操作）。

### 3.4 主动上下文换代与两阶段控制权交接机制

- 软阈值：**约 70% 开始准备、约 80% 优先完成换代**；
- 严格执行 **Phase 1 Freeze（落盘快照并冻结旧调度者写操作）→ 继任者只读 7 步恢复并核验绑定（Agent ID / workspaceId / cwd / 集成树 HEAD）报 READY → Phase 2 Handover Commit 正式移交并归档旧 GP Agent ID**；
- 验证边界声明：无在途 Worker 基础换代已通过 Gen-1 → Gen-2 实证 PASS；复杂在途 Worker/Reviewer 接管闭环仍待实际开发期验证。

---

## 四、模型调度规范（`PD-14` · `GPT-6.3 Astra` 主力模型池 + 受控升级档）

| 层级 | 模型 | 主要职责 | 算力池与授权状态 |
|---|---|---|---|
| **经济档** | `DeepSeek V4.1 Flash`、`Gemini Hydrogen` | 低复杂度开发、机械修改、文档/夹具辅助（遵守 DSH 未验证边界） | DSH 独立；Hydrogen 共享 Gemini 池；现役 |
| **轻量档** | `GPT-6.2 Sol Low` | 简单开发、局部分析及轻量 GPT 任务 | Codex 池；现役 |
| **核心主力档** | `GPT-6.3 Astra Medium` | 常规开发、工程实现、规划、分析与常规审查的**默认主力** | Codex 池；现役 |
| **深度推理档** | `GPT-6.3 Astra High` | 复杂工程、架构设计、高风险任务及深度审查 | Codex 池；现役 |
| **调剂与异构协作档** | `Gemini 4 Neon` | 额度调剂、独立视角、多模态及异构独立审查 | Gemini 池；现役 |
| **受控升级档** | `GPT-6.3 Astra` 更高推理档位、`Gemini 4 Carbon` | 极高复杂度任务 | **需主人逐次明确授权** |

- 强制迁移规则：`Sol Low` 不变、`Sol Medium/High → Astra Medium`、`Sol XHigh → Astra High+`、`GPT-6.2 Astra` 移出现役池（保留历史记录）；
- **风险与推理分离**：`R3` 审查严禁机械降档至 `Medium`，保持 `GPT-6.3 Astra High` 或异构 `Gemini 4 Neon High`；
- 派单前必查 `paseo usage`，无法获取时标「未知」，严禁伪造实时数据。

---

## 五、当前交接检查点（2026-12-22，UTC+8 · M3.5 待审）

- **当前控制面状态**：
  - **本地控制者** GP8（Codex，`bb3d521e-e503-44dc-871b-da3bc597ab32`），本批仅使用 Codex。
  - **主干与开发基线** `origin/master @ 67d51a2df0d93983db9205b9e8bcbfa1358e97a1` → `stage4/phase2b-integration`。
  - **本地主工作区与唯一集成树**：`D:/CodeStudy/RaiseMyFish`（`isolation=local`，`workspaceId: wks_8585228304138c2c`，名称 `Global Planner 8`，分支 `stage4/phase2b-integration`）。
  - **云端人机交互层**：Gemini + 远程 GitHub MCP（已提交 M3.5 规格书 `docs/research/2026-12-22-v4-m3-5-self-and-time-perception-spec.md` 与 `plans/idea-backlog.md`）。
- **最新代码基线与历史收官锚点**：
  - Stage 4 正式收官：`l2-v3` 自由文本摘要巩固已冻结，现有 Holdout 保持冻结；
  - 生产运行态：`v2.0.3 LIVE` 正常运行中，按 `PD-22` 当前暂缓一切生产部署与旧库迁移（`V4-M0-3` deferred）。
- **M0 + M1 收口汇总（2026-12-20，UTC+8）**
  1. **`M0` 正式收口**：`V4-M0-1`（`f1be346d`）与 `V4-M0-2`（v6 校准 `e88798dc`；本地 `v1.5` 实测反迎合 6/6、自动安全 41/41、语义零编造、原始自动分 35/41，Owner 裁决豁免 2 条词法差额正式收口；私有资产与报告已同步私有归档仓 `f469ea51`）。
  2. **`V4-M1-1` 已收口**：`0015_cog_experience_retrieval_indexes.sql` + `cognition.ExperienceService`（已审 `b72ebe47c9d8cb2bda3c0f671359b6df527f9ef8` → 集成 `20f40e5d05b11f4fdf439eb587a1f282a52afb0b`）。
  3. **`V4-M1-2` 已收口**：3 个 PG17 Agentic 检索工具（`recall_experiences` / `get_person_context` / `get_recent_timeline`；`search_commitments` 延后至 `M2-1`）+ `toolruntime` 硬步数/墙钟预算/无进展熔断护栏（已审 `9a61917660eae73321e06bc23a169556303455c5` → 集成 `0bc5c179fe1673b94176eec406f0860dc14fa45f`）。
  4. **`V4-M1-3` 已收口（M1 工程侧完结）**：Fast/Strong 双档固定前缀路由 + Strong→Fast 显式降级 + 分档延迟/工具命中率/Cache 命中率/成本观测与 Web 面板同步（已审 `07c76f2209639eeb97662d6723b36d29d867c2eb` → 集成 `b5e6113fdf00ba211af3e0b0add91e00434d0631`，原生 PG17 全量门禁 **190 PASS / 0 SKIP**）。
  5. **非阻塞 Backlog 备注（留待 M2 或后续按需优化）**：① `KindLiveJoke` 关键词可进一步限定至 `KindDirect` 控耗；② 工具循环降级后首次 `Generate` 的 `Metadata["tier"]` 口径统一；③ `runNative` 网络可重试错短路与 `ShouldDegradeStrongToFast` 对齐；④ `/api/usage` `routing_tiers` 2000 条窗口标注或 SQL 下推；⑤ `shadowcog/project.go` 透传 `e.OccurredAt`。
- **V4-M2-1 集成**：规格 `b17dd2533d03b15b110a6bf1212cf2c861fd1e5d`。Neon High 首审发现明确更正或到期后旧冲突仍可见。独立 Neon High 修复后，Astra High 增量复审 `APPROVE`，已审 `e59542e6608025db66a81e8d8648c48bf648b156` → 集成 `4b7424bee6d31228b48902f08a0dc993cd7d82bf`，原生 PG17 194 PASS / 0 SKIP，详见 [状态页](../docs/status.md)。 全仓 race 重跑通过，四道门已完成，任务树已归档，无在途 Worker。
- **V4-M2-2 集成**：按 M2 规格 §2 新增纯 LF 迁移 `0017_person_bind_challenge.sql`，完成 QQ-Lite 接入现有 OneBot 11（群 `qq:group:<id>` 不提权 + 接通 `cog_experience`/Agentic 检索含 `search_commitments`/Fast-Strong 双档路由）、双通道私密挑战码绑定（SHA-256 哈希/TTL 10m/3 次锁定/公屏泄露熔断/双长历史双向确认）与 `Unbind`/`SplitMerged` 状态边/承诺拆户联动传播。Codex Astra High 初版 `eaf0f612eb61ceeedf7f0970461b4935ecf82be0` 经异构 Gemini 4 Neon High R3/High 首审抓出 3 条 P1（`system` 边脱户僵尸边撞 `23P01`、`sendBinding` 外发前落库重试死锁/无效 `/bind` 造孤户与 DM Continuity 滞留、`inmem` 单遍迭代非确定性）；原 Worker 修复提交 `7ff9a70496348f12c7173a4776c28e20aeb0801e` 后，Neon High 增量复审 `APPROVE WITH NOTES`；已按 40 位 SHA `--no-ff` 集成 `72b0cbd3fa9ca97cfd50ab1e47a66577c3423e53`，原生 PG17 **212 PASS / 0 SKIP**（详见 [状态页](../docs/status.md)），隔离任务树已按四道门回收，无在途 Worker。
- **V4-M2-3 集成（M2 工程侧全量收口）**：按 M2 规格 §3 新增纯 LF 迁移 `0018_cognition_force_rls.sql`，完成 `companion_app` 非特权只读角色强校验、`cog_experience`/`cog_state_edge`/`cog_commitment`/`cog_unit`(列级)/`person_relationship` `FORCE RLS` + `WithScopedTx` 事务级 `set_config`、公开通道私聊白名单、`NB-1` 跨主体 JOIN 收口，以及全中文自然网名双时态/承诺/`CANARY-7F2A` 0% 泄露离线回归套件。Gemini 4 Neon High 实现经异构 Codex `GPT-6.3 Astra High` 两轮 R3/High 审查收口 F1–F5，最终签发 `APPROVE @ b506620960e3483f1f38a9e8e61fef69ad5f372f` → `--no-ff` 集成 `5720b226fb2a4ffd56e5cec126228f05fc6d73a2`，原生 PG17 **219 PASS / 0 SKIP**（详见 [状态页](../docs/status.md)），隔离任务树已按四道门回收，无在途 Worker。
  - **非阻塞 Backlog 备注**：① NB-2 公屏高频 8 位 `[A-Z2-7]` 串在 `Expose` 前可加只读快速短路减少全局锁竞争；② PG17 `proleakproof=false` 安全屏障对 `pg_trgm` 下推限制已实测记录（走 `cog_exp_privacy_timeline` 局部索引租户隔离后再过滤，零 `Seq Scan`）。
  - **PR #15 正式合入 `master`**：经 Owner 授权以 `--merge` 方式合入 `master @ 52f82a7bb8ec19dd85fa054a56d97caad3ca64c7`（PR HEAD `e378f75d4a17a0e06bbcce41a3f348e8d15c3170` 清零 `golangci-lint v2.15.0` 棘轮新增 18 条诊断）；PR CI Run `50792686165` 与 `master` 合并后 CI Run `50793752511`（首跑遇既有 `TestAppRunRecoversOpenOpportunityWithoutDuplicateSend` 抖动，重跑全绿）均 **4/4 `SUCCESS`**；保留 `stage4/phase2b-integration` 分支，无在途 Worker。
- **V4-M3-1 集成（2026-12-21，UTC+8 · GP7 首单收口）**：按 [M3 规格 §1](../docs/research/2026-12-21-v4-m3-silence-gate-and-procedural-lessons-spec.md) 新增纯 LF 迁移 `0019_event_outbox_and_silence_gate.sql`（独立 `event_metadata` 侧表 + `event_outbox`/`room_cooldown_state`/`gate_decision_log`、`REVOKE ALL FROM PUBLIC, companion_app` + `FORCE RLS`），完成统一四域事件模型/固定窗折叠与防抖（`max_wait=60s`）/白名单脱敏投影器，以及 `stay_silent` 三级漏斗（规则硬门控 + Fast/CAPA 空命题降级 + Strong 静态前缀改写与 `Reconsider`）。Codex `GPT-6.3 Astra High` 实现提交 `b785e945e1e5e0f9e38052a878baa7022b7edc06`（增量 `golangci-lint` `0 issues`），经异构 Antigravity `Gemini 4 Neon High` R3/High 只读复核签发 **`APPROVE WITH NOTES`**（0 阻塞项）；按 40 位 SHA `--no-ff` 集成 `9ce3711e80238afe6f83bf909005033c1d65db7d`，原生 PG17 **225 PASS / 0 SKIP**（详见 [状态页](../docs/status.md)），隔离任务树已按四道门回收，无在途 Worker。
  - **非阻塞 Backlog 备注**：① `cooldown.go` `Reserve` 补 `greatest(0, ...)` 与 `greatest(c.updated_at, excluded.updated_at)` 时钟回拨保护；② 接入 `internal/app` 时为 `Gate.Run` 加退避监管循环与 `event_outbox` `attempts` 上限转 `dead`；③ `outbox.go` `Listen` 补 `, ok` 类型断言并将 `event_metadata` 纳入 `42501` 测试；④ `M3-3` Shadow Mode 实测高流速直播间 `stale_context` 占比。
- **V4-M3-2 集成（2026-12-21，UTC+8）**：按 [M3 规格 §2](../docs/research/2026-12-21-v4-m3-silence-gate-and-procedural-lessons-spec.md) 新增纯 LF 迁移 `0020_procedural_lessons.sql`（`FORCE RLS` + `WithScopedTx` + `uq_lesson_scope_key_ver` 防存在性推断 + `idx_lessons_active_lookup` 无 HNSW），完成 `procedural_lessons` 两阶段准入/防投毒/三级冲突仲裁/私聊 fail-closed/近 5 次滑窗熔断/单条与批次单事务不可变版本链回滚，以及精确余弦检索与 Tier 0/1/2 Prompt Cache 动静分离（`SectionToolSchemas` 归入 Tier 1，真实 `app/tools.go` 跨渠道 Tier 0 字节 100% 一致）。Antigravity `Gemini 4 Neon High` 实现经异构 Codex `GPT-6.3 Astra Medium` 首审抓 2 P0 + 6 P1，两轮前向修复后按授权升档 `Codex GPT-6.3 Astra High` 终审确认 8 项全关闭并签发 **`APPROVE WITH NOTES @ 46fc4674447eb90aba2dd998f899a42ba0818db1`**（含 `MaxOpen=8` 真实多连接 PG17 并发发布/反馈/检索/回滚验证）→ `--no-ff` 集成 `42a9043830085e1bb99c6f7ee2e604523d51a1f1`，原生 PG17 **231 PASS / 0 SKIP**（详见 [状态页](../docs/status.md)），隔离任务树已按四道门回收，无在途 Worker。
- **V4-M3-3 集成与 PR #16 正式合入 `master`（2026-12-22，UTC+8 · M3 正式交付收口）**：按 [M3 规格 §3](../docs/research/2026-12-21-v4-m3-silence-gate-and-procedural-lessons-spec.md) 接通 `[silence_gate]` `shadow_mode` 配置与异步有界旁路/退避重启/真实 `PeerResolved`，并补齐零外部依赖、全中文网名、`inmem` + 原生 PG17 双跑的五维离线回归套件。Antigravity `Gemini 4 Neon Medium` 实现经异构 Codex `GPT-6.3 Astra Medium` 首审抓 4 条 P1（F1–F4），两轮前向修复后终审签发 **`APPROVE @ b2d0e21c3bec18e9dde66d8a29e9e3a6da27ecec`** → `--no-ff` 集成 `a4ea19cf3076fcc82cf9eb3700dbbaab447f2eed` + 全 M3 `golangci-lint` 清零 `20910bd8e0bb496f69f5ea81d8756ce7459f43b4`，原生 PG17 **239 PASS / 0 SKIP**（详见 [状态页](../docs/status.md)）。经 Owner 授权以 `--merge` 合入 `master @ 67d51a2df0d93983db9205b9e8bcbfa1358e97a1`（PR #16 HEAD `801bab8635a4c3aee2395396bf4be5c3fd538dad`），PR CI Run `50857527218` 与合并后 `master` CI Run `50858057842` 均一次性 **4/4 `SUCCESS`**；保留 `stage4/phase2b-integration` 分支，隔离任务树已按四道门回收，无在途 Worker。
- **V4-M3.5-1 集成（2026-12-22，UTC+8 · GP8 首单收口）**：按 [M3.5 规格书](../docs/research/2026-12-22-v4-m3-5-self-and-time-perception-spec.md) 新增纯 LF 迁移 `0021_self_perception_snapshots.sql`（`self_state_snapshot` 独立侧表 + `FORCE RLS`/`WithScopedTx` + `event_outbox` 双游标与存量回填），落地 `system` 四大生产者（心跳停机、渠道断连防抖与单周期合并、路由降级脱敏折叠、能力清单递增 Revision Diff）、`environment` 域时区 4 时段/跨日与不透明 ID 静默阶梯，以及 `SelfExperienceIngestor` 闭环（Write Filter / `shadowcog` 所有权隔离 / PD-20 / Tier 2 注入且 Tier 0/1 字节 100% 不变 / 零绕过 `stay_silent`）。Antigravity `Gemini 4 Neon High` 实现经异构 Codex `GPT-6.3 Astra Medium` 三轮严格只读复审收敛（关闭首审 7 P1 + 二审 4 P1 + 三审 1 交错竞态 P1）并签发 **`APPROVE @ 8746f06362f0c06d2b7ce6bffa4c3028b484caa8`** → `--no-ff` 集成 `fb805c954448260e18488033a22064fc1fdf0a10`，原生 PG17 **248 PASS / 0 SKIP**，增量 `golangci-lint v2.15.0` **`0 issues`**；隔离任务树 `wks_545160c5909d256a` 已按四道门回收，无在途 Worker。
- **V4-M3.5-2**（基线 7330d29dc92dee905a117bf7714c7bcfd6db91d3）Codex GPT-6.3 Astra Medium 实施及独立只读复核。首审发现重启绕过退避、发布与快照分离导致漏报。修复后 `APPROVE` 绑定 `25d4694de0cf502683280a7f715f924e7be3bd88`，按完整 SHA 以 `--no-ff` 集成至 `02791812f9fb3f71143192109350c3f86132579e`。
  - 合并后原生 PG17 共 249 通过、0 跳过（postgres 51、app 147、bilibili 6、inmem 45），含离线连续性端到端。Node 52 通过、0 跳过。gofmt、vet、全仓单测、core/runtime/trace 竞态、构建、架构与迁移检查通过。隐私 904 文件零命中。验证进程的 lint 步骤按里程碑口径运行 v2.15.0 `--new-from-rev=origin/master ./...`，0 issues。全仓历史 lint 债另计。
  - 请求前预存保守冷却，意外退出可能延长等待。既有直播采集器的 bootstrap 请求独立于 SelfPoller，限频仅适用于后者。生产配置选择、LiveFeed 注入与后台启动组合尚缺直接集成测试。
  - M3.5 后续由 PR #17 合入，M4 已获授权在独立集成分支推进。
- **V4-M3.6 集成（2026-12-26，UTC+8 · 陪伴感校准与主动沉默门控收口）**：基线 `3effa96ccd732c0a4422b751bd0d307e5421ee62`（`stage4/m4-growth`）。Antigravity `Gemini 4 Neon High` 在独立 Worktree（`task/v4-m3-6`，`wks_2f492630dc81383d`）实现四项陪伴感校准与主动模式受控装配；经异构 Codex `GPT-6.3 Astra Medium` 两轮审查收口 F1–F4/N1 并抓出 F5（承诺真实性校验）/F6（直播主动接话开关与水位门禁）；前向修复提交 `ba9182ea2820c7142379606595eda4ce7f2e302e` 经独立 `Gemini 4 Neon Medium` R2 增量复审签发 **`APPROVE WITH NOTES`**（0 阻塞项）→ 按已审 40 位 SHA `--no-ff` 集成至 `a3b00763b128304e13e1b4631f56a0b392dce9b6`。
  - 合并后原生 PG17 全量门禁 `verify.ps1 -WithPG -PgBackend local -BaseRef 3effa96ccd732c0a4422b751bd0d307e5421ee62` 退出码 `0`：四包 **257 PASS / 0 SKIP**（postgres 51、app 155 含 `TestOfflineContinuityPostgresEndToEnd=PASS`、bilibili 6、inmem 45）、Node 52/0、gofmt/vet/全仓单测与脚本内 race/构建/架构与 `0001..0021` 迁移全绿、隐私 `910 / 0 命中`、增量 `golangci-lint v2.15.0` `0 issues`。未验证 Docker 后端、远端 CI 或真实平台长期运行。
  - **非阻塞 Backlog 备注**：① N2 生成前限流按需后续排期；② `internal/app/v4_m3_6_f5_f6_regression_test.go`（579 行）后续若继续扩充用例再按主题拆分。隔离任务树已按四道门回收，无在途 Worker；未经主人明确授权不推送远端、不合并 `master`、不启动 `V4-M4-1`。

- **V4-M4-1 · 两阶段异步巩固、虚拟时钟与租约隔离** 基线 `b1007d2079d14980e04789b5cb200dedad760259`，Astra Medium 独立审查通过 `a61ac34bdbe48948aa970ff28502a122ffbd6e53`，集成 `652a279d2bde57211d87a1b2a842f47c7a189dae`。全仓门禁在 `447c78c6bd64b15ce6a1d43ddee1f3405b3ae500` 跑一次，app 恢复用例首轮失败，单例和剩余包复测通过。原生 PG17 累计 263 通过、0 跳过，Node 52 通过，隐私 926 文件、0 命中。终审仅调整 lint，脱敏测试、PG17 Growth 6 项与增量 lint（0 问题）通过。 合并后 Git 树与终审一致，认知和成长包回归通过。未验证生产运行。

- **V4-M4-2 · 分日 ACT-R、记忆分层、人格门控与回滚、经历输入和意图投影** 基线 `773edb332cc0ed0a860a2b9cd407b3c85bc94d29`，Astra Medium 独立审查通过 `54c58b22f2f625da56e040debcdc06e48ebdfc4a`，集成 `eb2e2ba374239c09ef59ae2893a60c2be798655f`。全仓门禁在 `e1f42bf9fb0bd0e2fc54a1305b65a702ccec65c5` 通过，原生 PG17 269 通过、0 跳过，Node 52 通过，隐私 941 文件、0 命中。终审仅调整作用域 switch，TestGrowthMemory 与增量 lint（0 问题）通过。 合并后 Git 树与终审一致，认知和成长包回归通过。未验证生产运行。

- **V4-M4-3 · 四区提示、六场景仿真和漂移回滚** 基线 `77d93254b356ab062d14cf9f4f9aba5f3e004947`，Astra Medium 独立复审批准 `d67738834a3e60c6cd228e3cbe847e5f7a544ec2`，集成 `bf28811a723136a823f2c7f9d6ee5872d3a99f88`。合并后文件树与终审一致，9 个受影响包定向回归通过。 原生 PG17 分段累计 279 通过、0 跳过。Node 52 通过，增量 lint 与隐私命中均为 0。门禁中断和补跑口径见 [状态页](../docs/status.md)。下一步为里程碑审阅，不自动合入主干。
