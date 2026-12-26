# Growth Prompt Cache 契约（V4-M4-3 · §4）

> 本契约定义 V4-M4-3 四区 Prompt Cache（4-Zone Prompt Cache）的端口、分区边界、会话冻结与失效条件、动态尾注硬上限及真实推理链集成规范。

## 1. 四区布局与缓存断点

每次对话推理（含 Fast 单步回复、Strong 降级兜底及 Fast/Strong 工具链的 native / JSON ReAct 路径）统一按以下四区顺序装配，确保跨轮 Prefix 字节流稳定：

```text
[Zone 1: Static Frozen]
  - Safety（硬约束，永不截断）
  - Constitution（L0 只读宪法，永不截断）
  - Persona（静态人格核心）
  - PersonaSnapshot（PG persona_snapshots.rendered_static_block，按 content_sha256 稳定冻结）
  - ChannelRules（渠道与房间固定规则）
  - ToolSchemas（本档固定静态工具定义）
  ====== Cache Breakpoint 1 (breakpoint_1_static_frozen) ======
[Zone 2: Session Frozen]
  - 当前对话对象/房间的 L3_RELATION 摘要（会话内冻结，受限于有界 LRU+TTL 缓存）
[Zone 3: Append-Only]
  - 线程可见历史对话消息流（按时间正序严格追加、不篡改旧消息、不注入相对时间）
  ====== Cache Breakpoint 2 (breakpoint_2_history_append_only) ======
[Zone 4: Dynamic Suffix]（总计硬上限 <= 900 tokens）
  - 当前时间与环境上下文 + M3.5 2-3 行固定槽位自状态栏（BL-04）
  - L5_STATE 瞬时状态
  - 本轮动态上下文与 Top-K 记忆召回（按完整条目与剩余预算裁剪）
[Current Turn Mandatory Guard & Request]（独立于 Zone 4 900 token 裁剪上限，永不截断）
  - Pinned（称呼授权、边界、未结清承诺）
  - Policy（隐私边界与事实帧硬提示）
  - Trigger（本轮当前用户请求）与本次回复/工具任务指令
```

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

## 4. Zone 3 受预算结构化历史、Zone 4 硬上限与安全保底

- **独立授权（fail-closed）**：`Compiler.Compile` 在预算裁剪前捕获 `FourZoneAuthState`，独立于段文本与预算剔除；启用 4-Zone 时若关系段查询失败、未复核或预算剔除导致未获 `ScopeChecked && PrivateVerified`，默认拒绝 `user_private` 历史，绝不降级绕过。
- **Zone 3 受预算结构化历史与显式换代**：严禁直接读取未受预算控制的 `Scene.Recent`；Zone 3 仅消费经编译器预算与过滤后的 `SectionRecent`（`[]RecentTurn`），按固定代次容量 `HistoryEpochSize = 48`（覆盖 >= 20 轮完整对话）与单代次上限 `MaxZone3HistoryTokens = 2400` 显式换代（记录 `Zone3Epoch`），并对私聊会话强制跨用户隔离（仅放行本人入站与明确发往本人的自发回复）。
- **Zone 4 动态尾注硬上限**：严格消费编译器预算与过滤后的 `included` 段，`EstimateTokens(Zone4Dynamic) <= 900`（`MaxDynamicSuffixTokens = 900`）。
- **程序性经验完整包装**：`SectionProceduralLessons` 超出 Zone 4 剩余预算时，必须逐条通过 `<procedural_lessons>` 标签与 L0 优先声明重新包装，放不下完整第 1 条时整段舍弃，严禁输出裸条目或截断指引。
- **关键安全与当前请求保底**：`SectionSafety`、`SectionConstitution`、`SectionPinned`、`SectionPolicy` 与当前用户请求（`SectionTrigger` 及任务指令）严禁因 Zone 4 900 token 上限被截断或丢弃。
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
- 20 轮连续对话断言：在仅推进时间戳、变动 M3.5 自状态栏、`L5_STATE` 与本轮召回时，Zone 1 字节流 100% 不变，Zone 2 字节流 100% 不变，Zone 3 严格追加（第 `k` 轮截至 Breakpoint 2 的前缀为第 `k+1` 轮前缀的精确字节前缀）。
