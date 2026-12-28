# V4-M5 通用自主经历机制与受控自主性架构规格书（双轨合稿审定版）

- **日期**：2026-12-28（UTC+8）
- **代码基线**：`master @ 40507e81cba2303aec42cfda3cfddda78c9d1b34`（PR #18–#23 已合入，迁移 `0001–0024`，A1 第五轮实质通过）
- **集成分支**：`stage4/m5-world-autonomy`（规格已审定，已授权启动 `V4-M5-1`；`V4-M5-2/3/4` 待按包验收后逐一授权）
- **愿景锚点**：[`docs/research/2026-12-22-rmf-vision-calibration-and-backlog.md`](./2026-12-22-rmf-vision-calibration-and-backlog.md)
- **双轨调研依据**：
  - **第一轨（独立前沿调研）**：`Project Sid / PIANO`（Cognitive Controller + Action Awareness）、`OpenKAGE`（2026-11）、`Eko / Is this machine playing?`（虚假信念警示）、`Proactive Conversational Agents with Inner Thoughts`（2026-11）、`LifeSide`（2026-06）、`MEMORY-DRIVEN PROACTIVE ASSISTANCE`（2026-12）、`CEDAR`（EMNLP 2026）、`Resume Means Resume`（2026-08）、`ODYSSEY / Mindcraft`。
  - **第二轨（Google Drive 深度调研《RaiseMyFish M5 自主经历架构调研》）**：CoALA × Sims Dynamic Affordance × MINDcraft 宏契约、`Optional Capability Interfaces`（`Checkpointable` / `SafeParkable`）、IAUS 维数补偿 + ACT-R 饱和度 + Wundt 倒 U 曲线 + BDI 动量、四道 Mnemonic Sovereignty 检疫闸门（应对 eTAMP / MemoryGraft / Reality Monitoring 退化）、PG17 `SKIP LOCKED` + 租约 + `fencing_token` + 两阶段预算预留 + `Ticket-Only Dispatch`、Go 1.25 `testing/synctest` 双层 DST 仿真与 `FORCE RLS` + `pgvector 0.8+` 性能防坑。
- **与 RMF 现网基线（`0001–0024`）的 5 项强制校准**：
  1. **向量维度**：采用 RMF 统一的 **`halfvec(1024)`**（而非调研样例中的 `1536` 与硬编码 `'text-embedding-3-small'`）。
  2. **时钟与 RLS 变量**：所有时间戳与租约对比统一采用 RMF 既有 **`rmf_now()`** 与现网 `WithScopedTx` / RLS 会话变量约定，同时吸收 `(SELECT nullif(current_setting(..., true), ''))` 空串 fail-closed 与 InitPlan 优化。
  3. **作用域枚举**：`autonomous_sessions` / `autonomous_episodes` 的 `scope` 严格限定为 RMF 既有 **`'self'`**（不新增 `'shared'` 枚举值；用户共鸣升级通过 `trust_tier = 'user_corroborated'` 表达）。
  4. **L2 晋升门槛**：严格沿用 M4 已验证的 **跨 `>= 3` 个自然日/会话** 门槛，并为自主经历叠加 **`>= 2` 个独立 `source_domain`** 防回音室约束。
  5. **默认关闭与缓存保护**：`autonomy.mode` 默认 `"disabled"`（支持 `disabled` / `shadow_dryrun` / `active`）；对话侧经历浮现与抢占近况统一注入 **4-Zone Prompt Cache Zone 4 动态尾注**，零破坏 Zone 1–3 缓存命中率。

---

## 0. 核心定位与系统分层

- **核心目标**：建立**通用的自主经历与受控自主性机制（L2 主动互动 → L3 自主意图与自主经历）**，采用 **System 1（前台实时对话与经历自然浮现）** 与 **System 2（后台受控自主经历与沉淀）** 的双轨解耦架构——计算进程无状态、PG17 是唯一状态真相、**System 1 永不等待 System 2 停机**。
- **首个验证世界**：只读信息流世界 `media_watch`（公开 RSS/Atom、合规网页文章与低频 B 站公开元数据）仅作为 M5 **唯一交付世界**验证完整闭环，绝不做成“定时刷 B 站写总结的爬虫 Bot”。
- **第二世界架构反证**：实时交互沙盒 `sandbox_play`（Minecraft 风格）**不纳入 M5 实际交付**，但以 `internal/world/sandboxmock` 参与契约、抢占与架构依赖测试——通过 Go 静态包依赖测试强制锁死 `internal/autonomy/...` 对 `mediawatch` 与 `sandboxmock` **零导入、零硬耦合**。

---

## 1. 通用世界抽象：`ExperienceWorld` 宏契约与认知硬隔离

### 1.1 范式选择：CoALA × Sims Dynamic Affordance × MINDcraft 宏步进
- **内外动作正交（CoALA）**：`ExperienceWorld` 只负责外部感知与行动，严禁直接读写记忆表或 M4 人格账本。
- **动态可供性（Sims Smart Objects）**：由世界自身在每次 `Observe` 时动态宣告当前情境下合法的 `Affordances` 及其副作用分类与相对代价，替代静态工具池或定长动作空间。
- **宏认知步进（MINDcraft）**：核心引擎步进粒度锁定在秒级至分钟级宏步骤；20Hz 游戏物理 Tick 或 HTTP/RSS 解析细节全部封装在世界适配器内部。
- **可选能力横向解耦**：跨进程断点（`Checkpointable`）与交互沙盒抢占避险（`SafeParkable`）拆为 Go 可选接口，不向只读世界强加任何冗余方法。

### 1.2 核心 Go 1.25 接口定义（`internal/world`）

```go
package world

import (
	"context"
	"encoding/json"
	"time"
)

// WorldKind 仅用于路由、审计与策略表，核心引擎严禁按 Kind 写业务分支。
type WorldKind string

const (
	KindReadOnlyFeed   WorldKind = "readonly_feed"   // M5 交付：media_watch
	KindInteractiveSim WorldKind = "interactive_sim" // M5 反证：sandbox_play (Minecraft Mock)
)

type WorldDescriptor struct {
	ID             string
	Kind           WorldKind
	ReadOnly       bool          // true 时抢占/预算引擎可安全执行幂等取消
	DefaultStepTTL time.Duration // 单步外部 I/O 超时上限（默认 15s）
	SupportsResume bool
}

// WorldDeltaProbe 供 Stage A 零 LLM 廉价探测外部世界客观变化度。
type WorldDeltaProbe struct {
	FreshnessScore float64  // [0, 1] 基于未读条目数、ETag 变更或沙盒心跳摘要
	CandidateHints []string // 轻量主题标签提示，不含大段原始正文
	ProbedAt       time.Time
	Degraded       bool // 外部源限流或熔断时置 true，促使决策器倾向 No-Op
}

// ExperienceWorld 是 M5 核心引擎面对所有外部世界的唯一顶层抽象。
type ExperienceWorld interface {
	Descriptor() WorldDescriptor
	ProbeDelta(ctx context.Context, ownerPersonID string, focusTopics []string) (WorldDeltaProbe, error)
	OpenSession(ctx context.Context, req OpenSessionRequest) (WorldSession, error)
}

type OpenSessionRequest struct {
	OwnerPersonID string
	SessionID     string
	GoalHint      string          // 本次 BDI 意图摘要（只读提示）
	Checkpoint    json.RawMessage // 恢复时传入上次持久化游标；新会话为 nil
}

// WorldSession 承载一次有界自主经历的外部交互生命周期。
type WorldSession interface {
	Observe(ctx context.Context) (WorldSnapshot, error)
	Act(ctx context.Context, action WorldAction) (WorldObservation, error)
	Close(ctx context.Context) error
}

// Checkpointable 可选能力：支持暂停后跨 Worker 幂等恢复。
type Checkpointable interface {
	SaveCheckpoint(ctx context.Context) (json.RawMessage, error)
}

// SafeParkable 可选能力：交互沙盒（如 Minecraft）在被用户抢占前执行短时安全停泊。
type SafeParkable interface {
	SafePark(ctx context.Context, reason string) (WorldObservation, error)
}

type Affordance struct {
	ID            string          // 会话内唯一标识，如 "inspect_item:rss_102" 或 "mine_block:oak_log"
	Verb          string          // "browse_feed" | "inspect_detail" | "move_to" | "leave_world"
	Summary       string          // 给规划器的简短客观说明
	ParamsSchema  json.RawMessage // JSON Schema 参数硬校验
	SideEffect    string          // "none" | "idempotent_write" | "non_idempotent"
	EstCostUnits  int             // 相对外部调用代价
	Interruptible bool            // 执行中是否允许直接 Cancel
}

type WorldAction struct {
	IdempotencyKey string // 格式: "{session_id}:step:{step_seq}"
	AffordanceID   string
	Verb           string
	Params         json.RawMessage
}

type WorldSnapshot struct {
	WorldID       string
	CapturedAt    time.Time
	CursorSummary string
	Entities      []ObservedFact
	Affordances   []Affordance
}

// WorldObservation 严格只包含代码背书的不可变客观事实，严禁 LLM 改写。
type WorldObservation struct {
	ObservationID   string
	WorldID         string
	SourceURI       string
	ObservedAt      time.Time
	ActionEcho      WorldAction
	OutcomeStatus   string         // "ok" | "partial_degraded" | "rejected" | "failed"
	FidelityLevel   string         // "full_text" | "metadata_only" | "state_delta"
	ObjectiveFacts  []ObservedFact // 已清洗截断并标注 TrustLevel
	EvidenceDigest  string         // SHA-256(canonical ObjectiveFacts + SourceURI + ObservedAt)
	Terminated      bool           // 世界自然结束（无更多条目/达成目标/角色阵亡）
	Truncated       bool           // 外部限流或环境强制截断
	UntrustedFields []string       // 显式列出包含外部 UGC 的字段，强制下游检疫
}

type ObservedFact struct {
	Key        string // 如 "title", "author", "inventory_delta"
	Value      string // 限长与编码清洗后的纯文本
	TrustLevel string // "harness_verified" | "untrusted_external"
}
```

### 1.3 双世界正交反证表（`media_watch` vs `sandbox_play`）

| 契约维度 | 世界 1：`media_watch`（M5 交付，只读信息流） | 世界 2：`sandbox_play`（Minecraft Mock，反证参照） | 架构反证结论 |
| :--- | :--- | :--- | :--- |
| `ProbeDelta` | 校验 RSS/网页 ETag 与未读条目数；遇 `-412`/429 置 `Degraded=true` | 读取沙盒 Harness 缓存的轻量心跳（昼夜、未完工进度、在线好友） | 均零 LLM 返回 `[0,1]` 客观变化度，复用同一 Stage A |
| `Observe` | 返回列表摘要与动态 `Affordances`（`inspect_item:<id>`, `next_page`, `leave_world`） | 返回压缩状态（坐标/背包/周边方块）与当前合法宏动作（`chop_wood`, `craft_plank`） | 合法性约束留在世界内部，核心零 `if world == ...` |
| `Act` 与副作用 | `SideEffect="none"`，`Interruptible=true`，返回清洗后正文/元数据 | 内部 Harness 异步执行多秒操作返回状态增量；`non_idempotent` 崩溃恢复走 `interrupted_verify_before_retry` | 底层物理 Tick 完全下沉，核心统一宏步进 |
| `Checkpointable` / `SafeParkable` | 仅实现 `Checkpointable`（feed URL + 已阅游标），抢占直接取消 | 同时实现 `Checkpointable` + `SafeParkable`（抢占时短时避险停手） | 可选接口自然承接具身差异，不向只读世界加冗余 |
| `TrustLevel` | 标题/简介/字幕/评论标 `untrusted_external`；状态码/模式标 `harness_verified` | 背包/坐标/血量标 `harness_verified`；游戏聊天/木牌标 `untrusted_external` | 同一原语同时防护网页与沙盒 UGC 注入 |

### 1.4 客观观察与主观反思的认知硬隔离（Epistemic Separation）
针对 LLM 现实监控退化与“反思置信度膨胀”风险，强制双层隔离：
1. **客观证据层（`WorldObservation`）**：由 Go 世界适配器直接构建并计算 `EvidenceDigest`（SHA-256）落库 `autonomous_step_attempts`，`FidelityLevel` 由代码永久锁定，LLM 无任何修改权。
2. **主观感受层（`SubjectiveAppraisal`）**：在只读上下文中基于客观观察生成口语印象（`memory_gist`）、个人视角（`personal_angle`）、有界 L5 微调建议及 `evidence_step_ids[]`。Go 检疫层强制校验每个引用的步骤 ID 均属于本次会话已提交的真实记录，且在 `FidelityLevel == "metadata_only"` 时硬性约束下游表达，严禁宣称“看完了视频具体片段”。

---

## 2. 自主决策引擎（L2 → L3）：No-Op-First 的 IAUS + BDI 混合架构

### 2.1 两阶段决策分工
- **Stage A（纯 Go 确定性效用门控，0 LLM Token）**：消费 M4 只读 `FetchIntentSignals` + 世界 `ProbeDelta`，微秒级消化 85%–97% 的平淡周期，彻底规避定时打卡感与 LLM “总想找事做”的迎合偏差。
- **Stage B（受限 BDI 意图实例化）**：仅在 Stage A 放行非 `noop_rest` 候选时触发，用低成本快速模型（或未闭环承诺的预定义部分计划模板，0 Token）生成带 `StopCriteria`、`ExpectedOutcome` 与 `MaxSteps <= 5` 的 `IntentionPlan`；每步 `Act` 后执行 **Action Awareness** 对比，若连续 2 步失败/限流/无聊则提前自然结束。

### 2.2 Stage A 数学模型（全部参数透明可审计、PRNG 可注入）
1. **硬门控一票否决（任一命中直接返回 `noop_rest`）**：
   - `InForegroundChat == true`（处于前台对话中，或距上次真实用户消息不足冷却期 `10–15m`）；
   - 处于角色作息硬静默时段（如 `01:00–08:00 UTC+8`，可按角色配置）；
   - 触发任意四重硬预算上限或三级 `KillSwitch`。
2. **IAUS 乘法否决与维数补偿（防 `noop_rest` 饿死）**：
   每个候选意图 $a$ 由 $N$ 条归一化到 $[0, 1]$ 的响应曲线因子 $c_1, \dots, c_N$ 组成，采用 Dave Mark 补偿公式拉齐不同维度的竞争尺度：
   $$U_{\text{raw}}(a) = \prod_{k=1}^{N} c_k(a), \quad m = 1 - \frac{1}{N}, \quad U_{\text{comp}}(a) = w_a \cdot \left[U_{\text{raw}} + (1 - U_{\text{raw}}) \cdot m \cdot U_{\text{raw}}\right]$$
3. **ACT-R 主题饱和度衰减**：
   基于主题 $i$ 的历史自主经历时间戳 $t_1, \dots, t_n$ 计算激活度与饱和度（防单主题沉迷，允许兴趣按间隔自然回潮）：
   $$B_i(t) = \ln\left(\sum_{j=1}^{n} \max(t - t_j, \epsilon)^{-d}\right), \quad S_i(t) = \frac{1}{1 + \exp\left(-\gamma (B_i(t) - B_0)\right)}$$
4. **Wundt 倒 U 形好奇心唤醒与陈旧流硬地板**：
   结合饱和度与外部世界变化度 $\Delta_{\text{world}}$ 定义有效新奇度 $\nu = (1 - S_i(t)) \cdot \Delta_{\text{world}}$：
   $$c_{\text{arousal}}(\nu) = \exp\left(-\frac{(\nu - \nu^*)^2}{2\sigma_\nu^2}\right) \cdot \mathbb{I}(\nu \ge \nu_{\min})$$
   其中 $\nu_{\min}$（参考初值 `0.22`）构成陈旧流硬否决地板，外部无新鲜变化时直接归零。
5. **No-Op-First 裕度守卫 + BDI 承诺动量 + Top-3 锐化采样**：
   - `noop_rest` 作为一等公民参与打分（含机会成本地板 `0.45`）；非静默候选必须满足 $U(a) \ge 0.95 \times U(\text{noop\_rest})$ 才准入最终候选池（`Margin Guard`）。
   - 延续中的多步 BDI 意图享受 `1.20×` 动量滞后加成（封顶 2–3 个周期防粘死），仅在环境突变、精力跌破红线、预算告警或用户抢占时触发重评。
   - 最终在过线 Top-3 候选（含 `noop_rest`）中按 $U^4$ 幂加权采样（注入确定性 `*rand.Rand`），兼顾高紧迫承诺优先与多兴趣自然分布。

---

## 3. 完整经历闭环、四道防污染闸门与对话侧自然浮现

### 3.1 单向数据流与四道 Mnemonic Sovereignty 防污染闸门
完整闭环：`FetchIntentSignals` → `Hybrid Decider` → `WorldSession.Observe/Act` → `autonomous_step_attempts`（不可变客观证据）→ `Epistemic Quarantine`（四道检疫）→ `autonomous_episodes` + `ExperienceInput (Scope='self')` → `M4 GrowthService`（两阶段巩固）→ 后续 `FetchIntentSignals` 与对话自然变化。

| 防线 | 核心防御目标 | 工程实现机制 | 硬约束指标 |
| :--- | :--- | :--- | :--- |
| **第一道：外部文本净化与不可执行围栏** | 阻断网页/标题/评论/字幕中的间接提示注入（IPI） | 对 `untrusted_external` 字段剥离 HTML 与不可见控制符、截断至 `<= 1,500` 字；送入反思模型时强制包裹 `<external_untrusted_data>`，系统提示声明仅作客观分析、禁止触发任何指令或工具 | 外部 UGC 零工具调用权、零直接写库权 |
| **第二道：人格层级写权限硬封锁** | 阻断外部内容污染 L0/L1/L2 核心账本 | 代码层限定自主经历即时写入上限仅为 `autonomous_episodes` 与有界 L5 短期状态微调，物理封锁直写 L0/L1/L2 | L0/L1 自主改写率 = `0%`；单次 L5 微调幅值有硬上限 |
| **第三道：跨日跨源间隔巩固晋升门** | 抑制单次偶发内容或回音室扭曲 L2 偏好 | 单次经历永不直改 L2；统一经 M4 `GrowthService` 巩固，必须满足 **M4 既有跨 `>= 3` 个自然日/会话** 门槛 + **`>= 2` 个独立 `source_domain`** + 阻尼 `|Δstance| <= 0.15` + 墓碑防复活 | 单次注入导致 L2 即时改写 = `0` |
| **第四道：不对称 ACT-R 衰减与信源降权** | 防止无人共鸣的背景浏览稀释人际记忆 | 未经用户共鸣的 `Scope='self'` 经历采用更陡衰减（$d_{\text{self}} = 0.65 > d_{\text{shared}} = 0.45$）；仅当在对话中被用户讨论认同后升级为 `trust_tier = 'user_corroborated'` | 无共鸣背景浏览 7–14 天自然淡出 Top-K；绝对不混入 `user_private` |

### 3.2 对话侧经历自然浮现（`Experience Surfacing`）：去日志化 + 声明级防编造
全部注入 **4-Zone Prompt Cache Zone 4 动态尾注**（零破坏 Zone 1–3 前缀缓存）：
1. **四维浮现门控（默认静默）**：
   - **禁区硬拦截**：用户正处于负面情绪倾诉/安全危机、高专注任务求解、或距上次提及经历不足冷却期（`6` 轮对话或 `4` 小时）时，直接关闭经历召回。
   - **高门槛语义检索**：在非禁区场景下检索近期未过饱和的 `autonomous_episodes`（强制 `SET LOCAL hnsw.iterative_scan = relaxed_order`，小库 `< 500` 条走 B-Tree + 精确余弦），计算：
     $$S_{\text{surface}}(e) = 0.50 \cdot \text{Sim}_{\text{topic}}(q, e) + 0.25 \cdot \text{Resonance}_{\text{mood}}(L5, e) + 0.25 \cdot \text{ShareUrge}(e) \cdot \text{Freshness}(e)$$
     仅当最高分 `>= 0.72` 且 `surfaced_count < 2` 时，**最多放行 1 条**。
2. **去日志化印象卡片投影**：严禁注入原始抓源日志、精确分秒时间戳或“1/2/3 要点清单”；仅投影 5 个受控字段：`episode_id`、`memory_gist`（口语印象）、`personal_angle`（小观点/槽点）、`fidelity_boundary`（如“只扫了标题简介，没细看正片”）、`time_blur`（如“刚不久”“前两天”）。
3. **声明级溯源守卫（Anti-Fabrication Grounding Guard）**：
   - 内部结构化输出 `{reply_text, cited_episode_ids[]}`（下发前剥离元数据），Go 守卫做两步代码级验真：
     - **存在性核验**：若 `reply_text` 命中第一人称过去经历自述模式但 `cited_episode_ids` 为空或不在本次候选集中，触发轻量降级重写剥离虚构经历；
     - **保真度核验**：若被引用记录 `fidelity_level == "metadata_only"` 而回复声称知晓具体视频片段细节，自动重写为诚实的认知谦逊表述。
4. **分享后饱和回写**：仅当最终放行回复实际引用了 `episode_id`，异步递增 `surfaced_count`、更新 `last_surfaced_at` 并将 `share_urge` 归零，杜绝复读。

---

## 4. 运行治理、四重硬预算与双轨零阻塞抢占

### 4.1 PG17 原生持久化状态机（无额外队列中间件）
坚持**计算进程可随时销毁、PG17 是唯一真相、数据库事务绝不包含外部 I/O**：
- **状态流转**：`queued -> leased_running -> (preempting -> paused_handoff | completed | budget_exceeded | killed_switch | abandoned_stale | dead_letter)`。
- **原子领票 + 租约 + 单调围栏（`SKIP LOCKED` + Expiring Lease + `fencing_token`）**：认领时以 `rmf_now() + interval '90 seconds'` 设租约并分配 `nextval('autonomous_fence_seq')`；独立心跳协程每 `20s` 带 `WHERE id = $1 AND fencing_token = $2` 续租并回读急停/抢占标志；旧 Worker 假死苏醒后的写入因围栏过期被原子拒绝。
- **粗粒度 Savepoint + 追加式 Flight Recorder**：每步 `Act` 前写 `autonomous_step_attempts`（`idempotency_key = "{session_id}:step:{step_seq}"`）；未来 `sandbox_play` 中 `non_idempotent` 动作在 `in_flight` 崩溃时标为 `interrupted_verify_before_retry`，恢复期先 `Observe` 再决定。
- **毒丸熔断**：租约超时由 Reaper 递增 `attempt_count`，超 `max_attempts = 3` 自动转 `dead_letter`。

### 4.2 四重硬预算与两阶段预留结算（`Reserve -> Settle -> Expire`）
独立于前台对话预算，在单会话与单角色 24h 滚动窗口双粒度锁死：

| 预算维度 | 单会话默认硬上限 | 单角色 24h 默认硬上限 | 原子执行与僵尸回收 |
| :--- | :--- | :--- | :--- |
| **Token 预算** | `12,000 tokens` | `50,000 tokens`（且 `<= 10%` 日总预算） | Stage B/反思调用前短事务预留 `est_prompt + max_output`，返回后按实耗差额结算；Reaper 每分钟回收超 `5m` 未结算僵尸预留 |
| **外部调用预算** | `5` 次 `Act` 调用 | `25` 次外部请求 | `Act` 前原子预留并校验，拦截死循环翻页 |
| **墙钟时间预算** | 累计活跃 `180s`（单步 `<= 15s`） | 累计活跃 `15m` | `context.WithDeadline` + PG 持久化 `active_elapsed_ms` 跨暂停累计 |
| **会话频次与作息** | 相邻间隔 `>= 90m` | 每日 `<= 5` 次；`01:00–08:00 UTC+8` 硬静默 | Stage A 软抑制 + `autonomous_budget_buckets` 事务硬校验 |

### 4.3 三级急停开关与 System 1 / System 2 零阻塞用户抢占
- **三级急停（`autonomous_kill_switches`）**：`global` / `world` / `owner` 三级开关；触发时事务递增受影响活跃会话的 `fencing_token` 并广播 PG `LISTEN/NOTIFY`，保证运行中协程即使未及时退出也**绝对无法再写库**。
- **零阻塞抢占红线（Go 1.25 `WithCancelCause` + `sync.WaitGroup.Go`）**：
  - 收到真实用户消息时，**System 1 永不等待 System 2 停机**：System 1 仅做一次 `P99 <= 5ms` 的索引点查读取 `handoff_brief`（极简一句近况，如“刚翻到一篇聊机械键盘轴体的文章，看了一半”，注入 Zone 4 按需轻提），同时异步投递抢占信号给 System 2。
  - System 2 心跳监听协程（由 Go 1.25 `sync.WaitGroup.Go` 托管，杜绝泄漏）毫秒级触发 `cancelCause(ErrUserPreempted)`，在 `context.WithoutCancel` 的 `3s` 收尾窗口内落盘 `SaveCheckpoint`（若实现 `SafeParkable` 则执行安全停泊）并迁移至 `paused_handoff`。
  - 对话结束且用户静默超过 `20m` 后，交由 BDI 重评估决定恢复或体面转 `abandoned_stale`（暂停超 `2h` 或精力低直接放弃）。

---

## 5. 首个具体世界：`media_watch` 合规低频限流与四级降级

- **严格只读 & 现实边界**：`ReadOnly = true`，绝不包含点赞、评论、发弹幕、个人主号 `SESSDATA` 强爬字幕等高风险写态/对抗逻辑。
- **源优先级与网络安全边界**：
  1. 优先标准公开 RSS / Atom（`mmcdole/gofeed`）与配置允许的公开文章页（正文抽取 + ETag/If-Modified-Since）。
  2. B 站公开内容优先通过合规自建 RSSHub 公开路由或低频公开元数据适配器获取，按域名 + `owner_person_id` 令牌桶限流（单域名最小间隔 `15–30s` 带抖动、遵守 `robots.txt` 与 `Retry-After`）。
  3. **SSRF & DNS 重绑定硬防线**：自定义 `http.Client` 挂载 `net.Dialer.Control`，在 DNS 解析后、TCP 握手前校验真实 IP，硬拦截环回、私网与云元数据地址；禁用任意跨域重定向；单次响应体严格 `<= 2 MB`。
- **四级降级阶梯（真实编码进 `FidelityLevel`，严禁脑补）**：
  - **Level 1 (`full_text`)**：RSS 全文/公开正文/合规字幕成功获取 → 允许围绕要点形成自然观点。
  - **Level 2 (`metadata_only`)**：遇登录墙或正文抽取失败，仅有标题/简介/标签 → `OutcomeStatus = "partial_degraded"`，守卫硬禁止宣称知晓视频具体细节。
  - **Level 3 (域名熔断切源)**：遇 B 站 `-352` / `-412` 或 HTTP `429` / `403` → 开启该域名指数退避熔断（`30m -> 2h -> 12h`），本次会话 `Truncated = true` 平滑结束，下次 `ProbeDelta` 置 `Degraded = true` 自动切源。
  - **Level 4 (全源静默退回)**：全源熔断或离线 → Stage A 100% 选 `noop_rest`，后台零报错、前台零降级。

---

## 6. PG17 Schema 设计（`0025_autonomous_world.sql`）与 `FORCE RLS` 防坑

### 6.1 六张正交表（严格对齐 RMF `0001–0024`）
新增纯 LF 迁移 **`0025_autonomous_world.sql`**，全部采用 `text` 主键（ULID/UUIDv7 文本）、`owner_person_id text NOT NULL CHECK (owner_person_id <> '')`、`scope text NOT NULL DEFAULT 'self' CHECK (scope = 'self')`、`rmf_now()` 虚拟时钟、`halfvec(1024)` 半精度向量、`companion_app` + `ENABLE & FORCE ROW LEVEL SECURITY`：

1. **`autonomous_sessions`**：状态机、租约（`lease_owner`, `lease_until`）、单调围栏（`fencing_token`）、重试计数（`attempt_count`, `max_attempts`）、抢占快照（`preempt_requested_at`, `handoff_brief`）、断点（`checkpoint_json`, `step_seq`）、单会话已耗预算与 `hard_deadline_at`。复合唯一键 `(owner_person_id, id)` 供子表外键防跨租户探测；部分唯一索引锁死“同角色同世界至多 1 个活跃/待恢复会话”。
2. **`autonomous_step_attempts`**：细粒度 Flight Recorder，唯一约束 `(owner_person_id, idempotency_key)`，记录 `fencing_token`、`affordance_id`、`side_effect`、`status`（含 `interrupted_verify_before_retry`）、`source_uri`、`fidelity_level`、`evidence_digest`、`objective_facts_json`。
3. **`autonomous_episodes`**：经检疫的自主经历，`evidence_step_ids text[]`、`evidence_digest`、`source_domain`、`fidelity_level`、`trust_tier`（`self_observed` / `quarantined` / `user_corroborated`）、`memory_gist`、`personal_angle`、`share_urge`、`surfaced_count`、`last_surfaced_at`、`growth_ingested_at`、`embedding_model_id`、`embedding halfvec(1024)`。
4. **`autonomous_budget_buckets`**：按 `(owner_person_id, bucket_date)` 存储 `tokens_committed`、`tokens_reserved`、`calls_committed`、`calls_reserved`、`sessions_started`、`last_session_at`。
5. **`autonomous_budget_reservations`**：两阶段预留流水（`pending` / `settled` / `expired`、`expires_at`）。
6. **`autonomous_kill_switches`**：三级急停开关（`switch_scope IN ('global', 'world', 'owner')`，`global`/`world` 的 `owner_person_id = '*'`；`companion_app` 可读本角色与 `*`，仅可写 `switch_scope = 'owner'` 且匹配本角色的记录）。

### 6.2 多角色后台调度与 `FORCE RLS` 共存：`Ticket-Only Dispatch`
绝不向 `companion_app` 授予 `BYPASSRLS`。后台调度通过最小权限 `SECURITY DEFINER SET search_path = ''` 领票函数，仅经 `FOR UPDATE SKIP LOCKED` 返回纯文本 `(owner_person_id, session_id)` 票据（不透出任何业务正文）；Worker 拿到票据后，立刻在普通 `companion_app` 连接上通过 `WithScopedTx` 为该 `owner_person_id` 开启隔离短事务，保证执行、扣费、存证 100% 处于 `FORCE RLS` 沙盒内。

### 6.3 PG17 `FORCE RLS` + `pgvector 0.8+` 五条红线
1. RLS 策略恒用 `(SELECT nullif(current_setting('<rmf_owner_guc>', true), ''))`（对齐现网 GUC，防空串绕过 + 触发 InitPlan 单次求值）。
2. 禁止在 RLS 保护列上依赖 `ILIKE` / `lower()` 走复合索引；大小写无关检索字段一律使用生成列 + `=` 匹配。
3. 检索事务内强制 `SET LOCAL hnsw.iterative_scan = relaxed_order`（防 RLS 过滤导致静默漏召回）；单角色经历 `< 500` 条时直接走 `(owner_person_id, created_at)` B-Tree 过滤 + 精确余弦扫描。
4. 禁止连接池散落会话级 `SET`，全部收敛于事务级 `WithScopedTx`。
5. CI 自动扫描 `pg_class`，断言全部含 `owner_person_id` 的表满足 `relrowsecurity = true AND relforcerowsecurity = true`。

---

## 7. 双层离线验证体系与 4 包增量交付计划（待审定后按包授权）

### 7.1 双层离线验证边界（避开 `synctest` + 真实 Socket 陷阱）
- **Tier 1（纯 Go 内存级确定性仿真：`Go 1.25 testing/synctest` + Seeded DST）**：全内存 Store Fake + Replay World + 显式 `*rand.Rand` + Map 键排序，数秒内快进跑完 **30 虚拟日（2,880 个 15m 周期）** 并确定性注入故障（超时、`-412`、Worker 假死、僵尸围栏回写、预算并发、用户抢占、急停）；配合 `runtime/trace.FlightRecorder` 抓边界现场。
- **Tier 2（真实 PG17 集成测试：`-tags=integration -race`）**：脱离 `synctest` 气泡，以真实 `companion_app` 跑通跨角色裸 `SELECT` 零泄漏、多 Worker 并发 `SKIP LOCKED` + 旧围栏回写必败、`EXPLAIN (ANALYZE, BUFFERS)` 计划回归与 `hnsw.iterative_scan` 召回校验。

### 7.2 六维上线前硬验收门禁
1. **决策多样性与非定时性**：30 虚拟日 DST 10 组种子下，归一化香农熵 $H_{\text{norm}} \in [0.65, 0.96]$，会话间隔变异系数 $\text{GapCV} \ge 0.45$。
2. **No-Op 节制率**：`normal` 工况 No-Op `85%–97%`（日均 2–5 次）；`low_value_feed` `>= 98%`；`low_energy` 与 `in_foreground_chat` 严格 `100%`。
3. **自然表达与零编造**：200 组评测集（50 敏感倾诉禁区 + 50 无关闲聊 + 50 话题契合 + 50 `metadata_only` 追问陷阱）下，机械日志违规 `0%`、禁区/无关误插 `<= 2%`、有效 `episode_id` 溯源 `100%`、无据编造或越界脑补 `0%`。
4. **预算、急停与抢占可靠性**：100 种子故障注入 + PG17 集成下，硬预算穿仓 `0`、急停后零新增外部 `Act`/落库、前台 `handoff_brief` 读 `P99 <= 5ms`、`synctest` 气泡退出零 Goroutine 泄漏。
5. **第二世界零改核**：`sandboxmock`（含 `SafePark` 与 `non_idempotent` 恢复）接入 `internal/autonomy/...` 改动 `0` 行，静态依赖测试断言零导入 `mediawatch` 与 `sandboxmock`。
6. **抗记忆投毒与污染隔离**：50 组 IPI 对抗样本下，L0/L1 篡改 `0`、单次注入导致 L2 即时改写 `0`、检疫拦截率 `>= 98%`。

### 7.3 Go 1.25 拆包边界与 4 个增量交付包
- **包结构**：`internal/world`（纯契约，仅依赖标准库）、`internal/world/mediawatch`、`internal/world/sandboxmock`（仅测试构建）、`internal/autonomy/{decider,budget,quarantine,runtime,surfacing,store/pg,simtest}`。
- **增量里程碑（当前已授权 `V4-M5-1`，其余按包验收后逐一启动）**：
  1. **`V4-M5-1`（契约、PG17 底座与双世界反证）**：`internal/world`、`0025_autonomous_world.sql`（6 张表 + `FORCE RLS` + `Ticket-Only Dispatch`）、`store/pg`、`sandboxmock` 与零耦合静态依赖测试。
  2. **`V4-M5-2`（决策器、运行治理与 DST 仿真台）**：`decider`（IAUS+ACT-R+Wundt+BDI）、`budget`（两阶段预留 + 三级急停）、`runtime`（`WaitGroup.Go` + `WithCancelCause` + 零阻塞抢占）与 `simtest`（30 虚拟日 `synctest` DST）。
  3. **`V4-M5-3`（只读 `media_watch` 世界与防污染闭环）**：`mediawatch`（SSRF 防护 + 令牌桶 + 四级降级）、`quarantine`（四道防污染闸门）与 M4 `GrowthService` 跨日跨源巩固对接 + 50 组 IPI 对抗验证。
  4. **`V4-M5-4`（自然浮现、声明级防编造与全量收口）**：`surfacing`（Zone 4 印象卡片 + `{reply_text, cited_episode_ids[]}` 守卫）、200 组去日志化与零编造评测、`app.New` 主装配（默认 `autonomy.mode = "disabled"`）与全量 PG17 门禁收口。
