# 影子身份契约

person.Store 与 cognition.Store 必须共享事务边界。内存版使用同一个 NewShadowStore 实例。所有端口接收 context，外部调用方设置截止时间。身份写入及审计读取仅供已鉴权的治理端使用。

- ResolveOrCreate 只按 (channel, external_user_id) 幂等。昵称不入键。默认分配独立主体、关闭私聊信任。person:owner 为预置主体。
- Bind 显式指定已有目标与信任策略。Unbind 分配新主体。SplitMerged 撤销最近一次仍有效的绑定，按原始账号恢复前一主体。后二者关闭信任。操作以账号和预期绑定版本做比较交换，重复旧请求返回冲突，不重复记账。每次成功追加操作、前后主体、操作者、时间和原因。关系按主体维护，归属变更令两端投影失效，须重新计算后按版本提交。
- Audience 由可信通道提供，禁止直接采用用户声明。仓储在读事务重查账号、主体与通道信任。私有数据要求所属主体一致、私聊且通道获准。system 另限主人。房间按通道与线程精确隔离。绑定不能把群聊变成私聊。
- 身份变更同步修正经历归属，剔除相关派生证据。私聊经历随原始账号归属变化，原主体其他账号的私有经历不随之转移。system 始终归主人。关系角色不授予读取权限。
- Bind 指向当前主体时仅允许显式变更通道信任，也推进版本并阻断旧投影。拆分跳过单纯信任调整，解绑截断回退链。脱离主人主体后，原 owner_direct 降为普通声明，相关已核验命题转待复核。

## QQ 与私聊自助绑定

- OneBot 群线程统一写 qq:group:<群号>，兼容旧 qq:<机器人>:group:<群号> 投递。群聊和群回执限定 room，固定 Fast。私聊 Strong，绑定前或关闭信任时禁止读取私密经历、状态与承诺。经历消费沿用 ShadowMemory 开关。
- 私聊 /bind <另一端账号> 指定另一平台（DM 与 QQ 互为对端），对端私聊 /verify <码>。每个对端同时只允许一个有效挑战。两端各有至少 10 条有效私密经历时，核验后双方分别私聊 /confirm <码>。全流程共用十分钟、三次错误预算。双方版本冻结，拒绝主人及已合户主体的自助扩权。成功时 B 归入 A，两端开启私聊信任。公开出现挑战码立即熔断。失效摘要在原有效期内继续用于重复曝光脱敏，不阻止重新发起。
- ChallengeStore 在影子写事务中执行挑战状态机，业务拒绝正常提交计数，基础设施错误回滚。仅持久化 SHA-256 摘要。入站指令与泄露告警脱敏，出站动作仅在发送边界填充一次性明文。
- 身份变更同步迁移单源状态与承诺，清理旧租约。跨账号来源、跨户争议依赖和目标排他重叠边按 unmerge_isolation 隔离，清除争议指针。跨源 active 承诺转 superseded，proposed 转 cancelled，终态不回退。

## 0018 FORCE RLS 与事务级受众上下文

- 数据库创建或复用无特权只读角色 `companion_app`（迁移内强制校验 `NOT rolsuper AND NOT rolbypassrls AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolinherit AND NOT rolcanlogin` 且在 `pg_auth_members` 无任何成员提权关系，否则拒绝迁移）；收回当前 schema 既有表/序列权限后仅按最小权限授予只读访问：不授予 `cog_episode` / `cog_evidence_link`，`cog_unit` 仅授非正文列级 `SELECT`（不含 `body`/`summary`），并对 `cog_experience`、`cog_state_edge`、`cog_commitment`、`cog_unit`、`person_relationship` 启用 `ENABLE ROW LEVEL SECURITY` 与 `FORCE ROW LEVEL SECURITY`。
- `Audience.PrivateSession()` 仅接受真实私聊通道（`dm` 与非群聊 `qq`），严禁 `live`、`comment` 等公开通道即使已绑定信任且伪造 `IsPrivate=true` 时通过私聊复核。
- PostgreSQL 适配层提供 `WithScopedTx(ctx, db, audience, fn)`：在显式只读事务内先执行 `SET LOCAL ROLE companion_app`，再复核 `person_channel_identity.allow_private_channel` 与 `Audience.PrivateSession()`，并仅以事务局部 `set_config('app.person_id' / 'app.scope' / 'app.channel' / 'app.thread_id' / 'app.private_verified', ..., true)` 注入上下文；严禁使用连接级 `SET` 或 `BeforeAcquire`。
- `companion_app` 策略统一以 `NULLIF(current_setting(...), '')` 防空串误匹配，未设上下文或越权访问时一律 fail-closed 返回 0 行且不受 `app.system_context` 放宽；`person_relationship` 仅对已验证私聊本人或主人 `system` 开放完整快照，公开/房间上下文仅能经 `cog_public_relationship` 读取裁剪掉私域字段与私聊通道的脱敏摘要；表所有者写入与后台投影仅在显式受控写/系统事务局部设置 `app.system_context='shadow_write'` 下放行。

## 0026 方案 C

经当前绑定复核的私聊可以读取本人参与的 room 经历和核心摘要。仅按主体匹配，不把同房间其他人的发言带入私聊。单源状态与承诺随本人公开互动可见，无参与者证据的派生数据仍按原分区。旧 event.Audience 仅在可信调用端提供 PrivateVerified 且 owner_id 匹配时承接房间记忆。群与直播间永远不能读 user_private，包括主人私聊。主人跨渠道约定写成独立 room 摘要，显式 shared_cross_channel 允许公开引用。仅标记 owner_shared 的约定限主人本人和事务复查通过的可信房间。白名单仅治理端维护，仅接受 QQ 群线程，app.trusted_owner_room 使用事务局部值并由 RLS 再查表。
