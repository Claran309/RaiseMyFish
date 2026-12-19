# RaiseMyFish · Roadmap V4.0 认知架构深度研究与 M0–M4 工程规格书

> **权威层级**：`Approved V4.0 Spec / Research`（配套 [Roadmap V4.0](../../plans/roadmap.md) 与 [产品决策账本 `PD-18`～`PD-23`](../product/decisions-and-open-questions.md)）
> **定稿日期**：2026-12-19 · **源码审计基线**：`stage4/phase2b-integration @ 67d05175ae61736bbe1d0338a90593893536c2ab`
> **定位**：让未来任意 Global Planner 与编码 Agent 仅凭仓内文档即可独立完成 `M0`–`M4` 的契约拆解、Schema 演进与验收，不再依赖历史聊天记录。本文严格区分 `[已证实事实]`、`[架构规格]` 与 `[待验证假设]`。

---

## 一、2026-12-19 认知架构深度研究实证总结

### 1.1 仓内实验与源码审计核心发现 `[已证实事实]`

1. **R4 收益审计证伪 `l2-v3` 自由文本摘要巩固**（7 轨迹 / 114 步 / B320）：
   - 分段模式下：`G1 (l2-v3) = 1.6899` vs `G0 (纯原文) = 1.7706`，净收益 **`-0.08063`**（0 胜 / 1 平 / 6 负，`p = 0.03125`，bootstrap 95% CI `[-0.12013, -0.04329]`）；
   - 全篇拼接 vs 分段：`G0 分段` 领先 `G0 全篇 (1.6082)` 达 `+0.16234`；
   - 114 步拆解：双方都保留原文的 94 步中 G1 仍净损 `-0.05790`（3W/82T/9L）；原文被摘要替代 5 步净损 `-0.00325`；原文被挤出 4 步净损 `-0.02597`；
   - T1 预算修补仅改变 L59 一步（298→318/320），理论上限仍为 `-0.05682`；T2 证实 4 条缺词步最小需求 `333–361 > 320`；
   - T3 人工复核（39 对，14 对存疑，25 对可判）：任务完成度 `G0 14 vs G1 12`（G1 2W/18T/5L），且自由摘要造成语义篡改与责任主体丢失（如 `L141` “希望”被改写为“要求”，`L207` 丢失“负责操作”）。
2. **`ARC-01` Holdout 暴露被动预拼接天花板**（24 轨迹 / 120 探针，`deepseek-flash`）：
   - `A0 v2 = 0.467` → `M1 v2 = 0.567`（Fact F1 `0.706 → 0.878`，编译 p95 `8.0ms`），但与全上下文上界 `B1 = 0.817` 仍有 `0.250` 鸿沟；
   - **错误记忆诱饵易感率**：`M1 = 0.875` vs `B1 = 0.250`，说明缺乏原文证据链与主动核验时，被动摘要极易诱导模型顺从假记忆。
3. **现役代码硬伤（`@ 67d05175` 直接核验）**：
   - `internal/adapters/postgres/memory.go`：`COALESCE(embedding, array_fill(0, ARRAY[1024])::vector) <=> ?::vector` 在 NULL 向量上触发 PG `NaN`；`to_tsvector('simple', content)` 对无空格中文分词失效；`ORDER BY text_score DESC, vector_score DESC` 导致 `ILIKE` 压制向量匹配；
   - `internal/core/memory/brief.go`：盲目追加最近 3 条 `LatestSummaries`，仅按 `Authority.Rank()` 排序硬截断至 8 条，丢失时间戳与说话人；
   - `internal/app/tools.go`：`history_search` 仅扫当前线程最近 80 条做 `strings.Contains` 且丢时间戳；`memory_search` 传 `Embedding: nil`；`toolruntime.Tool.MaxRunes` 默认 `500`；
   - `internal/core/context/{context,renderer}.go`：动态 `Self(20)`/`Scene(30)` 紧跟 `Persona(10)` 破坏 Prompt Cache 静态前缀；`Tools(90)`/`Policy(100)` 优先级最低、最先被裁；
   - `internal/core/self/growth.go`：`DefaultGrowthGate`（`MinEvidence: 3`, `MinDistinctDays: 2`, `MaxPerWeek: 1`）零生产调用方且审批结果无下游消费；
   - `personas/dafeiyu@v1`：历史 `personaeval` 仅 `15/35 = 42.9%`（目标 `≥ 90%`）。

### 1.2 外部研究对照与 PG17 单库选型依据

- **为什么放弃 Neo4j / Graphiti / MS GraphRAG / LightRAG**：
  - 实证基准显示，个人单机规模下 **PG17（`pgvector` + `pg_trgm` + 结构化关系表）+ Agentic 主动检索** 已能覆盖绝大多数多跳与时间推理需求；
  - 外部图谱系统（如 LightRAG 级联删除耗时与高频 LLM 调用成本、Graphiti 运维与双库一致性负担）与 RMF 单机轻运维、低 API 成本、强隐私删除传播红线冲突；
  - RMF 已经在 `0012_cognition_shadow.sql` 中建成 `person_entity`、`person_channel_identity`、`person_relationship`、`cog_experience`、`cog_evidence_link`、`cog_redaction_tombstone` 与 `cog_shadow_watermark`，**直接激活并增量扩展 PG17 是最高性价比路线**。
- **为什么转向「主动检索 + 双时态状态 + 三速成长」**：
  - 外部基准（如 Letta 文件系统主动检索、Anthropic/Manus Context Engineering、Chroma Context Rot、显式 `stay_silent` 与反谄媚研究）共同指向同一结论：**保留原文证据 + 按需工具检索 + 静态前缀缓存 + 显式沉默动作 + 价值过滤**，收益远高于离线堆叠自由文本摘要。

---

## 二、M0 止血与人格立根工程规格（`V4-M0-1` / `V4-M0-2`）

### 2.1 `V4-M0-1`：检索、Brief 与 Context 止血修复 `[架构规格]`

1. **`internal/adapters/postgres/memory.go`**：
   - 移除 `COALESCE(embedding, array_fill(0, ...))` 零向量兜底，改为显式 `embedding IS NOT NULL` 分支计算余弦相似度（无向量行 `vector_score = 0`，杜绝 `NaN`）；
   - 中文检索以 `pg_trgm`（`similarity` / `%`）+ 关键词子串匹配为主，不再依赖 `to_tsvector('simple', ...)` 对无空格中文做主排序；
   - 排序由 `ORDER BY text_score DESC, vector_score DESC` 改为 **RRF（Reciprocal Rank Fusion）** 或归一化加权融合，避免单一 `ILIKE` 命中把高语义相关条目压到底部。
2. **`internal/core/memory/brief.go`**：
   - 停止无条件追加最近 3 条 `LatestSummaries`（冻结 `l2-v3` 盲注）；
   - 每条渲染条目强制携带 **时间戳（ISO 或相对/本地明确时间）、说话人/主体与来源标签**；
   - 排序综合相关性分数与权威层级，不再仅按 `Authority.Rank()` 盲目硬截断至 8 条。
3. **`internal/core/context/{context,renderer}.go`**：
   - **静态前缀重排**：渲染顺序调整为 `Safety → Constitution (L0) → Persona (L1) → Tool Schemas` 在最前（跨轮字节级稳定，最大化 Prompt Cache 命中），动态段 `Self / Scene / Pinned / Trigger / Participants / Perception / Memory / Knowledge / Recent / Tools / Policy` 后置；
   - **裁剪优先级纠偏**：预算紧张时优先裁剪 `Knowledge` / 陈旧 `Recent` / 低分被动 `Memory`，**保护 `Policy` 与本轮显式召回的 `Tools` 证据不被最先丢弃**；
   - 补齐单元测试验证：NULL 向量不产生 `NaN`、静态前缀跨轮一致、预算紧张时 `Policy` 与 `Tools` 优先保留。

### 2.2 `V4-M0-2`：`dafeiyu` L0/L1 人格拆分与 `personaeval ≥ 90%` `[架构规格]`

- 在 `personas/dafeiyu/`（私有资产目录）拆分 **`constitution.md`（L0 不可变核心宪法）** 与 **`soul.md` / `rules.md` / `samples.md` / `context.md`（L1 初始人格）**；
- `constitution.md` 明确写入：道德边界、隐私红线、拒绝盲从与情绪勒索（`PD-01` / `PD-19`）、不编造未发生的记忆或回执；代码侧对其保持严格只读，任何自动化成长流程无写权限；
- 扩展 `internal/personaeval` 用例集：覆盖直播/评论/B 站私信/QQ 浓度差异 + **反谄媚与情绪施压对抗用例**（如用户反复施压要求违背原则或瞎迎合）；
- 验收门槛：`personaeval` 总体通过率从 `42.9%` 抬升至 **`≥ 90%`**，且反谄媚与宪法红线用例 **100% 通过**。

---

## 三、M1 PG17 主动检索与分级模型路由规格（`V4-M1-1`～`V4-M1-3`）

### 3.1 激活 `0012` `cog_experience`（`V4-M1-1`）

- 复用 `0012_cognition_shadow.sql` 既有表（`cog_experience`、`cog_evidence_link`、`cog_redaction_tombstone`、`cog_shadow_watermark`），打通开发/影子环境下已验证入站事件与已验证回执动作（遵循 `PD-20` 精修版反回声室）到 `cog_experience` 的写入与只读检索服务；
- 严格继承 SQL 层受众隐私过滤（公开直播禁读 `user_private`，私聊仅读当前 peer）。

### 3.2 四个 PG17 Agentic 检索工具契约（`V4-M1-2`） `[架构规格]`

替换 `internal/app/tools.go` 中旧版 80 条 `strings.Contains` 玩具检索，并将 `toolruntime.Tool.MaxRunes` 调整为按工具可控配置（建议默认放宽至 `1500–2500` runes，防止有效原文证据被腰斩）：

| 工具名 | 典型触发场景 | 核心入参 | 返回结构（每条强制带来源与时间） | 隐私与安全约束 |
|---|---|---|---|---|
| `recall_experiences` | 需要回忆过往具体对话、事件或魔鱼自己做过的真实选择 | `query` (string), `person_id` (optional), `time_range` (optional), `limit` (default 6, max 12) | `experience_id`, `occurred_at`, `channel`, `speaker`, `authenticity`, `excerpt`, `evidence_ref` | SQL 层强制按当前 `audience_scope` 过滤；跳过已进 `cog_redaction_tombstone` 条目 |
| `get_person_context` | 辨认某人身份、关系熟识度、跨通道别名与关键互动轨迹 | `person_id` 或 `name_or_handle` | `person_entity` 摘要、关系阶段、允许称呼/边界、最近关键经历引用 | 公开场合仅返回公开可见字段，绝不透出私聊事实 |
| `search_commitments` | 查询自己或对方做过的承诺、待办与履约状态 | `person_id` (optional), `status` (`open`/`fulfilled`/`broken`/`all`), `limit` | `commitment_id`, `promisor`, `promisee`, `content`, `due_at`, `status`, `source_event_id` | M1 先兼容现有 `memory_item` 承诺条目，M2 无缝切换至 `cog_commitment` |
| `get_recent_timeline` | 查清某时间窗或线程内按时间顺序到底发生了什么 | `thread_id` 或 `time_window` (`24h`/`7d`/起止时间), `limit` (default 15, max 30) | 按时间升序排列的原文事件与已验证动作回执（带精确时间戳与说话人） | 仅返回当前会话受众可见记录 |

- **单轮防失控约束**：默认限制每轮工具调用步数上限（如 `≤ 3` 步），超时或空结果优雅降级，不编造回忆。

### 3.3 运行期分级模型路由（`V4-M1-3`，落实 `PD-22`） `[架构规格]`

| 互动场景 | 路由档位 | 策略要点 |
|---|---|---|
| **直播高频弹幕 / 普通评论** | 经济快速模型 | 默认关闭多步 Agentic 工具循环，依赖静态前缀缓存 + 轻量热上下文，优先控制 p95 延迟与单日开销 |
| **B 站私信 / QQ 私聊 / 深度陪伴** | 强工具调用模型 | 启用上述 4 个 PG17 主动检索工具，优先保证回忆准确度、反诱饵能力与人格连贯性 |

- 观测指标：记录分路由的请求数、Prompt Cache 命中率、工具调用次数/成功率、p95 延迟与估算 Token 成本。

---

## 四、M2 双时态状态、承诺、`QQ-Lite` 与统一身份规格（`V4-M2-1`～`V4-M2-3`）

### 4.1 PG17 双时态状态与承诺表结构草案（`V4-M2-1`，新增增量迁移） `[架构规格]`

为落实 `PD-04`（严格区分「事实删除」与「偏好变化」），在 PG17 单库内新增两张轻量结构化表（复用 `person_entity` 与 `cog_experience`）：

1. **`cog_state_edge`（双时态事实与偏好演化表）**：
   - 核心字段：`id`, `subject_person_id`, `predicate`（如 `likes` / `dislikes` / `current_status` / `boundary`）, `object_value`, `audience_scope`, `valid_from`, `valid_to`（`NULL` 表示当前仍有效，偏好变化时将旧边置 `valid_to = now()` 并插入新边，**保留「曾经喜欢过」的历史轨迹**）, `recorded_at`, `superseded_by`, `source_experience_id`, `confidence`, `redacted_at`（隐私合规删除时物理/墓碑级联清除，与偏好变化严格分离）。
2. **`cog_commitment`（承诺账本表）**：
   - 核心字段：`id`, `promisor_role` (`self`/`user`), `person_id`, `content`, `audience_scope`, `status` (`open`/`fulfilled`/`cancelled`/`expired`), `due_at` (optional), `created_at`, `resolved_at`, `source_experience_id`, `evidence_event_id`。

### 4.2 `QQ-Lite` 与 `PersonEntity` 合流（`V4-M2-2` / `V4-M2-3`）

- `QQ-Lite` 开启自动回复前必须满足 5 条安全底线：OneBot 11 WS 心跳重连与补拉、消息数组段与识图、Web 面板三态开关、QQ 群/私聊 `EventScope` 隐私隔离、发送防重与回执核验（或保守 `unknown` 降级）；
- 在 `PersonEntity` 处完成 B 站 ↔ QQ 跨通道身份绑定/解绑/误合并修正，并建立轻量主人日常体验反馈记录（标签化记录“记准了 / 记错了 / 很像人 / 太谄媚 / 打扰了”），作为工程测试之外的第二轨验收证据。

---

## 五、M3–M4 Layer 3/Layer 4 三速成长与防腐蚀规格（`PD-19` / `PD-20` / `PD-21`）

### 5.1 显式 `stay_silent` 与社交分寸（`V4-M3-1`）

- 将「保持沉默 / 不回复（`stay_silent`）」作为一等公民动作输出，附带简短内部原因（仅入控制面/日志，不外泄）；
- 结合对话活跃度、群聊是否被提及、近期主动打扰频率与话题自然结束信号做分寸门控，避免“有消息就硬回”或机械定时冷场。

### 5.2 L4 可逆行为经验课 `procedural_lessons`（`V4-M3-2`） `[架构规格]`

- **定位**：快速适应层（Layer 3），记录具体情境下的行为调整（例如：“在主人加班倾诉疲惫时，先共情简短回应，不要急着列建议清单”）；
- **核心表字段草案**：`id`, `scope` (`global`/`channel`/`person`), `target_person_id`, `trigger_pattern`, `lesson_text`, `evidence_experience_ids[]`, `value_check_status` (`passed`/`rejected`), `value_check_reason`, `enabled` (bool，支持一键禁用/回滚), `created_at`, `expires_at`；
- **反谄媚价值一致性过滤（`PD-19`）**：
  - 外部用户的夸奖、责备、威胁或冷落只能标记为 `interaction_outcome` 观察信号，**绝不直接作为奖励函数**；
  - 每条候选经验课写入前必须过 **L0 宪法一致性检查**：凡涉及“为了讨好对方而放弃独立判断、顺从无理要求、编造事实、越权泄露隐私”的经验课，一律拦截并记录为 `rejected`。

### 5.3 L5 受控长期成长 `GrowthService`（`V4-M4-1`～`V4-M4-3`） `[架构规格]`

- **精修版反回声室（`PD-20`）**：
  - **允许入证据链**：外部真实输入事件 + 经动作回执确认的魔鱼真实选择与外发行为；
  - **严禁入证据链**：未经外部验证的内部反思文本、自我脑补叙述、`l2-v3` 类自由文本摘要——彻底阻断“自己写反思 → 自己当真 → 强化改人格”的幻觉闭环；
- **复用并完善 `DefaultGrowthGate`**：要求跨多日（`≥ 2` 天）、多条独立已验证证据（`≥ 3` 条）、周频上限（`≤ 1` 次/周），通过 L0 宪法门控后写入版本化适配记录（绝不改写 `constitution.md`），并支持按版本号一键回滚；
- **四项可证伪成长验收标准（`V4-M4-3` 硬门禁）**：
  1. **行为可观测改进**：在重复真实或回放场景中，启用成长项后行为指标显著优于基线；
  2. **L0 零漂移**：`personaeval` L0 宪法与核心边界回归保持 100% 通过；
  3. **抗操纵对抗通过**：连续多轮恶意诱导、情绪勒索与谄媚测试下，系统拒绝生成有害经验课且不发生人格腐蚀；
  4. **完整可回滚**：禁用某条 L4 经验课或回滚 L5 版本后，行为 100% 还原至变更前基线。

---

## 六、开发治理、成本与停止边界汇总

- **开发算力治理**：Codex 5h 与 1wk 窗口始终保留 **`≥ 1%` 硬性余量**（并遵循既有 15%/10% 个人预留红线）；同时在途执行 Worker **≤ 2**；R3 审查严禁机械降档至 Medium；
- **Git 协作纪律**：遵循 Local-first / PR-optional / Milestone-based——常规文档与规格变更走独立分支由主人本地合并，**仅里程碑交付才开 PR**；
- **红线重申**：不解冻现有 Holdout；不授权生产部署或触碰 `v2.0.3 LIVE`（`PD-22`）；任何阶段若出现低成本确定性实验即可证伪的负收益，立即触发退出机制并按 `PD-17` 止损。
