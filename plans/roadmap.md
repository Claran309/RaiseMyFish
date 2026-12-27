# RaiseMyFish · 全局路线图 Roadmap V4.0（Roadmap Rebaseline）

> **M4 及后续设计与验收** · [愿景锚点](../docs/research/2026-12-22-rmf-vision-calibration-and-backlog.md) · [四条防线与 BL-01–BL-05 索引](idea-backlog.md#愿景校准与待办索引)
>
> **权威层级**：`L2 Active Roadmap`（2026-12-19 主人正式批准结束 Stage 4 研究周期并重构为 **Roadmap V4.0**；依据 `PD-17`～`PD-23`）
> **更新日期** 2026-12-27 · M3.6 与 M4 已由 PR #18 合入。V4-M4.5 在 `stage4/m4-5-growth-llm-wiring` 完成本地验收，待确认建 PR。M5 仍待单独授权。
> **上层产品真源（必先阅读）**：[产品愿景与原则](../docs/product/vision-and-principles.md) · [产品决策与开放问题](../docs/product/decisions-and-open-questions.md)
> **配套控制面**：[Global Planner 双模式宪章与交接手册](global-planner-handoff.md) · [实时状态页](../docs/status.md) · [系统缺陷台账](engineering-foundation-backlog.md) · [日常 Bug 清单](bug-tracker.md) · [想法收件箱](idea-backlog.md)

---

## 一、原路线复盘与 Rebaseline 根本诊断（2026-12-19）

### 1.1 已被实证证伪的旧假设 `[已证实事实]`

1. **「离线自由文本摘要（`l2-v3`）能提升检索与回复质量」已被证伪**：
   - R4 实证（7 轨迹 / 114 步 / B320）：分段模式下 `l2-v3`（G1 `1.6899`）相对纯原文（G0 `1.7706`）净收益为 **`-0.08063`**（0 胜 / 1 平 / 6 负，`p = 0.03125`，bootstrap 95% CI `[-0.12013, -0.04329]`）；全篇拼接反而比纯原文分段低 `-0.16234`。
   - 114 步逐项拆解中，即便双方都保留原文的 94 步，G1 仍净损 `-0.05790`；T3 人工复核（25 条可判样本）显示任务完成度 `G0 14 vs G1 12`，且自由文本摘要引入语义篡改与关键责任词丢失（如 `L141` “希望”被改写为“要求”，`L207` 丢失“负责操作”）。
   - T1 预算修补仅改变 1 步（L59），理论收益上界仍为负（`-0.05682`）；T2 证实 4 条缺词步最小需求 `333–361 > 320`。
2. **「靠被动预拼接（MemoryBrief）就能支撑长期陪伴认知」已被证伪**：
   - `ARC-01` Holdout（24 轨迹 / 120 探针，`deepseek-flash`）：`M1` 仅将综合分从 `0.467` 抬升至 `0.567`（仍远低于全上下文上界 `B1 0.817`），且**错误记忆诱饵易感率高达 `0.875`**（对比 `B1 0.250`）。
3. **现役核心链路存在直接削弱体验的底层工程缺陷（源码核验 `@ 67d05175`）**：
   - `internal/adapters/postgres/memory.go`：`COALESCE(embedding, array_fill(0, ARRAY[1024])::vector) <=> ?::vector` 在 NULL 向量上触发 PG `NaN`；`to_tsvector('simple', content)` 对无空格中文分词失效；`ORDER BY text_score DESC, vector_score DESC` 让 `ILIKE` 压制向量相关性。
   - `internal/core/memory/brief.go`：盲目追加最近 3 条 `LatestSummaries`，仅按 `Authority.Rank()` 排序并硬截断至 8 条，且丢失时间戳与说话人。
   - `internal/app/tools.go`：`history_search` 仅扫描当前线程最近 80 条做 `strings.Contains` 且丢时间戳；`memory_search` 传入 `Embedding: nil`；`toolruntime.Tool.MaxRunes` 默认 `500`。
   - `internal/core/context/{context,renderer}.go`：动态 `Self(20)`/`Scene(30)` 紧跟 `Persona(10)` 破坏 Prompt Cache 静态前缀；`Tools(90)`/`Policy(100)` 优先级最低、预算不足时最先被裁。
4. **产品核心长期被记忆研究阻塞**：
   - 人格包 `dafeiyu@v1` 历史 `personaeval` 基线仅为 **`15/35 = 42.9%`**（目标 `≥ 90%`）；`internal/core/self/growth.go` 的 `DefaultGrowthGate` 零生产调用方且无下游消费；`QQ-Lite` 真实陪伴体验窗口长期滞后。

### 1.2 战略裁决（`PD-18`～`PD-23`）

- **正式结束 Stage 4 Phase 2B**：冻结 `l2-v3` 自由文本摘要巩固，**保持现有 Holdout 冻结不解冻**。
- **工程服务于产品**：从「记忆研究阻塞一切」切换为「**人格立根 + 主动检索 + 双时态状态/承诺 + 真实交互验证 + 三速可控成长**」的能力里程碑主线。
- **生产暂缓解耦（`PD-22`）**：当前阶段不管生产环境（`v2.0.3 LIVE`），集中精力在开发/影子环境打出可感知的陪伴能力跃迁。

---

## 二、Roadmap V4.0 核心设计哲学与治理约束

1. **产品目标优先**：衡量每个阶段的唯一标准是魔鱼是否变得**更像一个稳定、有边界、记得准、懂分寸、能成长的长期陪伴者**，而非架构复杂度。
2. **复用优先、单机轻运维**：完整继承 Stage 4 Phase 1 留骨层（`EF-09/02/10/01+06/08+16`）与 Phase 2A `0012` PG17 影子地基；坚持 **Go + PG17（`pgvector` + `pg_trgm`）** 单机架构，明确**不引入 Neo4j、Redis 或外部图数据库**。
3. **六层解耦人格与三速演化（`PD-21`）**：
   - **L0 不可变核心宪法**（慢/只读，LLM 永不可改）→ **L1 初始人格包**（`personas/dafeiyu/`，M0 优先达标）→ **L2 动态情境状态** → **L3 关系特定适配** → **L4 可逆行为经验课**（快，`procedural_lessons`）→ **L5 受控长期成长**（中，`GrowthService`，多日多证据门控）。
4. **反谄媚与精修版反回声室（`PD-19` / `PD-20`）**：
   - **外部反馈 ≠ 奖励信号**：用户赞扬/施压仅作观察输入，所有行为经验与成长提案必经 L0 价值一致性过滤；
   - **精修版反回声室**：允许经回执验证的自主选择与行动结果进入经历事实，严禁未验证的自我叙述、反思文本与自由文本摘要回流为权威事实。
5. **个人项目资源治理硬约束**：
   - Codex 5h 与 1wk 额度窗口强制保留 **`≥ 1%` 硬性余量**（并遵守既有 15% 预留 / 10% 个人保护红线）；同时在途执行 Worker 不超过 **2 个**；
   - 不盲目使用最高推理档位；R3 审查严禁机械降档至 Medium；遵循最小充分修复（`PD-16`）与可错性原则（`PD-17`）；
   - 每项认知/成长能力必须具备**可证伪验收条件、停止条件与回滚退出机制**。

---

## 三、现有模块保留 / 修改 / 冻结 / 废弃清单

| 模块 / 资产 | 处置决策 | 说明与依据 |
|---|---|---|
| Stage 4 Phase 1 留骨层（`EF-09`/`02`/`10`/`01+06`/`08+16`、`0011`） | **保留继承** | 隐私四层隔离、Jobs 租约代次、单事务投影、动作回执补账、快照版本化均已验证 |
| `0012_cognition_shadow.sql` 与 `P2A-1/2/3` 影子底座 | **保留并激活** | 已有 `person_entity`、`person_relationship`、`cog_experience`、`cog_evidence_link`、`cog_redaction_tombstone`、`cog_shadow_watermark` 与 `x_fence` |
| `internal/personaeval` | **保留并扩展** | 离线人格评测引擎，M0 补充反谄媚与跨通道用例，作为所有 Prompt/模型变更必过门禁 |
| `internal/adapters/postgres/memory.go`、`internal/core/memory/brief.go` | **立即修改（M0）** | 修复零向量 `NaN`、中文检索、RRF 排序、丢失时间戳/说话人与盲注摘要问题 |
| `internal/core/context/{context,renderer}.go` | **立即修改（M0）** | 固定静态前缀以恢复 Prompt Cache 命中率；修正 `Tools`/`Policy` 裁剪优先级 |
| `internal/app/tools.go`、`internal/runtime/toolruntime` | **修改升级（M1）** | 淘汰 80 条 `strings.Contains` 玩具检索，替换为 4 个 PG17 主动检索工具并放宽合理证据预算 |
| `personas/dafeiyu/`（L0/L1 人格资产） | **重点重构（M0）** | 拆分不可变 `constitution.md` 与 `soul/rules/samples/context`，将 `personaeval` 从 `42.9%` 抬升至 `≥ 90%` |
| `internal/core/self/growth.go` | **保留骨架、M4 接线** | 保留 `DefaultGrowthGate` 门控思想，M4 接入精修版反回声室、价值过滤与下游生效/回滚链路 |
| `l2-v3` 自由文本摘要巩固（`consolidation_openai.go`、`0013`–`0014` 中仅服务自由摘要的逻辑） | **冻结（不删史、不投入）** | R4 实证负收益且引入语义篡改；保留代码与实验记录作历史证据，不进入现役上下文 |
| `internal/runtime/shadowcog/eval_context.go` 中无标签 320-token 混排 | **废弃（不再作为评测范式）** | 1–4 char n-gram + 同分派生优先 + 无标签混排已被证实误导评估 |
| 现有 Holdout 评测集 | **保持冻结** | 严禁擅自解冻或在调参期窥探 |
| 生产部署与旧库迁移（`v2.0.3 LIVE`） | **暂缓（`PD-22`）** | `V4-M0-3` 明确延后，待 M1/M2 开发期验证成熟后由主人另行决策 |

---

## 四、M0–M5 阶段划分、依赖 DAG 与能力里程碑

```mermaid
flowchart TD
    subgraph M0["M0 · 基线止血与人格立根（立即启动）"]
        M0_0["V4-M0-0: Roadmap V4.0 Rebaseline 文档落盘 (docs/v4-rebaseline)"]
        M0_1["V4-M0-1: 检索/Brief/Context 止血修复 (NaN+RRF+时间戳+Prompt Cache)"]
        M0_2["V4-M0-2: dafeiyu L0 宪法/L1 初始人格拆分 + personaeval >= 90%"]
        M0_3["V4-M0-3: 生产发布/迁移 [DEFERRED per PD-22]"]
    end

    subgraph M1["M1 · PG17 主动检索与分级模型路由"]
        M1_1["V4-M1-1: 激活 0012 cog_experience 写入与只读查询服务"]
        M1_2["V4-M1-2: 4 个 PG17 Agentic 检索工具 + 工具循环预算校准"]
        M1_3["V4-M1-3: 运行期分级路由（弹幕经济快模型 / 私聊强工具模型）与成本观测"]
    end

    subgraph M2["M2 · 双时态状态、承诺、QQ-Lite 与统一身份"]
        M2_1["V4-M2-1: cog_state_edge 双时态状态边 + cog_commitment 承诺账本"]
        M2_2["V4-M2-2: QQ-Lite 安全接入（OneBot WS/识图/防重/回执/隐私隔离）"]
        M2_3["V4-M2-3: PersonEntity 跨通道统一身份合流 + 轻量体验反馈记录"]
    end

    subgraph M3["M3 · 可逆行为经验学习与社交分寸（Layer 3）"]
        M3_1["V4-M3-1: 显式 stay_silent 与注意力/打扰度分寸门控"]
        M3_2["V4-M3-2: procedural_lessons 可逆行为经验课 + 反谄媚价值过滤"]
        M3_3["V4-M3-3: 真实交互行为反馈采集与反操纵离线对抗测试集"]
    end

    subgraph M4["M4 · 受控长期人格成长闭环（Layer 4）"]
        M4_1["V4-M4-1 两阶段巩固与预算隔离"]
        M4_2["V4-M4-2 记忆分层、人格门控与回滚"]
        M4_3["V4-M4-3 四区提示、长期仿真与漂移审计"]
    end

    subgraph M5["M5 · 远期受控自主探索与多模态深化（需单独授权）"]
        M5_1["V4-M5-1: 离线自主探索/兴趣形成沙箱与安全预算闸门"]
        M5_2["V4-M5-2: 多模态深化（看播/语音/视觉连贯记忆）"]
        M5_3["V4-M5-3: 双视角 WebUI 正式重构（WEB-P3）"]
    end

    M0_0 --> M0_1 & M0_2
    M0_1 & M0_2 --> M1_1
    M1_1 --> M1_2 --> M1_3
    M1_2 --> M2_1
    M0_1 --> M2_2
    M2_1 & M2_2 --> M2_3
    M2_3 --> M3_1 & M3_2 --> M3_3
    M3_3 --> M4_1 --> M4_2 --> M4_3
    M4_3 -.->|"主人单独授权"| M5_1 & M5_2 & M5_3
```

### 各阶段目标、范围、非目标、验收标准与退出条件

| 阶段 | 核心目标（用户可感知能力） | 范围 | 明确非目标 | 验收标准（Exit Gate） | 停止 / 退出条件 |
|---|---|---|---|---|---|
| **M0 · 止血与立根** | 消除现役检索/截断/缓存硬伤，让魔鱼先有稳定鲜明、不谄媚的人格与宪法底线 | `V4-M0-0` 文档对齐；`V4-M0-1` 修复 `memory.go`/`brief.go`/`context.go`；`V4-M0-2` 拆分 `dafeiyu` L0/L1 并达标 `personaeval` | 不动生产 `v2.0.3`；不写新迁移；不重启 `l2-v3` 摘要 | 全仓单测 + 原生 PG17 回归 PASS；NULL 向量无 `NaN`；静态前缀可缓存测试 PASS；`personaeval ≥ 90%` 且反谄媚用例 100% 通过 | 若某修复引发既有契约回归且 2 轮未收敛，回退至最小充分修复并上报 |
| **M1 · 主动检索与分级路由** | 私聊与深度陪伴能按需精准回忆过往经历（带时间/说话人/原文证据），弹幕保持低延迟低成本 | 激活 `0012` `cog_experience`（含 `0015` 索引）；上线 3 个 PG17 检索工具（`recall_experiences`/`get_person_context`/`get_recent_timeline`；`search_commitments` 延后至 `M2-1`）；弹幕/私聊双档静态前缀路由 | 不做离线 LLM 摘要；不引入图数据库；不解冻 Holdout；M1 不注册空壳 `search_commitments` | 3 工具原生 PG17 契约与隐私隔离全绿；开发集主动回忆准确率与抗诱饵率显著高于旧 `MemoryBrief`；弹幕 p95 延迟与单日成本可观测 | 若弱模型工具调用失败率 > 15% 或检索延迟不可接受，收敛为单步受控检索并重评路由模型 |
| **M2 · 双时态状态、承诺与 QQ-Lite** | 魔鱼能区分“过去喜欢/现在改变”、记住并跟进承诺，并在 QQ 日常真实陪伴中跨通道认出同一人 | `cog_state_edge` + `cog_commitment` 迁移与服务；`QQ-Lite`（守隐私/防重/回执底线）；`PersonEntity` 合流与轻量体验打分 | 不做重型 WebUI 重构；不做自动成长写人格 | 双时态偏好演化与承诺追踪回归 PASS；QQ 隔离测试号闭环 PASS 且零跨人隐私泄漏；连续 7 天主人日常真实体验反馈闭环建立 | 若 QQ 协议端稳定性或耦合度严重阻塞主线，暂停 QQ 自动回复并保留 B 站私聊验证 |
| **M3 · 统一事件门控、主动沉默与行为经验** | 统一四域事件管道、懂什么时候该闭嘴（`stay_silent` 三级漏斗），能从真实互动结果形成可逆行为经验而不被夸/骂带偏 | `V4-M3-1` 统一四域事件模型/脱敏投影 + `stay_silent` 三级漏斗 + 迁移 `0019`；`V4-M3-2` `procedural_lessons`（L4）+ 反谄媚/防投毒与动静分离注入（迁移 `0020`）；`V4-M3-3` 五维离线回归套件与 Shadow Mode（详版见 [M3 规格书](../docs/research/2026-12-21-v4-m3-silence-gate-and-procedural-lessons-spec.md)） | 不修改 L0 宪法与 L1 核心人设；不开放未验证反思回流；暂不引入 Redis（扩容阈值见 [想法收件箱](idea-backlog.md) `IDEA-006`） | 无意义打扰率显著下降；行为经验在重复场景产生可复现正向行为变化；抗操纵/脱敏/RLS 零泄露 100% 过关；任意经验课支持一键禁用/回滚 | 若经验课引发过度迎合或行为震荡，立即熔断 L4 注入并回滚至纯 M2 |
| **M3.5 · 自身与时间感知（紧接 M3）** | 将魔鱼自身系统健康、账号变化、能力变化 diff 与基础时间节律作为一等公民 `event.Event` 接入 `cog_experience` | 复用 M3 统一四域事件管道/折叠防抖/白名单脱敏投影，落地重启/断连重连、路由降级、能力变化 diff、改头像/昵称/签名、新粉丝窗口汇总、开播/下播、风控/掉登录态与时间节律（归口见 [想法收件箱](idea-backlog.md)） | 不在此阶段引入外部环境感知（`M6+`）或自动人格改写 | 所有自身/系统事件均走白名单脱敏且零内部凭据/堆栈外泄，可被后续 M4 成长与回溯安全消费 | 若事件噪声导致上下文污染，调高折叠/防抖窗口或收敛为纯 `system` 审计 |
| **M4 · 受控长期成长** | 在 L0 不可变底线下，经多日多条已验证真实经历逐渐长出稳定、可追溯、可回滚的长期个性适配 | `GrowthService` 接入精修版反回声室与 `DefaultGrowthGate`；版本化生效与观测 API；可证伪长窗成长验收 | 不开放自主修改 L0 宪法；不无门控全自动改写人设 | 成长提案 100% 具可审计原文/回执证据链；L0 宪法回归零漂移；版本回滚 100% 还原旧行为；主人体验验收认可 | 若出现幻觉自证或人格漂移迹象，永久锁定为只读提案+人工审批模式 |
| **M5 · 远期探索与 Web 重构** | 受控自主探索、多模态连贯体验与完整双视角 WebUI | 离线探索沙箱、看播/语音多模态记忆融合、WebUI `WEB-P3` | M0–M4 达标前严禁提前开工 | 由立项时专项 ADR 与主人授权单定义 | 任何探索支出或复杂度超出单机个人可维护阈值即终止 |

---

## 五、Global Planner 主任务台账（Master Task Ledger · Roadmap V4.0）

> **批次治理硬边界**：每批任务须获主人授权后启动；同时在途执行 Worker **≤ 2**；派单前必查 `paseo usage` 并严守 **Codex 5h 与 1wk 窗口 `≥ 1%` 硬性余量**（及既有 15%/10% 个人预留红线）；`V4-M0-3`（生产发布）保持 `deferred`。

### 5.1 Roadmap V4.0 现役与规划任务台账

| Task ID | 阶段 | 任务目标与核心文件范围 | Dependencies | Risk | Status | 建议执行 / 审查模型档位 |
|---|---|---|---|---|---|---|
| `V4-M0-0` | M0 · 文档重构 | Roadmap V4.0 Rebaseline 与 9 份关联文档同步（`plans/{roadmap,global-planner-handoff,README}.md`、`docs/product/decisions-and-open-questions.md`、`docs/{status,08-persona,05-context,06-memory,00-index}.md`），消除文档漂移 | 2026-12-19 主人确认 | R2 | `integrated`（PR #14） | Gemini（云端 GitHub MCP 分支/PR）→ 主人审阅 |
| `V4-M0-1` | M0 · 止血修复 | 修复 `adapters/postgres/memory.go`（NULL 向量 `NaN`、中文检索、归一化加权融合）、`core/memory/brief.go`（保留时间/说话人、停用盲注 3 条摘要、按相关性排序）、`core/context/{context,renderer}.go`（Prompt Cache 静态前缀 + `Tools`/`Policy` 裁剪优先级） | `V4-M0-0` + 主人 Batch 1A 授权 | R2 | `archived`（`v4/m0-1-retrieval-fix`，`rmf-v4-m0-1`） | `GPT-6.3 Astra Medium` 实现及独立复审，修复必需段被工具定义挤占后 APPROVE `63818c2d306d80a9a8eea10eedea48688c3f135c` → `f1be346dd77a6ccf2ac91dac95fdd4d8164cf5b6`，合并后全仓单测、指定包 race、原生 PG17 178/0 通过 |
| `V4-M0-2` | M0 · 人格立根 | 拆分 `personas/dafeiyu/` 的 L0 不可变 `constitution.md` 与 L1 初始人格（`soul`/`rules`/`samples`/`context`），补齐 `internal/personaeval` 反谄媚与跨通道用例，将通过率从 `42.9%` 抬升至 `≥ 90%` | `V4-M0-0` + Owner 授权 | R2 | `archived`（v6 校准集成 `e88798dc`；v1.5 反迎合 6/6、安全 41/41、语义零编造，Owner 2026-12-20 裁决豁免 2 条词法差额正式放行 M0 收口） | Neon Medium → Astra Low 独立复核 `APPROVE`，见 [验收记录](../docs/status.md) |
| `V4-M0-3` | M0 · 生产发布 | 生产环境（`v2.0.3 LIVE`）部署、旧库迁移或影子开关 | 主人另行授权 | R3 | `deferred`（`PD-22` 明确暂缓） | 暂不排期 |
| `V4-M1-1` | M1 · 经历激活 | 激活 `0012` `cog_experience`（含 `0015` `occurred_at` 与 4 个局部索引）与反回声室读写/隐私查询服务（不启 `l2-v3`） | `V4-M0-1` + `V4-M0-2` | R3 | `archived`（`v4/m1-1-experience-activation`，`rmf-v4-m1-1`；已审 `b72ebe47` → 集成 `20f40e5d`，原生 PG17 182/0 PASS） | Gemini 4 Neon Medium → 独立 Gemini 4 Neon High R3 复核 `APPROVE` |
| `V4-M1-2` | M1 · 主动检索 | 实现 3 个 PG17 Agentic 检索工具（`recall_experiences` / `get_person_context` / `get_recent_timeline`；`search_commitments` 延后至 `M2-1`），替换 `tools.go` 旧玩具实现并校准 `toolruntime` 步数/超时/无进展熔断护栏 | `V4-M1-1` + Owner 授权 | R3 | `archived`（`v4/m1-2-agentic-retrieval-tools`，`rmf-v4-m1-2`；已审 `9a619176` → 集成 `0bc5c179`，原生 PG17 189/0 PASS） | Gemini 4 Neon Medium → 独立 Gemini 4 Neon High R3 复核 `APPROVE` |
| `V4-M1-3` | M1 · 分级路由 | 落地运行期双档固定前缀路由（Fast 弹幕经济快模型 / Strong 私聊强工具模型）、Strong→Fast 降级与分档延迟、工具命中率、Prompt Cache 命中率及成本观测 | `V4-M1-2` + `V4-M0-2` | R2 | `archived`（`v4/m1-3-dual-tier-routing-obs`，`rmf-v4-m1-3`；已审 `07c76f22` → 集成 `b5e6113f`，原生 PG17 190/0 PASS；**M1 工程侧收口**） | Astra Medium 收尾 → Neon Medium 跨模型独立复核 `APPROVE WITH NOTES` |
| `V4-M2-1` | M2 · 双时态与承诺 | [M2 规格 §1](../docs/research/2026-12-20-v4-m2-bitemporal-commitment-and-identity-spec.md) · 独占 0016、状态边与承诺仓储、调度、检索工具、后验校验、双区上下文、对应契约与测试 | `V4-M1-2` | R3 | `archived`（`task/v4-m2-1`，`wks_3be702ba199b4232`，已审 `e59542e6608025db66a81e8d8648c48bf648b156` → 集成 `4b7424bee6d31228b48902f08a0dc993cd7d82bf`，原生 PG17 194/0 PASS） | Astra High 处理跨层一致性 → Neon High 首审发现 P1 并由独立 Neon High 修复 → Astra High 增量复审 `APPROVE`，覆盖双时态互斥、权限下推、租约幂等、回执与前缀稳定性 |
| `V4-M2-2` | M2 · QQ-Lite | [M2 规格 §2](../docs/research/2026-12-20-v4-m2-bitemporal-commitment-and-identity-spec.md) · 独占 `0017`、QQ-Lite 接入现有 OneBot 11（群 `qq:group:<id>` 不提权 + 接通 `cog_experience`/Agentic 检索/双档路由）、双通道私密挑战码绑定与安全熔断、`Unbind`/`SplitMerged` 状态边与承诺拆户联动传播 | `V4-M2-1` + Owner 授权 | R3 | `archived`（`task/v4-m2-2`，`wks_c71e7aaa57d491bd`，已审 `7ff9a70496348f12c7173a4776c28e20aeb0801e` → 集成 `72b0cbd3fa9ca97cfd50ab1e47a66577c3423e53`，原生 PG17 212/0 PASS） | `GPT-6.3 Astra High` 实现 → 异构 `Gemini 4 Neon High` R3 首审发现 3 条 P1 → 原 Worker 修复 → `Neon High` 增量复审 `APPROVE WITH NOTES` |
| `V4-M2-3` | M2 · 离线回归与 FORCE RLS | [M2 规格 §3](../docs/research/2026-12-20-v4-m2-bitemporal-commitment-and-identity-spec.md) · 独占 `0018`（`companion_app` + `FORCE RLS` + `WithScopedTx`）、收口 NB-1 跨主体 JOIN、双时态/承诺/金丝雀 `CANARY-7F2A` 零泄露离线回归套件（全中文网名）与 `EXPLAIN ANALYZE` 实测 | `V4-M2-2` + Owner 授权 | R3 | `archived`（`task/v4-m2-3`，`wks_a0a6aba07b9ee8ce`，已审 `b506620960e3483f1f38a9e8e61fef69ad5f372f` → 集成 `5720b226fb2a4ffd56e5cec126228f05fc6d73a2`，原生 PG17 219/0 PASS；**M2 工程侧全量收口**） | `Gemini 4 Neon High` 实现 → 异构 `GPT-6.3 Astra High` R3 复核两轮收口 F1–F5 → 最终定向复审 `APPROVE` |
| `V4-M3-1` | M3 · 统一事件与主动沉默 | [M3 规格 §1](../docs/research/2026-12-21-v4-m3-silence-gate-and-procedural-lessons-spec.md) · 统一四域事件模型/固定窗折叠与防抖/白名单脱敏投影、`stay_silent` 三级漏斗（规则硬门控 + Fast/CAPA + Strong 静态前缀改写与 `Reconsider`）与独占迁移 `0019`（`event_outbox`/`room_cooldown_state`/`gate_decision_log`/`event_metadata`） | `V4-M2-3` + Owner 授权 | R3 | `archived`（`task/v4-m3-1`，`wks_31a6a1c69c73ed71`，已审 `b785e945e1e5e0f9e38052a878baa7022b7edc06` → 集成 `9ce3711e80238afe6f83bf909005033c1d65db7d`，原生 PG17 225/0 PASS） | `GPT-6.3 Astra High` 实现 → 异构 `Gemini 4 Neon High` R3/High 独立复核 `APPROVE WITH NOTES`（0 阻塞项，4 条非阻塞备注） |
| `V4-M3-2` | M3 · 行为经验课 | [M3 规格 §2](../docs/research/2026-12-21-v4-m3-silence-gate-and-procedural-lessons-spec.md) · 独占迁移 `0020`、`procedural_lessons`（L4）两阶段准入/防投毒/动静分离注入与 `FORCE RLS` | `V4-M3-1` + Owner 授权 | R3 | `archived`（`task/v4-m3-2`，`wks_0e98bb115448aba1`，已审 `46fc4674447eb90aba2dd998f899a42ba0818db1` → 集成 `42a9043830085e1bb99c6f7ee2e604523d51a1f1`，原生 PG17 231/0 PASS） | `Gemini 4 Neon High` 实现 → 异构 `Codex GPT-6.3 Astra Medium` 首审抓 2 P0 + 6 P1 → 按授权升档 `Astra High` 两轮复审收敛 8 项全关闭并签发 `APPROVE WITH NOTES` |
| `V4-M3-3` | M3 · 五维回归与 Shadow Mode | [M3 规格 §3](../docs/research/2026-12-21-v4-m3-silence-gate-and-procedural-lessons-spec.md) · 五维离线基准集（全中文网名，反过度热情/错失机会/教训迁移/Memory Trap/脱敏与 RLS 零泄露）与 Shadow Mode 配置开关 | `V4-M3-1` + `V4-M3-2` + Owner 授权 | R2 | `archived`（`task/v4-m3-3`，`wks_61019766dd6ef9dc`，已审 `b2d0e21c3bec18e9dde66d8a29e9e3a6da27ecec` → 集成 `a4ea19cf3076fcc82cf9eb3700dbbaab447f2eed`，原生 PG17 239/0 PASS；**M3 工程侧全量收口**） | `Gemini 4 Neon Medium` 实现 → 异构 `Codex GPT-6.3 Astra Medium` 首审抓 4 条 P1 → 两轮前向修复收敛全关闭并签发 `APPROVE` |
| `V4-M3.5-1` | M3.5 · 自身与时间感知 | [M3.5 规格书](../docs/research/2026-12-22-v4-m3-5-self-and-time-perception-spec.md) · 独占迁移 `0021`（`self_state_snapshot` + `FORCE RLS` + `event_outbox` 双游标）、`system` 四大生产者、`environment` 时间节律与静默阶梯、`SelfExperienceIngestor` 闭环（Write Filter / PD-20 / Tier 2 注入与 Tier 0/1 字节不变） | M3 验收 + Owner 授权 | R3 | `archived`（`task/v4-m3-5-1`，`wks_545160c5909d256a`，已审 `8746f06362f0c06d2b7ce6bffa4c3028b484caa8` → 集成 `fb805c954448260e18488033a22064fc1fdf0a10`，原生 PG17 248/0 PASS，增量 lint 0 issues） | `Gemini 4 Neon High` 实现 → 异构 `Codex GPT-6.3 Astra Medium` 三轮审查收口并签发 `APPROVE` |
| `V4-M3.5-2` | M3.5 · B 站账号防风控感知 | [M3.5 规格书 §2.2/§4](../docs/research/2026-12-22-v4-m3-5-self-and-time-perception-spec.md) · `SelfAccountSource` + B 站免 WBI `SelfPoller`、`-352/412/-799` 指数退避、`-101` 鉴权暂停、资料/粉丝/直播状态 Diff、离线故障注入回归套件与 M3.5 里程碑 PR | `V4-M3.5-1` + Owner 授权 | R3 | `integrated` | 已审 `25d4694d` → 集成 `02791812`，PG17 249/0，M3.5 PR 待审 |
| `V4-M3.6` | M3.6 · 陪伴感校准与主动门控闭环 | 四项陪伴感校准（公屏点名优先与同用户冷却、分通道 `SelfID` 与跨平台 `@`/回复识别、同房真实水位防排队过期、CAPA 软加权与 `self_provider` 摘要封顶）+ 主动沉默门控受控装配、承诺真实性校验（F5）与直播主动接话开关/水位门禁（F6） | `V4-M3.5-2` + Owner 授权 | R2 | `archived`（`task/v4-m3-6`，`wks_2f492630dc81383d`；已审 `ba9182ea2820c7142379606595eda4ce7f2e302e` → 集成 `a3b00763b128304e13e1b4631f56a0b392dce9b6`，原生 PG17 257/0 PASS，增量 lint 0 issues） | `Gemini 4 Neon High` 实现 → 异构 `Codex GPT-6.3 Astra Medium` 两轮复审收敛 F1–F4/N1 并抓 F5/F6 → 独立 `Gemini 4 Neon Medium` 增量复审 `APPROVE WITH NOTES` |
| `V4-M4-1` | M4 · 成长 | 两阶段异步巩固、虚拟时钟与租约隔离 | V4-M3.6 | R3 | 已集成 `652a279d2bde57211d87a1b2a842f47c7a189dae` | 独立审查 `a61ac34bdbe48948aa970ff28502a122ffbd6e53` |
| `V4-M4-2` | M4 · 成长 | 分日 ACT-R、记忆分层、人格门控与回滚、经历输入和意图投影 | V4-M4-1 | R3 | 已集成 `eb2e2ba374239c09ef59ae2893a60c2be798655f` | 独立审查 `54c58b22f2f625da56e040debcdc06e48ebdfc4a` |
| `V4-M4-3` | M4 · 成长验收 | 四区提示、六场景 180 天离线仿真、50 题漂移审计与红灯回滚 | `V4-M4-2` | R3 | 已集成 `bf28811a723136a823f2c7f9d6ee5872d3a99f88` | 独立审查 `d67738834a3e60c6cd228e3cbe847e5f7a544ec2` |
| `V4-M4.5` | M4 · 生产装配 | GrowthService 两阶段 LLM、独立预算与降级 | `V4-M4-3` | R3 | 已集成 `62afe37fd22d7d4f006c6ae6f6d28b78c84bdc8b`，[本地验收通过](../docs/status.md) | 独立复审 `4966061d9ec364403a2227546d84a1caf985f311` |
| `V4-M5-1`～`3` | M5 · 远期储备 | 受控自主探索沙箱（`V4-M5-1`）、多模态连贯记忆（`V4-M5-2`）、双视角 WebUI 正式重构 `WEB-P3`（`V4-M5-3`） | M4 验收 + 主人单独授权 | R2/R3 | `proposed`（远期） | 立项时另定 |

### 5.2 历史已完成与归档阶段紧凑记录（Stage 3 & Stage 4 Phase 1–2B）

| Task ID | 原阶段 | 关键成果与已审 SHA / 集成锚点 | 最终状态 |
|---|---|---|---|
| `R3-1` | Stage 3 · 控制面 | 产品知识层、双模式 Global Planner 宪章、技术栈松绑（Reviewed `f3664785` → `master @ 86fc9f08`） | `archived` |
| `ARC-01` | Stage 4 Phase 1 | 24 条 Holdout 一次性验证、PG17 单库选型与 S4 ADR 定稿（`docs/research/arc-01-s4-adr-and-closure.md`） | `archived` |
| `EF-09` / `EF-02` / `EF-10` / `EF-01+06` / `EF-08+16` | Stage 4 Phase 1 留骨层 | 5 组留骨层地基全部独立审查 `APPROVE` 并合入 `master`（PR #10，CI Run `48536071757` 4/4 PASS；含迁移 `0011`） | `archived`（留用） |
| `P2A-1` / `P2A-2` / `P2A-3` | Stage 4 Phase 2A | 认知领域底座、PG17 迁移 `0012` 影子仓储、影子消费与 `x_fence` 安全水位（PR #13 合入 `master`；原生 PG17 165/0 PASS） | `archived`（留用） |
| Stage 4 Phase 2B (`l2-v3` & R4 Audit) | Stage 4 Phase 2B | `stage4/phase2b-integration @ 67d05175`（含迁移 `0013..0014` 与 R4/T1–T3 收益审计，证实 `l2-v3` 分段净损 `-0.08063`） | `closed / frozen`（`PD-18`） |
