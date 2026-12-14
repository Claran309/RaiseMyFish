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

## P2A-3 消费与控制面

- A1/B1。只允许 EventStore.Append 在同一事务先写 thread 取得 XID 再取号。event_log_seq_seq 须 CACHE 1、正增量、NO CYCLE。禁止 setval 回拨、RESTART、显式历史 seq、绕过入口及运行期改变缓存或生成规则。现值无法证明历史连接未留预分配号。配置变更须停用、清退旧会话并由运维重新裁决水位，告警期间禁止推进安全线。
- B2。单写消费者仅在 fast > safe 时冻结 target=fast，独立短事务获取完整 xid8 并提交。新快照 xmin ≥ 栅栏后才按序分页。此时更早取号的事务均已结束，后续取号必大于 target。不得使用 xmax、低 32 位或扩大旧栅栏覆盖范围。失败不推进，重启从持久化水位重新采样。
- A2/B3。先落经历、确认墓碑或按来源持久化唯一 shadow_cognition_compensate 任务，再更新 fast。完整扫描 (safe,target] 的真实行，跳过永久空洞，检查经历来源与序号、墓碑和任务。页大小只限制单次资源。不得用空 Gaps 或一页成功证明安全。
- A3/B4。最早缺口或 ready/running/dead 任务阻断至 seq−1，无阻断才到 target。补偿重新读取原事件，经历持久化或确认墓碑才完成。任务删除不代表成功。影子与常规领取按 kind 互斥，租约过期可重做。死信仅主人显式重试，审计与状态同事务。
- A4。实时、闭区间回放、补偿共用投影。经历 ID 为来源 ID，消息只算未核验声明。动作须匹配账本和已验证回执。系统更正以可信 system 通道的 operator_note 载荷 supersedes_id 指向更早同受众经历，前件未到先补偿。当前账号版本由共享身份仓储复核。墓碑优先，禁止复活。
- A5。默认关闭，开启单消费者、每页 50、读和事务各 3000ms、200ms 至 5s 退避。无 LLM、巩固或现役上下文写入。
- A6。只读 M1 复用 context.EstimateTokens，按受众读主视图、按需读情景。不可拆分的正文有任一重复证据即整体跳过。最近 200 次保留耗时分位数，空窗为 null。p95 50ms、Token 增幅 50% 仅为候选观察线。
- A7/B5。主人 Token 鉴权 GET /api/shadow/status、GET /api/shadow/compare 和 fishctl shadow status 仅返回聚合快照。POST /api/shadow/dead-jobs/retry 仅接受 source_seq 和固定原因码，记录主体、原因、任务与序号。四层数据的正文和账号不得进入成功响应、错误、日志、CLI 或指标标签。
