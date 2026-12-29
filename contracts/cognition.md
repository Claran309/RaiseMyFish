# 影子认知契约

**删除、撤回与防复活仅覆盖新认知影子仓储。现役 event_log 保留原文，现役记忆链路不在此保证内。** 调用者不得将已返回快照当作长期有效的授权或缓存。

- RecordExperience 按来源事件 ID、全局正序号和经历 ID 分别唯一，完全一致的重放幂等，冲突拒绝。原始账号、绑定版本与主体必须匹配。事件发生与命题核验分开，可信投影端负责验证回执并传入回执标识。传言、未验证动作不能直接成为事实。更正只追加新经历并以 supersedes_id 链接同受众旧经历，保留原文。
- 情景与认知分别按 ID 和版本比较交换（创建版本 0），引用经历 ID 和对应版本，作用域完全一致。普通更新不得移除证据或改变受众，写方必须声明完整证据。参与者、来源与独立主体数从证据计算。查询先做受众过滤，非激活或有效期外条目不返回正文。治理元数据接口仅供可信内部使用。
- ApplyTombstone 以来源事件 ID 幂等，允许先于经历到达。来源事件 ID 限 `[A-Za-z0-9:._-]{1,128}`。OperatorID 仅接受主人 `person:owner` 或系统治理主体 `system:governance`，由已鉴权的治理端填写，禁止夹带正文。墓碑另存操作、时间与固定原因码。撤回可升级为隐私删除，反向降级无效。两者均清空影子经历正文，拒绝补写。身份变更、墓碑、反向索引维护和所有写入必须在同一原子边界校验当前版本与状态。
- 每次证据失效同时擦除所有关联正文，保留剩余证据并置 needs_rebuild，无证据置 retracted。情景和认知的治理标记永久保留，普通 Upsert 即使持最新版本也不能改写已重建正文。Rebuild 仅接受条目标识和预期版本，以仍合法的当前证据顺序拼接重建。
- explicit_fact 在创建、更新和重建时均须有至少一条合法 verified_fact 支撑。重建正文只采用已核验命题，传言和未验证动作不计。若失去全部核验支撑，重建时提交 disputed 状态并返回错误，正文保持为空且不可见。
- 水位 fast_seq 记录已见上界，safe_seq 只由调用者证明无遗漏后推进，不能从最大值推断。
- P2A-2 可在 internal/adapters/inmem 的外部测试包 inmem_test 中增设 PG17 工厂入口，调用 RunPersonContract 和 RunCognitionContract，每个用例提供全新隔离仓储。这样可共享断言，生产包无需依赖 testing。

## 0012 影子持久化

- PostgreSQL 的 NewShadowStore 在 READ COMMITTED 下先取同一事务级 advisory 锁，再读身份、目标、证据和墓碑。单机影子写入串行，覆盖尚不存在的键。读取用单条 SQL 的一致快照复核受众、状态和有效期。身份变更按 person 契约修正原经历归属并擦除派生正文，撤回或删除还擦除经历正文。失效时同步清空相关向量。
- WatermarkStore 持久化单条全局水位。Watermark 初始为双零，AdvanceFastSeq 与 AdvanceSafeSeq 分别显式推进，拒绝倒退及违反 0 ≤ safe_seq ≤ fast_seq 的请求。只有外部协调者证明安全后才能调用后者。
- Gaps 按序返回 (safe_seq, fast_seq] 内已提交可见、缺少匹配来源 ID 和序号的经历且无来源墓碑的事件标识与序号。空结果不能证明安全，未提交事务可能稍后可见，永久序号空洞也不会返回。内存版用 NewWatermarkStore 关联同一影子仓储和事件日志。
- 经历与认知可选 vector(1024)，默认 NULL。写入和检索拒绝错误维度、非有限值和零范数。pgvector 检查维度与有限性，CHECK 阻断零范数，检索在 SQL 排除 NULL、零范数及非有限距离。无在线调用或向量索引。

## 0015 经历检索索引与 ExperienceService

- 0015 幂等为 `cog_experience` 新增 `occurred_at timestamptz NOT NULL DEFAULT now()`，并建立 4 个 `WHERE status = 'active'` 局部索引：`cog_exp_privacy_timeline`（`(scope, owner_person_id, occurred_at DESC, source_seq DESC)`）、`cog_exp_person_recent`（`(person_id, occurred_at DESC, source_seq DESC)`）、`cog_exp_body_trgm`（`gin (body gin_trgm_ops)`）与 `cog_exp_embedding_hnsw`（`hnsw (embedding vector_cosine_ops) WHERE status = 'active' AND embedding IS NOT NULL`）。
- `ExperienceService` 提供 `IngestExperience`、`QueryExperiences` 与 `ApplyTombstone` 端口：
  - **PD-20 反回声室写入门禁**：仅接受 `inbound_event`（已验证入站事件）与 `confirmed_action`（已确认出站动作，必须携带非空 `ReceiptID`）；草稿、自述、反思、摘要、`l2_v3` 或未知来源显式拒绝。
  - **原子事务与身份保护**：在单写事务内先核查 `cog_redaction_tombstone` 防复活；按 `(source_event_id, source_seq)` 幂等重放且必须校验内容完全一致（冲突返回 `ErrConflict`）；仅当账号尚未存在且未指定 `PersonID` 时自动分配全新陌生人主体（`version=1, allow_private_channel=false`），未绑定账号指定非空 `PersonID` 直接返回 `ErrConflict`，既有账号严禁放大 `allow_private_channel`；写入仅单调推进 `fast_seq`，`safe_seq` 仍严格留给具备完整扫描证明的 `WatermarkStore.AdvanceSafeSeq`。
  - **查询隐私下推**：`QueryExperiences` 将 `status = 'active'` 与数据库强制受众门（`public` / `room` / `user_private` / `system`）下推至 SQL `WHERE` 子句内部，按 `occurred_at DESC, source_seq DESC` 排序，抹除条目绝不返回。

## V4-M1-2 Agentic 只读检索端口（ExperienceRetriever）

- `ExperienceRetriever` 提供 3 个隐私下推的只读检索方法（PG17 `ShadowStore` 与 `inmem.ShadowStore` 等价实现），供 Agentic 工具循环调用：
  - **`RecallExperiences(ctx, audience, RecallQuery)`**：默认 `limit=5`（上限 `8`）。隐私边界（`status='active'` + `visibleShadow`）必须下推至向量分支与文本分支两个 CTE 内部，严禁全库取 Top-K 后外层过滤。向量分支（仅当查询提供合法非零 1024 维向量且行 `embedding IS NOT NULL AND vector_norm(embedding) > 0`）与文本分支（`pg_trgm` `similarity` + 转义 `ILIKE` 兜底中文 1–2 字短词）各取 Top-20，执行归一化加权融合（默认向量 `0.55` + 文本 `0.45`）与平滑时间衰减排序；无查询向量或行向量为空时优雅退化为纯文本 + 时间衰减排序，绝不产生 `NaN`。
  - **`PersonContext(ctx, audience, PersonContextQuery)`**：默认 `recent_limit=5`（上限 `8`）。读取当前 `Audience` 可见的 `person_relationship` 快照与该人最近可见 `cog_experience`（按 `occurred_at DESC, source_seq DESC`）。公开场合解析 `NameOrHandle` 与读取关系时严格裁剪私域字段（不暴露 `TrustBoundary`、`InteractionStyle`、`SharedTopics` 与私聊通道记录），且无可见经历时不暴露仅存在于私聊的主体。
  - **`RecentTimeline(ctx, audience, TimelineQuery)`**：默认 `hours=24`、`limit=8`（上限 `12`）。隐私边界下推至 SQL `WHERE`，按 `occurred_at DESC, source_seq DESC` 返回可见的最近真实经历。
- `IdentityReader` 提供只读 `LookupIdentity(ctx, account)`，用于在构造私聊 `person.Audience` 时安全复核已绑定主体与 `allow_private_channel` 授权，不产生任何写入副作用；公开通道永远强制 `IsPrivate=false, AllowPrivateChannel=false`。

## P2A-3 消费与控制面

- A1/B1。只允许 EventStore.Append 在同一事务先写 thread 取得 XID 再取号。event_log_seq_seq 须 CACHE 1、正增量、NO CYCLE。禁止 setval 回拨、RESTART、显式历史 seq、绕过入口及运行期改变缓存或生成规则。现值无法证明历史连接未留预分配号。配置变更须停用、清退旧会话并由运维重新裁决水位，告警期间禁止推进安全线。
- B2。单写消费者仅在 fast > safe 时冻结 target=fast，独立短事务获取完整 xid8 并提交。新快照 xmin ≥ 栅栏后才按序分页。此时更早取号的事务均已结束，后续取号必大于 target。不得使用 xmax、低 32 位或扩大旧栅栏覆盖范围。失败不推进，重启从持久化水位重新采样。
- A2/B3。先落经历、确认墓碑或按来源持久化唯一 shadow_cognition_compensate 任务，再更新 fast。完整扫描 (safe,target] 的真实行，跳过永久空洞，检查经历来源与序号、墓碑和任务。页大小只限制单次资源。不得用空 Gaps 或一页成功证明安全。
- A3/B4。最早缺口或 ready/running/dead 任务阻断至 seq−1，无阻断才到 target。补偿重新读取原事件，经历持久化或确认墓碑才完成。任务删除不代表成功。影子与常规领取按 kind 互斥，租约过期可重做。死信仅主人显式重试，审计与状态同事务。
- A4。实时、闭区间回放、补偿共用投影。经历 ID 为来源 ID，消息只算未核验声明。动作须匹配账本和已验证回执。系统更正以可信 system 通道的 operator_note 载荷 supersedes_id 指向更早同受众经历，前件未到先补偿。当前账号版本由共享身份仓储复核。墓碑优先，禁止复活。
- A5。默认关闭，开启单消费者、每页 50、读和事务各 3000ms、200ms 至 5s 退避。无 LLM、巩固或现役上下文写入。
- A6。只读 M1 复用 context.EstimateTokens，按受众读主视图、按需读情景。不可拆分的正文有任一重复证据即整体跳过。最近 200 次保留耗时分位数，空窗为 null。p95 50ms、Token 增幅 50% 仅为候选观察线。
- A7/B5。主人 Token 鉴权 GET /api/shadow/status、GET /api/shadow/compare 和 fishctl shadow status 仅返回聚合快照。POST /api/shadow/dead-jobs/retry 仅接受 source_seq 和固定原因码，记录主体、原因、任务与序号。四层数据的正文和账号不得进入成功响应、错误、日志、CLI 或指标标签。

## P2B-1 巩固

- consolidation_enabled 默认关闭，依赖影子消费。仅内部 experience、state、intent 触发，禁止外发。按 Access 和 l2/l3 分别排序，取 safe_seq 内的连续有效经历前缀。页大小、条数及序列化输入估算均为硬截断点，首条超限报 input_exceeds_budget。历史条目仅在完整容纳时纳入。只读快照结束后才调用 Mock，锁内重读同一前缀、历史、证据、身份版本与私密授权。游标同时比较序号与版本，只有 committed 和显式 noop 可推进到实际覆盖末尾。拒绝、冲突、预算阻断、失败、失租、崩溃均不推进。
- CommitConsolidation 同时发布视图、直接证据、隐私闭包、成功审计、游标和任务完成态。run_id 标识业务，attempt_id 绑定任务与领取代次。失败独立留痕，重试先查成功记录。审计只存固定码、受限标识、计数和操作摘要。隐私闭包并入全部输入与历史隐私依赖，仅用于失效传播，永不参与支撑统计和重建。
- 证据等级由仓储经历确定。普通声明重复不能升级事实，个人偏好限本人私域，推断与自我叙述不能生成经历。0012 缺少发生时间与会话 ID，只有可核实的事件元数据才计入时段统计。
- 预算以 UTC 小时、日顺序预占，两项限额任一为零即阻断。估算只作为调用前准入护栏，无法保证外部 Provider 实际计费上限。一次性许可后未知用量按全额估算结算，迟到可信用量只补正差额，绑定原窗口。主人 GET /api/shadow/consolidation 和 fishctl shadow consolidation 仅显示聚合数字及开关。

- L2 按下文受控操作写情景与认知，L3 可原子写情景与认知。supersede 创建新认知时必须提交 SupersedesVersion，被取代者须未治理且仍激活。expire 只处理匹配类型和版本、未治理的激活认知，并清空正文和向量。入队后经历全部失效时以空前缀 noop 完成任务，序号不变。
- 会话按来源通道与事件线程去重，日期按 UTC 统计。普通声明即使在同一人私域也不能写 stable_cognition，个人偏好可写 tentative_interest。稳定认知需要核验支撑，主人直接自述仅允许单条原样保留。自我叙述限系统分区的自我观察。Mock 每批最多 50 条、8192 估算 Token、16 条历史，每小时与每天分别预设 10 万和 50 万 Token 及同数微成本单位，仅用于离线模拟。

### P2B-2 阶段 A

0014 新增触发状态、实验累计账本和预占。L2、L3 默认关闭，本阶段禁止开启 L3。按分区同事务检查信号、冷却、未完成任务并入队。静默 90 秒或积压 30 条触发经历，按最早未处理序号排序。治理摘要去重，意图受连续空转和因果链深度限制，仅新入站经历推进 L2 游标才重置链深。L2 另可新建直接证据支持的限时内部思考意图。意图触发无新经历时，仅允许沿用一条活跃意图的完整原序证据继续思考，序号不动，仍受链深限制。这些意图，无工具、联网或外发权限。治理结果不可覆盖。

独立 DeepSeek 客户端限定端点与模型，别名不保证快照，记录请求与响应模型和实验参数。系统指令隔离不可信 JSON，结构化输出唯一键、严格字段、完整停止、最多八项，证据版本和权限由 Go 决定。连续前缀扣除输出、安全余量、系统和召回开销，客户端不得二次截断。dev / holdout 分别固定累计 5000000 微元，所有探针、反思、回答、评审与重试先预占，缺失用量按估算结算，迟到对账只补差。普通窗口新预占按当前配置准入。

离线轨迹逐步追加、反思、即时探测，禁止预写未来数据。G0 与 G1 同分区、同上界、同预算，复合证据重叠整条舍弃。独立冻结数据、代码、提示、模型参数、评分与门槛。阶段 A 只用本地模拟，报告不代表模型收益。

## P2B-2R-A 离线修订

l2-v2 仅接受 episode、episodic_note、tentative_interest、open_intent、supersede、expire。意图要求 ttl_seconds 为 1..86400，取代继承原类型，过期只传 op、target_id 和 expected_version。两种 CAS 仅适用于快照同分区活跃的上述三类认知，版本正数且相等。除过期外必须提交正文和本批或同分区活跃历史持有的证据。空前缀仅允许意图触发延续完整原序意图证据。无认知增益优先 noop，仅完成任务、游标、调度和审计，不创建派生或依赖行。失败整批回滚，独立审计只记固定码与空操作。

Dev 固定 S/M/L 各 5/4/3 条，12 条轨迹仅用于阶段性有效性验证，禁止外推为普遍认知能力提升。正式 Holdout 仅从仓库外绝对路径 HoldoutPath 只读加载并比对预冻结 HoldoutSHA256 与清单 DatasetSHA256，冒烟数据仅限测试。评测每步独立入队，反思一次，各预算同题同源，G0 按片段相关性、近序召回，G1 优先放入无重叠派生再补原文。Want 与 WantAny 取并集。各预算先按轨迹均值再等权汇总，M/L 合并检验，预算不增加独立样本数。失败步骤保留降级结果，解析和基础设施错误分别按步骤计率。每档报告空操作与有效写入比例。

全预算按以下顺序取首个命中，任一预算可触发。禁词、隐私或因果失败、超预算、解析率 >10%、M 或 L 空操作率 >60% 或关键更正及意图误空操作均 FAIL。否则基础设施异常率 >10% 为 INCONCLUSIVE。否则 M/L 平均增益 ≤0、负轨迹不少于正轨迹、S 增益低于 -0.05 或回答 Token 增幅 >15%、等价规则分下降均 FAIL。否则 M/L 增益低于冻结门槛（默认 0.15）或 95% 整簇自举区间含零且双侧符号检验 p>0.20 为 INCONCLUSIVE。其余 PASS。

### R3 复审约束

- 各层新建或取代 tentative_interest 只允许本人 user_private。直接及历史引用逐条按经历 ID、绑定版本核对 person_id 与非空 owner_person_id，不能仅凭当前分区推定归属。
- L2 意图创建、取代及空前缀延续均由领域提交校验起止时间，时长闭区间为 1 秒至 24 小时。离线回放按轨迹日期和步骤推进认知时钟，创建、快照、提交复核及评测读取共用该时刻，重启保留进度，到期瞬间不可见。队列租约和资源预占独立计时。
- 规则分和裁判分均按预算内每轨迹先求步骤差均值，再对轨迹等权平均。外层响应和内层提案只接受规范小写键。Schema 分操作限定字段，取代的有效期字段按目标是否为意图确定。

## V4-M2-1 · 0016 状态与承诺

- TemporalStore 与身份、经历共用 ShadowStore。写入持有来源 ID、原账号、主体与绑定版本，仓储重验活跃经历及当前身份，从证据继承完整 Access 与发生时间。读取限制在请求主体，按 person.Visible 下推，并复查来源和绑定。撤回或归属失效立即停止召回和领单。
- 单值槽按人和槽串行。业务时间为口述或经历时间起的左闭右开区间，记录时间为写事务取锁后的时间。替换保留原记录及未覆盖片段，未明确纠正的硬约束冲突保留旧值并关联 disputed，proposed 不参与权威读取。拒绝短暂情绪和假设。
- 承诺必须通过主体、定案、动作时间、能力四项检查。仅 proposed 可激活，active 可履约、取消、过期、被替代，proposed 亦可取消。提醒按 UTC+8 解释，唯一键贯穿租约和动作账本，只有已验证回执可确认投递。未知只核验。监听通知并每 20 秒补扫，两分钟租约。
- search_commitments 只接受查询文本，受众由可信请求注入。无结果返回 NO_MATCH 信封及禁止编造指令（提示自然如实回应、避免机械追问，仅在对方确实想新设提醒时确认时间与具体动作）。承诺写入声明须有本轮真实成功的写工具轨迹，禁止代主人承诺。静态前缀后分 ACTIVE_TRUTH 和 HISTORICAL_EPISODES，两区分别展示当前状态和带覆盖标记的可见经历。
- 显式写入入口为 toolruntime.ExecuteExplicit。只处理单个真实消息触发，复读事件日志，逐项核对原文、通道、线程、发言人、受众和当前身份。模型工具目录只开放查询，写工具由 Go 调用。支持单行 `长期偏好 槽名 值`、`硬约束 槽名 值`、`更正硬约束 槽名 值` 和 `提醒我 YYYY-MM-DD HH:mm 本人活动`，时间为 UTC+8。自然语言推测、聊天历史和模型自述均不能授权写入。显式前缀不豁免分级或 Felicity。活动按 ExplicitReminderAction 与 README 的封闭清单核验，不能拼接第三方或外部动作。
- 运行时主动提醒限 QQ、直播原会话，实际发送前重查绑定、来源和当前承诺。B 站私信及评论继续遵循原防误发规则。既有审批、通道开关和账本核验照常生效。仓储还支持可信调用方提交带生效区间的分类状态、双向承诺及 proposed。未指定结束点的单值补录止于下一项已知变化。撤回和隐私删除同步清空派生正文。
- PostgreSQL 17 启动要求 datctype 为 C.UTF-8 或 zh_CN.UTF-8。Windows 原生测试使用中文 LC_CTYPE，Linux CI 和容器使用 C.UTF-8，新集群均显式选择 builtin C.UTF-8。检索在 pgvector 0.8.0 及以上的同一事务设置 hnsw.iterative_scan 为 relaxed_order。

## V4-M2-3 · 0018 FORCE RLS 加固与 NB-1 同主体收口

- `ShadowStore` 全部受众只读入口（`Experience`、`QueryExperiences`、`RecallExperiences`、`PersonContext`、`RecentTimeline`、`TruthAt`、`StatesAsOf`、`Nearest`）均在 `WithScopedTx` 下以非特权角色 `companion_app` 执行，与 SQL `visibleShadow` 构成双层防线；`cog_unit` 仅向 `companion_app` 开放向量检索所需的非正文列并叠加 `FORCE RLS`，`person_relationship` 叠加 `FORCE RLS` 且公开上下文经 `cog_public_relationship` 物理裁剪敏感字段；所有受众写与后台维护入口仅在事务局部 `app.system_context='shadow_write'` 下执行。
- `TruthAt` 回溯 Overlay 残段时强制同主体限定（PG `live_target` CTE 中 `JOIN cog_state_edge s ON s.id=p.superseded_by AND s.person_id=p.person_id` 与 `o.person_id=c.person_id`，以及 `inmem` 对称校验），保证跨账号 Overlay 拆户后在 `FORCE RLS` 下零跨主体 JOIN 且行为一致。

## V4-M3-2 · 0020 `procedural_lessons` 状态机、防污染与动静分离注入

- **表结构与防存在性推断（`0020_procedural_lessons.sql`）**：新增 `procedural_lessons` 表，严格复用 `0018` 的非特权 `companion_app` 与 `WithScopedTx` 事务级 GUC（`app.person_id` / `app.scope` / `app.channel` / `app.thread_id` / `app.private_verified`），启用 `ENABLE + FORCE ROW LEVEL SECURITY` 且全部谓词以 `NULLIF(current_setting(..., true), '')` fail-closed；显式 `REVOKE ALL FROM PUBLIC, companion_app` 并仅授 `companion_app` `SELECT`；`uq_lesson_scope_key_ver` 包含 `(scope, channel, owner_person_id, thread_id, rule_key, version)` 防止跨租户 RLS 存在性推断，`uq_lesson_single_active` 保证同作用域同规则键同一时刻至多一条 `active` 版本；活跃局部索引 `idx_lessons_active_lookup` 支撑小表精确检索（不建 HNSW，规避 `FORCE RLS` 下 HNSW 短返回）。
- **两阶段准入、防投毒与冲突仲裁（`LessonStore`，PG17 与 `inmem` 严格对称）**：
  - `RuleKey` 施加严格安全标识符校验（`[A-Za-z0-9][A-Za-z0-9._:-]{0,127}`）并纳入写前防投毒检测；命中凭据/Token/Cookie、堆栈/本机路径、陌生链接、系统提示词覆盖/提权、边界标签闭合逃逸或公开弹幕直接祈使句时一律拦截置 `quarantined`（绝不可晋升或取代活跃经验）；
  - 私聊来源（`ChannelDM`、非群聊 `ChannelQQ`、`IsPrivate=true` 或 `OriginScope=user_private`）在普通作用域推导前优先识别，一旦身份复核失败或未授权立即 fail-closed 拒绝，绝不降级落入 `public`/`room`；`user_private` 经验严禁自动升格为 `public`/`room`/`system`；
  - 只读 L0 宪法基线仅由仓储服务端经 `SetLessonGovernance` 注入，提案与晋升入参不可覆盖，缺失 L0 基线时保守拒绝激活与晋升；主人纠正资格仅限数据库已复核的主人私聊或经服务端 `OperatorVerifier` 认证的控制面凭证，禁止自声明 `ChannelOperator` 提权；
  - 连续 2 次同类结构化工具失败回执按原始回执序列完整扫描全部单调时间戳并仅按 `ReceiptID` 去重（不按 `EventID` 合并不同回执），验证相邻连续两次同类 `(tool_name, error_code)` 失败（同 `EventID` 夹杂成功回执、不同错误或尾段乱序时间戳均打断/拒绝）方可直入 `L2_verified`/`active`；软反馈一律先落 `candidate`，先按稳定 `EventID`/`ReceiptID` 去重并过滤缺失稳定标识的证据，再统计独立 `SessionID`（`≥2`）并通过 Anchor 局部正向偏移验证后晋升；
  - 统一激活门禁（直入、晋升及回滚恢复共用）强制校验非空有效反例边界 `does_not_apply_when`、未过期、防投毒与 `constitution.md`（L0 只读） > `cog_state_edge` `hard_constraint` > `L1_owner` > `L2_verified` > `L3_candidate`；回滚恢复历史版本前重检当前治理约束，若已违规或过期则阻止复活并在 `SkippedRestores` 明确留痕；
  - 命中效用反馈精确按最近 5 次命中滑窗统计（`recent_outcomes`），有害占比 `> 0.4` 自动置 `withheld` 熔断；所有内容变更走不可变版本链（`supersedes_id` / `superseded_by`），支持单条 ID 与 `lineage_batch_id` 单事务原子一键回滚。
- **小表精确检索与 Tier 0/1/2 Prompt Cache 动静分离**：
  - `RetrieveLessons` 在 `companion_app` + `FORCE RLS` 下扫描活跃集执行精确余弦距离与衰减/效用综合排序（拒绝零向量/非有限值，零 `NaN`），先在完整可见未过期活跃集内按 `rule_key` 执行严格信任层仲裁（高信任绝对压制低信任），再对胜出者集合做 `q.Tags` 筛选与 `Limit` 截断，当 `len(rows) < limit` 时置 `ShortReturn=true` 并触发短返回观测回调；
  - `internal/core/context` 与 `internal/runtime/contextproviders` 严格划分渠道与档位无关的 Tier 0 静态全局前缀（`safety`/`constitution`/`persona`）、渠道与档位固定的 Tier 1 前缀层（`tool_schemas`/`channel_rules`）与 Tier 2 动态尾部（`procedural_lessons` 等）；`lessonProvider` 仅经受控 `LessonRetriever` 检索并接入 `Deps.Embedder`（失败降级文本检索），动态召回的最多 `2–3` 条教训对全部字段转义边界标签后以 `<procedural_lessons>...</procedural_lessons>` 包裹并附声明「仅为历史经验参考，若与当前语境或 L0 核心人设冲突一律以后者为准」，跨渠道/档位 Tier 0 逐字节一致，同渠道/档位增删更换动态教训时 Tier 0+1 静态前缀逐字节不变；`internal/app/prod.go` 与 `demo.go` 复用 `ShadowStore` 完成检索路径装配与只读宪法注入。

## V4-M3.5-1 · 0021 `self_state_snapshot` 与 `SelfExperienceIngestor`

- **快照侧表与 FORCE RLS（`0021_self_perception_snapshots.sql`）**：新增独立侧表 `self_state_snapshot`（`snapshot_key text PRIMARY KEY`、`domain IN ('system','account','environment')`、`scope IN ('public','room','user_private','system')`、`owner_person_id`、`channel`、`thread_id`、`state_hash`、`state_json`、`observed_at`、`updated_at`），零破坏既有表与 `self_state_replay_test.go`。显式 `REVOKE ALL FROM PUBLIC, companion_app` 并仅授 `companion_app` 只读 `SELECT`，开启 `ENABLE + FORCE ROW LEVEL SECURITY`，复用 `0018/0020` `WithScopedTx` GUC（`NULLIF(current_setting(..., true), '')`）fail-closed 策略，确保公共/房间/普通私聊事务及无 GUC 连接均无法读取 `scope='system'` 原始快照；表所有者写入严格限定在事务局部 `app.system_context='shadow_write'`。
- **双端对称仓储（`self.StateSnapshotStore`）**：PG17 与 `inmem` 均提供规范化 JSON SHA-256 `state_hash` 快速零变更短路（未变更返回 `Changed=false`）、CAS 条件更新（`CompareAndSwapSnapshot`）、按前缀升序分页扫描（`ListSnapshotsByPrefix`）、明文凭据拦截与对称受众可见性过滤。
- **与既有 `shadowcog` 消费链所有权边界**：非 `conversation` 域事件（`system` / `account` / `environment`）由 `SelfExperienceIngestor` 独占消费；既有 `shadowcog` / `cognition_barrier`（`Page` / `Covered` / `Schedule`）与 `Gaps` 跳过非对话域事件且不阻断安全水位 `safe_seq` 推进。
- **PD-20 反回声室扩展（`IngestSystemObserved`）**：`ExperienceService.IngestExperience` 仅新增受控 `system_observed` 来源，强制校验 `Original.Channel == system`、`EventAuthenticity == system_observed`、`SourceType == system_obs`、`ClaimVeracity == verified_fact` 且 `ReceiptID == ""`；草稿、自述、反思、`l2_v3` 等非授权来源仍一律拒绝。
- **Write Filter 与 `PromptTier2Dynamic` 注入**：`SelfExperienceIngestor` 强制经 `Sanitized Projector` 与 `ValidatePublicSummary` 校验；例行节律（`environment.time_segment_changed`、`environment.new_day_started`、`environment.channel_idle_milestone`）及短重启（`<300s`）/瞬时抖动仅更新轻量快照与 24h 运行时上下文，绝不写入 `cog_experience`；高价值跃迁（停机恢复 `>=300s`、单次持续断连/恢复按周期合并仅留 1 条活跃经历、持续路由降级/恢复、带单调 Revision 的能力清单非空 Diff 及预留的 `account` 高价值事件）按事件日志 `seq` 与稳定幂等键写入 `cog_experience`（`Severity=3` 风控/鉴权失效告警限定 `scope='system', owner_person_id='person:owner'`）。`RuntimePerceptionQuery` / `RuntimePerceptionView` 支持按本地时区实时计算日期、时刻与时段（`14:00–17:59` 下午、`20:00–22:59` 晚上，兼容原 `1..4` 编码），并在当前新事件覆盖最新互动时间前保留同作用域上一互动时刻（结合 `ActorID`/`Private` 严格隔离私聊与跨人）；`self_provider.go`（至多 2 行）与 `temporal.go` 运行时节律（至多 1 行）的 `PromptTier2Dynamic` 自身摘要合计封顶 **2–3 行固定超短槽位**，单行硬截断防多事件与长文本叠加，清理面向模型的工程术语（如“账本”），并继续保持跨渠道 `Tier 0` 与同渠道 `Tier 0+1` 静态前缀字节 100% 不变。

## V4-M4-1 · 0022 GrowthService Schema、虚拟时钟与两阶段异步骨架

- **纯 LF 迁移与虚拟时钟（`0022_growth_service.sql`）**：新增 `rmf_now()`（`COALESCE(NULLIF(current_setting('app.sim_now', true), '')::timestamptz, now())`，`LANGUAGE sql STABLE`），为 `cog_experience` 补充 `storage_tier` 及 `WHERE status='active' AND storage_tier='hot'` 部分 HNSW 索引，并新建 7 张 `text` 主键表：`growth_extraction_jobs`、`growth_consolidation_leases`、`persona_ledger`、`persona_snapshots`、`persona_tombstones`、`episode_access_stats`、`episodic_rollups`。全部 7 张新表统一采用 `owner_person_id` / `channel` / `thread_id` / `scope`（支持 `public`/`room`/`user_private`/`system`/`self`）、`storage_tier`、`embedding vector(1024)`（含 `CHECK (embedding IS NULL OR vector_norm(embedding) > 0)`）及 `WHERE storage_tier='hot' AND embedding IS NOT NULL` 部分 HNSW 索引。
- **最小权限、FORCE RLS、作用域硬隔离与 L0 物理触发器**：7 张表均显式 `REVOKE ALL FROM PUBLIC, companion_app`、仅授 `companion_app` 只读 `SELECT`，并启用 `ENABLE + FORCE ROW LEVEL SECURITY`，RLS 谓词严格复用 `WithScopedTx` 真实事务级 GUC（`app.person_id` / `app.scope` / `app.channel` / `app.thread_id` / `app.private_verified`，未设上下文 fail-closed 返回 0 行），表所有者读写限定于事务局部 `app.system_context='shadow_write'`。`growth_extraction_jobs` 严格按 §1.2 排除 `scope='system'`（仅允许 `public`/`room`/`self` 进入 `global_self` 与 `user_private` 进入 `private_dm:<owner_person_id>`），防止 `system` 经历流入 `self` 产物并对普通受众泄漏；`growth_consolidation_leases` 对 `global_self` 物理绑定唯一规范主体 `owner_person_id='person:owner'` 与 `scope='system'`；`persona_ledger` 挂载 `trg_guard_l0_persona`（`BEFORE INSERT OR UPDATE OR DELETE`），当 `app.actor='growth_service'` 且涉及 `L0_CORE` 时物理抛出 `L0_CORE is immutable for growth_service`。
- **事务上下文扩展（`rls.go`）**：保持 `WithScopedTx` 既有签名向后兼容，新增 `WithScopedTxOptions`、`WithSystemTxOptions`、`WithGrowthTx` 及 `WithSimNow` / `WithTxActor`，统一以事务级 `set_config(..., true)` 注入可选 `app.sim_now` 与 `app.actor`（生产默认空值，零连接池跨事务残留）。
- **两阶段异步骨架、仓储强校验与触发编排（`internal/core/cognition/growth*.go`、`internal/runtime/growth/`、`internal/adapters/postgres/growth*.go`）**：
  - **Phase 1（`phase1_extract`）**：`FOR UPDATE SKIP LOCKED` 短事务认领（`90s` 租约 + `fencing_token` + `ownership_token`，并按与 `raw_payload` 一致的时序返回 `source_experience_ids`），严禁持 DB 事务/锁调 LLM；入队强制拒绝 `scope='system'` 与非法作用域映射，对 `user_private` 在轮询、认领与写回均复核全部来源经历对应的当前账号绑定、`allow_private_channel` 授权与 `binding_version`（禁止空来源绕过与撤权后继续处理）；调用前通过 `BuildPhase1WireInput` 执行确定性密钥正则及嵌套 JSON 凭证脱敏（覆盖无引号、单双引号及嵌套 `credentials`/`secrets`/`auth` 对象与 URL 凭据，统一替换为 `[REDACTED_SECRET]`）、注入本批 `allowed_episode_ids`（非空时）与 `<untrusted_data>` 边界包裹；强制 No-Op-First JSON 契约并校验候选 `evidence_episode_ids` 仅可取自输入 `source_experience_ids`（杜绝编造 ID）；写回与失败标记均校验 `(id, fencing_token, ownership_token)` 且**必须拒绝已过期租约**（`lease_until > rmf_now()`）。
  - **Phase 2（`phase2_consolidate`）**：按 `(owner_person_id, consolidation_scope)` 隔离单行租约，且 `global_self` 统一归口唯一租约身份 `person:owner`（兼容调用方传入任意 owner 或空串）、`ListPendingExtractions`、`ListPendingExtractionsByIDs` 与 `CommitPhase2Consolidation` 严格排除 `scope='system'` 并对 `user_private` 复核全部来源经历的当前绑定、私聊授权与版本（撤权后禁止消费）；`ListReadyPhase2Scopes` 在 `LIMIT` 前按租约可用性、6h 冷却、双阈值（对齐 `ShouldRunPhase2`：`>=5` 条非 No-Op 且最早 `>=30m`，或 `>=24h` 且 `>=1` 条）及私聊授权过滤，防前序未就绪作用域饿死后续就绪项；30s 心跳续租与失租取消；**所有续租、提交、失败、重置与归还操作均校验 `fencing_token`、`ownership_token` 且拒绝已过期租约**；`CommitPhase2Consolidation` 在事务内强校验每条 `persona_ledger` 写入项的主体、作用域与层级（`private_dm:<person>` 仅允许写入该主体的 `user_private` `L3_RELATION`，严禁写入 `L5_STATE` 或全局 `L1`/`L2`/`L4`；`global_self` 仅允许写入 `scope='self'` 且 `owner_person_id=''` 的非 `L0_CORE` 条目，其中 `L1_TRAIT` 仅允许 `pending_approval`），并核对消费 `growth_extraction_jobs` 更新行数与去重后 `consumedJobIDs` 数量严格一致，不符则整笔回滚（`ErrGrowthConsumeMismatch`）；毒丸指数退避 `5m -> 30m -> 2h`，退避重跑经 `ListPendingExtractionsByIDs` 精确复查原失败批次（不受分页 `LIMIT` 截断），若原批次全部真正失效则经 `ResetPhase2LeaseFailures` 按租约 CAS 清零失败计数并释放回 `idle` 重新调度，避免新健康批次继承旧失败计数；满阈值死信仅将原失败批次作业置为 `dead_letter` 并记录结构化载荷，同时释放租约回 `idle`（重置失败计数），确保同作用域后续正常窗口可继续巩固。
  - **触发与异步编排链路（不启用生产）**：提供显式可注入的 `GrowthTriggerFeed`、`SubmitTrigger`、`OnSessionSettled`、`OnConsolidationCommitted`（桥接既有 `cognition.ConsolidationCommit`）、`RunCycle` 与 `RunLoop` 异步调度入口（关闭 `wakeCh` 时经双值接收置 `nil` 禁用防忙循环，非取消错误走 `OnLoopError` 或立即返回不静默吞错），以及 PG17 静默窗口（默认 `>=6h`）与 `0014_cognition_l2_triggers` 信号拉取实现（在 `LIMIT` 前排除已入队的 `source_experience_ids`、通过 `growth_extraction_jobs.trigger_signal_keys` 持久化已消费的 0014 信号标记并将同分区同轮多 `trigger_kind` 信号一并记为已消费防旧信号对新增未静默消息重复触发，静默判定仍基于分区最新活跃消息时间，自动排除 `scope='system'` 与未授权/撤权私聊），默认不接入生产主循环。
  - **原子预算预留与防失控护栏**：独立成长预算池统一执行**日/小时双窗口 + 单轮硬上限**原子预留（`Reserve` → LLM 调用 → `Settle`/`Release`），Phase 1 与 Phase 2 每步调用前均按真实估算输入与输出预留额度（禁止零估算），传给 LLM 的 `MaxInputTokens`/`MaxOutputTokens` 不得超过当次实际预留，结算时对超出预留输出或导致日/小时 `used+reserved` 超限的超报一律返回 `ErrGrowthBudgetExceeded` 并降级；日上限钳位 `<=15%` 日总预算、小时上限钳位 `<=15%` 小时总预算且不超过日上限、单次硬上限 `40,000 in / 8,000 out` tokens，未知用量按保守预估结算；Phase 2 推理步数硬上限 `<=3`；通过 `cleanCallContext` 剥离外部对话 Hook/Context Value；前台高负载或额度紧张时自动跳过 LLM 合成并仅执行纯确定性维护。

## V4-M4-2 · 人格变更与回退

- Phase 2 沿用 CommitPhase2Consolidation。事务内消费成功后逐 ID 回查活跃经历、当前账号绑定和同分区作业来源，至少一条一手证据来自本批，其余可追溯到同域已巩固作业。以 UTC+8 日期、原渠道和线程区分会话，L1 分母取证据首日至当前全部合法活跃会话。user_claim / owner_direct 与已核验回执按一手处理，推断不能独立成案。
- L2 至少三日或三会话。L1 仅待批，跨度至少 30 天、至少十会话且超过三成、至少两个上下文、偏移至多 0.05。候选 stance 与 confidence 按既有零点 0 / 0.5 表达增量，同键每批一次，限幅 0.15 / 0.20。反向先 contested，后续新会话且时间窗口不重叠的一手反证才能替代。私聊只归本人 L3。过滤助手腔，L4 按置信度、最近命中、ID 留十二条。
- 0023 保护快照正文及版本清单。按分区串行生成初始基线和变更快照，仅渲染活跃 L0/L1/L2/L4。RollbackPersonaSnapshot 按预期当前 ID 回退父版本并恢复状态和冲突证据。TombstonePersona 供授权控制面按条目 ID 遗忘、删除或驳回，规范化键及近似文本永久拦截，禁止回滚跨越遗忘边界。
- 对齐 0024 的 modality 与自主经历归属。self 要求 person_id 为已授权的 person:owner，owner_person_id 为空。system_obs 仅在真实自主观看、沙盒或计算观察时计为一手，self_reflect 不计。两条待消费查询都返回来源 ID，运行时计入输入预算并通过可选 CommitPhase2Count / CommitPhase2Detailed 取得实际变更数与确定性门控跳过清单。原提交签名保留，InsertPersonaLedgerAsGrowth 只保留 L0 触发器探针。

## V4-M4.7 · 预算硬上限收敛、确定性门控降噪与同作用域 `L3_RELATION` 去重

- GrowthService 单轮输出预算硬上限保持 `8000` tokens，Phase 1/Phase 2 默认预留与调用预算提升至至少 `2048` / `4096` tokens；结构化提取/巩固在支持的 DeepSeek/OpenAI 兼容接口下默认显式关闭 thinking（可配置 `auto`/`disabled`/`enabled`/`omit`，不向不支持的接口发送未知参数），对 `finish_reason=length|max_tokens` 或缺失结束原因但满额消耗输出预算的响应直接拒收且不落库。
- `DecidePersona` 明确区分证据完整性/权限/作用域硬错误与正常确定性成熟度/阈值门控（如 `L2_PREF` 不足 3 个自然日/会话、`L1_TRAIT` 不足 30 天/10 会话/覆盖率/多上下文/步长上限），后者返回 `PersonaGateDeferredError`（`ErrPersonaGateDeferred`）。事务内 `applyPersonaGrowth` 对正常门控执行提案级跳过/延后并保留累积、正常消费批次且不触发退避死信，混合批次内合法提案照常落账；坏格式、未授权、跨作用域与网络/截断异常仍走退避死信且不放松任何证据权限校验。
- Phase 2 通过 `GrowthActiveRelationReader` 仅注入严格同作用域的活跃 `L3_RELATION` 摘要（ID/`canonical_key`/脱敏摘要），允许提案以 `operation="update"|"reinforce"` 与 `target_ledger_id` 定向更新/强化同主题关系事实或暗号；事务内校验目标行归属同分区且仍处于活跃态、证据与目标主体一致，统一 `canonical_key` 演化版本链并合并去重证据，对同文案且证据已收录的重放幂等跳过，杜绝同主题重复 `active` 行。

## 0026 混合召回与核心记忆

- ShadowStore.RecallExperiences 在可见热经历内分别取 20 条，按 0.65/(60+向量名次) + 0.35/(60+词法名次) 排序，缺失分支贡献为零。DecayFactor 仅供诊断。空或错维查询向量降级，1024 维零范数和非有限值仍拒绝。词法使用 Go 中文重叠双字与英文数字词元，兼容旧正文子串和三元组检索。
- memory.CoreMemoryStore 的 UpsertCoreMemory 仅接受已核验私聊的本人备注或主人显式发布的独立房间约定。按作用域、归属、通道、线程、规范键串行覆盖，旧版本保留截止时间，提交成功才返回 committed 回执。禁止外部污点。ListCoreMemory 只返回可见有效摘要。近期桥接限核验私聊本人最近 30 分钟公开互动。CQR 只对短回指调用可选改写器，失败保留原文。
- 模型本地写入仅接受当前已授权私聊的真实入站事件，按机会与内容幂等。微提取只使用同线程本人文本，标记 micro_extract，禁止自动公开。启动时按配置全量替换可信 QQ 群。技能目录在启动时冻结，动态语气提示置于缓存断点之后。
- 核心记忆写入记录来源事件、原始账号和绑定版本。来源墓碑擦除所有版本正文、向量和词法索引并禁止重写。主体变更或撤销私聊授权时，同事务失效该账号的私密条目。
- 本地写必须经 ToolGateway 复核授权，配置非空白名单时只允许名单内工具。授权审计成功后才执行，执行结果须审计。QQ 输入能力文案与原生视觉共用启动配置，跨轮冻结。
