# RaiseMyFish · 全局路线图 Roadmap V3.1（Stage 4 Phase 1 已授权启动）

> **权威层级**：`L2 Active Roadmap`（2026-12-09 主人正式授权启动 **Stage 4 Phase 1**：采用 **`ARC-01` 优先 + 留骨层有限并行（初期 1 研究 + 1 工程）** 策略；不提前授权记忆架构正式替换、数据库迁移或生产环境变更）
> **更新日期**：2026-12-09 · **代码基线**：`master @ 86fc9f08279f606b2f881a3a4ad1e33406b1836f`（Stage 3 已合入 `master`；生产运行 `v2.0.3 LIVE`）
> **上层产品真源（必先阅读）**：[产品愿景与原则](../docs/product/vision-and-principles.md) · [产品决策与开放问题](../docs/product/decisions-and-open-questions.md)
> **配套控制面**：[Global Planner 双模式宪章与交接手册](global-planner-handoff.md) · [实时状态页](../docs/status.md) · [系统缺陷台账](engineering-foundation-backlog.md) · [日常 Bug 清单](bug-tracker.md)

---

## 一、现状核对与战略定位变更摘要

### 1.1 已验证基线与待确认边界

| 维度 | 当前状态 | 口径 | 依据 |
|---|---|---|---|
| **主干与稳定版** | `master` 位于 `b89c4cf680281acc6d829591d0272c396b06b99c`（PR #8 / Tag `v2.0.3`）；主人 2026-12-08 确认 **`v2.0.3 LIVE` 正在独立工作**（观察到 1 例 `BUG-001` 已登记） | `[已验证事实]` + `[主人确认]` | `git log`/`git tag`、主人反馈、[bug-tracker.md](bug-tracker.md) |
| **PR #8 远端 CI Run ID** | 仓内尚未回填 PR #8 的远端 CI Run ID | `[待补录]` | `docs/status.md` |
| **SQL 迁移基线** | `0001_baseline.sql` .. `0010_injection_history.sql`（10 份）；当前尚未为新认知层锁死具体存储结构或迁移编号 | `[已验证事实]` | `internal/adapters/postgres/schema/` |
| **已关闭历史缺陷** | `EF-04`、`EF-05`（`R2-1` / PR #7 `5c7d2f0d`）、`EF-15`（`R1-2/R2-4`）已关闭核销 | `[已验证事实]` | `docs/status.md`、[engineering-foundation-backlog.md](engineering-foundation-backlog.md) |
| **模型调度与能力边界** | 2026-12-12 主人正式批准 **`GPT-6.3 Astra` 模型调度政策**（经济档 `DSH Flash / Hydrogen`、轻量档 `GPT-6.2 Sol Low`、核心主力档 `GPT-6.3 Astra Medium`、深度推理档 `GPT-6.3 Astra High`、调剂与异构协作档 `Gemini 4 Neon`、受控升级档 `GPT-6.3 Astra 更高推理档位 / Gemini 4 Carbon`；`GPT-6.2 Astra` 移出现役池但保留历史记录；R3 审查不得机械降档至 Medium）；继承 `SR-01`/`Baseline v1`/`H-001`/`Growing` 样本，保留 DSH 未验证边界 | `[已验证事实]` + `[主人批准]` | `AGENTS.md` §4.1、[global-planner-handoff.md](global-planner-handoff.md#四模型调度规范2026-12-12-gpt-63-astra-主力模型池--受控升级档) |

### 1.2 从 V3 初稿到 V3.1 的核心战略校准（2026-12-08 协作共识）

1. **回归产品本质**：RaiseMyFish 是**为大模型驱动的独立人格主体（魔鱼）构建持续生活环境**——Go + 存储底座维护事实、时间、持久化、回执与约束，LLM 负责意义理解、情绪感受、兴趣观点、自主意图与反思决策。
2. **确立「留骨换脑」战略（`PD-06`）**：因独立稳定版已正常工作且开发/生产隔离，**架构设计从头思考，工程实施渐进替换（Strangler Fig）**。只优先修复新架构仍依赖的「留骨层」最小 P0 地基；旧 `memory`/`self` 缺陷标记为 `deferred_to_replacement` 纳入新架构回归约束（**不修旧实现 ≠ 关闭旧缺陷，也不等于忽略现役生产风险**——待新架构回归与旧生产记忆审计迁移完成后正式核销；若期间造成持续记忆损失、隐私风险或严重影响日常使用，允许随时重新升级为独立修复任务）。
3. **认知主线升级为「三时间尺度」候选架构原则**：
   - **L1 · 即时认知（秒级）**：低延迟互动与感知，且**日间互动必须可作为临时/可沉淀的短期记忆与事实源**；
   - **L2 · 后台反思（分钟～小时级，事件/状态驱动）**：离开对话窗口后持续思考、探索未解问题、形成新兴趣与想法、动态判断是否联系主人；
   - **L3 · 睡眠巩固（小时～跨日级，空闲/积累触发）**：不仅做摘要压缩，而是探索**经历整合、跨时空因果/情感关联、矛盾处理、偏好演化、自我反思、未完成意图延续、自传形成**七大巩固能力。
   - **防过度规划边界**：具体存储结构、检索机制与模型选型**留待下一轮专项架构研究决定，不在本阶段提前锁死**。
4. **`QQ-Lite` 适度并行（`PD-08`）**：在最小工程地基后，与新认知架构适度并行，作为日常真实体验「活人感」的验证窗口；但**不因叫 Lite 而降低安全底线**（正式开启自动回复前必须落实隐私隔离、发送防重、回执核验/保守 `unknown` 处理与异常恢复），随后在统一身份 `PersonEntity` 处与新认知合流。
5. **Web 面板三阶段 + 双视角推进（`PD-09`）**：① 阶段一与新认知同步建观测接口（API/CLI 优先）；② 阶段二可独立提前探索「生活视角（观察面）」与「工程视角（控制面）」交互设计稿与原型；③ 阶段三待核心领域模型稳定后再选型合适前端技术栈正式重构。
6. **模型成本与技术栈松绑（`PD-10` / `PD-11`）**：暂不拍脑袋设死日预算金额（保留分级路由、成本观测与熔断护栏，先测再定）；核心语言保持 Go，已于 2026-12-08 获主人批准解除 `AGENTS.md` 僵化技术栈死锁，保留单机轻运维与 `R2/R3` ADR/主人批准护栏。

---

## 二、旧缺陷「留骨层 vs 换脑层」治理切分表

> 对照 [engineering-foundation-backlog.md](engineering-foundation-backlog.md)。明确区分立即修、待换脑替换与按需治理，杜绝沉没浪费或虚假关闭。

| 分类 | 缺陷编号 | 核心问题 | 处置策略与核销条件 |
|---|---|---|---|
| **已关闭（历史核销）** | `EF-04`、`EF-05`、`EF-15` | 集成测试强转 panic / `trace` 丢 span / 首页状态过期 | 已于 `R1-2`/`R2-1`/`R2-4` 关闭，不再排期 |
| **留骨层 · 优先修复（最小工程地基）** | **`EF-09`** | 内部离线原因进入普通私聊上下文（`PD-05` 已裁决仅主人及控制面可见） | **P0 优先修（R3）**；顺带复核 `web/actions_enrich.go:221`（SA9003） |
| **留骨层 · 优先修复（最小工程地基）** | **`EF-02`** | 持久任务租约到期无法接管与代次校验缺失 | **P0 优先修（R3）**；未来 L2 后台反思与 L3 睡眠巩固任务均依赖 `jobs` 可靠接管 |
| **留骨层 · 优先修复（最小工程地基）** | **`EF-08` + `EF-16`** | 投递尝试与已确认动作事件静默缺账 + 重复事件构建代码 | **P0 优先修（R3）**；守护「已验证回执才算真实经历」底线 |
| **留骨层 · 优先修复（最小工程地基）** | **`EF-01` + `EF-06`** | 场景提交早于自我/关系投影 + 关系查询回退行污染全局写目标 | **P0 优先修（R3）**；确保事件到投影的一致性与跨线程隔离 |
| **换脑层 · `deferred_to_replacement`** | **`R2-F1`**、`EF-03`、`EF-07`、`R2-F3` | 主人记忆提炼跳过 / 旧提炼尾页停滞 / 旧 `Sweep` 并发覆盖 / 旧 `HybridScore` 忽略 `Strength` | **不投入大精力修旧实现，也不提前关闭，亦不忽略现役生产风险！** 保持 `deferred_to_replacement` 状态并转为新架构强制回归约束，待新系统通过对应回归并完成旧生产记忆审计迁移切换后核销；**若相关缺陷造成持续记忆损失、隐私风险或严重影响日常使用，允许重新升级为独立修复任务** |
| **换脑层 · 归口新认知架构** | `EF-11`、`EF-14`、`R2-F2`、`R2-F4`、`R2-F5` | 共享自述规则 / 成长证据可信度 / 关系非熟悉度零写入+统一身份 / 看播 2h 断联 / 内部生活动作与主动门控 | 纳入新认知架构专项研究与渐进实施阶段统筹解决（其中 `PersonEntity` 身份语义、关系边界与记忆关联契约提前纳入 `ARC-01` 前置设计） |
| **随重构消化 / 按需观测** | `EF-10`、`EF-12`、`EF-13`、`EF-17`、`EF-18` | 重试快照版本化 / 路由成本对照 / 容量留存 / 真实长窗验收 / 63 条历史 lint 债 | **`EF-10` 须在 `ARC-01` 中重新评估其对认知回放与归因验证的影响**（若阻塞对照基线归因则前置修复）；`EF-18` 由 CI 棘轮守住新增 0，随重构自然消化后切回强门禁；`EF-12/13/17` 随观测体系按需推进 |
| **日常零碎缺陷（独立台账）** | `BUG-001` 等 | 生产回复异常截断等日常偶发问题 | 归口 [plans/bug-tracker.md](bug-tracker.md) 持续观察与分级，不强行并入 `EF-*` |

---

## 三、全局演进主线与宏观依赖 DAG

> 本 DAG 聚焦**宏观阶段与战略依赖**；具体新记忆表结构、检索机制、情绪/动机/成长算法与模型选型须经 **认知架构专项研究（`ARC-01`）** 论证后再展开细粒度任务卡。

```mermaid
flowchart TD
    subgraph S3["Stage 3 · 控制面收口与基础换代验收（已完成本地集成）"]
        R3_1["R3-1: AGENTS.md 技术栈修订 + 产品知识层 + 双模式 Global Planner + Roadmap V3.1<br/>(Codex R2/Medium APPROVE f3664785 → stage3/integration e903e435 + Gen-1→Gen-2 基础换代 PASS)"]
        GATE0["待主人另行正式授权启动 Stage 4 Phase 1（当前由 Gen-2 待命）"]
        R3_1 --> GATE0
    end

    subgraph S4A["Phase 1 · 留骨层最小地基 + 认知架构专项研究（可并行）"]
        BONE1["EF-09: 隐私与受众隔离 (P0/R3)"]
        BONE2["EF-02: Jobs 租约接管与代次 (P0/R3)"]
        BONE3["EF-01+06: 事件投影与关系写一致性 (P0/R3)"]
        BONE4["EF-08+16: 动作回执补账与统一映射 (P0/R3)"]
        ARC1["ARC-01: 专项架构研究——三时间尺度经历、长期记忆与睡眠巩固<br/>(继承 CE-01/personaeval/EXP-1~6 + 前置 PersonEntity 契约 + 重评 EF-10 + 旧记忆过渡)"]
    end

    subgraph S4B["Phase 2 · 并行两翼：新记忆渐进落地 ∥ QQ-Lite（守安全底线）"]
        MEM1["COG-MEM: 新经历与长期记忆内核渐进替换<br/>(L1 日间短期事实源 + L2/L3 睡眠巩固骨架 + 认知观测 API)"]
        QQLITE["QQ-Lite: OneBot WS/消息段/识图 + 面板三态开关<br/>+ 策略/隐私隔离/防重与回执核验 + 异常恢复"]
        WEB2["WEB-P2: 可选并行——探索生活视角/工程视角交互设计稿与原型"]
    end

    subgraph S4C["Phase 3 · 身份合流与活人感扩展（情绪 / 自主生活 / 成长）"]
        IDENT["PersonEntity: B站 ↔ QQ 跨通道统一身份与关系正式实施"]
        VAL1["双轨验收: 工程回归（核销 deferred 项）+ 日常 QQ/B站 体验反馈"]
        ARC2["ARC-02: 专项研究——经历驱动情绪、自主生活循环与可追溯成长"]
        COG2["COG-LIFE: 情绪 → 后台自主生活与动态主动交流 → 人格成长闭环"]
    end

    subgraph S4D["Phase 4 · 完整 Web 重构与长期稳态治理"]
        WEB3["WEB-P3: 领域模型稳定后选用合适前端栈重构生活/工程双视角 WebUI"]
        OPS["长窗观测与稳态收口: 模型成本定标、EF-18 清零恢复强门禁、包治理"]
    end

    GATE0 --> BONE1 & BONE2 & BONE3 & ARC1
    BONE3 --> BONE4
    BONE1 & BONE2 & BONE4 --> QQLITE
    BONE1 & BONE2 & BONE4 & ARC1 --> MEM1
    ARC1 -.->|"可选输入"| WEB2
    MEM1 & QQLITE --> IDENT --> VAL1
    VAL1 --> ARC2 --> COG2
    COG2 --> WEB3
    WEB2 -.->|"可选原型输入（非强阻塞）"| WEB3
    COG2 --> OPS
```

---

## 四、关键轨道边界说明

### 4.1 轨道一：留骨层最小工程地基（Phase 1）
- 仅包含 `EF-09`、`EF-02`、`EF-01+06`、`EF-08+16` 四组任务（预留 `0011` / `0012` 等必要增量迁移，由 Planner 派单前按最终方案分配）。
- 目标：确保新认知系统与 `QQ-Lite` 长在**隐私无洞、后台任务不卡死、回执不丢账、投影不损坏**的硬骨头上。

### 4.2 轨道二：新认知架构专项研究与渐进替换（第一主线）
- **先研究，后编码（`ARC-01`）**：聚焦「长期记忆与经历系统 + 三时间尺度（L1 即时含日间临时短期事实源 / L2 后台反思 / L3 七维睡眠巩固）」，必须满足四项硬要求：
  1. **充分继承 R1/R2 历史研究资产**：特别是 **`CE-01`、反事实/消融评测、`personaeval` 与 `EXP-1`～`EXP-6`**；具体实验可随新架构调整，但**绝不丢失对照基线与可证伪的评价体系**；
  2. **前置 `PersonEntity` 契约设计**：虽然 `PersonEntity` 在 Phase 3 正式实施，但其**身份语义、关系边界与记忆关联契约**须纳入 `ARC-01` 前置设计，防止 Phase 2 新记忆内核落地后重复返工；
  3. **重新评估 `EF-10` 影响**：评估重试上下文快照版本化对认知回放及归因验证的影响，如阻塞对照基线归因则提前排入优先修复；
  4. **评估存储/检索/模型与旧生产记忆过渡**：不提前锁死存储结构或模型，并制定旧生产记忆安全审计与过渡方案（严禁凭元数据粗暴淘汰真实记忆，严禁开发模拟数据回流生产）。
- **渐进替换（Strangler Fig）**：新系统通过影子/双写/回归验证并完成体验验收后，再逐步取代旧 `memory`/`self`，同步核销 `R2-F1`、`EF-03`、`EF-07`、`R2-F3` 四项 `deferred_to_replacement` 缺陷（若过渡期间上述旧缺陷触发生产高风险升级条件，则另立独立修复任务）。
- **接续演进（`ARC-02` → `COG-LIFE`）**：在经历与记忆底座站稳后，依次推进「经历驱动情绪 → 后台自主生活与动态主动关系 → 可追溯人格成长闭环」。

### 4.3 轨道三：`QQ-Lite` 适度并行（日常体验验证窗口）
- 基于现役 [internal/adapters/qq/onebot.go](../internal/adapters/qq/onebot.go) 的 6 项源码缺口审计：
  - `QQ-Lite` 覆盖：OneBot 11 WS 连接/心跳/断线重连与补拉策略、消息数组段与图片识图、Web 面板三态开关（`ManagedChannels` 纳入 `ChannelQQ`）、区分 QQ 群/私 `EventScope` 与独立审批策略、**发送防重、回执核验（或明确的保守 `unknown` 降级）与异常恢复**；
  - 跨通道身份统一（`PersonEntity`）与新记忆/关系模型合流落地，避免给旧记忆模型写一次性胶水；
  - 真实协议端联调仍须主人提供隔离测试账号授权。

### 4.4 轨道四：Web 控制与观察面板（三阶段 + 双视角）
- **第一阶段（与新认知同步）**：优先建立经历、记忆、情绪、后台反思、睡眠巩固与模型成本的**可观测接口（API / CLI 优先）**，暂不追求 UI 美观；
- **第二阶段（可选并行探索，不绑后端、不阻塞 Phase 4）**：围绕「生活视角（观察面）」与「工程视角（控制面）」独立讨论信息架构、视觉语言与原型设计；
- **第三阶段（领域模型稳定后）**：结合松绑后的技术栈政策选择合适前端技术栈，实现完整产品界面与控制能力（如已完成 `WEB-P2` 原型则作为可选设计输入吸收，未完成时在 Phase 4 内一并设计）。

### 4.5 护航轨道：模型调度能力边界与不可达包
- **模型分层与能力边界**：2026-12-12 已获主人正式批准 **`GPT-6.3 Astra` 核心主力模型池政策**（经济档 `DSH Flash / Hydrogen`、轻量档 `GPT-6.2 Sol Low`、核心主力档 `GPT-6.3 Astra Medium`、深度推理档 `GPT-6.3 Astra High`、调剂与异构协作档 `Gemini 4 Neon`、受控升级档 `GPT-6.3 Astra 更高推理档位 / Gemini 4 Carbon`；详见 [global-planner-handoff.md §四](global-planner-handoff.md#四模型调度规范2026-12-12-gpt-63-astra-主力模型池--受控升级档)），严格遵守 R3 审查不降档、DSH 未验证边界、Hydrogen 共享 Gemini 池与 15%/10% 预留红线。
- **不可达 Go 包（`trace` / `gift` / `skills`）**：列为 `OQ-05`，不阻塞核心主线，待合适节点顺手确认去留。

---

## 五、Global Planner 主任务台账（Master Task Ledger）

> Stage 4 Phase 1 已于 2026-12-09 获主人正式授权启动，初期严格控制为 **1 条研究任务（`ARC-01`）+ 1 条留骨层工程任务（`EF-09`）** 有限并行；其余 Phase 1 工程任务保持 `queued` 待接力，Phase 2–4 保持 `proposed`（重大架构替换与数据库迁移仍须主人审批）。

| Task ID | 阶段 / 轨道 | Owner / 范围摘要 | Dependencies | Risk | Status | Execution / Reviewer 原则 |
|---|---|---|---|---|---|---|
| `R3-1` | Stage 3 · 控制面 | `AGENTS.md`, `.agents/skills/rmf-{planner,reviewer}/SKILL.md`, `README.md`, `docs/governance/harness-playbook.md`, `docs/product/*`, `plans/{roadmap,global-planner-handoff,bug-tracker,README,engineering-foundation-backlog,stage-2.5-stable-release}.md`, `docs/{status,00-index}.md` | PR #8 (`b89c4cf6`) | R2 | `integrated`（Reviewed SHA `f36647852b038ab9cff9f71582e4937297ea2931` Codex `R2/Medium` `APPROVE`；已合入 `master @ 86fc9f08`；Gen-1 → Gen-2 无在途 Worker 主动换代基础验收 PASS） | Antigravity / Gemini 4 Neon / High → Codex GPT-6.2 Sol 独立审查（最终定向复审 `R2/Medium` `APPROVE`）；当前有效控制者 `Global Planner 2`（`3115d430-5e9c-4db6-b4ad-b9cf87bf6d6b`） |
| `ARC-01` | Phase 1 · 认知深研（已批准定稿收口） | `stage4/arc-01-memory-first`（`rmf-arc01-research`）；2026-12-10 主人正式批准 Memory-first 方向、`PersonEntity` 前置设计与 PG17 单库主存储选型；S4 ADR（`docs/research/arc-01-s4-adr-and-closure.md`）已补齐 7 项边界约束定稿，不再追加离线实验；原则认可后续顺序 `EF-10 → EF-01+06 → EF-08+16 → Phase 2`（各批仍须单独授权） | 24 条 Holdout 一次性验证完成 + 主人批准 S4 ADR 定稿 | R2 | `integrated`（研究正式收口定稿，全 Worker 归档静止，今晚硬阻塞不再启动新任务） | DSH Flash 零返工实现 + Planner 独立审查、PG17 实测、统计分析与 S4 ADR 定稿（零 Gemini/Codex Worker 消耗） |
| `EF-09` | Phase 1 · 留骨层（已完成本地集成） | `stage4/ef-09-privacy`（已四道门归档）；四层离线原因隐私隔离（SQL/Repository 查询层 + Provider + 工具 + Compiler 兜底）+ 清理 `web/actions_enrich.go:221`（`SA9003`） | Stage 4 Phase 1 授权（已获批） | R3 | `archived`（Reviewed SHA `3ffc5ff7d8fbfae2d4f677a9881ba7708ba0f746` 独立 `R3/High` `APPROVE`；本地集成 `stage4/integration @ ec9b2a8aa53cb03ae096d16e116234257bcee9d0` 全量原生 PG17 回归 PASS） | Antigravity / Gemini 4 Neon / Medium → 独立 Gemini 4 Neon / High 审查 `APPROVE`（遵循 2026-12-09 暂停 GPT 临时覆盖） |
| `EF-02` | Phase 1 · 留骨层（已完成本地集成） | `stage4/ef-02-jobs-lease`（已四道门归档）；`runtime/jobs/*`、`adapters/postgres/jobs.go`、`adapters/inmem/jobs.go`、迁移 `0011_jobs_lease_generation.sql`（过期租约接管、原子代次校验、慢任务续租、死信错误传播） | `EF-09` 收口后接力 | R3 | `archived`（Reviewed SHA `bd3d4df2f6ccc21d31b13f0c7743156f071d4eea` 独立 `R3/High` `APPROVE`；本地集成 `stage4/integration @ 5c5eaca10bed986fe39d85788a4edd54173a9cbe` 全量原生 PG17 回归 PASS） | Antigravity / Gemini 4 Neon / Medium → 独立 Gemini 4 Neon / High 审查 `APPROVE`（遵循暂停 GPT 覆盖） |
| `EF-01+06` | Phase 1 · 留骨层（已完成本地集成） | `stage4/ef-01-06-projection`（已四道门归档）；`runtime/room/{actor,room,warm}.go`、`adapters/{inmem,postgres}/projection*`、`adapters/{inmem,postgres}/{self,scenes,events,memory}.go`、`app/{app,continuity,inbound_repair,memory_extract}.go`、`contracts/event.md`（单事务原子投影、分页续接与重试预热、超窗缺账受控补录、`HistoryOnly` 账本门控、关系回退只读与精确写入隔离，复用 `0001..0011` 零新增迁移） | 2026-12-10 批次授权 | R3 | `archived`（Reviewed SHA `c1abcc2dbf53f1c9c8b0bc30d9a4efc490610213` 独立 Codex `R3/High` `APPROVE`；本地集成 `stage4/integration @ 0ee1cf63ef9de7c5164cff70d6ed4746272d852c` 全量回归 PASS） | Codex `GPT-6.2 Sol` Medium 实现 → 独立 Codex `GPT-6.2 Sol` High 审查 `APPROVE`（保护紧缺 Gemini 额度池） |
| `EF-08+16` | Phase 1 · 留骨层（已完成本地集成） | `stage4/ef-08-16-receipts`（已四道门归档）；`core/action/{action,acked_event}.go`、`adapters/{inmem,postgres}/action*`、`app/{action_recovery,app,channels}.go`、`runtime/worker/worker.go`、`operator/operator.go`、`web/server.go`、`contracts/{event,sender}.md`（独立无取消超时保全已验证回执、`(created_at, id)` 游标跨页恢复、启动补账绝不重发、三条路径统一 `AckedEvent` 映射与受众隔离，复用 `0001..0011` 零新增迁移） | `EF-01+06` | R3 | `archived`（Reviewed SHA `76c37819d23d3c5b2408de05eb908494de215411` 独立 Codex `R3/High` `APPROVE`；本地集成 `stage4/integration @ 19c407768d931416d87c2de45bbdb1c990346061` 全量回归 PASS） | Codex `GPT-6.2 Sol` Medium 实现 → 独立 Codex `GPT-6.2 Sol` High 审查 `APPROVE`（保护紧缺 Gemini 额度池） |
| `EF-10` | Phase 1 · 留骨层（已完成本地集成） | `stage4/ef-10-snapshot-versioning`（已四道门归档）；`runtime/worker/worker.go`、`core/context/context.go`、`adapters/{inmem,postgres}/contexts*`、`operator/operator.go`、`contracts/brain.md`（随机无碰撞快照 ID、重复冲突 `ErrSnapshotExists`、初编/终编保存失败禁发且耗尽落库末次失败码、Explain 精确匹配与历史只读兼容） | 2026-12-10 批次授权 | R2 | `archived`（Reviewed SHA `d4f1c9b4fe5a4d9c5a9f08cedf52ec148a366010` 独立 Codex `R2/Medium` `APPROVE`；本地集成 `stage4/integration @ 9a399f95a92103fec614a9335a8aecfb3088e2b7` 全量回归 PASS） | Codex `GPT-6.2 Sol` Medium 实现 → 独立 Codex `GPT-6.2 Sol` Medium 审查 `APPROVE`（保护紧缺 Gemini 额度池） |
| `P2A-1` | Phase 2A · COG-MEM 领域底座（已完成本地集成） | `stage4/p2a-1-cog-domain`（已四道门归档）；`core/{person,cognition}/*`、`adapters/inmem/{person,cognition}*`、`contracts/{person,cognition,README}.md`（身份绑定/解绑/误合并拆分、三重门控、双层真实性、部分证据失效立即阻断旧正文+受治理不可覆盖、墓碑防复活与可信治理主体校验、可复用契约测试套件；明确仅覆盖新认知影子架构） | 2026-12-13 批次授权 | R2 | `archived`（Reviewed SHA `80852caa53177b94a8e79880e82f305e38ce78ef` 独立 `GPT-6.3 Astra Medium` Round 3 `APPROVE`；本地集成 `stage4/phase2-integration @ 558dd4a937c60fd880081a6a05fcd2ddeaa70d5b` 全量回归 PASS） | Codex `GPT-6.3 Astra Medium` 实现 + 独立 `GPT-6.3 Astra Medium` 审查（实测：总耗时 ~26min，首审 3 P1 经 2 轮极速收敛关闭，全门禁 PASS；同期账户级额度净变化 Codex 5h +30%/周 +5%、Gemini 5h +10.48%/周 +1.87%，含潜在并行会话影响，不直接单归因本批） |
| `P2A-2` | Phase 2A · PG17 迁移 `0012` 与影子仓储（已完成本地集成） | `stage4/p2a-2-pg-shadow`（已四道门归档）；`schema/0012_cognition_shadow.sql`、`adapters/postgres/{person_shadow,cognition_shadow,cognition_watermark,cognition_vector*}.go`、`adapters/inmem/{cognition.go,postgres_contract_test.go}`、`core/cognition/{store,types}.go`、`contracts/cognition.md`（零改旧表、事务级 advisory lock 串行防复活、SQL 查询层受众隔离、同事务删除传播与回滚、`WatermarkStore` 单调持久化与只读缺口对账、向量三重防线、双后端共享契约与显式同步点多连接并发；明确仅覆盖影子仓储） | `P2A-1` + 2026-12-14 恢复授权 | R3 | `archived`（Reviewed SHA `b7873946d0545db87013dd921e3c04e342c1fb4e` 异构 `Gemini 4 Neon High` Round 2 `APPROVE`；本地集成 `stage4/phase2-integration @ c1345b30c5897250d9d0ac3769421af836ef59e8` 原生 PG17 全量回归 PASS） | Codex `GPT-6.3 Astra Medium` 实现 + 异构 `Gemini 4 Neon High` 审查（实测：总耗时 ~44min，首审 2 P1 经 1 轮 6min 收敛关闭；同期账户级净变化 Codex 5h +26%/周 +4%、Gemini 5h +18.26%/周 +5.24%，含潜在并行会话影响，不直接单归因本批） |
| `P2A-3` | Phase 2A · 影子消费、安全水位与 M1 观测（已完成本地集成） | `stage4/p2a-3-shadow-consumer`（已四道门归档）；`runtime/shadowcog/*`、`adapters/postgres/cognition_barrier.go`、`config/{config,shadow_test}.go`、`app/{app,ctl,shadow_cognition_test}.go`、`web/{pages,shadow_test}.go`、`scripts/harness/verify.ps1`、`.github/workflows/ci.yml`、`contracts/cognition.md`（PG17 `x_fence` 64 位安全水位证明、B1–B5 补强、超批 120 条分页与 5 崩溃点、死信不跨越与独立 POST 审计重试、M1 只读去重对照与五面隐私、`MaxOpen=4` 共享 DB 隔离、补齐 `verify.ps1` 8d 与 CI `inmem` 门禁；默认关闭零侵入现役） | `P2A-2` + 2026-12-14 授权 | R3 | `archived`（Reviewed SHA `d0518ac8b294df5ba9a26707413572f6ecef5bce` 异构 `Gemini 4 Neon High` Round 2 `APPROVE`；本地集成 `stage4/phase2-integration @ a08158ae1ca1cd9a3ea9816d623a3ab91c6602fa` 原生 PG17 165/0 全量回归 PASS） | Codex `GPT-6.3 Astra Medium` 实现 + 异构 `Gemini 4 Neon High` 审查（实测：总耗时 ~48min，首审 1 P1 时钟源混用经 1 轮 4min 收敛关闭；同期账户级净变化 Codex 5h +37%/周 +5%、Gemini 5h +22.97%/周 +6.24%，含潜在并行会话影响，不直接单归因本批） |
| `QQ-Lite` | Phase 2 · 适度并行 | `adapters/qq/*`、`core/channel/mode.go`、`app/{channel_modes,continuity}.go`、`core/{action,policy}/*`、`internal/web/*`（不降安全底线） | Phase 1 留骨层 | R2/R3 | `proposed` | `GPT-6.3 Astra Medium/High` + 独立 Reviewer（R3 保持 `High`） |
| `COG-MEM` | Phase 2 · 核心换脑 | 新经历与长期记忆内核渐进替换 + 阶段一认知观测 API/CLI | Phase 1 + `ARC-01` 定稿 | R3 | `proposed` | 经 `ARC-01` 拆分具体任务卡 |
| `PersonEntity` | Phase 3 · 身份合流 | 跨通道统一身份与关系实体正式实施（契约已于 `ARC-01` 前置定义） | `COG-MEM` + `QQ-Lite` | R3 | `proposed` | 遵循 `ARC-01` 前置契约实施 |
| `ARC-02` / `COG-LIFE` | Phase 3 · 认知扩展 | 经历驱动情绪 → 后台自主生活与动态主动关系 → 可追溯成长闭环 | `PersonEntity` + 双轨验收 | R3 | `proposed` | 先专项研究后渐进实施 |
| `WEB-P2`（可选） / `WEB-P3` | Phase 2–4 · Web 重构 | `WEB-P2` 可选并行原型探索（非强阻塞）→ `WEB-P3` 领域模型稳定后正式前端重构 | `ARC-01`（可选）/ 领域模型稳定 | R2 | `proposed` | 视觉原型先经协作评审 |

---

## 六、2026-12-08 主人确认记录与进入 Phase 1 前置门

1. **已批准事项（2026-12-08 主人确认）**：
   - 认可 Roadmap V3.1 战略方向与认识边界声明；
   - 3 条补充产品原则正式转正（见 [vision-and-principles.md §4.1](../docs/product/vision-and-principles.md#41-已确认产品原则)）；
   - `AGENTS.md` 技术栈演进原则与护栏修订获准按 `R2` 流程落盘并接受独立审查。
2. **严格执行边界**：
   - `R3-1` 已获独立 Codex `R2/Medium` 审查 `APPROVE`（`f36647852b038ab9cff9f71582e4937297ea2931`）并完成本地 `--no-ff` 集成（`stage3/integration @ e903e435e65db20d6ed04bda933b7945f161c1d9`），且已完成 Gen-1 → Gen-2 无在途 Worker 主动换代基础验收 PASS（复杂在途接管闭环尚待实际开发期验证）；
   - **Stage 4 Phase 1 不提前启动，须由主人另行正式授权**；当前由 Gen-2 Global Planner（`3115d430-5e9c-4db6-b4ad-b9cf87bf6d6b`）待命，严禁擅自 `git push` 或合并 `master`。
