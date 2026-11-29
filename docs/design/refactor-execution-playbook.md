# 全量重构执行手册：分阶段 Goal 与提示词

> **重要：如果你要的是“一个 Goal 自己跑完全部重构”，请使用 `docs/design/goal-refactor.md`。**
> 本文件是分解说明与验收参考，不是要求主人逐阶段参与的执行入口。

> 配套文档：
> - `docs/design/companion-agent-blueprint.md`
> - `docs/design/architecture-review-2026-11-25.md`
> - `docs/design/refactor-plan-and-goal-prompt.md`
>
> 原则：**一个 Goal 只做一个阶段；每个阶段验收通过后再开下一个 Goal。**  
> 不要把所有阶段塞进一个超长 Goal，否则 Codex 会在中途丢失边界，重新长成上帝文件。

---

## 1. 怎么用这份文档

推荐流程：

1. 建一个独立分支/工作区：`codex/cognitive-core-refactor`。
2. 建一个专用 dev 数据库，名字里必须带 `_refactor` 或 `_test`。
3. 先跑一次基线测试，记录结果。
4. 按 Phase 0 → 7 顺序，每个阶段：
   - 新建一个 Codex Goal；
   - 粘贴本阶段提示词；
   - 只允许它做本阶段；
   - 阶段结束后人工检查 + 跑验收命令；
   - 更新 `docs/design/refactor-log.md`；
   - 通过后再开下一个 Goal。
5. 任何阶段测试失败，不进入下一阶段。
6. 如果 Codex 开始加功能、保留旧路径、做兼容层，立即打断并拉回本阶段范围。

---

## 2. 安全边界

- **不读取 `.env`**；需要数据库时用环境变量，例如 `FISH_REFACTOR_DSN`。
- **不调用真实 B站/QQ/LLM 做破坏性测试**；使用 fake / dry-run。
- **不对生产库执行 DROP/TRUNCATE/迁移**；只允许对名字含 `_refactor` / `_test` 的库做破坏性操作。
- **不打印完整 prompt、消息正文、cookie/token**。
- **不自动 commit/push**，除非主人明确授权。
- 允许删除旧代码，但必须在新路径通过验收后删除。

---

## 3. Goal 拆分原则

- 一个 Goal = 一个 Phase。
- 每个 Goal 必须有：
  - 明确范围；
  - 明确不做清单；
  - 可执行验收；
  - 停止条件。
- Phase 0–2 是“骨架期”，禁止添加工具/页面/多模态。
- Phase 3–4 是“自我与记忆期”，禁止添加新通道。
- Phase 5–6 是“通道与运维期”，禁止改认知核心语义。
- Phase 7 才允许删除旧世界。

---

## 4. Phase 0 · 基线、ADR 与重构边界

**Goal 名称**：`R0 基线、ADR 与重构边界`

**目标**：不改业务逻辑，先把基线、决策、保留/删除清单、场景测试骨架立起来。

**提示词**：

```text
你是本项目的首席工程师。现在执行全量重构的 Phase 0：基线、ADR 与重构边界。只做 Phase 0，不要开始写新架构业务代码。

先读：
- docs/design/companion-agent-blueprint.md
- docs/design/architecture-review-2026-11-25.md
- docs/design/refactor-plan-and-goal-prompt.md
- docs/design/refactor-execution-playbook.md
- README.md、docs/02-architecture.md、docs/03-events.md、docs/04-scheduler.md、docs/05-brain.md、docs/06-memory.md、docs/09-data-model.md、docs/10-observability-cost.md、docs/14-decisions.md
- AGENTS.md

任务：
1. 盘点当前仓库：保留资产、待删除资产、待替换资产。
2. 写 docs/design/refactor-adr.md：新架构决策、模块边界、数据模型方向、非目标。
3. 写 docs/design/refactor-log.md：阶段、日期、决策、证据、风险。
4. 建场景回放骨架：A/B 称呼、旁观争议、离线两天、玩梗/事实帧、事实检测、600/min。先只做测试数据与入口，不实现新逻辑。
5. 记录当前测试基线：能跑的全量测试、已知红项、环境限制。不要伪造通过。
6. 建专用 dev 数据库说明：新库 baseline，不做旧库迁移；只允许 _refactor/_test 库做破坏性操作。
7. 给出 Phase 1 的文件清单与验收清单。

禁止：
- 不改业务逻辑。
- 不删除旧代码。
- 不调用真实平台/真实模型。
- 不读取 .env。

交付：
- docs/design/refactor-adr.md
- docs/design/refactor-log.md
- 场景回放骨架
- 基线测试记录
- Phase 1 任务清单
```

**验收**：

- [ ] ADR 与重构日志存在。
- [ ] 保留/删除清单明确。
- [ ] 场景骨架可运行（可以是失败用例）。
- [ ] 基线测试结果真实记录。
- [ ] 没有业务代码改动。

---

## 5. Phase 1 · 新脊柱（Event / Scene / Action / Context）

**Goal 名称**：`R1 新脊柱：事件、场景、动作、上下文`

**目标**：建立新架构骨架，用 fake channel + fake LLM + dry-run sender 跑通空转。

**提示词**：

```text
执行全量重构 Phase 1：新脊柱。先读 docs/design/refactor-execution-playbook.md 的 Phase 1、docs/design/refactor-adr.md、docs/design/refactor-log.md。

只做 Phase 1。不要接真实直播、不要做 Self/Operator/Memory 完整功能、不要删除旧代码。

目标目录：
internal/core/event
internal/core/scene
internal/core/action
internal/core/context
internal/core/policy
internal/core/persona
internal/adapters/postgres
internal/adapters/llm
internal/app
internal/obs
internal/config
cmd/fishd（或临时的 cmd/fishd-next）

任务：
1. 定义新配置 v2，不兼容旧 config。
2. 建新 baseline migration：
   - event_log（seq/dedupe/source/channel/thread/actor/kind/payload/time）
   - thread
   - room_scene / scene_snapshot
   - action / delivery_attempt / receipt
   - 最小 llm_usage / event_error / dead_letter
3. 实现 EventLog repository：幂等插入、全局 seq、按 thread 读取。
4. 实现 SceneSnapshot 最小模型与 repository。
5. 实现 ActionLedger：proposal→send→receipt；先 dry-run sender。
6. 实现 ContextSnapshot 骨架 + ContextCompiler 接口；先只有 SelfCard stub / Scene / RecentEvents。
7. 实现 app 装配与最小观测：结构化日志、trace id、health。
8. 用 fake channel + fake LLM + dry-run sender 写集成测试，跑通：
   event → scene snapshot → context → fake reply → action ledger → receipt。
9. 更新 docs/design/refactor-log.md。

禁止：
- 不接真实 B站/QQ。
- 不调用真实 LLM。
- 不删除旧 scheduler/brain/presence。
- 不添加工具、Web 页面、多模态。
- 不做旧数据迁移。

验收命令：
gofmt -l .
go vet ./...
go test ./...
go test -race ./internal/core/... ./internal/runtime/...
go build ./...

交付：
- 新目录与最小实现
- 新 baseline migration
- 集成测试证据
- Phase 2 文件清单
```

**验收**：

- [ ] `cmd/fishd` 或 `fishd-next` 能启动新骨架。
- [ ] 空转链路有集成测试。
- [ ] 新核心不 import GORM/HTTP/平台 SDK。
- [ ] 没有新增上帝文件（>500 行需说明）。
- [ ] 旧代码仍可运行，没有被新代码偷偷依赖。

---

## 6. Phase 2 · Scene、Attention、Live

**Goal 名称**：`R2 场景注意力与直播链路`

**目标**：把直播从“每事件 Task + 房间串行”改成“Scene + Attention + ReplyOpportunity + 并行生成”。

**提示词**：

```text
执行全量重构 Phase 2：Scene、Attention、Live。先读 Phase 2 手册、refactor-adr、refactor-log。

只做 Phase 2。不要做 Self/Operator/Memory 完整功能，不要接评论/私信/QQ，不要做 Web。

任务：
1. 实现 RoomActor/SceneActor：每个直播间一个 actor，串行更新 Scene；不调用 LLM。
2. Scene 维护：RecentEvents、Participants、Aliases、Boundaries、Commitments、ActiveTopics、OpenQuestions、RecentSelfActions。
3. 即时结构化写入：
   - “叫我 X / 以后叫 X / 别叫 X”
   - 明确边界
   - 明确承诺
4. 实现 Attention：每 1-2 秒评估 Scene，输出 0..N 个 ReplyOpportunity；不是每条事件都生成。
5. 实现 WorkerPool：按 opportunity 生成；同用户/同 thread 串行，不同用户并行。
6. 实现 ActionLedger 提交：发送前检查重复、矛盾、隐私。
7. 接入 live 适配器：可以用现有采集/发送协议，但走新链路；先用 fake LLM + dry-run sender。
8. 影子运行：旧链路与新链路对比；只在新链路通过后切流。
9. 写 600 条/分钟同房间压测，记录 P50/P95/未完成/重复。
10. 更新 refactor-log。

禁止：
- 不把房间锁包住 LLM 调用。
- 不为每条弹幕建 Task。
- 不接真实发送。
- 不加新工具。

验收：
- A 让叫“A”，B 问“为什么叫他 A”，摘要器关闭也正确。
- 房间争议只更新 social observation / scene，不写用户事实。
- 600/min 不无界积压；不重复发送。
- 旧 1x/10x 容量不回归。
```

**验收**：

- [ ] A/B 场景通过。
- [ ] 600/min 压测有原始数据。
- [ ] 同房间不再因为一个 LLM 调用阻塞所有事件。
- [ ] 旧路径仍可回退。

---

## 7. Phase 3 · Self、Presence、Operator

**Goal 名称**：`R3 持久自我与主人控制面`

**目标**：让“为什么没上线、我现在什么状态、我答应过谁”成为结构化事实。

**提示词**：

```text
执行全量重构 Phase 3：Self、Presence、Operator。先读 Phase 3 手册、refactor-adr、refactor-log。

只做 Phase 3。不要接评论/私信/QQ，不要做完整 Memory 检索/多模态/Web。

任务：
1. 新表/模型：
   - presence_interval
   - self_state
   - self_narrative
   - self_growth_log
   - relationship
   - commitment
   - boundary
2. presence：online/offline interval、reason、source；启动检测 gap。
3. self_state：energy/mood/arousal/social_battery/engagement/stress/boredom；有界、衰减、事件驱动。
4. self_narrative：第一人称、可追溯、按场/按天生成；自我卡从这些投影生成。
5. commitments：到期、履行、放弃、来源事件。
6. relationships：熟悉度、信任、好感、张力、最近互动。
7. operator：CLI/HTTP 最小控制面；支持问答、注入、审批、暂停、解释。
8. 离线流程：gap → OwnerQuery → 主人注入原因 → presence_reason → 公开解释。
9. SelfCard 进入 ContextSnapshot。
10. 事实检测：查 presence/action/event 账本，返回 supported/contradicted/unknown。
11. 更新 refactor-log。

禁止：
- 不让观众直接改写核心人格。
- 不把私密原因原样暴露到公开通道。
- 不接真实外发工具。

验收：
- “你昨天为什么没上线”与账本一致。
- 主人注入原因后可审计、可撤回。
- 重启后自我状态不丢。
- 说错能纠正，不确定能承认。
```

**验收**：

- [ ] 离线两天场景通过。
- [ ] 自我卡有来源事件。
- [ ] Operator 有认证/审计/权限边界。
- [ ] 事实检测与账本一致。

---

## 8. Phase 4 · Context 与 Memory

**Goal 名称**：`R4 统一上下文与记忆门面`

**目标**：把多段 ad hoc prompt 拼装收束为 `ContextSnapshot + MemoryBrief`。

**提示词**：

```text
执行全量重构 Phase 4：Context 与 Memory。先读 Phase 4 手册、refactor-adr、refactor-log。

只做 Phase 4。不要接新通道、不要做多模态、不要新增工具。

任务：
1. ContextSnapshot 完整化：
   - SelfCard
   - SceneDigest
   - ParticipantCards
   - PinnedFacts（alias/boundary/commitment）
   - MemoryBrief
   - KnowledgeBrief
   - RecentTurns
   - ToolEvidence
   - PolicyHints
   - BudgetManifest
2. ContextCompiler：provider 聚合、排序、预算、渲染；不写 SQL。
3. MemoryBrief：authority（persona > self ledger > structured facts > episodic > knowledge）、scope、provenance。
4. Memory 模型：
   - memory_item / memory_summary / memory_link / memory_evidence
   - pgvector，混合检索（向量 + 全文/trigram + 结构化过滤 + MMR）
5. 关键事实同步写入，长尾事实异步提炼。
6. 多分辨率摘要：micro/session/day/week/chapter。
7. 反思/embedding/遗忘 jobs；pg_try_advisory_lock / SKIP LOCKED。
8. 观众 summary stable/recent 模式迁入 relationship/social，不保留旧 viewer/summary 代码。
9. 隐私过滤在 repository/SQL 层。
10. 更新 refactor-log。

禁止：
- 不让 LLM 决定隐私/权威。
- 不把全部历史塞进 prompt。
- 不做旧 memory 表迁移。

验收：
- “叫我 A”即时生效，摘要器关闭也过。
- DM 内容不进公开上下文。
- 同一事实弹幕/私信一致。
- 记忆删除/撤回级联。
- “为什么这样回复”能列出 memory/scene/self 来源。
```

**验收**：

- [ ] ContextSnapshot 只有一个入口。
- [ ] MemoryBrief 有权威/Scope/证据。
- [ ] pgvector 故障可降级。
- [ ] 没有新的上帝文件。

---

## 9. Phase 5 · Channels、Account、Tools

**Goal 名称**：`R5 通道、账号与工具网关`

**目标**：把平台边缘迁入新架构，工具从“19 个 ad hoc”变成受管能力。

**提示词**：

```text
执行全量重构 Phase 5：Channels、Account、Tools。先读 Phase 5 手册、refactor-adr、refactor-log。

只做 Phase 5。不要做多模态、不要新增产品功能、不要改 Self/Scene 语义。

任务：
1. account 模块：B站/QQ 凭据、登录态、刷新、风控、限频、健康事件；凭据不进 prompt/日志。
2. 将 B站 live/comment/DM、QQ 迁入新 Channel 端口。
3. ToolGateway：read/write 风险等级、确认、限频、审计、幂等。
4. 只保留真正需要的工具；删除旧 19 工具中的冗余。
5. 私信/评论外发审批流；写动作必须进 ActionLedger。
6. 通道级限流、回执、失败分类、重试、死信。
7. 更新 refactor-log。

禁止：
- 不做真实外发测试。
- 不把平台 SDK 类型泄漏到 core。
- 不新增多模态。

验收：
- 每个通道有 fake 集成测试。
- 外发需要确认/白名单。
- 发送→核验→记账一致。
- 账号失效有健康事件。
```

---

## 10. Phase 6 · Web、Observability、Resilience

**Goal 名称**：`R6 运维面板、可解释链路与容灾`

**目标**：能看见、能解释、能恢复。

**提示词**：

```text
执行全量重构 Phase 6：Web、Observability、Resilience。先读 Phase 6 手册、refactor-adr、refactor-log。

只做 Phase 6。不要改认知核心语义，不要加新功能。

任务：
1. 最小 Web：概览、场景、消息、自我、动作、审批、日志、账号。
2. “为什么这样回复”API/页面：ContextManifest、memory ids、policy decisions、model、latency、token。
3. metrics：事件率、队列、场景延迟、生成延迟、发送成功、token、记忆召回、fact-guard 失败。
4. trace/audit 串联；不打印 full prompt/正文/凭据。
5. crash-only 恢复：scene/action 从事件重建；不重复发送。
6. outbox/DLQ、超时、重试、熔断、退避。
7. DB 断连策略：退出+watchdog 或进程内重连，明确一种并演练。
8. 降级模式：normal/busy/text_only/read_only/offline。
9. 故障注入：DB 断、LLM 超时、平台 500、向量不可用、kill -9。
10. 更新 refactor-log。

验收：
- 能解释任意一条回复。
- DB 断连有明确恢复路径。
- kill -9 后不重复发送。
- 向量故障不影响称呼/边界/承诺。
```

---

## 11. Phase 7 · 删除旧世界与最终验收

**Goal 名称**：`R7 删除旧世界与最终验收`

**目标**：彻底删除旧架构，更新文档，跑完整验收。

**提示词**：

```text
执行全量重构 Phase 7：删除旧世界与最终验收。先读 Phase 7 手册、refactor-adr、refactor-log。

现在允许删除旧代码。不要保留兼容层。

任务：
1. 删除旧 scheduler 逐事件路径、旧 brain/context、旧 presence/window、旧 conversation 兼容层。
2. 删除旧 web 页面、旧 config、旧 migrations、旧测试。
3. 删除旧 cmd 入口/临时 fishd-next，只保留新 cmd/fishd。
4. 重写文档：README、architecture、presence、memory、context、operator、runbook。
5. 更新 AGENTS/开发说明（只写新架构）。
6. 跑完整场景回放、600/min 压测、故障注入、隐私、重启、人格回归。
7. 跑：
   gofmt -l .
   go vet ./...
   go test ./...
   go test -race ./internal/core/... ./internal/runtime/...
   go build ./...
8. 写最终重构报告：保留/删除/新增、指标、剩余风险。

验收：
- 旧代码不再被引用。
- 新代码没有 >500 行上帝文件（例外需说明）。
- 所有场景通过。
- 文档没有目标态/当前态混淆。
- 没有真实凭据/消息正文进入日志。
```

---

## 12. 每阶段人工验收清单

每个 Goal 结束后，人工检查：

- [ ] `git diff --stat` 是否只改了本阶段范围。
- [ ] 是否出现新的上帝文件（>500 行）。
- [ ] `internal/core/*` 是否 import 了 adapters/GORM/HTTP。
- [ ] 是否还在走旧路径作为主路径。
- [ ] 是否有本阶段场景测试，而不是只跑旧测试。
- [ ] 是否调用了真实平台/模型/数据库。
- [ ] 是否打印了 prompt/正文/凭据。
- [ ] 是否更新了 `refactor-log.md`。
- [ ] 是否写了“已完成”但没有证据。

通用命令：

```powershell
gofmt -l .
go vet ./...
go test ./...
go test -race ./internal/core/... ./internal/runtime/...
go build ./...
```

数据库相关：

```powershell
# 只允许 _refactor / _test 库
$env:FISH_REFACTOR_DSN = "postgres://.../raisemyfish_refactor"
```

---

## 13. 阶段验收文档模板

每个阶段写一份 `docs/design/phase-N-acceptance.md`：

```text
# Phase N Acceptance

## 范围
## 新增/修改/删除文件
## 测试命令与结果
## 场景回放证据
## 压测/故障注入证据（如适用）
## 已知风险
## 是否进入下一阶段
```

---

## 14. 常见跑偏与纠正

| 跑偏 | 纠正 |
|---|---|
| 继续在 `cmd/fishd/serve.go` 加逻辑 | 拉回 Phase 1/2，先建新脊柱 |
| 把 Scene 做成另一个大 Context 文件 | Scene 只存状态，不拼 prompt |
| 保留旧路径双跑太久 | 影子最多一个 Phase，之后切流 |
| 为每条弹幕建 Task | 改为 ReplyOpportunity |
| 房间锁包住 LLM | 只锁 Scene 更新与 Action 提交 |
| 把社交观察写成用户事实 | 只进 social_observation |
| 继续加工具/页面/多模态 | 回到 Scene/Self 验收 |
| 文档说“已实现”但代码没有 | 以代码/测试证据为准 |

---

## 15. 最终完成标准

- [ ] 新 `cmd/fishd` 只依赖 `internal/app`。
- [ ] EventLog → Scene → Attention → Opportunity → Context → Action → Sender → Receipt 全链路可跑。
- [ ] A/B、旁观、离线、玩梗、事实检测、隐私、重启、600/min、向量故障全部通过。
- [ ] 旧架构代码删除。
- [ ] 新文档与代码一致。
- [ ] 没有真实凭据/消息正文进入日志。
- [ ] 全量测试/race/vet/lint/build 通过。
- [ ] 最终重构报告完成。
