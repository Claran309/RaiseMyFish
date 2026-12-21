# ContextSnapshot v2

## 1. 唯一入口

模型每轮只收到一个 `ContextSnapshot`。调用方不再分别拼 Persona、Memory、Viewer、
Conversation、Knowledge、RecentSelf 等 prompt 片段。

`ContextCompiler` 只做：

1. 聚合 provider；
2. 固定顺序；
3. 预算裁剪；
4. 渲染；
5. 生成 manifest。

它不写 SQL、不调用 LLM、不访问平台 SDK。

## 2. 固定段

| 段 | 内容 | 是否可裁 |
|---|---|---|
| safety | 事实、隐私、回执、称呼、未知边界 | 不可裁 |
| constitution | 外部提供的 L0 静态文本，默认空 | 不可裁 |
| persona | 人格核心 + 通道口径 | 不可裁，但有段内预算 |
| tool_schemas | 工具轮从注册表取稳定顺序、参数与说明 | 整段保留或省略 |
| self | SelfCard、在场、状态、叙事、承诺 | 可裁 |
| scene | SceneDigest、社会观察 | 不可裁 |
| pinned | 称呼、边界、承诺结构化事实 | 不可裁 |
| trigger | 本轮 Opportunity 的真实触发事件、发送者、目标用户、合并原因 | 不可裁 |
| participants | 被点名者/高显著参与者的关系卡 | 可裁 |
| perception | 最近看播/ASR/视觉 Observation 摘要 | 可裁 |
| memory | MemoryBrief（authority/scope/provenance） | 可裁 |
| knowledge | KnowledgeBrief | 可裁 |
| recent | 本线程最近原文 | 可裁 |
| tools | 本轮工具证据 | 可裁 |
| policy | 隐私、事实帧、账本提示 | 可裁 |

## 3. 预算

- 全局 `context.max_prompt_tokens` 默认 12000。
- 直播人格段上限 3000 tokens；私信/评论/QQ 上限 6000 tokens。
- 同一通道口径和工具集下，静态段排在动态段之前。普通快速回复无工具定义，原生调用仍传结构化工具参数。
- 预算先满足必需段。策略和本轮工具证据优先于被动记忆、最近消息和知识。记忆从低分端、最近消息从旧端按完整条目裁剪，同步缩减快照和来源清单。
- `BudgetManifest` 记录每段估算 token、是否纳入、是否截断、被丢弃段。
- 中文截断按 `EstimateTokens` 二分计算，并预留渲染标题开销；测试断言 Rendered 不超上限。
- 非 mandatory provider 失败写 `Manifest.Degraded`（section/code），不再静默消失。

## 4. 注入内容

- `participants`：DisplayName/Alias/Relationship + `ParticipantCard.Facts`；Facts 来自 viewer profile 与当前 audience 可见 memory。
- `trigger`：按顺序列出当前要回复的事件 ID/文本/时间/发送者，明确“本轮要回复谁”；
  工具循环的 Question、工具默认查询文本与 reply target 都从这里解析，不从 scene latest 猜测。
- `memory`：结构化事实、viewer preferences、episode 与最近 `memory_summary`（`MemoryBrief.Summaries`）。
- `self`：SelfCard.Gap、RecentActions、Narrative、Commitments。
- `tools`：本轮 ReAct 工具 Evidence，作为最终 ContextSnapshot 的一部分。
- `perception`：只放摘要/OCR/ASR 文本，不放原始帧或媒体二进制。

## 5. Manifest

`ContextSnapshot.Manifest` 记录：

- snapshot id、thread id、event seq、scene version、opportunity id；
- persona/scene/self/memory/event/trigger 的 item refs；
- policy hints；
- budget manifest；
- 创建时间。
- provider 失败列表（degraded）。

`/api/explain` 与 `fishctl explain` 用它回答“为什么这样回复”。

## 6. 隐私

- Context provider 只通过 repository 读取；repository 在 SQL 层过滤 scope。
- 公开直播上下文不能读取 `user_private`。
- DM/QQ 私聊上下文只读取当前 peer 的私有记忆。
- `recent` 段还会用 `event.Visible` 做二次纯函数检查。
- 隐私不依赖 prompt 自觉。

## 7. Roadmap V4.0 上下文编译演进目标（`V4-M0-1` 已实施，`M1` 待实施）

> 以下为 2026-12-19 Roadmap V4.0 Rebaseline 确立的目标规范，对应 [plans/roadmap.md](../plans/roadmap.md) `V4-M0-1` 与 `M1`。

1. **Prompt Cache 静态前缀重排（`V4-M0-1`）**：将跨轮稳定的 `safety`、`constitution (L0)`、`persona (L1)` 与工具定义固定在渲染前缀最前，将高频变化的 `self`、`scene`、`trigger`、`participants`、`memory`、`recent`、`tools` 后置，修复原有 `Self(20)`/`Scene(30)` 紧跟 `Persona(10)` 导致 KV/Prompt Cache 失效的问题。
2. **裁剪优先级纠偏（`V4-M0-1`）**：修正 `Policy(100)` 与本轮已检索 `Tools(90)` 证据优先级过低导致最先被裁的缺陷——预算紧张时优先裁剪冗余 `knowledge` / 陈旧 `recent` / 低分被动 `memory`，保全 `policy` 与本轮显式召回的 `tools` 证据。
3. **显式来源标签与时间/说话人保留（`V4-M0-1` + `M1`）**：禁止未标注地将原文事件与派生摘要混排；所有召回条目必须携带时间戳、说话人与明确来源标签，并停止无条件盲注 `LatestSummaries`。
