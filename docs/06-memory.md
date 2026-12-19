# Memory v2

## 1. 权威层级

```text
persona > self ledger（称呼/边界/承诺/在场）> structured facts
        > episodic > knowledge
```

每条 `MemoryBrief.Item` 带 authority、scope、source id、kind、confidence。

## 2. 写入

### 同步写入

进入 Scene 的事件如果被识别为：

- 称呼授权/撤回；
- 明确边界；
- 明确承诺；

会在同一处理链内 upsert 到 `memory_item`，ID 派生自来源事件，重复回放幂等。

### 异步写入

启动后 `jobs.Runner` 持续领取持久任务：

- `memory.embedding`：为待办记忆生成/更新向量；失败退避重试，最终进死信；
- `memory.summary`：先写确定性日摘要；有模型时补 `day_model`，模型失败保留确定性结果；
- `self.reflection`：有模型时生成受预算约束的第一人称反思；失败不覆盖旧叙事；
- `memory.cleanup`：执行衰减、归档与过期清理。
- `memory.extract`：从事件游标提炼 preference/fact/episode/claim。

这些任务不与回复生成共享锁；embedding 失败不会阻断回复。无 embedding 配置时
任务不会入队，也不会伪造“语义召回已运行”。

### 提炼质量门

- 只写明确第一人称偏好或稳定自述事实；玩笑、纯符号、复读、一次性闲聊、无证据推断不写。
- `claim` 与 `fact` 分离；claim 不进入 pinned fact。
- `claim` 落库为 `AuthorityClaim`，注入时带“未核实/可能只是听说”标签，不冒充事实。
- 只有当前说话人的第一人称自述可写稳定偏好/事实；“你说过我喜欢猫”、
  “他说我喜欢猫”、“他喜欢猫”不写当前用户偏好；转述最多进入 claim。
- 同 scope/owner/content 用确定性 ID 幂等；重复出现只强化 importance/strength。
- 去重键做标点/空白/语气词归一化；`哈哈但我确实喜欢猫` 仍保留稳定偏好，纯玩梗不写。
- 每用户 24 小时最多 6 条稳定记忆，每主题最多 2 条。
- Episode 候选带真实 `SourceEventIDs []string`，每条 episode 为每个来源写
  `memory_evidence`（quote/method 可审计），不再使用 `thread|hour` 合成键。
- 每条带 source_event_ids、evidence、confidence、scope、authority。

### 观众档案

- `viewer_profile` 保存 stable_facts、recent_topics、summary 与来源。
- live 只读 room/public；DM 只读 user_private，不回落到公开档案。
- ParticipantProvider 注入 profile facts、relationship summary 与当前 audience 可见的 memory。
- 稳定公开偏好/事实使用主体级记录（`thread_id=''`），可跨公开通道召回；
  当前线程 episode 仍按 thread 隔离；DM 私密事实不进入公开检索。

## 3. 检索

`memory_item` 字段包含 scope、owner、thread、kind、authority、importance、confidence、
strength、validity、status、source_event_ids、访问强化。

检索在 SQL 层完成：

- scope/owner/thread/kind 结构化过滤；
- scope 为空/effective 时间过滤；
- trigram + `simple` 全文；
- 可选 pgvector 余弦；
- Go 侧权威排序与 MMR 去冗余。
- relationship/affinity 参与 hybrid score，不再恒为 0。

向量只是索引，不是真相。向量不可用时返回降级 brief，结构化称呼/边界/承诺仍然可用。
启用 `[memory].embedding_enabled` 后，Context provider 会为查询文本生成 embedding；
生成失败时静默退回文本/trigram 检索。

知识文件通过可选 `KnowledgeBrief` provider 进入上下文；它位于权威链最低层，
不覆盖结构化事实。未启用时知识段为空，不影响其余段。

## 4. 遗忘

`strength` 按类别半衰期衰减；访问强化提高 strength。

| 类别 | 半衰期 |
|---|---|
| 边界/承诺/称呼/核心 | 不归零，只保留最低强度 |
| 情景 | 7 天 |
| 普通事实/偏好 | 30 天 |
| 关系 | 180 天 |

低于阈值的普通记忆转 `archived`；边界/承诺/核心永不自动归档。

## 5. 摘要

支持 `micro/session/day/week/chapter` 分辨率表结构。
当前确定性生成 `day` 摘要：事件数、参与者数、活跃话题、未回答问题数；
摘要只压缩，不传播新事实。模型摘要写入 `day_model`，不删除 `day`；
反思写入 `self_narrative.period_kind=reflection`，模型失败时不写新版本。

最近 summary 通过 `MemoryBrief.Summaries` 注入普通上下文，并受 Memory 段预算裁剪。

## 6. 预算与隔离

- 当前用户/主体、当前线程情景与房间公共记忆分别可见；私密条目只在对应 peer 的
  DM/QQ 私聊上下文出现。
- Episode 受线程/主题预算与去重约束，低价值统计句不写入。
- 记忆写入预算、隔离与质量门指标进入 `/api/status`、`/metrics` 与面板概览。

## 7. Roadmap V4.0 认知记忆演进与冻结边界（`PD-18` / `PD-20`，2026-12-19）

> 以下为 Roadmap V4.0 Rebaseline 确立的演进与冻结口径，详见 [plans/roadmap.md](../plans/roadmap.md)：

1. **正式冻结 `l2-v3` 自由文本摘要巩固（`PD-18`）**：Stage 4 Phase 2B R4 收益审计证实 `l2-v3` 分段净收益为 `-0.08063`（p=0.03125）且引入语义篡改；不再继续优化自由文本摘要，也不再在 `MemoryBrief` 中无条件盲注最近 3 条 `LatestSummaries`。
2. **M0 现役检索止血（`V4-M0-1`，待实施）**：修复 `internal/adapters/postgres/memory.go` 中 `COALESCE` 全零向量触发 `NaN`、无空格中文 `simple` 分词失效及 `ILIKE` 压制向量分的问题（改用安全空值处理与 RRF 融合排序）；修复 `internal/core/memory/brief.go` 丢失时间戳/说话人及仅按 `Authority.Rank()` 截断的问题。
3. **M1–M2 换脑方向（PG17 主动检索 + 双时态状态/承诺）**：
   - **M1**：激活 `0012_cognition_shadow.sql` 中的 `cog_experience` 底座，提供 4 个原生 PG17 Agentic 检索工具（`recall_experiences` / `get_person_context` / `search_commitments` / `get_recent_timeline`），坚持单机 PG17，不引入 Neo4j / Redis；
   - **M2**：新增双时态状态边（`cog_state_edge`，落实 `PD-04` 区分“事实删除”与“偏好变化”）与承诺账本（`cog_commitment`）；
   - **精修版反回声室（`PD-20`）**：允许经回执验证的自主选择与真实行动结果作为经历证据，严禁未验证的自我叙述、反思文本与自由文本摘要回流为权威记忆事实。
