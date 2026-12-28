# 弹性上下文与压缩契约（R1-1）

## 1. 三区与双缓存断点

沿用 FourZonePrompt 和消息字段以兼容既有调用方。启用成长计划时静态 Zone 1 完整保留 Safety、Constitution、人格含样例、PersonaSnapshot、ChannelRules，工具定义走原生 Tools。首次断点位于静态区末尾。
Zone 2 包含 Zone2Session（冻结关系、checkpoint 和独立 side_constraints）及 Zone3History（仅追加未覆盖原文），第二断点位于历史末尾。
Zone 3 包含 Zone4Dynamic 和必需护栏及当前请求。默认总预算 32768，会话与动态预算分别为 16000、3200，受剩余总预算限制。保留旧路径渲染兼容性。

Request.Compaction 仅接受与线程、通道、可见范围和已复核身份一致的快照。PlanCompactionSplit 返回可压缩前段和原文尾段，按用户回合切分、保留工具对。连续三次释放不足两成停止自动压缩。不得修改 event_log。
ArtifactStore 和 CompactionStore 以 person.Audience 及 RuntimeKey（scope、channel、thread、owner 规范 person ID）限定读写，私聊须复核绑定。ReadArtifact 按 Unicode 码点分页，LatestCompaction 和 ListCompactions 按 end_seq、created_at、id 降序。缺失返回零值与 false。

## 2. 端口定义（`internal/core/context`）

- `GrowthPromptSource.ReadGrowthPromptState(ctx, GrowthPromptQuery) (GrowthPromptState, error)`：
  - 返回当前全局静态快照 `GrowthStaticSnapshot`（`persona_snapshots` 中 `is_current=true` 且 `scope='self' AND owner_person_id='' AND channel='' AND thread_id=''`）、经数据库 RLS 与身份表复核的受众作用域指纹 `GrowthScopeState`、当前受众可见的活跃 `L3_RELATION` 条目及全局活跃 `L5_STATE` 条目。
  - `internal/core/context` 严禁依赖数据库或适配器；单次 `Compiler.Compile` 内通过请求局部上下文 memo 复用同一次读取结果，避免同轮重复查询，且不跨请求缓存敏感状态。

## 3. Zone 2 会话冻结与立即失效规则

- 缓存组件：`context.SessionRelationCache`，必须显式配置有界容量（默认 `MaxEntries = 512`）与过期时间（默认 `TTL = 30m`），严禁无界增长。
- 缓存键：`SessionRelationKey{Channel, ThreadID, ActorID, Private}`，严格隔离不同用户、不同线程及公开/私聊维度，杜绝跨用户或跨作用域串读。
- 立即失效指纹：`SessionRelationFingerprint{VerifiedScope, PersonID, BindingVersion, PrivateVerified, PrivateSnapshotID, RelationVersion, RelationsDigest}`。以下任一变化发生时，旧缓存条目必须**立即删除并重算**，绝不重放已撤权或已删除关系：
  1. 隐私撤权（`allow_private_channel` 置为 `false` 导致 `PrivateVerified` 变化；同时驱逐同通道同账号全部私聊线程缓存，并阻止 Zone 3 注入 `user_private` 历史）；
  2. 身份绑定版本变更或主体重绑/拆分（`BindingVersion` 或 `PersonID` 变化）；
  3. 受众作用域降级或切换（`VerifiedScope` 变化）；
  4. `L3_RELATION` 账本删除、墓碑驳回、内容修改或私密快照版本变化（`RelationVersion`、`RelationsDigest` 或 `PrivateSnapshotID` 变化）；
  5. 读取错误时严格 fail-closed 并清理旧缓存，或超过有界 TTL / 触发 LRU 淘汰。

## 4. Zone 3 受预算结构化历史、动态预算与安全保底

- **独立授权（fail-closed）**：`Compiler.Compile` 在预算裁剪前捕获 `FourZoneAuthState`，独立于段文本与预算剔除；启用 4-Zone 时若关系段查询失败、未复核或预算剔除导致未获 `ScopeChecked && PrivateVerified`，默认拒绝 `user_private` 历史，绝不降级绕过。
- 历史按完整回合从最新端保留，跳过失败草稿与 checkpoint 已覆盖序号。动态尾注按请求配置裁剪。
- **程序性经验完整包装**：`SectionProceduralLessons` 超出 Zone 4 剩余预算时，必须逐条通过 `<procedural_lessons>` 标签与 L0 优先声明重新包装，放不下完整第 1 条时整段舍弃，严禁输出裸条目或截断指引。
- **关键安全与当前请求保底**：`SectionSafety`、`SectionConstitution`、`SectionPinned`、`SectionPolicy` 与当前用户请求（`SectionTrigger` 及任务指令）严禁因 动态尾注 上限被截断或丢弃。
- **真实请求与快照留证统一**：启用 4-Zone 时 `Snapshot.Rendered` 统一输出 `PromptPlan.RenderCanonical()`；未启用 `GrowthPrompt` 的旧路径保持 `DefaultRenderer` 与原 `[System, User]` 协议 100% 兼容。

## 5. PostgreSQL 17 仓储与隐私隔离（`internal/adapters/postgres/growth_prompt.go`）

- 全局静态快照（`persona_snapshots`）与全局 `L5_STATE` 仅在 `ReadOnly: true` 的受控事务内以精确分区谓词 `owner_person_id = '' AND channel = '' AND thread_id = ''` 读取，严禁读取任何 `user_private` 行。
- 受众身份查表（`person_channel_identity`）、私聊授权复核（复用 `resolveScopedContext` / `applyScopedContext`）、`L3_RELATION` 与私密快照版本读取必须在 `ReadOnly: true` 事务内执行 `SET LOCAL ROLE companion_app` 并启用 `FORCE ROW LEVEL SECURITY`；对于携带 `evidence_episode_ids` 的 `user_private` 关系行，SQL 层同步校验来源经历仍绑定当前 `person_id`、当前 `binding_version` 且 `allow_private_channel = true`。
- 单连接池复用零残留：全部 `app.*` GUC 仅使用 `set_config(..., true)` 事务局部注入。

## 6. 推理链集成与旧路径兼容

- `reasoner.Request` 新增可选 `Messages []Message` 与 `CacheBreakpoints []int`；`reasoner.ToolRequest` 新增可选 `CacheBreakpoints []int`。
- `llm.OpenAI.Generate` 在 `len(req.Messages) > 0` 时发送结构化四区消息序列，未设置时保持原 `[system, user]` 协议。
- `toolruntime.Request` 新增可选 `PromptPlan *context.FourZonePrompt`，在 `runNative`、`runJSON` 与 `fallback` 中真实使用四区布局，为 `nil` 时保持旧路径完全兼容。
- `worker.Pool` 在 Fast 单步生成、Strong 降级兜底与 Fast/Strong 工具链中统一透传 `Snapshot.PromptPlan`，同时保留 `Snapshot.Rendered` 与 `DefaultRenderer` 既有行为供可解释面板与既有测试使用。
- 60 轮连续对话断言：在仅推进时间戳、变动 M3.5 自状态栏、`L5_STATE` 与本轮召回时，Zone 1 字节流 100% 不变，Zone 2 字节流 100% 不变，Zone 3 严格追加（第 `k` 轮截至 Breakpoint 2 的前缀为第 `k+1` 轮前缀的精确字节前缀）。
