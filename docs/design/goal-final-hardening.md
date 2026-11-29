# Codex Goal：全局陪伴体最终硬化（默认看播/ASR + ReAct）

你是本项目的首席工程师。当前仓库已经完成一轮激进重构和一轮上下文/工具/记忆接线，但
`docs/design/final-audit-2026-11-26.md` 的独立审计证明：现在仍是“接线完成”，不是“产品验收完成”。

> 这是一份**新的单 Goal**。不要沿用旧 Goal 的“看播默认关闭、工具只是可选项”的前提；
> 本次要把看播/ASR 改成默认主动运行的基础感知能力，并把 ReAct 工具闭环作为复杂回复的正式路线。

现在执行一个**单 Goal**。不要重做架构，不要再拆成多个需要主人确认的阶段，不要中途问
“先做哪一个”。你在内部按下面的 P0 → P1 顺序推进，自己决策、自己修、自己补测试、自己更新文档，
最后给出可复核的报告。只有真实凭据、真实平台外发、非 `_refactor`/`_test` 的破坏性数据库操作，
或者环境确实无法运行时才停。

## 0. 先读与工作边界

先读：

- `AGENTS.md`、`README.md`
- `docs/design/final-audit-2026-11-26.md`（本轮最高优先级输入）
- `docs/design/context-injection-audit-2026-11-26.md`
- `docs/design/context-injection-fix-report.md`
- `docs/design/refactor-before-after.md`
- `docs/design/goal-reasoning-perception-memory.md`
- `docs/02-architecture.md`、`docs/05-context.md`、`docs/06-memory.md`、`docs/presence.md`
- `internal/core/*`、`internal/runtime/*`、`internal/adapters/*`、`internal/app/*`、
  `internal/operator/*`、`internal/web/*`
- 旧代码只读参考：`D:\CodeStudy\RaiseMyFish-legacy-archive`

硬边界：

- 不引入 Redis、Kafka/RabbitMQ/NATS、Milvus、K8s、服务发现或微服务。
- 不读取 `.env`；不把真实 cookie/token/prompt/私信正文写进代码或日志。
- 不接真实平台做外发测试；不调用真实模型/视觉/ASR/搜索做破坏性测试；
  用 fake、httptest、dry-run、测试库。
- 不自动 `git commit` / `git push`；除非主人明确授权。
- 不删除平台协议、人格、知识、安全/隐私测试和已确认有效的适配器。
- 不把“测试全绿”当成语义验收；每个 P0 必须有端到端证据。
- 被触及的超过 500 行文件要拆分；不要把新逻辑继续堆进上帝文件。
- 每次改可观测数据，必须同步 `/api/*`、面板页面和 httptest 断言。

## 1. 已定产品原则

1. **一条鱼，多通道**：直播、评论、私信、QQ 共享同一个人格与自我状态；
   公开主体事实可跨公开通道，私密事实严格限制在对应 peer 的私密 scope。
2. **关键环境事实被动注入**：当前在线状态、离线 gap、公开/内部原因、场景、
   称呼/边界/承诺、当前观众档案、最近摘要、最近原文、触发消息、工具证据，
   不能依赖模型自己“想起来找”。
3. **短期上下文不用向量做主键**：短期靠 timeline/Scene/ContextSnapshot；
   偏好和稳定事实靠结构化记忆被动注入；向量只做模糊召回，不是事实源。
4. **ReAct 是默认的深度路线，不是可选项**：简单直播短句可以走单步快速回复；
   复杂问题、事实核验、DM/评论、看播/ASR、长期记忆深查默认进入 ReAct/工具循环。
   只要模型决定调用工具，就必须走完整的工具消息回环，不能用一次性假 ReAct。
5. **反思不是暴露思维链**：反思只做输出校验/改写；不记录、不展示原始 CoT。
6. **直接 @/回复鱼必须最终送达**：可以被暂停、封禁、限频排队，但不能被注意力阈值
   或一次临时错误静默吞掉。
7. **记忆宁缺毋滥**：稳定偏好/关系/承诺优先；claim 不伪装成事实；episode 必须有
   真实来源；低价值内容衰减/归档。
8. **失败可见、可恢复**：生成、发送、看播、ASR、迁移失败都要有错误码、重试/死信/
   人工处理路径，不能永久沉默。
9. **活人感来自连续性**：同一观众的公开身份、称呼、关系、最近互动和当前场景
   能接上；断线后知道“发生了什么”，而不是编造“我一直在”。
10. **看播/ASR 默认主动运行**：不是“等模型想起来调用才工作”。启动后由后台感知
    调度自动看画面、听音频；模型通过工具读取最近观察，必要时再发起一次即时观察。

## 2. P0：回复生命周期与发送幂等

### 2.1 问题

当前 `EventIDs()` 把所有进入过机会的事件都当作已处理；worker 在上下文/生成/动作失败时
把机会标为 `dropped`；`action.StatusFailed` 是终态。结果：

- 一次临时 LLM/DB/发送失败会让该事件永久沉默。
- `@鱼` 虽然产生 `mustReply`，但不能保证最终送达。
- 发送结果未知时没有安全的核验/重试策略。
- `Dispatcher.Resume()` 存在但生产启动流程没有调用。

### 2.2 要求

- 设计完整的机会状态机，至少区分：
  `open`、`claimed`、`retry_wait`、`completed`、`dead`、`expired`/`rejected`。
  `dropped` 不能再作为“临时失败”的垃圾桶。
- 生成失败、上下文失败、快照保存失败、模型空回复、工具失败、发送失败分别分类：
  可重试 / 不可重试 / 结果未知 / 需要人工。
- 同一机会失败后在原机会上退避重试，不重复创建同事件机会；
  超过上限进入 `dead`，可在 operator/面板/explain 中看到，不能静默消失。
- 机会必须先持久化再提交 worker；提交失败要回到可重试状态。
- 发送账本增加真实尝试次数、退避时间、错误码、未知结果和 dead 状态。
- 发送结果未知时：能做只读核验的只核验，不能核验的进入人工/死信；
  绝不能在“可能已经发出”的情况下盲目重投。
- 启动时调用 `Dispatcher.Resume`；恢复 `sending` / `unknown` 状态；
  对已确认回执的动作只补记账，不重发。
- 机会完成与动作 ack 要有幂等收口：发送已成功但记账失败时，后续不能重复发送。
- 直接 @ 非问句的端到端测试必须覆盖一次临时失败后的最终送达。

### 2.3 必须新增测试

- LLM 临时失败 → 下一 tick 重试同一机会 → 最终只 ack 一次。
- context 编译/快照保存临时失败 → 恢复后只回复一次。
- 发送器返回可确认未发送错误 → 按退避重试 → 不重复。
- 发送结果未知 → 只核验/进入人工 → 不盲目重投。
- 达到最大重试 → dead 可见，事件不会无声消失。
- 进程在 `sending` 崩溃后重启 → `Resume` 核验，平台已接受时只补账。
- `@鱼 你好` 在第一次生成失败后仍最终送达。

## 3. P0：看播/ASR 默认开启并真实可用

### 3.1 问题

- `[watch]` 默认关闭；没有后台观察循环，只有模型主动调用工具才会产生 Observation。
- 工具运行时固定 6 秒超时；pipeline 默认录制 12 秒，再叠加视觉/ASR，真实调用会被切断。
- `watch_stream` 和 `transcribe_audio` 共用完整“录制 + 抽帧 + 视觉 + 音频 + ASR”pipeline。
- 启用 watch 时配置强制要求 ASR endpoint，不能视觉-only。

### 3.2 要求

- **产品默认开启**：示例配置和正常运行默认使用
  `watch.enabled=true`、`watch.auto_start=true`、`watch.vision_enabled=true`、
  `watch.audio_enabled=true`。只有显式关闭或环境确实无法提供任何视觉/音频时才降级，
  不能因为 ASR 没启动就让整个 App 启动失败。
- 新增可配置的后台感知调度（例如 `perception.watch` job 或独立 supervisor）：
  - 默认在启动后自动运行，不必等模型调用；
  - 如果直播通道已配置，默认复用其 room/cookie；
  - 有间隔、并发、单次时长、总预算、失败退避和观察 TTL；
  - 不阻塞弹幕/评论/私信的回复闭环；
  - 定时产生的 Observation 落 `perception_observation`，供 PerceptionProvider 注入摘要；
  - 视觉和音频分开记录，任何一路失败只标记该模态 unavailable/degraded。
- 提供一组可落地的默认值（允许配置覆盖）：
  - `watch.interval_seconds = 60`
  - `watch.seconds = 12`
  - `watch.frames = 3`
  - `watch.vision_enabled = true`
  - `watch.audio_enabled = true`
  - `watch.auto_start = true`
- 工具超时改为工具级配置，不能所有工具共用 6 秒。
  watch 工具的预算至少要覆盖“录制秒数 + 合理的视觉/ASR 预算”；
  如果选择异步模式，工具只读最近观察，并明确返回“刚刚/几分钟前”的时间。
- `watch_stream` 与 `transcribe_audio` 语义拆分：
  - `watch_stream` 看画面/截帧/视觉摘要；
  - `transcribe_audio` 只听音频并转写；
  - 二者可以共享录像临时文件，但不能假装彼此等价。
- ASR 可选但不能拖垮启动：未配置 ASR 时允许视觉-only；视觉不可用时允许音频-only；
  两路都不可用时进入 `watch.degraded`，文本回复和私信照常工作。
- 后台观察失败不能让 App 退出；必须回退、记指标、稍后重试，并明确暴露
  `watch` 当前是 `running` / `degraded` / `disabled`。
- 直播通道未启用、room/cookie 缺失或平台未登录时，watch 进入 `disabled/degraded`，
  私信/评论/QQ 和纯文本回复仍然正常启动。
- 视觉或 ASR 单路失败只降级该模态，不能阻塞文本回复；失败时不能声称
  “我看到了/我听到了”。
- 真实文件 pipeline 的 fake 测试要包含慢速 recorder（至少阻塞 7–15 秒），
  证明不会被旧的 6 秒常量误杀；测试不得只使用瞬时 fake source。

### 3.3 必须新增测试

- 默认配置解析后 `watch.enabled=true`、`auto_start=true`，且不因为缺少 ASR
  在装配阶段直接失败。
- 启动 App 后后台观察自动运行一次，不需要模型先调用工具。
- 后台观察运行一次 → Observation 入库 → 下一次 ContextSnapshot 的 `perception` 段可见。
- 慢速 fake recorder + fake vision → 工具不被 6 秒切断。
- ASR 未配置、视觉可用 → App 正常启动，视觉 Observation 可用。
- vision 失败、ASR 成功 → 文本回复正常，ASR 摘要可注入。
- ASR/vision 都失败 → 文本回复正常，不伪造感知。
- 后台观察失败 → 有退避/指标，不拖死主循环。

## 4. P0：触发消息绑定与多用户并行正确性

当前 worker 用 `latestWorkerText(scene)` 作为工具循环问题；直播中 A/B 同 tick
产生机会时，A 可能拿 B 的最后一句话去查记忆/看播。必须修复：

- Opportunity 持久化本轮触发的：
  - `EventIDs`；
  - 按顺序的触发文本/时间/发送者；
  - 目标用户/目标显示名；
  - 合并原因（同一用户多条、问题合并、场景追问）。
- ContextSnapshot 增加稳定的“本轮触发”段，始终位于最近原文之前；
  模型必须明确知道现在要回谁、回哪几条，不得从 scene 猜。
- `useTools`、工具循环的 `Question`、工具默认查询文本、回复目标，全部从当前
  Opportunity 解析；不能使用整个 scene 的 latest 消息。
- 同一用户串行、不同用户并行时，A 的上下文可以包含 B 的公共场景，
  但不能把 B 的问题当成 A 当前任务。
- 补交错测试：A 说“查我的猫”，B 说“鱼你好”，A 的回复/工具查询必须围绕 A。

## 5. P0：记忆质量、Episode provenance 与跨通道主体态

### 5.1 Episode 证据

- `ExtractEpisodes` 的候选改为真实 `SourceEventIDs []string`；
  不再使用 `thread|hour` 合成键作为来源。
- `memory_extract` 写入所有真实 source IDs；每条 episode 写 `memory_evidence`，
  quote/method 可审计。
- Episode 内容不能只是“本时段 N 条、M 位参与者”的统计句；
  至少包含关键话题、关键事件、参与者关系变化/冲突/承诺/情绪显著点。
  可以 deterministic 生成，也可以在 LLM 可用时批量总结；无论哪种都要有来源。
- Episode 纳入每用户/主题预算、去重、衰减、归档；低价值时段不写。

### 5.2 质量门

- 偏好、稳定事实、claim、episode、summary、commitment、boundary 分别有清晰规则。
- claim 不进入结构化事实，不作为“已确认”；注入时必须带“未核实/听别人说”标签。
- 玩笑、复读、一次性玩梗、纯情绪、无证据推断不能写长期事实。
- 规则不能因为出现“哈哈/笑死”就误杀“哈哈但我确实喜欢猫”这类稳定偏好。
- 同一语义的不同语气要去重；至少做标点/语气词/空白归一化。
- 记忆注入有预算：当前用户/主体、当前线程、房间公共、私密分别可见；
  不能只查当前用户而漏掉“直播间所有用户的公共上下文”。

### 5.3 跨通道全局态

当前 alias、relationship、viewer profile 和公开 memory 大多按 `thread_id` 隔离，
导致直播里建立的称呼/偏好不会进入评论或私信。必须建立主体级语义：

- 稳定公开偏好/事实使用主体级记录（例如 `thread_id=''` 或明确的 global scope），
  可被同一主体的其他公开通道召回；
- 线程 episode 保持 thread 级；
- DM 私密 profile/事实仍只对对应 peer 可见，绝不能进入公开检索；
- `alias` 至少支持“公开全局称呼 + 线程/私密覆盖”，并明确优先级；
- `relationship`/viewer profile 至少有公共主体摘要，不能每个通道从陌生人开始。
- 检索时合并：主体公开事实 + 当前线程情景 + 当前私密 scope；
  不要把所有 thread 混在一起，也不要把所有内容都锁死在一个 thread。
- 补跨通道测试：评论里说“我喜欢猫” → 直播问“我喜欢什么”可见；
  私信里说“我喜欢狗” → 直播不可见；同一用户私信能看到公开主体记忆。

## 6. P0：ReAct 路由与 native tool calling 真正闭环

当前 `GenerateTools` 只发送 system/user + 扁平 observations，没有把上一轮
assistant `tool_calls` 和 tool `tool_call_id` 放回消息；并且只处理第一个 tool call。

要求：

- 明确 ReAct 路由，不能把“是否用工具”完全交给一个不稳定的关键词判断：
  - 简单直播问候、短句接梗：可以走单步 fast path，但仍必须注入本轮触发消息；
  - DM/评论/QQ、事实核验、长文本、记忆/档案深查、看播/ASR：默认 deep + ReAct；
  - 直接 @ 且包含问题/请求：必须能进入 ReAct，不被普通显著性过滤；
  - 如果模型返回 tool call，必须执行并继续下一轮；不能把 tool call 当普通文本。
- 路由依据要使用当前 Opportunity 的触发事件和合并事件，不能用整个 scene 的 latest 文本。
- 扩展 reasoner 协议，保留完整工具消息：
  system / user / assistant(tool_calls) / tool(tool_call_id, content)。
- 支持一轮多个 tool calls，有总数/步数/超时/结果长度上限；
  参数非法、未知工具、工具失败都作为 tool result 回填，而不是静默丢弃。
- OpenAI-compatible native 调用优先；provider 不支持或协议失败时，
  明确降级 JSON ReAct，不伪装 native。
- 工具证据仍进入最终 ContextSnapshot/ToolEvidence；单步 fallback 保留已有证据。
- Reflection 只在长回复、DM/评论、用过工具或事实核验时执行；失败保留原稿，
  不暴露原始思维链。
- 用 httptest 断言第二轮请求确实包含：
  - assistant tool_calls；
  - 对应 tool_call_id；
  - tool 结果正文；
  - 未超预算的 tools schema。
- 补多 tool call、工具失败、provider 不支持、超时降级测试。
- 补路由测试：简单直播短句仍走 fast；带“看看直播/听听刚才/查一下”的消息走 ReAct；
  `@鱼` 的问题走 ReAct；普通噪音不走工具。

## 7. P1：记忆迁移、旧数据和真实环境

- `import-legacy` 继续只读；支持真实旧库 `FISH_LEGACY_DSN` 的 dry-run。
- 至少覆盖旧 `memory_records`、viewer profile/summary、关系/实体；
  字段缺失要显式记录，不能默默跳过。
- 每条导入带 provenance、原来源、原置信度、scope 修复、导入时间和去重结果。
- 低质量/一次性玩笑/无证据条目进入 quarantine，不进入长期事实。
- 输出真实迁移统计：导入/跳过/冲突/隔离/失败原因与样本 ID。
- 如果没有可用的真实旧库 DSN：
  - 仍完成工具、fixture 测试和 runbook；
  - 在最终报告中明确写“真实旧库迁移未执行”，不得用 synthetic 报告冒充完成。
- 真实平台/真实视觉/真实 ASR/真实搜索仍未联调时，必须列为“未验证”，
  不能写成“已通过”。

## 8. P1：可观测性、容灾与可维护性

- `/api/overview`、`/api/status`、explain 和面板增加：
  - opportunity retry/dead；
  - action retry/unknown/resume；
  - watch observation 时间/模态/失败；
  - memory 写入预算/隔离/质量门；
  - context trigger event IDs 与 provider degraded。
- 每个新 API 必须有 httptest；页面改动必须有“页面包含 X”断言。
- 启动时恢复 `sending` 动作；channel supervisor、job runner、watch loop 都有明确退出路径。
- 保证失败不拖死 worker pool；所有外部调用有超时；重试幂等。
- 将被触及的上帝文件拆成职责模块；不要让 `worker.go`、`prod.go`、`jobs.go`
  继续无限膨胀。
- 保留既有 Web/账号/运营/隐私能力，不为了重构删功能。

## 9. 必须补的产品场景验收

以下不是“可选测试”，是完成标准：

1. 直播间 A 要求叫“叉叉大人”，B 起哄要求叫“小哥”；最终称呼决策仍以本人授权为准，
   围观意见只作为社会观察，不覆盖 alias。
2. A 的问题和 B 的起哄同时存在时，A 的回复围绕 A，B 的公共上下文仍可见。
3. `@鱼 你好` 非问句在瞬时失败后最终送达；普通噪音仍不回复。
4. 私信能注入该 peer 的档案/关系/私密记忆；直播不泄漏。
5. 评论里的公开偏好能在下一条直播上下文出现；DM 私密偏好不能。
6. 两天离线后，普通直播/私信能说出 gap 事实；公开原因与内部原因按 scope 隔离。
7. 用户说“你被关小黑屋了，怎么还说在直播”，回复能基于 presence 账本和事件证据
   说明不确定性，不编造连续在线。
8. 默认启动后后台看播/ASR 自动运行；真实慢速 pipeline 不被 6 秒切断；
   ASR 未配置时视觉可用，视觉/ASR 都不可用时文本照常回复。
9. Episode 能从 `memory_item` 追到具体 `source_event_ids` 和 `memory_evidence`。
10. 低质量闲聊、玩梗、无证据 claim 不进入稳定事实；重复偏好不重复膨胀。
11. ReAct 路由可用：简单直播短句走 fast，复杂/看播/ASR/@问题走 deep；
    native tool calling 至少完成一次“assistant tool_calls → tool result → final”
    的真实协议闭环测试。
12. 进程重启后 `sending` 动作只核验不重发，`retry_wait` 能继续；dead 可见。
13. 旧数据 dry-run 有真实 schema 报告（若有 DSN）或明确未执行（若无 DSN）。
14. 面板能看到 retry/dead/watch/记忆质量指标。
15. 全部相关单元/集成/race 测试通过，且没有新增空字段/空链路。

## 10. 验收命令

至少执行：

```text
gofmt -l .
go vet ./...
go build ./...
go test ./internal/core/... ./internal/runtime/... ./internal/adapters/... ./internal/app/... ./internal/operator/... ./internal/web/...
go test -race ./internal/core/... ./internal/runtime/...
```

PostgreSQL（测试库名必须含 `_refactor` 或 `_test`）：

```powershell
$env:FISH_REFACTOR_DSN = "postgres://postgres@127.0.0.1:5433/raisemyfish_refactor?sslmode=disable"
go test -count=1 ./internal/adapters/postgres ./internal/app -run TestPostgres -v
```

如果全仓测试有既有红项，写清“既有失败，不是本次引入”；不能在本轮声称全绿。

## 11. 交付物

- 代码、migration、测试。
- 更新：
  - `docs/design/final-audit-2026-11-26.md`（修复状态与证据）
  - `docs/design/context-injection-audit-2026-11-26.md`
  - `docs/design/refactor-before-after.md`
  - `docs/02-architecture.md`、`docs/05-context.md`、`docs/06-memory.md`、`docs/presence.md`
  - `docs/testing.md`、README 的“已支持/未验证”
- 最终报告必须分开写：
  1. 已修复；
  2. 新增测试与真实执行结果；
  3. 真实旧库迁移结果；
  4. 真实平台/模型/视觉/ASR/搜索未验证项；
  5. 仍存在的风险与为什么可接受。

只有达成这些，才可以把状态从“接线完成”改为“产品验收候选”。
