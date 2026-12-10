# Engineering Foundation 缺陷台账

更新于 2026-12-08，当前同步基线 `master@b89c4cf6`（原始审计基线 `6ed9237c`，合流 R1 `EF-01`–`EF-18` 与 R2 `R2-F1`–`R2-F4`；`R2-F5` 属新认知架构能力演进项，归口 [Roadmap V3.1](roadmap.md)；日常零碎/生产偶发缺陷另见 [bug-tracker.md](bug-tracker.md)）。
**状态分层（2026-12-08 留骨换脑切分）**：① **已关闭**：`EF-04`、`EF-05`（`R2-1` / PR #7 `5c7d2f0d`）、`EF-15`（`R1-2/R2-4`）；② **留骨层优先修复**：`EF-09`、`EF-02`、`EF-08/16`、`EF-01/06`；③ **换脑层 `deferred_to_replacement`（不修旧实现，不提前关闭，也不忽略现役生产风险！）**：`R2-F1`、`EF-03`、`EF-07`、`R2-F3`，须待新认知/记忆架构通过对应回归测试并完成旧生产记忆受控审计迁移切换后才正式核销；**若期间造成持续记忆损失、隐私风险或严重影响日常使用，允许随时重新升级为独立修复任务**。④ **`EF-10` 前置重评**：须在 `ARC-01` 中重新评估其对认知回放与归因验证的影响。每项只描述证据所及的影响，不据此统计线上事故数。[Roadmap V3.1](roadmap.md) · [日常 Bug 清单](bug-tracker.md) · [R1 总报告](../docs/research/cognitive-evolution-review.md) · [R2 独立研究](../docs/research/2026-12-06-cognitive-architecture-research-r2.md) · [实测及复现方法](../docs/research/2026-12-05-cognitive-evidence.md) · [双轨路线](cognitive-evolution.md)

Confirmed 表示可复现或从代码足以推出；Suspected 表示影响仍需验证；Design Concern 表示存在可说明的取舍或边界；Verification Gap 表示缺验收。P0 优先保护不可逆数据、隐私、投递与持久进度，P1 阻塞指定里程碑，P2 有界治理，P3 随相邻工作合并。修复成本“小”通常局限单模块，“中”跨接口或需要新迁移，“高”涉及历史数据或多路径切换。各条中的数字均为观察值或测试条件。未经授权保持研究状态。

现行排期一律以 [Roadmap V3.1](roadmap.md) §二为准：优先处理**留骨层**（`EF-09`、`EF-02`、`EF-01/06`、`EF-08/16`，待 `R3-1` 集成后由主人另行授权启动 Stage 4 Phase 1）；`EF-04`/`EF-05`/`EF-15` 已关闭；`R2-F1`/`EF-03`/`EF-07`/`R2-F3` 标为 `deferred_to_replacement`（不提前关闭，触发持续记忆损失、隐私风险或严重影响日常使用时可重新升级为独立修复）；`EF-10` 纳入 `ARC-01` 前置重评。（历史 2026-12-05 审计条目正文中保留的旧排期建议仅作审计溯源，不再作为现行派单指令。）

## EF-01 场景完成早于自我与关系投影（`[已本地集成 · stage4/integration @ 0ee1cf63，待里程碑 PR 合入 master]`）

> **本地集成证据（2026-12-10）**：与 `EF-06` 合并完成（Reviewed SHA `c1abcc2dbf53f1c9c8b0bc30d9a4efc490610213`，独立 Codex `R3/High` Reviewer Round 2 签发 `APPROVE`，本机 `golangci-lint v2.15.0` 棘轮新增 0；本地 `--no-ff` 集成至 `stage4/integration @ 0ee1cf63ef9de7c5164cff70d6ed4746272d852c`）：实现场景/结构化事实/自我状态/事实记忆/关系互动单事务原子投影（复用 `0001..0011` 零新增迁移）、按持久水位补齐与幂等重放、超 500 条分页续接且不回收已接在线点名的 actor、预热瞬时故障有限退避重试与持续故障显式报错、超 14 天缺账本前缀受控补录及 `HistoryOnly` 账本门控。合并后全仓单测/竞态/Node 52/串行原生 PG17（`postgres 23/0`、`app 108/0`、`bilibili 5/0`）全绿，Worktree 已四道门归档。待 Stage 4 里程碑 PR 合入 `master` 后最终关闭。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 正确性 / 崩溃恢复。Confirmed · 已复现，内存仓储故障注入 |
| 代码与数据流 | runtime/room/actor.go 的 apply 先 Scenes.Save、更新 lastSeq，再 State.Apply、syncFactMemory、syncRelationship；warm.go 的 WarmRecent 从快照 LastSeq 之后读取。 |
| 触发与影响 | 场景已提交、后置写任一步失败或进程退出；重启后状态、事实记忆或互动计数可能缺一段。复现实测只注入 State.SaveState 失败。 |
| 根因或假设 | 每个消费者缺少独立完成记录。CAS 避免版本覆盖，无法修复已跨过的事件。 |
| 建议修复 | PG 在同一事务内写入待投影记录和场景进度，或同事务完成全部有限写入；用 (投影种类, 事件 ID) 去重，重复消费无增量。warm 分页续接，不以一页视为追平。 |
| 优先级、风险与成本 | P0 · 高影响 / 中高改动；回填历史时要固定 event time、衰减版本与先后顺序。 |
| 依赖与演进阻塞 | 无；与 EF-06 共用关系写接口。阻塞 CE-02 的持久化和以经历为证的成长。 |
| 验收与回归 | 事件写入、场景提交、各投影前后逐点中断；重启两次及倒序到达后，逐事件对照无故障快照。加一组超过 500 条的积压，在线点名仍可工作。 |

## EF-02 持久任务的租约到期后不能接管（`[已本地集成 · stage4/integration @ 5c5eaca1，待里程碑 PR 合入 master]`）

> **本地集成证据（2026-12-09）**：已于 `EF-02`（Reviewed SHA `bd3d4df2f6ccc21d31b13f0c7743156f071d4eea`，独立 `R3/High` Reviewer 签发 `APPROVE`；本地 `--no-ff` 集成至 `stage4/integration @ 5c5eaca10bed986fe39d85788a4edd54173a9cbe`）新增迁移 `0011_jobs_lease_generation.sql`，落实 PG/inmem 原子过期租约接管、代次校验（失租返 `ErrLeaseLost` 影响 0 行）、慢任务续租、`Runner.dead` 显式错误传播及双端先红后绿回归（合并后全量原生 PG17 门禁 8/8 PASS：`migrations 0001..0011`、`adapters/postgres` 16/0、`internal/app` 104/0、`adapters/bilibili` 5/0）。待 Stage 4 里程碑 PR 合入 `master` 后最终关闭。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 可靠性 / 后台调度。Confirmed · 已复现，独立 PG17 |
| 代码与数据流 | adapters/postgres/jobs.go 的 Claim 只取 ready，写 running 和一分钟 lease；runtime/jobs/jobs.go 的 Step 一批领取后串行执行，单项超时两分钟；Complete、Retry 按 ID 写。 |
| 触发与影响 | 领取后退出，原任务停在 running；仅放开重新领取又可能造成旧执行者覆盖新结果。 |
| 根因或假设 | 租约写入没有对应的回收与持有者校验；整批等待时间亦可能超过租约。 |
| 建议修复 | 按实际空闲槽领取，过期可接管，每次领取生成代次。续租、完成、重试、死信均验证代次；处理器用业务键幂等。让 Runner.dead 返回写死信失败。 |
| 优先级、风险与成本 | P0 · 高影响 / 中；需兼容历史 running，去重可能涉及计费用量。 |
| 依赖与演进阻塞 | 无；与 EF-03 协调 job 接口。阻塞 CE-03 后台意图执行。 |
| 验收与回归 | 领取者退出，快进五分钟，新执行者领取一次；旧执行者迟到提交影响 0 行。慢任务、死信库写失败、同周期重启均能观测。 |

## EF-03 记忆提炼在静止积压尾部停止（`[deferred_to_replacement · 待换脑替换，不提前关闭]`）

> **处置说明（2026-12-08）**：因旧 `memory_extract` 模块将由新经历与长期记忆内核渐进替换，暂不对旧实现做重改；但旧模块仍在生产运行，本缺陷**保持未关闭**，并转为新架构强制回归约束，待新系统通过对应回归测试并完成切换后正式核销。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 正确性 / 记忆丢处理。Confirmed · 已复现，合成 201 条 |
| 代码与数据流 | app/memory_extract.go 的 enqueueMemoryExtract 用事件末 seq 作周期键，handleExtractJob 每次只提炼 200 条；app/jobs.go 的 enqueueKeyedJob 按 lastJobKey 抑制再次入队。 |
| 触发与影响 | 停止输入且积压超过单批，最后一条或更多经历一直等待下一次新事件或重启。 |
| 根因或假设 | 末 seq 未变，但消费游标已变；入队标识没有表达剩余区间。 |
| 建议修复 | 按起始游标标识一页，成功后若仍有尾页就继续；每轮有预算，持久记录已处理批与独立证据；写游标不能早于本页事实落地。 |
| 优先级、风险与成本 | P1 · 中高影响 / 小至中；防止满负载持续占用前台。 |
| 依赖与演进阻塞 | 可先于 EF-02 修复单进程分批，持久去重接口同时评审。阻塞 CE-04。 |
| 验收与回归 | 0/199/200/201/401 条，停止输入仍清空；重复执行同一页不增强同一证据；到达下一批不饿死实时回复。 |

## EF-04 隔离 PG 集成测试在发送器装饰层处 panic（`[已关闭 · R2-1 / PR #7]`）

> **关闭证据（2026-12-07）**：已于 `R2-1`（Reviewed SHA `10f4a1ab`，PR #7 合入 `master@5c7d2f0d`）改为经只读统计快照与独立库隔离验证，保留生产 `dmSendGuard` 装配；隔离原生 PG17 四库集成（`adapters/postgres` 9/0/0、`internal/app` 102/0/0、`adapters/bilibili` 5/0/0）与远端 CI Run `47692493873` 全绿。下表保留原审计记录供追溯。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 测试缺陷 / 维护。Confirmed · 两包及单例空库复现 |
| 代码与数据流 | app/prod.go 以 dmSendGuard 包装 dryrun.New()。app/postgres_integration_test.go、postgres_live_room_test.go 和 adapters/bilibili/postgres_continuity_test.go 将公开 Sender 强转为 *dryrun.Sender。 |
| 触发与影响 | 启用 PG 环境后运行测试；app 与 bilibili 包提前退出，后续断言没执行。线上发送失败无法由该 panic 推出。 |
| 根因或假设 | 测试依赖内部类型；无 DSN 的全仓测试跳过了关键路径。 |
| 建议修复 | 经可注入的发送记录器或 PG attempts/receipt 观察，走正常装配并保留 guard。单测库按套件隔离，显式报告 skips。 |
| 优先级、风险与成本 | P1 · 高验证影响 / 小；去掉 guard 会改变被测系统。 |
| 依赖与演进阻塞 | 无；与主代码可并行。阻塞真实平台验收的可信基线。 |
| 验收与回归 | 三个原用例在各自空库无 panic，确认目标和唯一回执；再全包跑。混合套件 LiveRoomRestart 曾先返回 0 个机会，独库达到转型行，须排查共享状态/时钟后两种运行均绿。 |

## EF-05 Flush 确认时尚有已结束 span 未上报（`[已关闭 · R2-1 / PR #7]`）

> **关闭证据（2026-12-07）**：已于 `R2-1`（Reviewed SHA `10f4a1ab`，PR #7 合入 `master@5c7d2f0d`）修复 flush 排空屏障与 `Close()` 收口；`TestLocalExportsEndedSpans` 100/100 PASS + `-race` 60/60 PASS。下表保留原审计记录供追溯。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 可观测性 / 生命周期。Confirmed · 20 次独跑失败 9 次 |
| 代码与数据流 | trace/trace.go 的 exportLoop 在 exportCh 和 flushCh 之间 select，flush 只导出已读入 batch；Local.Close 只关 JSONL。 |
| 触发与影响 | 紧接 End 调 Flush 时，确认可先于仍在队列的 span；创建多个 exporter 时另需核实退出行为。旧模块是否用于本次部署应以装配为准。 |
| 根因或假设 | 跨两个队列没有屏障顺序；丢失是本次 flush 的观测缺口，未证明已写入的本地账本丢失。 |
| 建议修复 | 同一有序队列放屏障或等待目标计数，关闭路径有停止与等待；保留原有非阻塞业务和满队列指标。 |
| 优先级、风险与成本 | P2 · 中 / 小；阻塞式导出可能拖慢关停。 |
| 依赖与演进阻塞 | 无；不阻塞纯领域实验。 |
| 验收与回归 | TestLocalExportsEndedSpans -count=100 全过；慢导出器、队列满和取消均在期限内结束，出口明确已导出/丢弃量。 |

## EF-06 关系查询的回退结果被当成写目标（`[已本地集成 · stage4/integration @ 0ee1cf63，待里程碑 PR 合入 master]`）

> **本地集成证据（2026-12-10）**：与 `EF-01` 合并完成（Reviewed SHA `c1abcc2dbf53f1c9c8b0bc30d9a4efc490610213`，独立 Codex `R3/High` Reviewer `APPROVE`；本地集成 `stage4/integration @ 0ee1cf63ef9de7c5164cff70d6ed4746272d852c`）：将全局关系回退严格限定于同人物只读展示，互动计数按 `(thread, actor)` 精确原子累加，`memory_extract` 摘要仅更新指定关系行的摘要字段，`inmem` 与 PG17 共用契约并通过双私聊/公开/全局脱敏矩阵与并发摘要保真回归。待 Stage 4 里程碑 PR 合入 `master` 后最终关闭。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 隐私 / 跨线程状态覆盖。Confirmed · 明确代码路径，未作运行复现 |
| 代码与数据流 | postgres/self.go:GetRelationship 允许回退 thread_id=''，inmem 同语义；room/actor.go:syncRelationship 修改返回对象的 DisplayName、计数、时间后原样 SaveRelationship；app/memory_extract.go 可创建全局关系。 |
| 触发与影响 | 已有全局关系但特定私聊无专属行。私聊展示名或互动时间可污染全局关系，供其他场景读取；未观察到真实对话披露。并发读改写也可能丢计数。 |
| 根因或假设 | 面向展示的回退读取被复用作写入基线，返回对象保留全局主键。 |
| 建议修复 | 区分精确写目标与只读回退，私聊限定线程与对象，以 (线程,人,事件) 增量写入；并发摘要和计数各更新所属字段。历史纠正须另评估。 |
| 优先级、风险与成本 | P0 · 高隐私影响 / 中；不能以清空共有关系替代修复。 |
| 依赖与演进阻塞 | 与 EF-01 共用关系事务。阻塞跨受众学习、共享关系特征。 |
| 验收与回归 | 脱敏矩阵覆盖全局行存在/缺失、两个私聊和公开线程，私聊变更前后全局行完全一致；并发后计数、摘要各保留，PG 与内存一致。 |

## EF-07 遗忘清理可覆盖较新的记忆状态（`[deferred_to_replacement · 待换脑替换，不提前关闭]`）

> **处置说明（2026-12-08）**：因旧 `memory.Sweep` 将由新记忆与睡眠巩固架构渐进替换，暂不对旧实现做重改；本缺陷**保持未关闭**，转为新架构并发安全与单调撤回的强制回归约束，待新系统通过对应回归及旧记忆安全过渡后正式核销。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 数据完整性 / 并发。Confirmed · 代码可判定交错，未量化发生率 |
| 代码与数据流 | postgres/memory.go:Sweep 在事务外读取 active LIMIT，再在事务内用 WHERE id 更新 strength/status/updated_at。 |
| 触发与影响 | 扫描后人工撤回、并发提炼或归档；旧副本可覆盖较新的状态或强度；LIMIT 无处理顺序和游标，大表覆盖率未知。 |
| 根因或假设 | 读写之间没有状态或版本条件，也没有每条下次到期时间。 |
| 建议修复 | 按截止时间稳定分页，更新检查原状态和版本，冲突留到下轮。撤回/人工归档保持单调，保护既有记录；共享衰减公式。 |
| 优先级、风险与成本 | P0 · 高完整性影响 / 中；整表长锁会损伤实时检索。 |
| 依赖与演进阻塞 | 无；阻塞基于活跃记忆的 CE-04。 |
| 验收与回归 | PG 用事务屏障交错 Sweep 与撤回/证据强化，撤回绝不复活；超过 500 行多轮均得到处理；保留小时与日衰减等价测试。 |

## EF-08 投递尝试和已确认动作事件可静默缺账（`[已本地集成 · stage4/integration @ 19c40776，待里程碑 PR 合入 master]`）

> **本地集成证据（2026-12-10）**：与 `EF-16` 合并完成（Reviewed SHA `76c37819d23d3c5b2408de05eb908494de215411`，独立 Codex `R3/High` Reviewer Round 2 签发 `APPROVE`，本机 `golangci-lint v2.15.0` 棘轮新增 0；本地 `--no-ff` 集成至 `stage4/integration @ 19c407768d931416d87c2de45bbdb1c990346061`）：实现 `Send` 返回后独立 5s 无取消超时窗口保全尝试日志与已验证回执、`(created_at, id)` 排他游标跨页恢复（首批 100 条长期未知不阻塞后续可确认动作）、启动基于持久化回执安全补齐 `action-acked` 事件与机会状态且绝不重复外发、Web 审批 409 响应显式暴露平台已确认与失败写点（复用 `0001..0011` 零新增迁移）。合并后全仓单测/竞态/Node 52/串行原生 PG17（`postgres 23/0`、`app 110/0`、`bilibili 5/0`）全绿，Worktree 已四道门归档。待 Stage 4 里程碑 PR 合入 `master` 后最终关闭。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 动作一致性 / 错误传播。Confirmed · 代码依据，未观测真实漏记或重复发送 |
| 代码与数据流 | core/action/action.go:dispatch 忽略 RecordAttempt 错误；app/app.go:Run 的 Resume 分支忽略 MarkOpportunity 和 recordActionEvent 错误。PG 的 RecordReceipt 单事务写 receipt 与动作状态，Resume 筛选 sending/unknown/到期 retry_wait。 |
| 触发与影响 | 外部行为已有证据，随后尝试表或恢复时场景投影写失败；主账可 acked 而自传/解释缺链。 |
| 根因或假设 | 账本确认与派生事件不共用提交点；acked 不在该恢复扫描中。 |
| 建议修复 | 保留原回执，建立只补投影的对账路径与错误指标；幂等 action-acked 键。attempt 独立记录是否落库，不能因日志失败重投平台。 |
| 优先级、风险与成本 | P0 · 高 / 中；误将补账变成重发的代价高。 |
| 依赖与演进阻塞 | 与 EF-01 定义投影契约；阻塞将真实动作当认知奖励。 |
| 验收与回归 | 假发送一次后断开各写点；恢复两次，Send 次数始终为 1、动作事件恰一条；失败可定位到动作、回执与补账状态。 |

## EF-09 系统级内部离线原因会进入普通私聊的模型上下文（`[已本地集成 · stage4/integration @ ec9b2a8a，待里程碑 PR 合入 master]`）

> **本地集成证据（2026-12-09）**：已于 `EF-09`（Reviewed SHA `3ffc5ff7d8fbfae2d4f677a9881ba7708ba0f746`，独立 `R3/High` Reviewer 签发 `APPROVE`；本地 `--no-ff` 集成至 `stage4/integration @ ec9b2a8aa53cb03ae096d16e116234257bcee9d0`）完成四层隐私隔离（PG SQL `CASE WHEN` / `inmem` 查询层 + `selfProvider` + `presence_history`/`live_status` 工具 + `Compiler` 兜底脱敏），顺带消除 `internal/web/actions_enrich.go:221` `SA9003` 空分支并补齐四受众矩阵与 PG17 集成回归（合并后全量原生 PG17 门禁 8/8 PASS：`adapters/postgres` 10/0、`internal/app` 103/0、`adapters/bilibili` 5/0）。待 Stage 4 里程碑 PR 合入 `master` 后最终关闭。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 安全与隐私 / 授权边界。Confirmed · **2026-12-07 主人已裁决：内部离线原因默认限定为主人及授权控制面，不允许直接向普通私聊暴露**（待 Stage 4 Track A 实施修复） |
| 代码与数据流 | runtime/contextproviders/self_provider.go:latestGap 由 req.Audience.Private 决定是否带 ReasonText；worker 对 DM 设置 Private。当前实现仍允许普通私聊上下文读取内部原因（属于现有实现缺口，已于 2026-12-07 裁决默认限定为主人及授权控制面，待 Stage 4 Track A 修复）。 |
| 触发与影响 | 操作者给出内部原因后，任一私聊可能把它送给推理供应商。确认的是输入路径；未检查真实消息或认定已发生外泄。 |
| 根因或假设 | 当前模型表达通道私密性，未单独表达该收件人是否有权知悉内部原因。 |
| 建议修复 | 按 2026-12-07 主人裁决执行：内部离线原因默认限定为主人及授权控制面可见，不允许直接向普通私聊暴露。查询层按主体和受众取值，提示、快照、工具和反思同样执行该规则。 |
| 优先级、风险与成本 | P0 决策 · 高隐私影响 / 小至中；已有依赖私聊解释的行为将改变。 |
| 依赖与演进阻塞 | 决策已落地（2026-12-07）；代码修复排入 [Roadmap V3.1](roadmap.md) Stage 4 Phase 1 留骨层（待 `R3-1` 集成后另行授权启动），修复前阻塞把该信息接入新的共享状态。 |
| 验收与回归 | 用公开、主人私聊、普通私聊、后台共享四种受众做可见性断言，覆盖跨线程与二次编译；只比对合成标记。 |

## EF-10 重试时保存的上下文可能属于旧一次生成（`[已本地集成 · stage4/integration @ 9a399f95，待里程碑 PR 合入 master]`）

> **本地集成证据（2026-12-10）**：已于 `EF-10`（Reviewed SHA `d4f1c9b4fe5a4d9c5a9f08cedf52ec148a366010`，独立 Codex `R2/Medium` Reviewer 签发 `APPROVE`，本地 `golangci-lint v2.15.0` 棘轮新增 0；本地 `--no-ff` 集成至 `stage4/integration @ 9a399f95a92103fec614a9335a8aecfb3088e2b7`）完成随机无碰撞尝试快照 ID（保留 `-final` 尾缀）、`inmem`/PG 双端冲突返回 `ErrSnapshotExists`、初编/二次编译保存失败禁止投递且预算耗尽落库末次失败码、`Explain` 精确匹配与历史 `ctx-<opID>` 只读兼容（无新增 SQL 迁移）；合并后全仓单测/竞态/Node 52/原生 PG17 回归全绿，Worktree 已四道门归档。待 Stage 4 里程碑 PR 合入 `master` 后最终关闭。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 可解释性 / 重试审计。Confirmed · 明确代码依据，未复现用户可见错误 |
| 代码与数据流 | worker/worker.go 给同一机会固定 ctx-<opID> 与 -final，每次重编译；postgres/contexts.go 的 SaveSnapshot 遇同 ID DO NOTHING，GetSnapshot 从持久 JSON 返回。 |
| 触发与影响 | 一次已保存快照后模型失败；下次状态或临时注入改变，模型读新内容，explain 可能仍返回旧快照。 |
| 根因或假设 | 机会身份与一次生成尝试的身份混用。 |
| 建议修复 | 冻结重试输入，或每次生成分配 attempt snapshot 并保存引用；优先后一种以重查权限和撤回。历史引用保持可解析。 |
| 优先级、风险与成本 | P1 · 中高 / 中；版本化会增加存储，联动 EF-13。 |
| 依赖与演进阻塞 | 无；阻塞归因与 CE-01 正式采证。 |
| 验收与回归 | 两次尝试之间变更临时注入；假模型捕获输入和动作引用可逐次核对，PG 与内存契约相同。 |

## EF-11 常规已确认发言不能直接成为共享自述来源

| 项目 | 记录 |
|---|---|
| 分类与证据 | 领域模型 / 行为质量。Design Concern · 写读两侧可证，共享规则待定 |
| 代码与数据流 | worker.recordAcked 和 app.recordActionEvent 取 action.EventScope()，live/comment 写 room；postgres/narrative.go 仅取 public 的鱼本人 live/comment action_sent。TestSharedNarrativeIsolation 手工种入 public 与 room 对照。 |
| 触发与影响 | 走常规回复路径时这类发言不会被 sharedNarrativeActions 选中。直接放开 room 将破坏原隐私保证。 |
| 根因或假设 | 已对平台发出与允许跨受众引用目前没有独立的授权投影。 |
| 建议修复 | 保留范围过滤。仅在来源和用途都允许时生成可共享事实或脱敏描述，带来源/撤销；无可共享经历时正确留空。 |
| 优先级、风险与成本 | P1 · 中 / 中；扩大 scope 会泄露受限内容。 |
| 依赖与演进阻塞 | 依赖 EF-06/09 与主人共享规则；阻塞跨通道自传的 CE-05。 |
| 验收与回归 | 经正常入口产生房间、私聊及经明确许可的发言，再刷新自述；前两类不能被跨域引用，允许的一类能追到回执。 |

## EF-12 工具路由与复核的额外用量缺少行为收益测量

| 项目 | 记录 |
|---|---|
| 分类与证据 | 行为质量 / 性能。Suspected · 已证实路由条件，成本收益未经对照 |
| 代码与数据流 | runtime/worker/reply.go:useTools 按通道、字数及查/看/听等词选择；shouldReflect 对 DM/评论等返回 true；worker 工具带证据会再跑 Compiler，memoryProvider 可再次请求 embedding。 |
| 触发与影响 | 简单问候可能进工具循环；复杂无关键词也可能走快路径。嵌入开启时重复查询有额外调用。 |
| 根因或假设 | 路由信号用通道和词面近似证据需求，当前欠缺按意图的对照账单。 |
| 建议修复 | 冻结简单/核验/时效/无答样本，记录每机会 calls、真实 token、延迟和目标正确率；仅在收益明确时精简重复编译/复核，必要事实工具保留。 |
| 优先级、风险与成本 | P2 · 中 / 小实验；过度省调用会提高虚构率。 |
| 依赖与演进阻塞 | CE-01；不阻塞合成经历实验。 |
| 验收与回归 | 分桶比较快慢路径、无复核与有复核，记录误触和漏核验。单位有效机会成本下降且隐私和证据正确性门槛保持。 |

## EF-13 快照与后台记录的长期容量尚无 V2 预算

| 项目 | 记录 |
|---|---|
| 分类与证据 | 性能 / 保留期限 / 运维。Verification Gap · 结构可证，运行上限未知 |
| 代码与数据流 | postgres/contexts.go 保存完整 snapshot JSON、manifest JSON 与 rendered；schema/0001_baseline.sql 有线程时间索引；jobs 持久化 done，memory.cleanup 处理记忆条目。未找到相应的快照保留作业。 |
| 触发与影响 | 工具轨迹、长文本、高流量长期累积；PG 空间、备份时长和短期私密正文保留期增大。实际每月容量未知。 |
| 根因或假设 | 单次上下文 token 上限不限制快照行数或序列化字节数。 |
| 建议修复 | 在隔离库用 pg_total_relation_size 和 EXPLAIN (ANALYZE, BUFFERS) 测增长、检索与清理；分开保留短期正文和长期最小证据，待主人确定留存期。 |
| 优先级、风险与成本 | P2 · 中 / 中；清理可能使历史解释不可回放。 |
| 依赖与演进阻塞 | EF-10；不阻塞小规模离线实验，阻塞长期无人值守放量。 |
| 验收与回归 | 给出每天新增 MB、30/90 天容量预测、保留后仍能解引用的比例；同时测前台 p95、队列年龄、内存/连接与移除成本。 |

## EF-14 成长证据与文字反思的可信度不足以用于自动改写

| 项目 | 记录 |
|---|---|
| 分类与证据 | 认知安全 / 事实性。Design Concern · 门槛与消费者经源码核对 |
| 代码与数据流 | core/self/growth.go:EvaluateGrowth 计 len(Evidence) 并采信调用方 DistinctDays；app/narrative.go:reflectOnce 对非空模型文本截断存储。共享检索复核来源范围，未逐条核其语义。 |
| 触发与影响 | 今后把输出自动接入学习时，重复证据、转述或模型发挥可能被当成多次经历。当前生产链尚未自动应用成长。 |
| 根因或假设 | 来源可读取、内容属实、当事者有权改变偏好是三个条件。 |
| 建议修复 | 在 CE-04/05 一次实现来源去重、按发生日计数、对立证据与候选审批；非可信输入只提议，可撤回的状态变更须有核准依据。 |
| 优先级、风险与成本 | P1 · 潜在高 / 中；误拒新兴趣同样影响体验。 |
| 依赖与演进阻塞 | EF-01/06/09；阻塞自动持久成长，不阻塞影子评估。 |
| 验收与回归 | 同一事件多次摘要只计一次；假日期、未确认行动、非授权人格指令不能激活；固定候选经合法跨天多源证据后可生效与回滚。 |

## EF-15 仓库首页的真实验收状态已经过期（`[已基本关闭 · R1-2 / R2-4]`）

> **关闭证据（2026-12-07）**：已于 `R1-2` / `R2-4`（PR #7 `5c7d2f0d`）精简 `README.md` 指向单一状态真相页 `docs/status.md` 并建立五层权威索引 `docs/00-index.md`；后续随每个里程碑同步维护，不再作为独立工程缺陷派单。下表保留原审计记录供追溯。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 文档漂移 / 工程卫生。Confirmed · 版本记录对照，未重做历史外发 |
| 代码与数据流 | README 的真实旧库及平台未验证表述，对照 plans/companion-experience-refactor.md 中的实际迁移和 12-03 少量私信/评论回查，以及 6ed9237 提交。旧 30 天报告使用 events/send_log 等旧表。 |
| 触发与影响 | 新接手者可能重复迁移、误把合成用例或历史少量实投理解成全量上线证明。 |
| 根因或假设 | 历史里程碑、当前实现、部署二进制、验收数据没有共用版本索引。 |
| 建议修复 | 先索引各项证据、日期、适用通道与版本；保留历史原文，未来 README 指向可维护状态页。 |
| 优先级、风险与成本 | P2 · 中 / 小；不可披露原始昵称和正式回执明细。 |
| 依赖与演进阻塞 | 无；不阻塞研发。 |
| 验收与回归 | 给定一个主张，能定位是代码、隔离、影子还是真实样本；未验的新私信、QQ、预算、跨模型仍单列。 |

## EF-16 同一已确认动作有两份事件构建代码（`[已本地集成 · stage4/integration @ 19c40776，待里程碑 PR 合入 master]`）

> **本地集成证据（2026-12-10）**：与 `EF-08` 合并完成（Reviewed SHA `76c37819d23d3c5b2408de05eb908494de215411`，本地集成 `stage4/integration @ 19c407768d931416d87c2de45bbdb1c990346061`）：提取纯领域映射 `internal/core/action/acked_event.go`（`AckedEvent`），统一正常发送、审批执行与异常恢复/补账三条路径的去重键（`action-acked:<id>`）、回执时间、来源、目标与 `EventScope`（私信/QQ `user_private`、直播/评论 `room`），并通过双后端共同契约测试。待 Stage 4 里程碑 PR 合入 `master` 后最终关闭。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 可简化设计 / 技术债。Confirmed · 两个调用点，未发现字段已分叉 |
| 代码与数据流 | runtime/worker/worker.go:recordAcked 与 app/channels.go:recordActionEvent 各自生成 action-acked 键、身份、目标、scope、payload 和时间；正常发送、审批与恢复分别调用。 |
| 触发与影响 | 演进来源标记或受众时只改一处，会造成路径依赖的自我经历。 |
| 根因或假设 | 动作到事件的领域映射被两个拥有不同依赖的调用者各持一份。 |
| 建议修复 | 随 EF-08 提取一个纯映射与共同契约测试，各入口保留自己的事务/错误处理；单独重构的收益低。 |
| 优先级、风险与成本 | P3 · 低 / 小；误合并可能改变审批或恢复时序。 |
| 依赖与演进阻塞 | 与 EF-08 合并；不单独阻塞。 |
| 验收与回归 | 相同动作与时钟经三个入口生成相同去重键、目标和受众，修复后重启回归仍绿。 |

## EF-17 真实环境与长期行为仍缺对照验收

| 项目 | 记录 |
|---|---|
| 分类与证据 | 平台适配 / 评测。Verification Gap · 历史小样本可追，本轮未实投 |
| 代码与数据流 | app/channels.go:prepareAndAdmit、DM/评论远端只读核对、app/supervisor.go、obs/usage.go、personaeval/trajectory.go；现役计划仍有新私信、真实跨通道和运行费用开放项。 |
| 触发与影响 | 平台返回限流或不完整分页、手机已读与人工回复交错、数周重启和模型变化；可能漏答、重复回复或成本超额。 |
| 根因或假设 | 合成正确性、真实平台幂等、人格长期稳定需要不同观察窗口与授权。 |
| 建议修复 | 先以模拟限流/网络断开、平台游标缺口和历史回执回放；后续获授权才做单通道、小窗口、明示停止条件的实测；真实账单单列。 |
| 优先级、风险与成本 | P1 发布门 · 高 / 中高；成本与权限由主人定。 |
| 依赖与演进阻塞 | EF-04/08。阻塞新增真实主动外发，不阻塞离线认知。 |
| 验收与回归 | 对每种场景记录目标、平台确认、暂停后零投递、未知结果零盲重发；7/30 天汇总漏答、重复、费用和积压。QQ 通道已于 2026-12-07 解除暂缓，转入高优先级候选开发支线另行评估验收。 |

---

## R2 独立研究合流缺陷（2026-12-06 新增，2026-12-07 合流编目）

> 来源：[2026-12-06-cognitive-architecture-research-r2.md](../docs/research/2026-12-06-cognitive-architecture-research-r2.md)。以下 4 项为代码级现状缺陷，现行排期以 [Roadmap V3.1](roadmap.md) §二为准（注：R2 原报告 §4.3 另列 `R2-F5`「缺失内部生活动作与内心独白分层」，属新架构能力而非存量缺陷，已归口至 Roadmap V3.1 换脑层新认知架构 `ARC-02` / `COG-LIFE`）。

### R2-F1 主人消息在异步记忆提炼中被 `OwnerIDs` 排除导致静默丢失（`[deferred_to_replacement · 待换脑替换，不提前关闭]`）

> **处置说明（2026-12-08）**：不投入精力修补旧 9 关键词提炼器，但本缺陷**绝不提前关闭，也不忽略现役生产风险**；作为新经历与长期记忆内核（`ARC-01` / `COG-MEM`）的 P0 强制回归约束（含 `TestAuditOwnerMemoryExtractionSkipped` 转绿），待新系统替换并完成切换后正式核销；若期间造成持续记忆损失、隐私风险或严重影响日常使用，允许随时重新升级为独立修复任务。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 正确性 / 记忆盲点。Confirmed · 2026-12-07 源码复核证实 |
| 代码与数据流 | `internal/app/memory_extract.go:89,114` 将 `a.Config.Identity.OwnerIDs` 传给 `memory.ExtractEvent` / `ExtractEpisodes`；`internal/core/memory/extract.go:37,101` 将该参数作为排除名单直接跳过。 |
| 触发与影响 | 主人发出的消息永远不会被异步提炼为偏好、事实或情景记忆。 |
| 建议修复 | 区分 `SelfID`（排除主体自身）与 `OwnerIDs`（应按受众与专属归属提炼主人偏好与共同经历），补充先红后绿回归 `TestAuditOwnerMemoryExtractionSkipped`。 |
| 优先级与依赖 | P0/P1 · 现行状态 `deferred_to_replacement`（归口 `ARC-01` / `COG-MEM` 强制回归约束，满足高风险条件可升级独立修复；历史 2026-12-07 审计曾建议排入原 Track A）。 |

### R2-F2 关系模型非熟悉度维度在生产代码零写入

| 项目 | 记录 |
|---|---|
| 分类与证据 | 领域模型 / 行为质量。Confirmed（源码路径）· 运行态待补回归锁定 |
| 代码与数据流 | `internal/runtime/room/actor.go:153-170` 仅更新 `InteractionCount` 与 `Familiarity += 0.01`；`Trust`/`Affinity`/`Tension` 生产零写入；`adapters/postgres/memory.go:195` 将同一关系分常量加到全部候选上；缺跨通道统一人物实体。 |
| 建议修复 | 结合 Stage 3 认知路线与 QQ V2 跨通道身份设计，引入语义驱动的多维关系更新与 `PersonEntity`。 |
| 优先级与依赖 | P1 · 依赖 `EF-01/06` 与 Stage 3 全局 Roadmap 裁决。 |

### R2-F3 遗忘衰减强度 `Strength` 未参与混合检索评分且 `memory_link` 零写入（`[deferred_to_replacement · 待换脑替换，不提前关闭]`）

> **处置说明（2026-12-08）**：纳入新长期记忆与检索架构专项研究（`ARC-01`）的强制回归约束，本缺陷**保持未关闭，也不忽略现役生产风险**，待新系统通过检索/衰减回归并完成切换后正式核销；若期间造成持续记忆损失、隐私风险或严重影响日常使用，允许随时重新升级为独立修复任务。

| 项目 | 记录 |
|---|---|
| 分类与证据 | 检索质量 / 记忆一致性。Confirmed（源码路径）· 运行态待补回归锁定 |
| 代码与数据流 | `internal/core/memory/memory.go:182-187` 的 `HybridScore` 未乘入 `Strength`；`adapters/postgres/memory.go:180` SQL 候选截断把 `text_score` 排在 `vector_score` 之前；`memory_link` 与 `SaveLink` 生产零调用。 |
| 建议修复 | 将 `Strength` 接入 `HybridScore` 并修正 SQL 候选排序权重；`memory_link` 留待认知巩固阶段按需启用。 |
| 优先级与依赖 | P1 · 现行状态 `deferred_to_replacement`（与 `EF-07` 协同归口 `ARC-01` / `COG-MEM` 强制回归约束，满足高风险条件可升级独立修复；历史 2026-12-07 审计曾建议排入原 Track A）。 |

### R2-F4 多模态看播观察在 2 小时 TTL 后与长期认知断联

| 项目 | 记录 |
|---|---|
| 分类与证据 | 感知连续性 / 认知孤岛。Confirmed（源码路径） |
| 代码与数据流 | `internal/runtime/contextproviders/perception_provider.go:18-50` 仅在 2 小时窗口读取 `perception_observation`；看播/ASR 观察不进入情绪评价或长期情景记忆提炼。 |
| 建议修复 | 引入体验投影（Experience Envelope）将高显著观察接通长期记忆与状态评价。 |
| 优先级与依赖 | P2 · 排入 Stage 3/4 认知演进路线统一评估。 |

---

## EF-18 清零历史 `golangci-lint v2.15.0` 技术债并恢复全仓强制门禁

> **来源与口径**：按 R2-5 最终远端交付采用 `--uniq-by-line=false` 的统计口径，EF-18 历史 lint 债统一为 **63 条**：**68 → 63，净减 5，新增 0**。2026-12-07 PR #7 首轮远端 CI（[Run #47690104406](https://github.com/Claran309/RaiseMyFish/actions/runs/47690104406)，默认 `uniq-by-line=true`）的 60 条仅作为首轮分类基线；最终总量以 63 为准，差集 3 条待后续按远端棘轮输出补充分类，本轮不清债。当前 CI 保留全部 `.golangci.yml` 规则并采用**棘轮式增量门禁 + 全仓可观测报告**（关闭 `uniq-by-line`，按 `(FromLinter, Filename, Text)` 多重集阻断诊断键计数增加，不局限修改行）；**现行排期以 [Roadmap V3.1](roadmap.md) §二为准**：随留骨换脑重构自然消化并在稳态收口阶段实测全仓 0 issues 后立即恢复全仓强制 0-issue lint 门禁（历史 2026-12-07 审计记录曾归入原 Stage 4 Track A）。

### 风险分类与安全核查摘要（首轮 Run #47690104406 分类基线；最终口径 63 条，差集 3 条待补充分类）

| 风险层级 | 类别与计数 | 涉及文件与轻量源码核查结论 |
|---|---|---|
| **安全与鉴权核查（P1 复核项）** | `gosec` **9 条** | **2026-12-07 源码级轻量安全核查结论：当前单机回环部署下未发现实质性高危可利用漏洞。** 逐项明细：① `internal/web/auth.go:133`（G710）与 `:138`（G705）均经固定白名单 `sanitizeNextPath` 校验且 `:138` 经 `html.EscapeString` 转义，属静态污点误报；② `internal/web/auth.go:175,195`（G124）已设 `HttpOnly` + `SameSite=Strict`，`Secure: r.TLS != nil` 在本机回环 HTTP 合理，但**若未来置于 HTTPS 反向代理后需补 `Secure` 标志或可信代理识别加固**；③ `internal/app/channels.go:685`（G703）仅对运维配置环境变量路径做只读 `os.Stat`，不读取/回传文件内容；④ `internal/app/temporary_injection_test.go:149`、`internal/web/channel_mode_api_test.go:87`、`internal/web/dashboard_api_test.go:126`（G101）均为测试标签字面量误报；⑤ `internal/web/watch_modality_test.go:52`（G104）为测试 `t.Cleanup` 未处理 `Close` 返回值。 |
| **正确性与隐私语义复核（P1）** | `staticcheck SA9003` **1 条**、`ineffassign` **2 条**、`errcheck` **7 条** | `internal/web/actions_enrich.go:221`（`SA9003` 空 `if !includePrivate && e.Scope == event.ScopeUserPrivate && scope == ""` 分支，建议随 `EF-09` 一并核实预期语义）；`internal/adapters/postgres/actions.go:188`、`internal/adapters/postgres/channel_modes_migration_test.go:66`（`ineffassign`）；`internal/app/{channel_mode,lifecycle,watch_runtime}_test.go`（7 处未检查 `<-runDone`/`<-runErr` 错误返回）。 |
| **上下文传播与取消语义（P2）** | `contextcheck` **13 条** | `internal/app/{app,channel_modes,channels,tools,watch_runtime}.go`（9 处）、`internal/obs/usage.go:104`（1 处）、`internal/adapters/{bilibili/postgres_continuity_test.go,postgres/channel_modes_migration_test.go}`（3 处测试 `t.Cleanup`）。 |
| **代码简洁度与可维护性（P3）** | `gocritic` **10 条**、`staticcheck QF/S` **9 条**、`unparam` **6 条**、`wastedassign` **3 条** | 分布于 `internal/app/{channel_modes,channels,continuity,demo,memory_extract,prod,watch_modalities,watch_runtime}.go`、`internal/core/{attention/attention,channel/continuity,event/dm,self/state}.go`、`internal/runtime/{worker/worker,toolruntime/toolruntime}.go`、`internal/adapters/legacy/importer.go`、`internal/web/{memory_api.go,server_test.go}` 及 `internal/app/{channel_mode,offline_continuity_regression}_test.go`。 |

| 项目 | 记录 |
|---|---|
| 优先级与排期 | P1（安全/语义项优先）+ P2/P3（批量清零）；CI 棘轮守住新增 0，按 [Roadmap V3.1](roadmap.md) §二随重构消化并在稳态收口阶段清零（历史审计曾归原 Stage 4 Track A） |
| 退出条件（恢复全仓强门禁） | **63 条**历史债逐类真实修复（禁止通过放宽 `.golangci.yml` 或滥加 `//nolint` 消音）→ 全仓 `golangci-lint run --timeout=5m` 实测 `0 issues` → 将 `.github/workflows/ci.yml` 切回全仓强制 0-issue 门禁并经独立审查与 CI 验证通过 |
