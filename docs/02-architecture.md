# 认知核心 v2 架构

> 状态：当前实现（2026-11-26）
> 真源：`docs/design/goal-refactor.md`、`docs/design/refactor-adr.md`

## 1. 一句话

一个主体，多个通道；事件先进入场景，注意力决定是否发言，统一上下文驱动模型，
所有外发经过动作账本与回执。

## 2. 运行链

```text
Channel Adapter
  → event_log（幂等、全局 seq）
  → Thread/Room Actor（串行更新 Scene）
  → Attention（周期评估，产出 0..N 个 ReplyOpportunity）
  → Opportunity 持久化（触发投影/attempts/next_retry_at）
  → WorkerPool（同用户串行、跨用户并行）
  → ContextCompiler（统一 ContextSnapshot）
  → Reasoner（fast 单步 / native ReAct 多轮 / JSON fallback）
  → ActionProposal
  → Policy / Operator Approval
  → ActionLedger（幂等键 + 状态机）
  → Channel Sender
  → Receipt（verified 才记为 acked）
  → 场景动作事件 / Memory / Self Narrative
```

## 3. 分层

```text
core/event      事件、Scope、Audience、EventLog 端口
core/scene      线程场景、参与者、称呼/边界/承诺、OpenQuestion、SocialObservation
core/attention  场景级机会生成与过载取舍
core/context    ContextSnapshot、provider 端口、预算、渲染
core/action     ActionProposal、Ledger、DeliveryAttempt、Receipt、Dispatcher
core/policy     称呼仲裁、隐私、事实帧、动作/工具权限
core/self       Presence、SelfState、Narrative、Relationship、Growth、FactGuard 端口
core/memory     MemoryItem、Summary、Link、Evidence、MemoryBrief、MMR、遗忘
core/persona    人格包加载
core/channel    统一 Channel 端口
core/reasoner   模型端口
core/account    本地账号状态机（不执行真实登录）

runtime/room      每线程 actor、场景写入、注意力 tick
runtime/worker    治理后的并发生成与动作提交
runtime/jobs      持久任务领取、重试、死信；embedding/summary/reflection/cleanup
runtime/toolruntime 受预算的 native/JSON ReAct 工具循环
runtime/contextproviders 统一上下文投影（含 Perception）
core/viewer       观众动态档案与 scope
core/perception   OCR/ASR/视觉 Observation 摘要端口

adapters/postgres  GORM/pgx repository 与 baseline migration
adapters/inmem     场景回放/单测内存实现
adapters/llm       OpenAI 兼容客户端与 fake
adapters/bilibili  直播/评论/私信协议适配
adapters/qq        OneBot 11 HTTP + webhook
adapters/dryrun    不触网的发送器
adapters/perception 接 internal/watch 的看播/ASR Source
adapters/legacy   旧记忆/观众档案 dry-run/import
```

## 4. 边界规则

1. `internal/core/*` 不 import `adapters`、GORM、HTTP、平台 SDK。
2. `internal/adapters/*` 实现 core 端口，不写认知决策。
3. `cmd/fishd` 只调用 `internal/app`。
4. 新 Go 文件软上限 500 行；超出按所有权拆分。
5. 任何调用方都不直接写 SQL，统一走 repository。

## 5. 一致性

- 事件幂等键唯一；插入成功才处理。
- 直接 @/回复 fish 进入 Scene.Mention，Attention 生成 mustReply 候选；普通噪音不生成。
- 同一直播线程内，12 秒内的公开视觉和两位不同观众的近期弹幕有可复核的共同词片段时，可以生成一次房间机会。账本保留观察 ID、原始弹幕和理由，并按同组证据幂等保存。
- Worker 出队后、编译前按持久化类型检查直播普通接梗和房间机会的截止时间。到期机会以 `deadline_expired_before_context` 收口。直接点名和缺少类型的旧记录沿用原有重试语义。
- Opportunity 先落库再提交 worker；`open/claimed/retry_wait/completed/dead/expired|rejected`
  是完整生命周期，临时失败在原机会退避，不重复创建同事件机会。
- 每个 Opportunity 持久化触发事件顺序、文本、发送者、目标用户与合并原因；
  ContextSnapshot 固定渲染“本轮触发”，位于最近原文之前。
- 每线程只有一个 Scene 写者；场景保存使用版本乐观并发。
- 生成并行，动作提交串行；动作幂等键唯一。
- `proposed → validated → committed → sending → acked`；可重试失败进入
  `retry_wait`，结果未知进入 `unknown`，超限/永久错误进入 `dead`。
  只有 verified receipt 才 acked；启动时 Resume 只核验不盲目重发。
- 场景可从事件日志重建；重启后已 acked 动作不重发。
- `App.Run` 先做有界 warm，再开 attention；损坏单线程跳过，DB 顶层错误 fail fast。
- 线程 actor 与用户锁都有空闲 TTL；有引用/排队/处理中时不淘汰。
- 单通道启动失败由独立 supervisor 退避重连并标 degraded，不杀其他通道。
- ContextSnapshot 保存 `event_seq`、`scene_version`、manifest、预算与来源。
- 简单直播短句单步；复杂问题/DM/评论/事实核验/看播走 ReAct，工具 Evidence 进入最终快照。
  native 协议保留 assistant tool_calls 与 tool_call_id；多 tool call 全部执行后继续下一轮。
- 看播/ASR 只注入最近 Observation 摘要，详细内容由工具按需取。
- 看播默认 `enabled/auto_start=true`，后台 supervisor 不阻塞回复；视觉/音频分路、
  独立超时、失败退避与观察 TTL 由配置控制。

## 6. 记忆与档案

- `memory.extract` 从事件窗口提炼 preference/fact/episode/claim；稳定信号、证据、scope、去重与预算在写入前检查。
- `viewer_profile` 保存观众稳定事实/最近话题；live 读取 room，DM 读取 user_private，SQL/仓储层隔离。
- 稳定公开偏好/事实使用主体级 `thread_id=''`；线程 episode 保持线程级；
  alias 支持全局公开绑定 + 线程/私密覆盖，优先级为本人授权 > 围观建议。
- B 站回复按目标 UID 检索偏好，私信继续按会话与 UID 读取。直播回复的参与者档案跳过与目标同名的旁观者档案。
- `memory_summary` 通过 `MemoryBrief.Summaries` 回注上下文。
- 临时注入按场景保留版本区间。普通回复读取目前有效的版本，询问过去的设定时可回想同场景近期的已结束版本及起止时间。新增的离线历史回想引用在场账本的公开解释。
- `relationship.Summary`、Memory Search relationship 分、Scene.Topics 与 SelfCard.RecentActions 都有生产者。

## 7. 当前通道

- 直播：Node 子进程采集 + NodeTransport 发送，保留 prepare → permit → commit → result。
- 评论：生产入口分页发现当前登录账号的自有视频和动态，轮流读取顶层评论和楼中楼。按账号、评论区与根楼层记录连续水位，入站确认后推进，分页未追平时保留缺口。切换采集器时，如果旧「回复」和「提及」都保留有效的已完成水位，单独扫过旧采集器最后读到新版开始之间的区间。回复前核对目标评论是否已有同账号出站，发送后记录平台 rpid。
- 私信：B站私信会话轮询，使用 `end_seqno` 向旧翻页，逐条 ack 后推进水位。分页出错或重复返回最新页时持久化缺口，重启接着扫。发送 `SendMessage` 后记录平台 msg_key。
- 消息附图：回复 worker 在领取本轮入站后，只读取绑定消息的图片。视觉结论和对应事件 ID 进入本轮快照，私信附图不进入公开回复或跨场景检索。
- QQ：OneBot 11 webhook 入站 + HTTP API 出站；私聊/群聊分区。

真实外发没有被自动化测试调用；测试使用 fake/dry-run 与本地 httptest。

## 8. 七维内在状态

旁听弹幕只小幅提高唤醒度和投入度、降低无聊度。被点名会提高互动负荷，收到回执后的实际发言才进一步消耗能量与社交电量。历史回填与在场心跳无需更新这些状态。每次互动的变化在接近该类事件的作用边界时逐渐减小。

安静时，各项向中性值恢复。半衰期表示与中性值的差距缩小一半所需的时间。

| 维度 | 中性值 | 半衰期 |
|---|---:|---:|
| 能量 | 70% | 45 分钟 |
| 心情 | 60% | 60 分钟 |
| 唤醒度 | 40% | 7 分钟 |
| 社交电量 | 70% | 22 分钟 |
| 投入度 | 50% | 10 分钟 |
| 压力 | 20% | 15 分钟 |
| 无聊度 | 30% | 12 分钟 |

面板、回复上下文与注意力使用同样的当前值估算。连续交谈后，社交电量低于 33%、压力达到 65%，或能量低于 30% 时，注意力暂缓可放弃的直播接话。点名仍按原规则进入回复。当状态恢复时，主动接话需要新的相关证据。高负荷下的回复上下文会提示平稳或简洁表达。
