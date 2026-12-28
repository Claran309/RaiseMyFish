# 自主经历底座（V4-M5-1）

[审定规格](../docs/research/2026-12-28-v4-m5-world-and-autonomy-spec.md) §1、§4、§6 定义语义。本包只提供契约和持久化操作，未接入应用启动、定时调度、外部媒体或对话投影。

## 世界与证据

- `internal/world` 只用标准库。调用方通过 `ExperienceWorld` 探测增量、打开会话，再通过 `WorldSession` 观察、执行、关闭。断点与安全停泊分别按 `Checkpointable`、`SafeParkable` 探测。
- 当前可执行动作由快照列出。动作键为 `{session_id}:step:{step_seq}`。非幂等动作结果未知时先核验，不能靠重试推断成功。
- 事实、来源与观察时间参与 SHA-256 摘要。外部文本标为 `untrusted_external`，环境核实的状态标为 `harness_verified`。印象与个人感受不改写客观事实。自然结束与受限截断分别记录。
- 沙盒仅在测试构建出现。自主经历核心不得依赖沙盒或具体媒体适配器。

## 持久化边界

- 迁移 `0025_autonomous_world.sql` 随 PostgreSQL 适配器嵌入。六表以 `app.person_id` 隔离，空身份不可见。业务事务使用 `companion_app` 与事务级上下文。跨角色调度函数只交付角色 ID 和会话 ID，正文须按该角色重新读取。
- 领取与接管分配递增围栏，租约 90 秒。后台写入须持有本轮未过期围栏。交接摘要按角色和更新时间读取，无需等待后台停泊。外部调用不得进入数据库事务。
- 预留、结算和过期回收在事务内完成。会话与角色额度同时受限，预留只能结算或释放一次。三级急停按全局、世界、角色合并判断，普通应用只可维护本角色开关。
- 经历检索隔离模型与角色，排除隔离中的经历。小集合精确计算余弦距离，大集合使用部分 HNSW 索引和事务局部迭代扫描。
- 隔离验收运行 `go test -race -tags=integration -count=1 ./internal/autonomy/store/pg`，由本地 harness 或 CI 创建专用测试库并提供 DSN。禁止使用真实运行实例。
