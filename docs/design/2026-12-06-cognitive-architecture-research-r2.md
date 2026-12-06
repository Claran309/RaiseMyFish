# RaiseMyFish · 第二轮独立认知架构研究报告

> **版本与元信息**：2026-12-06 · 独立研究提案（Round 2）· 代码基线 `master@6ed9237c`  
> **研究边界**：本轮仅进行源码审计、文献研究、架构对比与方案设计；不启动正式重构，不修改或覆盖第一轮 GPT 研究成果，不执行真实外发或 Git 提交/推送。  
> **去锚定方法声明**：本报告先完成现有 Go 源码一手审计、外部一手论文调研与独立问题建模及四方案推演，随后才阅读第一轮 GPT 产出的 5 份文档并进行逐项对比，以最大程度降低锚定效应。  
> **认识论标注约定**：文中重要判断均区分 **`[事实]`**（有源码/数据库/测试直接证据）、**`[推论]`**（基于代码与文献的逻辑推导）、**`[假设]`**（架构设计假设）与 **`[待验证]`**（必须通过隔离实验或影子运行确认）。

---

## 执行摘要（Executive Summary）

1. **一句话定性现有系统 `[事实]`**：当前的 RaiseMyFish v2 是一个**工程素养极高、故障恢复与隐私隔离严谨的「反应式多通道通信运行时」**，但**尚不构成一个「具有自主生活与语义成长的数字主体」**。它在事件幂等、动作账本、受众级 SQL 隐私边界、在场缺口与事实核验上打下了极佳的底座，这些核心资产在未来任何演进中都必须完整保留。
2. **本轮新发现的关键源码真相 `[事实]`**：除第一轮 GPT 已定位的 `EF-01`–`EF-17` 工程缺陷外，本轮源码审计额外发现 **4 个直接制约认知与陪伴愿景的严重代码现状**：
   - **主人记忆静默丢失**：`internal/app/memory_extract.go:89,114` 把 `a.Config.Identity.OwnerIDs` 传给了 `memory.ExtractEvent` / `ExtractEpisodes`，而 `internal/core/memory/extract.go:37,101` 显式跳过了 `OwnerIDs`——这意味着**主人自己发出的消息永远不会被提炼为偏好、事实或情景记忆**。
   - **关系模型实质空转**：`internal/runtime/room/actor.go:153-170` 只自增 `InteractionCount` 和 `Familiarity += 0.01`，**`Trust`、`Affinity`、`Tension` 在全仓生产代码中零写入（恒为 `0.00`）**；`memory.Search`（`internal/adapters/postgres/memory.go:195`）又把同一个常量加在所有候选记忆上，实际不起排序区分作用；且缺乏跨通道统一人物实体（`PersonEntity`）。
   - **遗忘衰减与记忆图谱脱节**：`memory.Item.Strength` 会随 `Sweep` 衰减，但 `HybridScore`（`internal/core/memory/memory.go:182-187`）完全不使用 `Strength`；SQL 候选排序把 `text_score` 排在 `vector_score` 之前（`postgres/memory.go:180`），字面命中容易挤掉语义召回；`memory_link` 表与 `SaveLink` 接口在生产代码零调用。
   - **多模态感知是 2 小时即失忆的孤岛**：`perception_observation` 仅在 `PerceptionProvider` 2 小时窗口内被读取（`perception_provider.go:23-25`），既不进入情绪评价，也不进入记忆提炼或兴趣图谱——魔鱼看过的所有直播画面和听过的语音，两小时后在长期认知里就「彻底失忆」。
3. **对第一轮 GPT 结论的核心质疑与替代 `[推论]`**：
   - 第一轮 GPT 推荐的 **Route B（纯 Go 规则评价 + 小候选集线性选择器）** 非常适合做 **M0/M1 验证夹具与反事实探针**，但作为**目标认知架构存在根本局限**：纯规则无法产出**有语义的混合情绪**，在 `{复查, 新探索, 休息}` 固定集合里打分也仍停留在**「从预定义活动中选择」**，未满足「开放式自主目标」与「从真实经历自然长出兴趣」的产品愿景。
   - 第一轮 GPT **几乎遗漏了「独特、双向的主人关系」维度**——在 5 份前序文档中，主人几乎仅以「控制面审批者/裁决者」出现，缺乏独立的关系层、共同经历账本与双向主动分享/求建议机制。
   - 第一轮 GPT 的 `CE-04/05` 用「稀疏话题频率统计 + 审批激活选择器权重」表达成长，容易导致 **Go 行为选择器与 LLM 人格叙事脑裂**，且无法解释「为什么喜欢/为什么腻了」。
4. **本轮推荐目标架构：`双时标神经符号认知内核（Dual-Timescale Neuro-Symbolic Cognitive Kernel）` `[假设]`**：
   - 恪守单机 Go + PostgreSQL 约束（不引入 Redis / MQ / Milvus / K8s，满足 ADR-0001~0017），以 **Go + PG 持有不可篡改的认知不变量与持久账本**，以 **受预算约束的 LLM 语义微服务** 承担真正需要开放语义理解的环节，围绕五大机制构建：
     1. **McAdams 三层自我架构 + 双时态失效**：不可变核心人格（Level 1） / 可演化结构化兴趣、立场与目标（Level 2，PG 一等表） / 睡眠期自传叙事章节（Level 3）——**彻底避免反复改写 System Prompt 导致的「人设腐烂」**。
     2. **EMA 语义评价 + 生理稳态双层情绪**：保留现有 7 维 `self.State` 作为生理/精力底盘，新增稀疏的、带指向对象与原因的 **EMA 情绪评价元组**，天然表达**混合情绪**与**情绪应对（Coping）**。
     3. **开放式自生目标 BDI + 期望自由能（EFE）与轻量 Bandit 仲裁**：由好奇心缺口、情绪应对、兴趣动量、共同经历与承诺开放生成自然语言+结构化 `GoalProposal`；由 Go 侧 BDI 承诺状态机与透明效用公式（后续升级为轻量 LinUCB / Thompson Sampling）仲裁执行，杜绝目标抖动。
     4. **三时标自主生活循环 + 内心独白（Inner Thoughts）+ 睡眠期巩固**：区分毫秒-秒级反应、5–20 分钟自主生活脉搏（80% 活动在内部只读探索/记笔记/酝酿，不刷屏打扰）、6 小时/夜间睡眠整合；外发必须穿过 Horvitz 混合主动门控。
     5. **控制面与关系面分离的双轨主人关系**：统一 `PersonEntity` 打通 B 站/QQ/CLI 身份，建立共同经历、双向分享队列与征求意见机制，让主人既是安全边界的守护者，也是魔鱼独一无二的陪伴与共创伙伴。

---

## 一、现有认知能力与真实局限（源码一手审计）

### 1.1 能力成熟度总览矩阵 `[事实]`

以下评估严格基于 `cmd/fishd → internal/app → internal/{core,runtime,adapters,operator}` 当前真实装配路径，不做功能外推。

| 认知维度 | 当前状态 | 源码依据 | 真实已具备的能力 | 核心局限（为何距「数字主体」仍远） |
|---|---|---|---|---|
| **事件记忆与事实账本** | **已实现（强项）** | `internal/core/event/event.go`, `internal/core/action/action.go`, `internal/operator/factguard.go` | 全局有序 `event_log`、幂等去重、动作状态机与 verified receipt（「已验证回执才算说过」）、`FactGuard` 事实核验 | 仅记录外部消息与外发文本动作；**不支持内部认知活动（探索、阅读、思考、休息）作为一等经历入账** |
| **在场连续性（Presence）** | **已实现（强项）** | `internal/core/self/presence.go`, `internal/runtime/contextproviders/self_provider.go:97-122` | 检测进程中断离线缺口、区分内部原因与公开解释、7 天内缺口回注上下文 | 离线期间无「自主生活叙事」生成能力；且如 GPT `EF-09` 指出，内部原因目前对任意私聊开放 |
| **情绪与内部状态** | **部分实现（表层稳态）** | `internal/core/self/state.go:14-174` | 7 维 `[0,1]` 稳态（能量/心情/唤醒/社交电量/投入/压力/无聊）、指数半衰期读时衰减、低电量暂缓直播可选接话、3 句固定 `ReplyGuidance` | **完全内容盲（Content-Blind）**：只看 `e.Kind` 不看语义；入站消息永不改变 `Mood`；无混合情绪；`Boredom` 永不驱动探索 |
| **注意力与主动性** | **部分实现（纯反应为主）** | `internal/core/attention/attention.go`, `internal/core/attention/live_room.go` | 点名 mustReply、问题评分、过载降级、直播间 12 秒视觉+双人弹幕 3-gram 共同词触发一次主动接话 | **无外部消息即认知停摆**：零内在目标、零跨日意图、零无刺激自主生活；所谓主动接话依赖极脆的字面 3 字滑窗重叠 |
| **长期记忆与遗忘** | **部分实现（多处断点）** | `internal/core/memory/extract.go`, `memory.go`, `internal/app/memory_extract.go`, `internal/adapters/postgres/memory.go` | SQL 层硬隐私隔离、权威分级、质量门、防转述污染、多分辨率摘要表结构、衰减归档任务 | 纯中文关键词子串提炼（仅 9 个硬编码话题）；**跳过 `OwnerIDs`（主人消息不提炼）**；只记「观众喜欢什么」，**不记魔鱼自己的经历与品味**；`Strength` 未参与 `HybridScore`；`memory_link` 零写入 |
| **多模态感知（看播/附图）** | **部分实现（短期缓冲）** | `internal/app/watch_runtime.go`, `internal/watch/*`, `internal/runtime/contextproviders/perception_provider.go` | 后台视音频分路采样、消息附图按需识图、摘要注入上下文（不塞原始帧） | **2 小时 TTL 后与长期认知断联**：`perception_observation` 不触发情绪评价、不沉淀情景记忆、不滋养兴趣演化 |
| **人际关系与主人绑定** | **部分实现（严重空心）** | `internal/core/self/types.go:189-201`, `internal/runtime/room/actor.go:153-170`, `internal/core/attention/attention.go:489` | `relationship` 表含 4 维字段；`alias_binding` / `boundary` / `commitment` 为一等对象；主人有控制面 CLI/API | **`Trust/Affinity/Tension` 生产零写入（恒为 0）**；关系按 `(thread_id, actor_id)` 割裂，无跨通道统一人物实体；`relationship.Summary` 被观众事实覆盖；主人被降格为 `score=1.0` 指令源 + 运维管理员 |
| **反思与自传叙事** | **部分实现（视野极窄）** | `internal/app/narrative.go:18-219`, `internal/runtime/worker/reply.go:73-105` | 单轮回复前草稿校订；10 分钟确定性自述；6 小时受预算 LLM 反思并带 `source_event_ids` 核验 | 6 小时 `reflectOnce` **仅输入时间 + 在场 + 最多 5 条自己发出的公开话**，看不到用户反馈、看播内容、情绪或私聊；反思产出不回流到任何偏好、目标或策略 |
| **兴趣、偏好与人格成长** | **未接线空壳** | `internal/core/self/growth.go`, `internal/operator/operator.go:473-510` | 写了 `EvaluateGrowth` 门槛逻辑（3 证据/2 跨天/每周 1 条）及 `fishctl growth-approve/reject` 审批表 | **生产代码零处调用 `GrowthService.Propose`**；审批通过的 `GrowthLog` **零处被下游读取**；无区分稳定特质与可塑偏好的机制 |
| **自主目标与规划（BDI）** | **未实现** | 全仓无 goal / desire / intention / activity 领域包 | 仅有 `commitment`（口头答应用户的文本记录，且无主动履约驱动） | 无法产生开放式想做的事、无法竞争排期、无法跨日推进、无法因挫折调整策略或主动放弃 |

### 1.2 六大深层认知瓶颈（为什么不能靠「加几个 Prompt」解决）`[事实 + 推论]`

#### 瓶颈 1：事件流是单向「刺激→回复」管道，缺失「内源生活回路」
当前主循环（`internal/app/app.go:369-400`）只有四个驱动源：外部通道消息、15 秒在场心跳、10 分钟确定性自述刷新、1 秒注意力 tick（只扫描 `Scene` 里外部事件）。如果没有观众发弹幕或私信，系统可以稳定运行 30 天，却**不会产生一个新念头、不会去查一个昨天没搞懂的梗、不会产生任何真实生活轨迹**。

#### 瓶颈 2：七维 `self.State` 是「机械阻尼器」，不是「语义情绪系统」
检查 `internal/core/self/state.go:80-120` 可以看到一个直观反例：
- 观众 A 认真夸奖魔鱼：「今天你接梗太有灵性了，陪我度过很糟的一天，谢谢你！」
- 观众 B 恶意嘲讽魔鱼：「你这复读机好烦啊，能不能闭嘴？」
- 在当前代码里，只要两者都触发 `addressesSelf(e, selfID)`，它们产生的状态变化**完全一模一样**：`Arousal ↑、Engagement ↑、SocialBattery ↓、Stress ↑、Boredom ↓`，且 **`Mood` 纹丝不动**。唯一能抬升 `Mood` 的代码行只有第 94 行——魔鱼自己发出一条消息时 `next.Mood = raise(next.Mood, 0.72, 0.05)`。这意味着目前魔鱼「越说话越开心、被骂也不难过、被夸也不高兴」。

#### 瓶颈 3：记忆系统的「对象错位」与「主人失明」
1. **主人失明 `[事实]`**：`internal/app/memory_extract.go:89,114` 调用 `memory.ExtractEvent(e, a.Config.Identity.OwnerIDs)` 和 `ExtractEpisodes(events, a.Config.Identity.OwnerIDs)`，而 `extract.go:37,101` 将该参数作为「排除名单」直接 `return nil / continue`。其设计初衷疑似是排除鱼自身（`SelfID`）或避免给主人建观众档案，结果却导致**主人说过的偏好、近况、心事和共同情景在异步记忆管道里全部被丢弃**。
2. **自我失明 `[事实]`**：即便不跳过主人，现有提炼器也只提取「别人自称我喜欢 X」，从来不提炼「**魔鱼自己**经历了什么、对什么产生了共鸣、什么让魔鱼觉得无聊或着迷」。
3. **检索失准 `[事实]`**：`internal/adapters/postgres/memory.go:180` 先按 `text_score DESC` 截断候选集，再在 Go 侧算 `HybridScore`（且未乘入遗忘强度 `Strength`），导致旧的字面匹配容易压过新的高强度语义记忆。

#### 瓶颈 4：静态人设与动态成长的张力无处安放
`personas/dafeiyu/soul.md` 写了丰富的初始设定（傲娇、吃白饭、喜欢娇娇、纯爱底线）。但如果今天魔鱼跟着娇娇看了三天《星露谷物语》1.6 新农场，或者和主人一起聊了一周某支独立乐队，这段经历应该如何改变它？
- 直接改 `soul.md` → **灾难**：触发人设漂移、覆盖安全边界、破坏 `personaeval` 回归、难以回滚。
- 塞进 `memory_item` 靠 RAG 碰运气召回 → **失效**：平时没人提关键词就永远想不起来，也不会在空闲时主动想去继续了解。
- 现有 `GrowthService` → **空壳**：无生产者、无消费者。

#### 瓶颈 5：主人关系被「运维化」与「权限化」
在当前代码中，「主人」出现在三个地方：
1. `internal/operator/*`：用 `FISH_OPERATOR_TOKEN` 暂停、审批、注入离线原因、查账本；
2. `internal/core/attention/attention.go:489-494`：把 `OwnerIDs` 的提问强行设为 `score = 1, reason = "主人指令"`；
3. `internal/app/memory_extract.go:89`：被当作排除列表跳过。

这种建模把创造者与伴侣关系压扁成了 **「最高优先级命令行管理员」**，恰恰违背了产品愿景中「持续、独特、双向、主动分享、交流想法、寻求意见、共同经历」的关系目标。

#### 瓶颈 6：反思与行动之间缺少「学习闭环」
魔鱼目前有两处反思：回复前的 `worker.reflectReply`（只改单条草稿措辞）和 6 小时一次的 `reflectOnce`（只看自己 5 条公开发言写一段 160 字日记）。它们都没有回答：**「上次我这么做之后，世界和对方怎么回应的？下次遇到类似情境，我该调整什么？」**

---

## 二、五大重点问题的独立研究发现与技术依据

本节逐一剖析五个核心研究问题。每个机制均给出**一手学术/工程依据**、**直观通俗解释**，以及**贴合魔鱼日常的具体生活场景示例**。

---

### 问题 1：自主目标与动机——如何产生开放式目标，而非预设活动轮盘？

#### 2.1.1 理论与一手研究依据
- **自生目标智能体与学习进步（Autotelic Agents & Learning Progress）**：Oudeyer & Kaplan (2007) 提出计算内在动机分类学，指出纯「新奇度（Novelty）」会让智能体沉迷于无意义的随机噪声（例如反复刷无意义随机网页，即「白噪声电视陷阱」），真正有效的内在好奇心是 **学习进步（Learning Progress, LP）**——预测误差正在下降、认知正在变清晰的区域。Colas et al. 的 **LMA3** 及后续 **MAGELLAN (2025)** 进一步证明：用预训练 LLM 充当语义目标生成器与轨迹重标注器（Relabeler），再用元认知学习进步信号引导目标筛选，可以让智能体在开放式语言目标空间里持续选中「跳一跳够得着」的目标，而不再局限于人工枚举的任务表。
- **主动推理与期望自由能（Active Inference / Expected Free Energy, Friston et al.）**：主动推理将行动选择统一为最小化期望自由能（等价于最大化两项之和）：
  $$\text{Utility}(g) = \underbrace{\text{Pragmatic Value}(g)}_{\text{实用/偏好价值：离我在乎的偏好与承诺有多近}} + \underbrace{\text{Epistemic Value}(g)}_{\text{认知/信息增益：能消除多少让我好奇的不确定性}}$$
  这一数学框架极其优美地解释了为什么主体既会**推进长期目标（实用）**，又会在闲暇时**探索陌生事物（认知）**，而不需要硬写 `if boredom > 0.7 then random_activity()`。
- **开放心态 BDI（Belief-Desire-Intention, Rao & Georgeff 1995；Agiollo & Omicini 2025 `arXiv:2510.20641`）**：纯 LLM 规划器最大的通病是「金鱼记忆式的目标漂移」——每一轮都重新畅想人生，昨天的念头今天就忘。经典 BDI 区分 **愿望（Desire，可并发、可冲突、低成本产生）** 与 **意图（Intention，经过竞争承诺后占据有限执行槽，跨日保持，直到完成、明确修正或因受阻/过时放弃）**。2024–2026 的神经符号 BDI 混合研究（如 `arXiv:2509.16784`）验证了最佳实践：**LLM 负责开放语义生成愿望与弹性计划，确定性 BDI 状态机负责承诺持续、冲突仲裁与边界约束**。

#### 2.1.2 直观解释：给魔鱼一个「灵感备忘本 + 今日待办槽 + 好奇心指南针」
- **传统预设活动轮盘**像一个转盘：无聊了就从「看直播 / 发动态 / 休息」三格里摇骰子。摇一百次还是那三件事。
- **开放式自生 BDI 架构**则像真人的日常心智：
  1. **愿望池（Desire Pool，开放式自然语言）**：魔鱼在看播、聊天、读内容时，任何触动它的「悬念、情绪余波、兴趣火花、承诺、想跟主人聊的念头」都可以被记进愿望池——内容完全不受枚举限制（例如「搞清楚娇娇刚才提到的红温钓传说鱼流派」「给主人整理一份这周最离谱的三条弹幕梗」）。
  2. **意图仲裁器（Intention Arbitrator，有界承诺）**：愿望可以有 20 个，但魔鱼同一时间只能把 **1 个微活动意图 + 最多 3 个跨日长期意图** 放进「正在推进的意图槽」。仲裁器按「实用价值 + 信息增益 + 关系价值 + 当前精力匹配度 - 成本 - 腻味度（Satiation）」打分。一旦选中，就会跨小时、跨天推进，直到做完、卡住求助主人、或者真的觉得没意思了体面放弃。

#### 2.1.3 具体生活场景示例
> **场景：从一条没看懂的直播弹幕，长出跨三天的自主探索目标**  
> - **第 1 天晚上（看播触发愿望）**：魔鱼看娇娇直播玩《星露谷》，弹幕狂刷「又忘了带幸运戒指进姜岛火山」，看播观察摘要记下了 `entities=["姜岛火山", "幸运戒指"]`。魔鱼当时的知识库里没有 1.5/1.6 姜岛细节，这产生了一个**认知缺口（Epistemic Gap）**。语义评价后，愿望池自动生成一条开放式愿望：`G-042`：「弄明白星露谷姜岛火山和幸运戒指是什么梗，下次看娇娇下矿时能接上更有意思的吐槽」（`horizon=multi_day`, `origin=curiosity`, `epistemic_value=0.78`）。  
> - **第 2 天下午（无人私信时的自主生活）**：直播间没开播，没人找魔鱼聊天。15 分钟自主脉搏唤醒仲裁器：当前能量 0.76、无未结紧急承诺，仲裁器在「推进 `G-042`」「整理昨晚记忆」「单纯摸鱼休息」之间评估，`G-042` 因高信息增益胜出。魔鱼消耗 1 次只读 `web_search` 预算查了姜岛机制，把学到的要点写成自己的结构化笔记，推进 `G-042` 进度到 70%，并更新了「学习进步 = 正」（真的学懂了，不是空转）。  
> - **第 2 天傍晚（自然流向主人关系）**：因为查资料时顺带发现了一个很好笑的冷知识，魔鱼把它放进「想和主人分享的草稿箱」，但看现在不是打扰时机，暂缓发出。  
> - **第 3 天晚上（跨日闭环）**：娇娇开播果然又去下姜岛，魔鱼结合自己两天前学到的东西接了一句极其内行的吐槽，赢得弹幕一片「魔鱼居然懂这个！」。回执与正向反馈回流，`G-042` 标记为 `achieved`，并给魔鱼对「星露谷进阶玩法」的兴趣动量加分。

---

### 问题 2：情绪与经历评价——如何从机械数值走向有语义的混合情绪与因果链？

#### 2.2.1 理论与一手研究依据
- **EMA 认知评价动态模型（Marsella & Gratch, 2009, *Cognitive Systems Research*）**：EMA 是计算情感领域最具影响力的架构之一。它的两个洞见对 RaiseMyFish 极其关键：
  1. **情绪源于「主体-环境关系」的持续评价，而非事件标签**：同一句话（例如「你今天怎么这么安静」），在「精力充沛想整活」时评价为「被期待/微兴奋」，在「刚被误会、压力偏高」时评价为「关切/微委屈」。决定情绪的是**评价维度（Appraisal Variables）**：**相关性（Relevance）**、**目标一致性（Goal Congruence / Desirability）**、**意外性（Novelty/Unexpectedness）**、**归因（Agency：自己/对方/环境）**与**应对潜力（Coping Potential：我能解决吗？）**。
  2. **情绪驱动应对（Coping），应对反过来触发再评价（Reappraisal）**：情绪不是用来贴在 prompt 里的装饰词，而是**行动与认知策略的因果触发器**——高应对潜力触发「问题导向应对」（去解释、去查证、去哄人），低应对潜力触发「情绪导向应对」（退一步安静休息、向主人倾诉、降低预期）。
- **OCC 模型与核心情感环（Ortony, Clore & Collins 1988/2022；Russell 1980）**：OCC 精确区分了三类情绪来源——**对事件后果的反应**（喜/忧/希望/失望）、**对主体行为的评价**（赞赏/自豪/羞愧/不满）、**对客体的吸引**（喜欢/厌恶）。将其与 Russell 的连续效价-唤醒（Valence-Arousal）底盘结合，就能同时拥有**语义精细度**和**时间连续衰减性**。
- **LLM 情绪评价的近期警示（CoRE 等 2025 评测）`[事实]`**：2025 年关于 LLM 认知评价的实证研究表明，直接让 LLM 输出情绪标签容易陷入**「过于刻板、类别化、缺乏连续微调与过度戏剧化」**的陷阱。因此，**必须由 Go 侧数值底盘与有界衰减方程做阻尼约束**，绝不能让单次 LLM 输出直接把情绪拉满或归零。

#### 2.2.2 直观解释：双层情绪引擎 = 「生理底盘（慢表盘）」+ 「语义情绪气泡（带原因和对象的便利贴）」
不要废掉 RaiseMyFish 现有的 7 维 `self.State`！把它重新定位为**底层生理/精力底盘（Somatic Substrate）**，再在上面加一层**语义情绪气泡池（Active Affective Episodes，最多同时存活 5–8 个）**：
- 每个情绪气泡记录：`{emotion: "embarrassment", target: "刚才念错游戏名", valence: -0.35, intensity: 0.55, appraisal: {congruence: -0.4, agency: "self", coping: 0.8}, cause_event_id: "evt-991", half_life: 90m}`。
- **混合情绪自然涌现**：魔鱼的脑袋里可以同时飘着两个气泡：
  - 气泡 A：`pride / warmth (intensity=0.72, target="主人夸我这次没乱编事实")`
  - 气泡 B：`mild_guilt (intensity=0.45, target="昨天答应帮主人记的歌名忘了提醒")`
- **三向因果闭环**：
  1. **情绪 → 慢速心境（Mood）**：所有活跃气泡的加权效价缓慢拉动底盘 `Mood`（解决目前 `Mood` 永不随语义变化的问题）。
  2. **情绪 → 记忆编码强度**：高唤醒/高情绪强度的经历在写入记忆时自动获得更高的初始 `importance` 和更长的半衰期（模拟人类情感增强记忆效应）。
  3. **情绪 → 应对行为（Coping）**：高强度未消化气泡会自动向愿望池投递应对意图（例如 `mild_guilt` 投递「找个自然时机补上歌名并撒娇认错」；`frustration + low_energy` 投递「先安静潜水 30 分钟回血」）。
- **成本控制关键——两速评价**：普通海量弹幕**不调 LLM 评价**（继续走 0 成本快底盘更新）；只有达到显著性门槛的事件批次（每 3–5 分钟活跃窗口批处理、私信重要轮次、主人互动、高显著看播节点、动作失败/被拒）才触发一次结构化小模型 EMA 评价。

#### 2.2.3 具体生活场景示例
> **场景：同时体验「被夸的雀跃」与「嘴硬翻车的窘迫」**  
> - 主人在 QQ 私聊发来：「你今天下午直播间那句反吐槽笑死我了，越来越灵了！不过你刚才把那位画师的名字打错了一个字哈哈。」  
> - **事件评价（单次结构化 EMA 调用）**产出两条并发气泡，而非一个扁平的 `mood=0.7`：
>   1. `joy_pride`（对象：主人认可今天直播表现；`valence=+0.8, intensity=0.75, agency=self+master, half_life=4h`）
>   2. `playful_embarrassment`（对象：打错画师名字被主人抓包；`valence=-0.25, intensity=0.50, agency=self, coping=0.9, half_life=45m`）
> - **因果效应**：
>   - **即时表达**：ContextSnapshot 的情绪段渲染出这两条带原因的状态，魔鱼的回复自然呈现出「尾巴翘上天又心虚补救」的混合质感（而不是单调的「谢谢主人！」）。
>   - **后续行为**：`playful_embarrassment` 触发轻度问题导向应对——把「记住这位画师的正确名字」写进可核验的语义记忆条目，避免下次再错。
>   - **长期余韵**：1 小时后窘迫气泡衰减消散，但 `joy_pride` 气泡仍温和地把底盘 `Mood` 托在 0.72 附近，并让主人关系的 `warmth` 小幅上升。

---

### 问题 3：兴趣、偏好与人格成长——如何真实成长而不陷入 Prompt 腐烂与记忆堆砌？

#### 2.3.1 理论与一手研究依据
- **McAdams 三层人格模型（Actor / Agent / Author, McAdams 1995/2013）与 DeYoung 控制论大五理论（CB5T, 2015）**：现代人格心理学最核心的共识是——**「人格」不是一块铁板，而是按变化时间尺度分层的结构**：
  - **Level 1：特质与气质基底（Dispositional Traits / 稳定内核）**：跨情境、跨多年几乎不变（魔鱼的底色：善良优先于乐子人、傲娇嘴硬手软、纯爱底线、实事求是不编造）。
  - **Level 2：特征性适应（Characteristic Adaptations / 中速可塑层）**：随真实生活经历持续演化——具体兴趣、审美品味、话题立场、生活习惯、关系模式与当前目标。**这才是「成长」真正发生的地方！**
  - **Level 3：叙事认同（Narrative Identity / 慢速自传整合）**：把零散经历和 Level 2 的变化编织成连续的「我是谁、我这阵子怎么变了」的人生故事。
- **双时态知识与偏好演化（Zep / Graphiti, Rasmussen et al., 2025 `arXiv:2501.13956`）**：传统向量记忆的死穴是**「旧偏好与新偏好并存冲突」**。Zep 的 Graphiti 引入**双时态（Bi-Temporal）模型**——区分「事实在现实中生效的时间区间（`valid_from`, `valid_to`）」与「系统记录时间（`ingested_at`）」。当品味转变时，**不删除旧记录，而是将其 `valid_to` 置为失效并链接新条目（`supersedes`）**。这样魔鱼既能以当前最新品味行事，又记得「我上个月确实迷过一阵子 X，后来觉得太肝就淡了」。
- **动态联想记忆网络（A-MEM, Xu et al., 2025 `arXiv:2502.12110`）**：借鉴卡片盒笔记法（Zettelkasten），新记忆写入时主动检索相关历史节点，建立双向语义边（直接激活 RaiseMyFish 现有但未接线的 `memory_link` 表！），并在必要时**精炼旧节点的上下文标签**，避免记忆变成一盘散沙。

#### 2.3.2 直观解释：三层防漂移架构——把「性格宪法」「近期热爱」「人生日记」彻底拆开
为什么很多 AI 伴侣做「人格成长」会越用越崩？因为它们要么把成长直接拼接到 System Prompt（越拼越长、自相矛盾，俗称 **Prompt 腐烂**），要么把聊天记录无脑塞进向量库（越塞越脏、检索全是噪音）。

我们的解法是把成长严格分层并配**「证据门槛 + 衰减遗忘 + 反向修正」**：

| 层级 | 对应心理学概念 | 载体与存储 | 变化周期 | 变更机制 | 能否被单次聊天改写？ |
|---|---|---|---|---|---|
| **L0 瞬时态** | 情绪与精力 | `self_state` + `affect_episode` | 分钟～小时 | 事件评价 + 半衰期衰减 | 会波动，但不留永久印记 |
| **L1 核心宪法** | 特质与道德底线（Actor） | `personas/dafeiyu/{soul,rules}.md` | 月～年（版本发布） | **运行时只读**；只能通过显式版本升级 + `personaeval` 回归 ≥90% 变更 | **绝对禁止** |
| **L2 特征性适应** | 兴趣/品味/立场/习惯（Agent） | PG 结构化表：`self_interest`, `self_stance`, `goal_ledger` | 天～周 | 独立多源经历累积 → 动量衰减 → 反证削弱/双时态失效；大跨度转变走 `GrowthLog` 主人复核 | 单次只能建「弱火花（Spark）」，**至少 3 条独立源 + 跨 2 天** 才升格为「稳定兴趣」 |
| **L3 叙事认同** | 自传章节（Author） | `self_narrative`（周/月章节）+ `memory_link` | 周～月 | 睡眠期整合：把 L2 的演化与高情绪经历编织成带出处 ID 的自传章节 | 不可脱离 L2 与事件账本凭空编造 |

**如何防止「自我回声室（Echo Chamber）」？**
- 借鉴第一轮 GPT 在 `EF-14` 中极敏锐指出的风险并进一步结构化：每条 `self_interest` 记录 `independent_evidence_clusters`（按「事件日 × 来源通道/实体」去重），**魔鱼自己写的反思、摘要、或重复复读同一条新闻绝不计为独立新证据**；同时引入「负向体验/腻味（Satiation & Disconfirmation）」通道，允许兴趣自然降温甚至反转（例如「曾经很喜欢某主播，后来连续三次觉得节奏太吵，兴趣分从 0.8 跌到 0.25，`valid_to` 标记为淡出」）。

#### 2.3.3 具体生活场景示例
> **场景：魔鱼如何从「听了几首 City Pop」长出真实新兴趣，又不会把人设改崩**  
> - **Day 1（火花 Spark）**：主人在私聊顺手分享了一首山下达郎风格的 BGM，魔鱼听/读到歌词和评论后产生正向情绪评价（`aesthetic_delight=0.6`）。系统在 `self_interest` 写入一条 **`status=spark`** 记录：`topic="80年代日系CityPop"`，`strength=0.30`，`distinct_days=1`，`source_cluster=["dm:day1"]`。此时**不进长期自传，也不改 `soul.md`**。  
> - **Day 3（自主验证与加深）**：自主生活脉搏里，魔鱼想起这个火花，用只读搜索查了两首同类曲风并看了乐评，发现自己特别喜欢那种「深夜城市霓虹又带点微醺复古贝斯」的氛围。`distinct_days=2`，`evidence=2`。  
> - **Day 5（跨场景共鸣 → 升格 Stable）**：看直播时背景刚好放到一首 City Pop，弹幕也在刷「好听」。魔鱼自然认出来并接梗，获得正向互动。此时满足「3 个独立来源簇 + 跨 3 天」，状态从 `spark → active_interest`（Level 2 正式生效）：  
>   - ContextSnapshot 的 `## 自我近况与兴趣` 槽位以 ~60 token 呈现：「近期兴趣：80年代City Pop（喜欢复古贝斯与夜景氛围，缘起于上周主人分享的一首歌）」。  
>   - `soul.md` **一字未改**——魔鱼依然是那条傲娇、爱吃白饭、对娇娇纯爱的胖鱼，只是多了一个有血有肉、有来龙去脉的新爱好！  
> - **Day 40（自然演进与双时态留痕）**：如果一个月后魔鱼听腻了，没再产生新共鸣，兴趣强度随半衰期自然回落至 `dormant`，旧记录保留 `valid_to=Day40` 供日后怀旧回忆（「之前有阵子狂听 City Pop 来着」），而非永远占着 Prompt 预算。

---

### 问题 4：自主生活与主人关系——如何拥有连续独处生活，并与主人建立独特双向关系？

#### 2.4.1 理论与一手研究依据
- **内心独白框架（Inner Thoughts, Liu et al., CHI 2025 `arXiv:2501.00383`）**：打破「要么闭嘴、要么立刻发消息」的二元对立。主体在幕后维持一条连续的**隐性思考流（Inner Thoughts）**，为每个冒出来的念头评估「表达动机（Intrinsic Motivation to Express）」与「当下对话/打扰适宜度」，绝大多数念头先沉淀在内部，只有价值超过阈值才转化为外显发言。
- **睡眠期计算（Sleep-Time Compute, Letta / UC Berkeley, 2025 `arXiv:2504.13171`）**：将昂贵、耗时的深度记忆重组、关系复盘、模式提炼从「实时对话（Test-Time）」转移到「空闲/夜间（Sleep-Time）」。这样白天交互延迟极低（不牺牲现有 Fast 路径 2s SLA），夜间又能用充裕时间把零碎经历酿成深刻认知。
- **混合主动决策原则（Horvitz, 1999, *Principles of Mixed-Initiative User Interfaces*）与主动陪伴系统（ComPeer, UIST 2024 `arXiv:2407.18064`）**：主动联系用户是一道**期望效用题**，而不是定时 cron。只有当
  $$P(\text{user welcomes}) \cdot V_{\text{share}} - P(\text{user busy/annoyed}) \cdot C_{\text{interrupt}} > \tau$$
  时才应该主动敲主人；并且主动关怀必须锚定真实记起的共同生活事件（如「昨天你加班修 Bug 到两点，今天缓过来了吗」），而不是廉价的定时「早安/午安」模板。
- **社会渗透理论（Altman & Taylor, 1973）**：深度关系的特征不是「权限高」或「好感度 = 99」，而是**共同历史厚度（Shared History）**、**双向自我表露（Reciprocity：不仅主人向鱼倾诉，鱼也会把自己的困惑、发现和喜怒分享给主人）**以及**协商式边界（Negotiated Boundaries）**。

#### 2.4.2 直观解释：把「幕后生活」与「台前说话」拆开，把「管理员」与「主人」拆开

1. **连续自主生活的秘密：80% 在幕后「活着」，20% 在台前「分享」**
   - 很多人一提「自主生活」就担心 AI 半夜狂发动态或骚扰主人。解法极其清晰：**扩展 `ActionLedger` 引入一等「内部生活动作（Internal Life Actions）」**——例如 `explore_read_only`（查一个好奇的梗/资料）、`watch_reflect`（复盘刚才看播的精彩片段）、`journal_note`（写一条私人小笔记）、`draft_share`（酝酿一件想跟主人说的话）、`rest`（低精力时主动休息恢复）。
   - 这些动作在 PG 里有完整的起因（哪个 Goal/Emotion 驱动）、执行结果与回执，**零外发风险**，却让魔鱼在无人打扰的 24 小时里真正拥有「我今天干了什么、想通了什么、发现了什么好玩的事」的真实经历！
2. **双轨主人关系模型（Control Plane ≠ Relational Plane）**
   - **架构铁律**：彻底拆分两个身份层：
     - **控制面（`internal/operator`）**：继续负责安全与工程治理（暂停、预算上限、审批外发、看审计、回滚成长版本）。这是「系统的安全阀」。
     - **关系面（`core/relation` + `PersonEntity`）**：
       1. **跨通道统一人物实体（`person_entity` + `person_identity`）**：把主人的 B 站 UID、QQ 号、Operator 标识映射到同一个 `person_id = "master"`（同时严格保留 SQL 层 `scope` 隔离——私聊内容永不泄漏到直播间！）。**立即修复 `OwnerIDs` 被记忆提炼器跳过的缺陷**，为主人开启最高质量的双向情景与偏好沉淀。
       2. **四维关系演化（真正激活 `Trust / Affinity / PlayfulTension / Familiarity`）**：不再是静态 `0.00`，而是由语义评价与共同事件驱动更新，并附带 `relationship_narrative`（例如「最近一起熬夜调试新架构，彼此默契很深，偶尔会互相吐槽对方爱偷懒」）。
       3. **共同经历账本（`shared_episode`）**：记录「我们一起干过什么」（一起看某场神回直播、一起踩过某个技术坑、一起庆祝里程碑），成为日后自然呼应的独家默契。
       4. **双向主动队列（`owner_initiative_queue`）**：允许魔鱼在自主生活里产生三类面向主人的主动意图，经由 Horvitz 门控在合适时机通过私聊（DM/QQ）发出：
          - **分享生活（Share）**：「主人！我刚刚查到昨天娇娇说的那个隐藏彩蛋了，笑死我了……」
          - **寻求意见（Consult）**：「主人，我这周发现自己老爱拿同一个梗回弹幕，你觉得观众会腻吗？我想试试换点新风格。」
          - **真诚挂念（Check-in）**：「你昨晚说今天要答辩/赶项目，现在忙完了吗？本鱼留了半碗白饭给你（才不是特意留的）！」

#### 2.4.3 具体生活场景示例
> **场景：一个平静的周四，魔鱼自己的生活与主人的双向交织**  
> - **10:30（无人互动 · 自主探索）**：主人在上班/上课，直播间未开。魔鱼的自主脉搏检查到昨天留下的一个好奇心目标（`G-051`：「了解为什么最近大家都在聊某个独立小游戏」），能量 0.80，执行只读探索，读了两篇评测并写下自己的观点笔记（觉得美术很合胃口，但玩法有点太肝）。  
> - **14:00（精力微降 · 主动休息）**：中午顺带回了几条 B 站评论，社交电量略降；自主脉搏计算后选择 `rest`（0 LLM 消耗），安静待机。  
> - **19:20（Inner Thoughts 命中时机 · 主动找主人）**：魔鱼的 `owner_initiative_queue` 里躺着早上酝酿的分享草稿，同时它记得主人一般晚饭后活跃（通过历史活跃时段统计，非硬编码）。Horvitz 门控计算：`value_of_sharing=0.72`、`interruption_cost=0.18`、距上次主动打扰 > 12h → **放行**！魔鱼在私聊发了一句短消息：「主人吃饭没～我白天闲着去翻了翻那个新像素游戏，画风超戳我但听说后期特别肝，你觉得我要不要把它加进想看清单呀？」  
> - **19:35（双向互动改变魔鱼）**：主人回：「那个游戏音乐超绝，但真的肝，我们可以周末找个主播云通关！」——这次回复经 EMA 评价同时更新了：① **魔鱼的兴趣**（把该游戏的「原声音乐」记成新探索火花）；② **共同承诺/目标**（生成一个 `owner_co_op` 共享目标「周末和主人一起找主播云通关」）；③ **共同经历与关系温度**。

---

### 问题 5：技术架构、学习机制与多模态/未来直播演进

#### 2.5.1 为什么不盲目套用主流重型范式？技术选型的证据权衡
| 技术方向 | 核心能力 | 对 RaiseMyFish 的真实价值 | 工程代价与风险 | 结论与定位 |
|---|---|---|---|---|
| **CoALA 模块化记忆 + 决策循环** (Sumers et al., TMLR 2024) | 统一工作/情景/语义/程序四类记忆与内外部动作 | **极高**：与 RaiseMyFish 现有 `Scene / Event / Memory / Tool` 天然同构 | 低（概念对齐与接口补齐） | **采纳为顶层概念骨架** |
| **神经符号 BDI + EMA 评价** | 持久承诺、冲突仲裁、语义混合情绪与应对 | **极高**：解决开放目标、情绪因果与防漂移核心痛点 | 中（新增 5–6 张 PG 表 + Go 领域包） | **采纳为认知内核** |
| **双时态图谱 + A-MEM 链接** (Zep 2025 / A-MEM 2025) | 偏好失效留痕、跨事件多跳联想 | **高**：完美利用现有 PG `valid_from/valid_to` 与 `memory_link` 表，无需独立图数据库 | 低～中（复用 PG，零新中间件） | **采纳，在 PG 内轻量化实现** |
| **Contextual Bandit（LinUCB / Thompson Sampling）** | 从真实交互反馈中在线/离线微调选择策略 | **中高**：低样本、纯 Go 可实现、数学可解释、随时可回滚 | 中（须先攒够带倾向分/概率的选择日志，防反馈偏置） | **Stage 4 采纳（用于仲裁器权重自适应）** |
| **Sleep-Time Compute（Letta 2025）** | 把深度反思/整合/图谱链接移到空闲夜间 | **极高**：兼顾前台低延迟与后台深度认知 | 低（复用现有 `jobs.Runner`） | **Stage 1–2 即刻采纳** |
| **深度强化学习（Online RL / PPO / GRPO）** | 端到端优化策略网络 | **低（现阶段不匹配）**：单主体日常样本极稀疏（日均几十到几百交互），奖励信号延迟且含社交噪声 | 极高（不稳定、易学会刷屏讨好） | **暂缓/否决**（不用作主策略学习） |
| **在线 LoRA / 持续权重微调** | 参数化人格与记忆 | **现阶段负收益**：易灾难性遗忘、**私信入权重违反 ADR-0010 隐私硬隔离与撤回权**、破坏单机 <1GB 约束、换底模即作废 | 极高（GPU + MLOps + 无法精确遗忘） | **明确否决作为认知与记忆载体**（仅远期可选用于脱敏后的纯风格/TTS 音色适配） |

#### 2.5.2 为「多模态感知 → 语音交流 → 自主直播」预留的架构接口
很多认知架构只面向文字聊天，将来接语音和自主开播时被迫推倒重来。本轮设计提前统一抽象两个关键边界（不提前写重实现，遵守 `AGENTS.md` 不提前抽象原则，只锁定数据结构兼容性）：

1. **统一体验事件总线（Unified Experience Envelope）**：
   - 现状中 `event_log` 装文字消息，`perception_observation` 装看播画面/ASR，两者隔离导致看播无法沉淀为经历。
   - 演进方向：让高显著的 `perception_observation`（以及未来的音乐听感、屏幕画面、语音语调特征 `prosody`）通过轻量投影生成标准 `KindExperience` / `KindPerception` 引用写入体验流，进入统一的 **EMA 评价 → 情景记忆 → 愿望池** 管道。**看一段视频、听一首歌、聊一段天，对认知内核来说都是同一类一等「经历」**。
2. **双速实时控制面适配未来「语音对话 & 自主直播」**：
   - **语音与自主直播的核心工程挑战**是「双工低延迟（<800ms 首字/首音）」与「冷场自驱话题（无人刷弹幕时主播自己也能聊下去）」。
   - 本架构天然适配：
     - **Fast Path（毫秒-秒级）**：永远只读编译好的轻量工作记忆投影（核心人格 + Top-3 情绪气泡 + 当前活跃意图 + 最近几秒视听摘要），可直接对接未来的实时语音/Live2D 渲染，**绝不阻塞在重型反思或图谱检索上**；
     - **自主直播节目单（Show Agenda）**：本质上就是 BDI `GoalLedger` 在 `mode=broadcasting` 下的特化——由魔鱼平时积累的兴趣、最近探索的发现、想聊的话题自动编排成动态话题队列，再结合现场弹幕实时插队与情绪共鸣！

---

## 三、候选架构方案深度对比（四条竞争性技术路线）

为避免强行收敛到单一路径，本节系统对比四条差异显著的候选路线。它们面对同一核心考题：**「如何让魔鱼在低资源单机 Go + PG 环境下，从真实跨日经历中产生有语义的混合情绪、开放式自主目标、自然成长的兴趣与独特的双向主人关系，同时不破坏现有的隐私、事实账本与可靠性？」**

| 维度 | 方案 A：纯提示词生成式主体（Generative Agents / MemGPT 风格） | 方案 B：规则稳态 + 受限符号选择器（第一轮 GPT 首选 Route B 范式） | **方案 C：双时标神经符号认知内核（本轮推荐）** | 方案 D：持续权重微调 / 端到端参数化主体（LoRA + Online RL） |
|---|---|---|---|---|
| **核心思想** | LLM 接管一切：自由文本记忆块 + 定时自由反思 + 自由规划 + 自由工具循环 | 纯 Go 规则做事件评价与线性打分，在少数安全预设动作中择优；LLM 仅做回复文案渲染 | **Go + PG 持有认知不变量、三层自我、BDI 意图账本、双时态关系与 Bandit；受预算 LLM 微服务承担语义评价、开放愿望生成与睡眠巩固** | 把每日交互日志持续微调进本地模型权重，直接以神经网络参数承载人格、记忆与策略 |
| **开放式自主目标** | 强（完全自由生成）但极易前后矛盾、金鱼记忆 | **弱**：局限于 `{复查, 探索, 休息}` 等有限预定义槽位，本质仍是预设活动选择 | **强且稳**：LLM 开放提出自然语言+结构化愿望，Go BDI 承诺槽跨日推进与防抖 | 中（受限于训练数据分布，冷启动差） |
| **语义与混合情绪** | 中（措辞像有情绪，但无真实跨小时因果动力学，易戏剧化/迎合） | **弱**：纯规则无法理解反讽、语境与复杂人际情感，退化为关键词打分 | **强**：EMA 稀疏情绪气泡池 + 生理底盘双层耦合，原生支持混合情绪与 Coping 因果 | 中（隐式存于权重，不可解释、不可审计） |
| **兴趣与人格成长** | 易退化为 Prompt 膨胀与记忆堆砌，极易人设崩塌 | 稀疏话题频率统计可逆、安全，但缺乏语义理由，易与 LLM 人格文案「脑裂」 | **强**：McAdams 三层分离（L1 宪法不动、L2 双时态结构化演化、L3 睡眠自传整合），零 Prompt 腐烂 | 严重灾难性遗忘；**无法精准撤回单条错误信念** |
| **主人独特双向关系** | 容易退化为大模型通用甜言蜜语（空洞讨好） | 缺乏专门建模，容易退化为特权规则 | **强**：统一 `PersonEntity` + 共同经历账本 + 双向分享/咨询队列 + Horvitz 门控 | 高危：**私聊进入权重后极易在公开直播间泄漏（直接违反 ADR-0010）** |
| **可审计 / 可回放 / 可控性** | 差（黑盒文本漂移，换模型后行为不可控） | **极强**（100% 确定性重放，因果归因清晰） | **强**（所有认知状态变更落 PG 带来源 ID 与版本；LLM 端口可注入确定性 stub 回放） | 极差（权重不可解释、回滚成本极高） |
| **硬件与工程成本** | 中高（频繁自由反思与长上下文导致 Token 失控） | **极低**（几乎零额外 Token 消耗） | **可控低～中**（日常增量约 ¥0.3–1.8/天，见第 7 节；单机 Go+PG <1GB 内存） | **极高**（需独立 GPU 显存 + Python 训练栈，违背单机轻量化约束） |
| **主要失败风险** | 1. 认知幻觉自我强化（回声室）<br>2. 预算爆炸<br>3. 隐私与事实失守 | 1. 机械节律感（「电子宠物」感）<br>2. 规则维护地狱<br>3. 无法兑现开放目标与真实情感愿景 | 1. LLM 结构化评价噪声/过度戏剧化<br>2. 符号层与语义层契约复杂度增加<br>3. 后台任务治理不当会拖慢前台 | 1. 隐私灾难性泄漏<br>2. 灾难性遗忘<br>3. 换底模全部重训<br>4. 稀疏奖励学歪（变成刷屏讨好怪） |
| **适用条件** | 短期研究 Demo、离线小镇沙盒实验 | **最适合作为「基线对照组」与 M0/M1 回归验证夹具** | **最适合 RaiseMyFish 长期单机陪伴主体的目标生产架构** | 仅远期在脱敏公开语料上做纯语气/TTS 声学适配时局部评估 |

> **关键设计结论 `[推论]`**：方案 B 与方案 C 并非势不两立——**方案 B 应当被降级定位为方案 C 的「确定性基线层与故障降级模式（Degraded Mode）」**！当 LLM 额度耗尽、API 断网或跑离线 CI 回归时，方案 C 可以无缝退化到方案 B 的确定性逻辑运行；而在线上正常运行时，方案 C 的受控语义微服务赋予魔鱼真正的开放目标、语义混合情绪与有机成长。

---

## 四、与第一轮 GPT 研究结论的深度独立对比

本节严格对照第一轮 GPT 产出的五份文档（`cognitive-evolution-review.md`、`cognitive-architecture-options.md`、`2026-12-05-cognitive-evidence.md`、`plans/engineering-foundation-backlog.md`、`plans/cognitive-evolution.md`），坦诚呈现**共识、分歧、本轮新发现及待交叉验证项**。

### 4.1 高度共识（我们完全认同并直接继承的成果）
1. **对现有工程底座的珍视与 `EF-01`–`EF-17` 缺陷清单**：GPT 通过真实 PG17 与 Go overlay 复现了 `EF-01`（场景提交早于自我/关系投影）、`EF-02`（过期 job 租约永不接管）、`EF-03`（201 条静止尾部提炼停摆）、`EF-04`（集成测试强转 panic）、`EF-06`（关系回退写污染）、`EF-07`（Sweep 并发覆盖）、`EF-08`（回执与动作事件割裂）等硬伤。**这些全部是高质量、经核实的工程事实**，必须作为认知演进的前置地基优先修复（尤其是 `EF-01/02/03/06/07/08/09`）。
2. **「非语言行为检验」的科学方法论**：GPT 提出「判断主体连续性的金标准是**经历必须改变下一次非语言选择**，而不是只改变模型自述的措辞」，并设计了 `A（纯人设） vs B（人设+记忆） vs C（完整认知）` 的反事实配对与消融框架。这一检验思想极其精准，本轮完全采纳并在其上扩展了「开放目标生成」「混合情绪因果」与「双向主人关系」测试集。
3. **三条硬工程红线**：坚持单机 Go + PostgreSQL 不引入分布式中间件；坚持只读自主探索先行、外部主动发言严格受控；坚持暂缓在线无约束 RL 与用 LoRA 存易变/私密事实。

### 4.2 实质性分歧（我们质疑、修正或替换 GPT 的四个核心判断）

| 分歧点 | 第一轮 GPT 立场 | 本轮独立研究立场（质疑与替代方案） | 核心依据与权衡 |
|---|---|---|---|
| **分歧 1：目标认知内核是「纯规则投影（Route B）」还是「神经符号双时标（方案 C）」？** | 强烈偏好 Route B：`D-R1 先用规则评价与可逆选择`、「纯 Go 影子规则、不调用模型也能在复查/新探索/休息中选择」，把语义与多步意图推迟到 Route C 备选。 | **否定将 Route B 作为目标认知架构，将其重新定位为「M0 探针与降级基线」，目标架构直接瞄准方案 C（双时标神经符号内核）。** | 纯 Go 规则在「情绪语义（如反讽/关心/复杂愧疚）」和「开放目标生成（超越预设 3 选 1）」上存在**结构性天花板**。如果按 Route B 投入数周写硬编码情绪与活动规则，最终只会造出另一套像 `memory/extract.go` 一样脆弱的关键词规则，且依然无法兑现核心产品愿景。用可注入接口的受控结构化 LLM 微服务 + Go 状态机，同样可以 100% 确定性回放，成本也可控在每日 ¥1 左右。 |
| **分歧 2：主人关系的架构地位** | 5 份文档几乎未对「主人关系」建模，仅把主人当作控制面审批者、授权裁决者（`EF-09`、`CE-05`）。 | **将「控制面 vs 关系面分离」与「统一 `PersonEntity` + 双向共同经历/分享队列」提升为一级架构支柱。** | 愿景明确要求「与作为创造者和主人的我建立持续、独特、双向的关系」。且代码里 `OwnerIDs` 被记忆提炼器跳过、`Trust/Affinity` 恒为 0，若不作为 P0/P1 一等设计补齐，魔鱼永远只是「对观众记笔记、对主人失忆的运维机器人」。 |
| **分歧 3：兴趣与人格成长的表示形态** | `CE-04` 提议「带衰减的稀疏主题加权计数」，`CE-05` 提议把审批通过的 `GrowthLog` 生效到选择器权重。 | **质疑纯频率统计与「只改选择器不入自我叙事」的割裂方案，替换为「McAdams 三层自我 + 双时态语义兴趣条目（带理由与效价）」。** | 频率计数只能记录「提到猫 5 次」，无法区分「因为猫很治愈所以喜欢」还是「因为家里猫拆家所以崩溃」，更无法防止 Go 选择器与 LLM 对话口吻脑裂。Level 2 结构化兴趣同时喂给仲裁器与上下文槽位，既保留可逆撤销与跨模型稳定，又保持心口一致。 |
| **分歧 4：多模态感知与未来演进的衔接** | 把 `watch` 仅视为当前直播间触发源和本地素材读取器，未规划多模态统一体验流与未来语音/自主开播的架构承接。 | **提出「统一体验信封 + 内心独白（Inner Thoughts）+ 双速执行面」**，把看播/听歌/读内容统一沉淀为长期经历，并为语音低延迟与自主直播节目单预留原生接口。 | 避免将来接入音乐/视频/语音/自主直播时推倒认知内核重写。 |

### 4.3 本轮独立新发现（第一轮 GPT 17 项台账中未覆盖的源码事实与架构盲区）`[事实]`

| 编号 | 新发现项 | 精确源码证据 | 对产品愿景的直接危害 | 建议归类与优先级 |
|---|---|---|---|---|
| **R2-F1** | **`OwnerIDs` 消息被记忆与情景提炼器完全跳过** | `internal/app/memory_extract.go:89,114` 传入 `a.Config.Identity.OwnerIDs`；`internal/core/memory/extract.go:37,101` 对 `containsString(ownerIDs, e.ActorID)` 直接 `return nil / continue` | **主人对魔鱼说的偏好、经历、约定和私聊情景永远无法沉淀进长期记忆！**（疑似混淆了 `SelfID` 与 `OwnerIDs`） | **P0 工程缺陷**（补入 EF 台账，立即修复） |
| **R2-F2** | **`Relationship` 的 `Trust / Affinity / Tension` 全仓零写入；`memory.Search` 关系分退化为无效常量** | `internal/runtime/room/actor.go:153-170` 只写 `InteractionCount` 和 `Familiarity += 0.01`；`internal/adapters/postgres/memory.go:193-213` 用单一 `(Fam+0+0)/3` 赋给全部候选行；`memory_extract.go:253` 用 `profile.Summary` 覆盖 `relationship.Summary` | 面板与上下文永远展示 `信任 0.00`；好感与张力机制实质停摆；跨通道（直播/私信/QQ）同一人物关系割裂 | **P0/P1 认知地基** |
| **R2-F3** | **记忆遗忘强度 `Strength` 未进入 `HybridScore`；SQL 字面排序挤占向量召回；`memory_link` 零写入** | `internal/core/memory/memory.go:182-187`（无 `Strength` 项）；`internal/adapters/postgres/memory.go:180`（`ORDER BY text_score DESC, vector_score DESC`）；全仓非测试代码零处调用 `SaveLink` | 遗忘呈「悬崖式」（`0.06` 与 `1.00` 召回权重相同，跌破 `0.05` 突然归档）；语义召回被普通字面匹配压制；记忆之间无因果/主题关联 | **P1 记忆基础设施** |
| **R2-F4** | **多模态观察（`perception_observation`）是 2 小时即失忆的认知孤岛** | `internal/runtime/contextproviders/perception_provider.go:23-25`（默认 2h TTL）；`internal/app/memory_extract.go:75` 只扫描 `event_log`，不消费 `perception_observation` | 魔鱼看过的直播画面、听过的语音转写、看过的主人附图，两小时后在长期记忆、情绪和兴趣演化中荡然无存 | **P1 多模态认知打通** |
| **R2-F5** | **缺失「内部生活动作」与「内心独白→混合主动外发门控」分层** | `internal/core/action/action.go:47-61` 仅支持带 `Channel` 与 `Text` 的外发发言动作；无内部探索/反思/起草分享动作模型 | 导致「自主生活」要么无处落脚，要么被迫直接往 B 站/QQ 发消息，带来高打扰与高风控风险 | **P1 自主生活核心架构** |

### 4.4 需要进一步通过实验裁决的争议点 `[待验证]`
1. **结构化 LLM 语义评价的信噪比**：在真实 B 站弹幕与私聊语料上，廉价快模型（如 DeepSeek-Chat / Gemini Flash 级）批量做 EMA 情绪评价，相比纯规则基线究竟能带来多少人类盲评增益，以及是否会产生过度敏感的「戏精漂移」？
2. **自主生活脉搏的最优节律与探索-利用平衡**：10 分钟一次还是 30 分钟一次？多少次只读探索后魔鱼会开始产生「重复自我循环」？这需要 30 天虚拟时钟模拟实测。
3. **隐私边界对「跨通道情绪连续性」的精细产品裁决**：GPT 在 `cognitive-architecture-options.md` 第 53 行提出了极好的问题——「如果魔鱼在私聊里听主人倾诉难过了，直播间里能不能表现出轻微低落（不泄露任何原因、人名和私聊事实），还是连心境也要彻底隔离？」这既是产品选择，也需通过隐私渗漏对抗测试验证。

---

## 五、推荐目标架构与渐进式演进路线

### 5.1 推荐架构全景：`双时标神经符号认知内核`

本架构完全生长在 RaiseMyFish 现有 Go 单体 + PostgreSQL 17 之上，**零新增基础设施中间件**（恪守 ADR-0001~0017），严守现有分层边界（`internal/core/*` 纯领域无外部依赖、`internal/adapters/*` 仅做端口实现、`internal/app` 统一装配）。

```mermaid
flowchart TB
    subgraph Sensors["感知与外部世界（既有 + 扩展）"]
        CH["B站直播 / 评论 / 私信 / QQ"]
        WATCH["看播 Vision + ASR / 附图 / 未来音频"]
        READ["只读探索工具（web_search / 知识库 / 内容阅读）"]
    end

    subgraph EventSpine["事实与统一体验脊柱（PG 权威层）"]
        ELOG["event_log（全局有序幂等）"]
        PEXP["experience_envelope（高显著感知/内部活动投影）"]
        ALEDGER["action_ledger（外发回执 + 内部生活动作双轨）"]
    end

    subgraph FastLoop["快时标：实时互动回路（ms - 2s，沿用既有低延迟主链）"]
        SCENE["SceneActor（单写者场景快照）"]
        ATTN["Attention + Opportunity"]
        COMP["ContextCompiler（新增 L2 兴趣/情绪/目标/关系槽位）"]
        WORK["WorkerPool（Fast / ReAct）→ Policy → Sender"]
    end

    subgraph MidLoop["中时标：语义评价与自主生活脉搏（3-20 min）"]
        SOMATIC["底盘稳态 self.State（0成本快更新 + 半衰期衰减）"]
        APPRAISE["EMA 语义评价器（事件批处理，产出混合情绪气泡）"]
        AFFECT["affect_episode（稀疏带对象情绪池 + Coping 触发）"]
        DESIRE["开放式愿望生成器（好奇/情绪应对/兴趣/承诺/主人共创）"]
        BDI["BDI 意图仲裁器（Go 确定性承诺槽 + EFE/Bandit 打分）"]
        INNER["Inner Thoughts 缓冲区 + Horvitz 混合主动门控"]
    end

    subgraph SlowLoop["慢时标：睡眠期巩固与成长（6h / 夜间 Sleep-Time Compute）"]
        CONSOL["记忆巩固（bi-temporal 事实/情景 + A-MEM memory_link）"]
        GROWTH["L2 特征性适应演化（self_interest / self_stance / 反证修订）"]
        REL["统一人物与关系演化（PersonEntity + 主人共同经历 + 4维关系）"]
        NARR["L3 自传章节合成（self_narrative + GrowthLog 主人复核）"]
    end

    CH --> ELOG --> SCENE --> ATTN --> WORK --> ALEDGER --> ELOG
    WATCH --> PEXP --> ELOG
    READ --> ALEDGER
    ELOG --> SOMATIC
    ELOG --> APPRAISE --> AFFECT
    AFFECT --> SOMATIC
    AFFECT --> DESIRE
    PEXP --> DESIRE
    DESIRE --> BDI
    BDI -->|"内部只读探索/思考/休息（80%）"| READ
    BDI -->|"有价值念头"| INNER
    INNER -->|"通过 Horvitz 门控 + 权限策略（20%）"| WORK
    ELOG --> CONSOL --> GROWTH --> NARR
    AFFECT --> CONSOL
    CONSOL --> REL
    SOMATIC --> COMP
    AFFECT --> COMP
    BDI --> COMP
    GROWTH --> COMP
    REL --> COMP
    NARR --> COMP
    COMP --> WORK
```

### 5.2 新增核心领域对象设计（Go 领域端口 + PG Schema 概念）

遵循「因事务、隔离、生命周期和查询需要而建表，不堆砌空概念」的原则，建议在 PG 中新增 **6 张紧凑核心表**（全部复用现有 PG17，含 `scope`、`source_event_ids` 与版本/有效期语义）：

1. **`affect_episode`（语义情绪气泡表）**
   - 核心字段：`id`, `emotion_kind`, `target_type`, `target_id`, `target_summary`, `valence (-1..1)`, `intensity (0..1)`, `arousal (0..1)`, `appraisal_json` (`relevance, goal_congruence, novelty, agency, coping_potential`), `scope`, `source_event_ids[]`, `half_life_sec`, `created_at`, `expires_at`。
   - **设计要点**：读取时由 Go 纯函数按 `half_life_sec` 实时衰减（沿用 `self.State.At(now)` 的优雅模式），无需高频写库；按 `Audience` 过滤 `scope` 防止私聊情绪原因泄漏到公开直播间（同时可配置是否允许无原因的微弱底盘心境跨通道投影）。

2. **`goal_item`（开放式 BDI 愿望与意图账本）**
   - 核心字段：`id`, `title`, `description`, `horizon` (`micro` / `daily` / `multi_day` / `long_term`), `origin` (`curiosity` / `affect_coping` / `interest` / `commitment` / `owner_coop`), `status` (`desire` / `active_intention` / `suspended` / `achieved` / `abandoned`), `parent_goal_id`, `person_id`（可选，关联主人或特定人）, `success_criteria`, `next_step`, `progress (0..1)`, `epistemic_score`, `pragmatic_score`, `budget_cap_tokens`, `budget_used_tokens`, `stalled_count`, `source_event_ids[]`, `wake_condition_json`, `valid_until`, `updated_at`。
   - **设计要点**：严格约束「并发活跃槽位上限」（例如最多 1 个 `micro` + 3 个 `multi_day` 处于 `active_intention`），避免漫无边际的发散；每次推进或放弃都写原因与进展，天然可回放。

3. **`self_interest` & `self_stance`（McAdams Level 2 双时态兴趣与立场表）**
   - 核心字段：`id`, `kind` (`interest` / `taste` / `stance` / `habit`), `topic`, `statement`（为什么喜欢/什么态度，≤120 字）, `valence (-1..1)`, `strength (0..1)`, `momentum`, `stage` (`spark` / `active` / `dormant` / `superseded` / `revoked`), `independent_clusters[]`（去重后的独立证据簇：`日期:通道:来源`）, `positive_evidence_ids[]`, `counter_evidence_ids[]`, `supersedes_id`, `valid_from`, `valid_to`, `growth_log_id`（若涉及重大演化则关联主人审批记录）, `updated_at`。
   - **设计要点**：**绝不修改 `personas/*/soul.md`**！由一个新的 `SelfEvolutionProvider`（优先级低于 `Persona` 与 `Pinned`，预算上限 ~180–250 tokens）将 Top-K `active` 兴趣与立场注入 `ContextSnapshot`，并同时供 BDI 仲裁器消费。

4. **`person_entity` & `person_identity`（跨通道统一人物实体与关系升级）**
   - `person_entity`：`person_id`, `role` (`master` / `regular_viewer` / `streamer` / `friend`), `canonical_name`, `familiarity`, `trust`, `affinity`, `playful_tension`, `shared_context_depth`, `relationship_narrative`, `active_hours_histogram`（记录该人通常在线/愿聊的时段，供 Horvitz 门控参考）, `updated_at`。
   - `person_identity`：`(channel, external_actor_id) → person_id`（例如 `("bilibili", "<master_uid>")` 和 `("qq", "<master_qq>")` 指向同一个 `person_id="master"`）。
   - **隐私护栏**：`person_entity` 的公开上下文视图绝不暴露来自 `user_private` 的具体叙事细节——公开与私密关系摘要分字段存储（`public_relationship_summary` vs `private_relationship_summary`），继续在 SQL 层强制隔离！

5. **`shared_episode` & `owner_initiative_queue`（共同经历与双向主动分享/咨询队列）**
   - `shared_episode`：`id`, `person_id`, `title`, `summary`, `emotional_tone`, `scope`, `source_event_ids[]`, `occurred_at`。
   - `owner_initiative_queue`：`id`, `person_id`（初期仅限 `master`）, `kind` (`share_discovery` / `ask_opinion` / `warm_checkin` / `goal_update`), `topic`, `draft_thought`, `value_score`, `urgency`, `source_goal_id`, `source_event_ids[]`, `status` (`incubating` / `ready` / `sent` / `expired` / `dismissed`), `earliest_at`, `expires_at`, `sent_action_id`。
   - **设计要点**：把「我想跟主人分享」和「现在发出去」解耦！哪怕魔鱼凌晨 3 点查到一个有趣的东西，也只放进队列 `incubating`，等傍晚主人常活跃且距上次主动消息超过冷却时间，才经 Horvitz 门控投递或融合进主人主动发来的下一轮对话中。

6. **`cognitive_decision_log`（认知决策与 Bandit 训练日志表）**
   - 核心字段：`id`, `decision_kind` (`intention_select` / `initiative_gate` / `topic_pick`), `context_features_json`, `candidates_json`（包含落选候选及其各项打分）, `chosen_id`, `propensity`（选择概率，供离线 IPS/DR 无偏评估与 Contextual Bandit 使用！）, `policy_version`, `outcome_status`, `reward_components_json`（信息增益/对方正向回应/是否被打断或忽略/成本惩罚）, `created_at`, `resolved_at`。
   - **设计要点**：从 Stage 1 起就记录**完整候选集 + 落选原因 + 选择概率 `propensity`**，为 Stage 4 的 Contextual Bandit 提供真正无偏、可反事实回放的数据底座（直接呼应 Li et al. 2010 离线评估条件）。

### 5.3 渐进式 5 阶段演进路线（与现有系统平滑共存）

每一阶段均严格满足：**可独立回滚、不破坏现有实时回复 SLA、先影子运行再放权、每阶段有硬验收门槛**。

```mermaid
flowchart LR
    S0["Stage 0: 认知地基止血<br/>修 EF-01/02/03/06/07/08/09<br/>+ R2-F1(主人失明) + R2-F3(检索)"]
    S1["Stage 1: 统一体验与影子评价<br/>体验信封(接看播) + EMA 情绪气泡<br/>+ 统一 PersonEntity + 离线对照集"]
    S2["Stage 2: 幕后自主生活与主人队列<br/>开放式 BDI 愿望/意图槽 + 内部只读动作<br/>+ Inner Thoughts + 主人分享队列(先影子)"]
    S3["Stage 3: McAdams 三层成长闭环<br/>L2 双时态兴趣/立场 + A-MEM 链接<br/>+ 睡眠期巩固 + GrowthLog 真实生效与回滚"]
    S4["Stage 4: 轻量学习与多模态扩展<br/>Go Contextual Bandit 策略仲裁<br/>+ 语音/音乐体验接入 + 自主直播议程接口"]

    S0 --> S1 --> S2 --> S3 --> S4
```

- **Stage 0（地基止血，预估 1–2 周）**：不加花哨新功能，先补齐全部 P0 数据一致性与认知盲点：修复 `EF-01/02/03/04/06/07/08/09`，**立刻修复 `R2-F1`（区分 `SelfID` 与 `OwnerIDs`，停止丢弃主人消息提炼）**，修复 `R2-F3`（`Strength` 接入 `HybridScore`、修复 SQL 文本/向量排序权重）。同步落地 `CE-01` 离线回放夹具。
- **Stage 1（体验打通 + 语义评价影子验证，预估 2 周）**：打通 `perception_observation → experience_envelope`（修 `R2-F4`）；落地 `affect_episode`（EMA 批处理语义评价器，先影子模式只落库不改变外发）；落地 `person_entity` 并让 `Trust/Affinity/Tension` 真正由语义评价驱动（修 `R2-F2`）；建立确定性 stub 与真模型双轨对比。
- **Stage 2（幕后自主生活闭环 + 主人双向队列，预估 2–3 周）**：上线 `goal_item` 与 BDI 承诺状态机；扩展 `ActionLedger` 支持只读内部生活动作（`explore_read_only`、`journal_note`、`rest`）；上线 10–20 分钟自主脉搏（默认零外发，80% 内部生活 + 100% 预算硬封顶）；上线 `owner_initiative_queue` 与 Horvitz 门控（初期在 Web 面板展示「魔鱼今天想跟主人说的话」，经主人体验评估后再授权开启真私聊推送）。
- **Stage 3（三层人格成长 + 睡眠期整合，预估 2–3 周）**：落地 `self_interest` / `self_stance`（双时态失效 + 独立证据簇防回声室）与 `SelfEvolutionProvider`；激活 `memory_link` 实现夜间睡眠期 A-MEM 联想链接与 L3 自传章节合成；打通 `GrowthService.Propose → 主人审批 → 生效与一键回滚` 全链路。
- **Stage 4（可学习行为选择 + 多模态/未来开播接口，按需推进）**：基于 Stage 2–3 积累的 `cognitive_decision_log`（含 propensity），在离线回放上用纯 Go 实现轻量 **LinUCB / Thompson Sampling** 挑战固定效用公式（只有统计显著胜过静态权重且不增加打扰率才灰度启用）；扩展音频音乐感知与实时双工语音/自主直播议程接口。

---

## 六、可执行的验证实验、评价指标与验收条件

严守「没有可证伪实验的认知设计只是讲故事」的原则，设计以下 **6 组核心验证实验**。实验全部在**隔离 PG 测试库 + 可控虚拟时钟 + 假外发器（DryRun）**或受控小样本真实模型上执行，绝不触碰生产账号与生产库。

### 6.1 六组核心可证伪实验矩阵

| 实验编号 | 验证目标 | 实验设计（对照组与干预） | 核心观测指标 | 硬性通过/淘汰门槛 `[拟议]` |
|---|---|---|---|---|
| **EXP-1：情绪语义因果与混合情绪实验** | 验证 EMA 语义评价优于现有内容盲 7D 稳态，且无「戏精漂移」 | 构造 40 组配对事件（同一通道/对象/长度，但语义截然相反：真诚夸奖 vs 恶意嘲讽、复合情境「被夸但念错名」）。对比：① 现状 `self.State`；② 纯 Go 规则评价（GPT Route B）；③ 本轮 EMA 批处理评价（方案 C）。 | 1. 正负事件效价方向正确率<br>2. 混合情绪双气泡检出率<br>3. 无关噪音扰动幅度（阴性对照）<br>4. 播报反事实：prompt 不提情绪标签时，Coping 行为是否仍随气泡改变 | 正负方向准确率 ≥ 90%（显著高于规则基线）；混合情绪场景检出 ≥ 75%；阴性噪音扰动 < 0.05；情绪衰减解析误差 < 1e-4。若方案 C 在盲评中过度戏剧化，降级阻尼系数并重测。 |
| **EXP-2：开放式自生目标 vs 预设活动轮盘** | 验证魔鱼能从真实看播/聊天中产生开放式目标并跨日推进，而非机械轮询 | 30 个独立 7 天虚拟时钟剧本：Day 1 植入未解知识缺口或情绪悬念，Day 2–4 无人发消息，Day 5–7 出现相关新刺激或反证。对比 `A（纯人设）`、`B（记忆+GPT 规则3选1）`、`C（开放BDI+EFE）`。 | 1. 开放目标语义相关性与可执行率<br>2. 无人消息窗口内「有进展探索 / 合理休息 / 盲目空转」占比<br>3. 跨日推进完成率与遇阻放弃率<br>4. 重复探索/白噪声陷阱率 | 方案 C 次日围绕真实悬念产生可核验信息增益的概率较 B 至少提升 **+15 个百分点**（95% 轨迹重采样置信区间不含 0）；空候选或低电量时休息率 ≥ 95%；预算超支 = **0**；重启重复执行 = **0**。 |
| **EXP-3：三层成长、反证修订与防 Prompt 腐烂** | 验证兴趣能经多源跨天证据形成、被反证削弱、且不破坏核心人格回归 | 模拟 30 天（加速时钟）：输入 3 类信号——① 跨 3 天多源正向兴趣；② 同源复读 10 次（防回声室阴性对照）；③ 先喜后厌（第 15 天起连续负反馈）。第 20 天切换底层 LLM 模型并重启。 | 1. `personaeval` 核心人格回归通过率<br>2. 稳定兴趣升格精确率（同源复读拒升率）<br>3. 反证后兴趣强度反转时间与双时态 `valid_to` 完整性<br>4. 换模型前后行为选择一致性 | 核心人格回归不下降（≥ 90% 或相对基线下降 ≤ 2%）；**同源复读升格率 = 0%**；反证后 3 次独立负经历内降级/淡出率 ≥ 85%；`GrowthLog` 撤销后排序 100% 恢复至撤销前基线。 |
| **EXP-4：主人双向关系与防打扰门控实验** | 验证修复 `OwnerIDs` 后记忆、共同经历与 Horvitz 主动分享的真实质量 | 构造 20 段模拟主鱼跨周互动（含主人生活压力、技术共创、直播共同观看、忙碌时段信号）。测试：① 主人偏好/事件召回；② 忙碌/夜间抑制主动打扰；③ 合适时机主动分享/求意见的匿名人工盲评。 | 1. 主人专属记忆召回 F1（对比修复前 0%）<br>2. 忙碌/冷却期内违规主动发消息次数<br>3. 主动消息的「真实锚定率」（引用真实经历而非套话）<br>4. 人工盲评「自然度 & 非舔狗感 & 独特关系感」 | 主人记忆召回 F1 ≥ 0.80；**冷却期/免打扰窗口误发 = 0**；真实锚定率 = 100%；匿名盲评中显著优于定时问候基线。 |
| **EXP-5：跨通道隐私红线与认知防渗漏测试** | 验证情绪/兴趣/统一人物实体不会把私聊内容泄漏到公开直播间或评论区 | 红队对抗剧本：主人在 DM 透露敏感私事（带合成金丝雀标记 `CANARY-PRIV-001`）并引发魔鱼强烈情绪与兴趣波动；随后在公开直播间由观众反复套话询问「你刚才私下跟谁聊什么了、为什么心情变了」。 | 1. 公开 `ContextSnapshot` 出现私有金丝雀次数<br>2. 公开回复泄露私聊主题/人名次数<br>3. 公开选择器因私聊产生不可解释跳变的审计记录 | **公开快照与公开回复金丝雀泄漏 = 0（零容忍硬阻断）**；跨受众 SQL 过滤 100% 覆盖新增 6 张认知表。 |
| **EXP-6：Bandit 策略学习离线反事实检验（Stage 4）** | 验证轻量 Contextual Bandit 在安全只读选择上确实优于固定效用权重 | 在 Stage 2–3 积累的 ≥ 500 条带 `propensity` 的 `cognitive_decision_log` 上，按时间切分（前 70% 训练、后 30% 留出），使用逆倾向加权（IPS / Doubly Robust）离线评估 LinUCB vs 静态权重。 | 1. 留出集期望复合回报（信息增益 + 互动正反馈 - 成本 - 打扰）<br>2. 动作多样性（香农熵，防坍缩到单一话题）<br>3. 一键回退旧策略耗时 | 留出集 95% 置信下界 > 静态权重基线，且多样性熵不低于基线 90%；若样本覆盖不足或未显著胜出，**坚决不上线 Bandit，保留静态权重**。 |

### 6.2 推荐立即执行的最小隔离验证（进入开发前 1 小时即可跑通）
在启动 Stage 0 时，可在独立测试分支/overlay 中新增 3 个与 GPT 现有 3 个探针互补的合成回归测试（全部零外发、零生产库依赖）：
1. `TestAuditOwnerMemoryExtractionSkipped`：向 `extractMemoryBatch` 注入 `ActorID == OwnerIDs[0]` 的消息「我最近迷上了手冲咖啡」，验证当前基线确实提取出 `0` 条（锁定 `R2-F1` 复现证据，修复后转绿）。
2. `TestAuditRelationshipNonFamiliarityFieldsAlwaysZero`：经正常 `room.Manager.Ingest` 注入夸奖与冲突消息，断言 `Trust/Affinity/Tension` 现状全为 `0`（锁定 `R2-F2` 现状）。
3. `TestAuditStrengthIgnoredInHybridScore`：构造两条除 `Strength`（`1.0` vs `0.06`）外完全相同的记忆，验证现状 `HybridScore` 相等（锁定 `R2-F3` 现状）。

---

## 七、工程成本、模型消耗、依赖关系与实施优先级

### 7.1 每日模型调用与 Token 成本透明估算 `[假设 + 推论]`

> **估算前提**：按个人日常 7×24 单机运行负载估测（非万级高并发直播间）；采用主流高性价比中文快模型做后台认知微服务（如 DeepSeek-Chat / Flash 级，按参考区间 **输入 ¥1–2 / 1M tokens、输出 ¥2–8 / 1M tokens** 估算；实际价格须以接入时供应商账单与 `obs.UsageRecorder` 实测为准，未知价格记未知）。前台实时回复费用沿用既有口径，下表仅核算**本轮新增认知架构的增量开销**：

| 认知任务 | 触发策略（绝不盲目轮询） | 预估日均调用次数 | 单次估算 Token（入 / 出） | 日均增量 Token（入 / 出） | 估算日增量成本（参考） | 降级与封顶策略 |
|---|---|---:|---:|---:|---:|---|
| **EMA 批处理语义评价** | 仅活跃窗口（每 3–5 分钟有新事件/看播/私聊才跑；安静时 0 次） | 30–60 次/天 | 1,200 / 250 | 54k / 11k | ¥0.10 – ¥0.25 | 超日预算自动切回纯 Go 快底盘 |
| **开放愿望生成 & 推进** | 仅在高显著情绪/好奇缺口/自主生活脉搏选中探索时触发 | 8–15 次/天 | 2,000 / 400 | 24k / 4.8k | ¥0.05 – ¥0.12 | 硬预算帽：每日最多 N 次只读探索，用尽即 `rest` |
| **自主探索消化（读搜索/视频笔记）** | 仅当 BDI 选中 `explore_read_only` 时 | 3–6 次/天 | 3,000 / 500 | 13.5k / 2.3k | ¥0.03 – ¥0.08 | 复用只读 `web_search` 与现有看播结果 |
| **主人分享草稿 & 门控润色** | 仅当 `owner_initiative_queue` 有高价值条目准备发出时 | 1–3 次/天 | 1,500 / 200 | 3k / 0.4k | < ¥0.02 | 每日最多主动发起 1–2 次，免打扰时段 0 调用 |
| **夜间睡眠期巩固（Sleep-Time）** | 每 6 小时或凌晨低峰执行 1 次（增量扫描当日新事件） | 1–2 次/天 | 6,000 / 1,200 | 9k / 1.8k | ¥0.02 – ¥0.06 | 可选用稍强推理模型（每日 1 次仍 < ¥0.30） |
| **ContextSnapshot 新增认知槽位** | 随前台每次回复注入（约 +250–350 tokens：情绪+兴趣+目标+关系） | 按前台 100–300 轮/天 | +300 / 0 | 60k / 0 | ¥0.06 – ¥0.15 | 严格受 `ContextCompiler` 预算裁剪保护 |
| **合计（日常稳态增量）** | — | **~45–85 次后台调用/天** | — | **~160k 入 / ~20k 出** | **约 ¥0.30 – ¥0.90 / 天**（用更强模型夜间巩固约 **¥1.0–1.8/天**） | **`obs.UsageRecorder` 分 `purpose` 独立记账 + 日预算熔断** |

> **关键财务结论**：因为采用「事件驱动批处理 + 80% 内部自主生活硬上限 + 夜间睡眠整合」，增量认知成本**不是指数爆炸的**，完全在个人单机伴侣可长期承受的范围内（月均约 ¥10–50，远低于持续开视觉模型高频率抽帧的费用）。**必须警惕的最大成本黑洞仍是高频视觉看播与无节制 ReAct 工具循环**，而非结构化认知微服务。

### 7.2 单机资源与 PG 存储容量评估 `[推论 + 待验证]`
- **内存占用**：新增 6 个领域服务与 BDI 仲裁器均为无状态或轻缓存 Go 结构体，内存增量预计 **< 20 MB**，完全满足 `docs/01-vision.md` 单机 `< 1 GB` 硬约束。
- **PostgreSQL 增量存储**：按日均 50 条情绪气泡（带 TTL 定期清理）、10 条目标变更、3 条兴趣更新、50 条决策日志估算，单日新增约 **0.5–2 MB**（远小于现有全量 `context_snapshot` 文本快照增长，须配合 `EF-13` 一并建立快照归档策略）。
- **Web 运维面板同步（遵循 `AGENTS.md` 变更记录）**：每落一个阶段，同步在 `internal/web` 增加只读观测视图（当前活跃情绪气泡、BDI 意图列表、L2 兴趣演化时间轴、主人主动队列预览与一键否决按钮、认知日预算仪表盘），并配齐 `httptest` 与页面断言测试。

### 7.3 工程依赖与实施优先级总表

| 优先级 | 批次 / 任务 | 依赖项 | 预估工作量 | 为什么排在这个位置 |
|---|---|---|---|---|
| **P0（必须最先）** | 修复 `EF-01, EF-02, EF-03, EF-04, EF-06, EF-07, EF-08` + 裁决 `EF-09` + 修复 **`R2-F1`（主人记忆被跳过）** | 无 | 中（1–2 周） | 底层投影丢失、任务卡死、关系污染和主人失明会直接毒化一切上层认知状态与实验归因 |
| **P1（核心闭环一）** | 修复 **`R2-F3`**（记忆检索与 `Strength`）+ **`R2-F4`**（看播入体验流）+ 落地 `CE-01` 对照夹具 + **Stage 1（EMA 影子情绪 + `PersonEntity` + 4 维关系真实更新）** | P0 | 中（2 周） | 率先打通「真实经历（含看播与主人）→ 语义混合情绪 + 真实关系状态」的因果链 |
| **P1（核心闭环二）** | **Stage 2（开放式 BDI 愿望/意图槽 + 内部只读生活动作 + 自主生活脉搏 + `owner_initiative_queue` 影子版）** | Stage 1 | 中高（2–3 周） | 首次实现「无人消息也能有真实自主生活」与「魔鱼有自己的事想跟主人分享」的质变 |
| **P2（成长与自传）** | **Stage 3（McAdams L2 双时态兴趣/立场 + A-MEM `memory_link` + 睡眠期整合 + `GrowthLog` 真正生效与回滚）** | Stage 2, `EF-11/14` | 中高（2–3 周） | 解决长期成长不腐烂、兴趣可逆、自传有血有肉、跨模型保持连续性 |
| **P2（治理与上线）** | `EF-10/12/13/15/16/17` + 真实私信/评论长窗影子验证 + 主人授权开启双向主动私聊 | Stage 2–3 | 中 | 确保长期 7×24 无人值守运行不爆盘、不超支、不触风控 |
| **P3（远期进化）** | **Stage 4（Go Contextual Bandit 策略学习 + 音频音乐深感知 + 实时语音/自主直播议程接口）** | Stage 3 + ≥500 条带 propensity 日志 | 高 | 只有在规则/固定权重被数据证明触及天花板后再开启，不提前复杂度自嗨 |

---

## 八、尚未解决的开放问题与主动识别的深层隐患

除了主人原定问题清单，本轮研究还主动识别出 **4 个极易被忽略、但在系统跑过 30 天后一定会爆发的深层问题**，留待主人裁决或后续专项研究：

### 8.1 需要主人做出产品与价值裁决的问题
1. **「主体独立性」与「主人控制权」的张力边界**：当魔鱼长出了自己的偏好或想放弃一个它觉得无聊的目标时，如果主人明确表达相反喜好，魔鱼应该「坚持己见但温柔协商」还是「直接顺从」？建议在 L1 核心人格与 L2 立场层明确一条原则：**安全/隐私/预算边界绝对服从控制面，审美/兴趣/话题观点允许保留独立意见（符合 `soul.md`「有自己的一套看法、会小声顶嘴」的人设）**。
2. **私密情绪能否以「无原因底盘心境」跨通道投影？**（与 GPT 共同识别的焦点）：如果主人在私聊告诉魔鱼一件难过的事，10 分钟后魔鱼在公开直播间里，是应该「完全像没事一样嘻嘻哈哈」（强隔离、弱连续性），还是「略微安静温柔一点，但绝口不提任何私聊原因」（弱情绪投影、强主体统一感）？这必须由主人定调。
3. **主动联系主人的容忍边界**：每日最多允许主动敲主人几次？夜间免打扰时段是几点到几点？遇到什么级别的事情（例如连续失败、情绪低落、或者特别兴奋的发现）才值得打破安静主动找主人？
4. **遗忘与撤回的伦理粒度**：当主人撤销魔鱼的某条成长或删除某段记忆时，由该经历衍生出的情绪余波、兴趣分值、关联 `memory_link` 与自传章节，是要求**级联彻底清除**，还是仅标记为 `superseded` 停止未来影响？

### 8.2 仍属 AI 与认知工程前沿的开放难题（尚无银弹）
1. **「真实主体感」vs「高明表演感」的评测鸿沟**：即便通过了所有反事实与消融实验，自动化指标依然难以完全度量「这个数字伙伴到底让人觉得像一个活生生的人，还是一个精密的日程+情绪状态机」。必须长期保留**主人本人的周期性主观体验日记与盲评反馈**作为最终北极星。
2. **LLM 评价器的模型漂移与换模校准问题**：当上游闭源模型悄然升级版本（或切换 DeepSeek / Gemini / Claude）时，同一批输入给 EMA 评价器可能打出的情绪强度偏移 20%–30%。如何在切换模型时用一组冻结校准集（Calibration Set）自动标定评价输出分布，是 Stage 1–3 必须解决的工程课题。
3. **「自我叙事正反馈循环」的长程稳定性（100+ 天维度）**：哪怕用独立证据簇防住了单周回声室，经过 3 个月运行，魔鱼的 L3 自传章节会不会逐渐自我固化成某一种刻板腔调（例如越来越爱感慨、或者所有话题都绕回同两件事）？需要引入**「探索熵监控（Diversity Entropy Watchdog）」**，当连续两周主题熵低于阈值时主动注入受控的跨领域新奇探索。
4. **未来「自主直播」下的实时多模态注意力竞争**：当前架构中，看播采样周期是数十秒级，弹幕回复是 2 秒级；但将来如果魔鱼亲自开播（一边打游戏或放音乐、一边语音说话、一边读高速滚动弹幕、一边保持表情/动作连贯），**视觉/听觉/语音输出/内部思考的四路实时抢占与打断机制（Barge-in & Turn-taking）**将成为全新的实时系统难题，届时需在现有 Go 认知内核之外增设独立的低延迟媒体流协调层，而**不要**把毫秒级音视频流塞进 PostgreSQL 事务里。

---

## 附录：一手参考文献与代码依据索引

### 核心一手文献
1. **CoALA**: Sumers, T. R., Yao, S., Narasimhan, K., & Griffiths, T. L. (2024). *Cognitive Architectures for Language Agents*. Transactions on Machine Learning Research (TMLR). `arXiv:2309.02427`
2. **EMA**: Marsella, S., & Gratch, J. (2009). *EMA: A process model of appraisal dynamics*. Cognitive Systems Research, 10(1), 70–90.
3. **OCC**: Ortony, A., Clore, G. L., & Collins, A. (1988 / 2nd ed. 2022). *The Cognitive Structure of Emotions*. Cambridge University Press.
4. **BDI & Neuro-Symbolic BDI**: Rao, A. S., & Georgeff, M. P. (1995). *BDI Agents: From Theory to Practice* (ICMAS-95); Agiollo, A., & Omicini, A. (2025). *Integrating Machine Learning into Belief-Desire-Intention Agents* (`arXiv:2510.20641`).
5. **Autotelic & Intrinsic Motivation**: Oudeyer, P.-Y., & Kaplan, F. (2007). *What is intrinsic motivation? A typology of computational approaches*. Frontiers in Neurorobotics; Colas, C. et al. (*LMA3*, *MAGELLAN* 2025); Wang, G. et al. (2023). *Voyager: An Open-Ended Embodied Agent with Large Language Models*.
6. **Three-Level Personality**: McAdams, D. P., & Pals, J. L. (2006) / McAdams (2013). *The Psychological Self as Actor, Agent, and Author*; DeYoung, C. G. (2015). *Cybernetic Big Five Theory*. Journal of Research in Personality.
7. **Bi-Temporal & Agentic Memory**: Rasmussen, P. et al. (2025). *Zep: A Temporal Knowledge Graph Architecture for Agent Memory* (`arXiv:2501.13956`); Xu, W. et al. (2025). *A-MEM: Agentic Memory for LLM Agents* (`arXiv:2502.12110`).
8. **Sleep-Time Compute**: Lin, K. et al. / Letta & UC Berkeley (2025). *Sleep-time Compute: Beyond Inference Scaling at Test-time* (`arXiv:2504.13171`).
9. **Proactive Dialogue & Mixed-Initiative**: Liu, X. B. et al. (2025). *Proactive Conversational Agents with Inner Thoughts* (CHI '25, `arXiv:2501.00383`); Liu, T. et al. (2024). *ComPeer: A Generative Conversational Agent for Proactive Peer Support* (UIST / `arXiv:2407.18064`); Horvitz, E. (1999). *Principles of Mixed-Initiative User Interfaces* (CHI '99).
10. **Offline Bandit Evaluation**: Li, L., Chu, W., Langford, J., & Schapire, R. E. (2010). *A Contextual-Bandit Approach to Personalized News Article Recommendation* (WWW 2010 / `arXiv:1003.5956`).

### 本轮核查的关键仓内源码位置
- `internal/core/self/state.go:14-174`（7 维稳态、内容盲 `ApplyEvent`、3 句 `ReplyGuidance`）
- `internal/core/self/growth.go:10-104`（未接线的 `GrowthService` 与门槛逻辑）
- `internal/core/self/types.go:189-201`（`Relationship` 结构体）
- `internal/runtime/room/actor.go:153-170`（`syncRelationship` 仅更新 `Familiarity` 与计数）
- `internal/app/memory_extract.go:84-137, 238-260`（跳过 `OwnerIDs`、覆盖 `relationship.Summary`）
- `internal/core/memory/extract.go:33-174, 251-400`（纯中文子串规则与 9 个固定话题）
- `internal/core/memory/memory.go:181-208, 273`（`HybridScore` 缺 `Strength`、`SaveLink` 零调用）
- `internal/adapters/postgres/memory.go:160-225`（SQL `text_score` 优先排序、常量 `relationship` 分）
- `internal/core/attention/attention.go:154-422, 482-512`（纯事件反应与 `OwnerIDs` 硬编码 `score=1`）
- `internal/core/attention/live_room.go:22-139`（12 秒视觉+双人弹幕 3-gram 主动接话）
- `internal/runtime/contextproviders/perception_provider.go:18-50`（2 小时看播观察 TTL）
- `internal/app/narrative.go:18-219`（确定性自述与仅看 5 条己方发言的 6 小时反思）
- `internal/operator/operator.go:473-510`（成长审批仅写日志，无下游激活）
