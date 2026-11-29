# 运行手册 v2

## 1. 前置

- Go 1.25+
- PostgreSQL 17 + pgvector + pg_trgm
- Node（仅直播通道）
- 一个名字包含 `_refactor` / `_test` 的数据库

## 2. 初始化

```powershell
$env:FISH_REFACTOR_DSN = "postgres://user@127.0.0.1:5432/fish_refactor?sslmode=disable"
go run ./cmd/fishd migrate -config config/fishd.toml
```

## 3. 启动

```powershell
$env:FISH_OPERATOR_TOKEN = "change-me"
go run ./cmd/fishd run -config config/fishd.toml
```

面板：`http://127.0.0.1:8090`

健康：

```powershell
Invoke-WebRequest http://127.0.0.1:8090/healthz
Invoke-WebRequest http://127.0.0.1:8090/readyz
```

启动顺序：

1. 打开 PG 并执行 readiness；
2. `Room.WarmRecent` 恢复活跃场景；
3. 开启 presence、job runner、通道监督器与 Web；
4. 最后进入 attention tick。

启动时还会：

5. `Attention.RecoverPending` 把崩溃遗留的 open/claimed 机会放回 retry_wait；
6. `Dispatcher.Resume` 核验 sending/unknown 动作并处理到期 retry_wait；
7. 若 `[watch].auto_start=true`，后台感知 supervisor 立即跑一次，再按间隔运行。

warm 默认只扫描最近 72 小时/最多 32 个优先线程，单线程最多补 500 个快照后事件；
带未结问题/承诺的线程优先。单个损坏快照只记录并跳过，数据库顶层错误则启动失败。

## 4. 日常操作

```powershell
fishctl status
fishctl pause "维护"
fishctl resume
fishctl ask "你昨天为什么没上线"
fishctl explain <snapshot-id>
fishctl growth
fishctl growth-approve <growth-id> "证据充分"
```

### 旧数据导入

```powershell
$env:FISH_LEGACY_DSN = "postgres://readonly@legacy/raisemyfish"
go run ./cmd/fishd -config config/fishd.toml import-legacy -dry-run -report state/legacy-import-report.json
# 审核报告后去掉 -dry-run 执行正式导入
```

低质量/一次性/玩笑/无证据条目只记 quarantine；不把 JSON 原文、完整私信或凭据写入公开表。

## 5. 故障

### DB 断开

主循环 `ready` 默认每 30 秒 Ping。失败时进程返回错误退出；`deployment/docker-compose.yml`
使用 `restart: unless-stopped`，非 Docker 部署必须由 systemd/Windows Service/`fishwatchdog`
等外部 supervisor 拉起。不要声称进程内自愈。重启后：

- 事件日志仍在；
- 场景可从事件重建；
- 已 acked 动作不重发；
- 停留在 sending 的动作只核验，不盲目重发。

### LLM 超时

单次机会进入原机会的 `retry_wait`，按指数退避重试；达到上限进 `dead`。
错误计数与日志只记安全错误码，不记 prompt。直接 @ 的 mustReply 不应被一次失败吞掉。

### 平台 429/500

可确认未发送的发送失败进入 action retry_wait；结果未知进入 action unknown，
只核验/人工处理，不会因为“可能已发”而盲目重投。面板 `/api/actions?status=unknown`
与 `/api/status` 可见。

### 单通道持续失败

每个通道有独立监督器：`Start` 失败只把该通道标为 `degraded`，指数退避（1s → 30s）
重连，并写 `channel_failed` 审计；恢复后写 `channel_recovered`。其他通道与主进程继续运行。

### 向量不可用

Memory search 降级，ContextSnapshot 带 `degraded=true`；
称呼、边界、承诺仍从 self ledger 直出。

### 凭据失效

通道健康变为 degraded/offline；凭据永不写日志。重新注入环境变量或文件后重启。

账号状态机支持本地 `logged_out → logging_in → active → expired/risk_control → reauth`
与有界健康事件，但真实扫码、验证码、token 刷新尚未联调；不得把 fake 测试当成真实登录。

### 异步任务积压

- `memory.embedding` 失败可重试，最终进死信；
- `memory.summary` 的模型失败保留确定性日摘要；
- `self.reflection` 失败保留旧叙事；
- `memory.cleanup` 只做有界 sweep；
- 不保留无消费者的 outbox；外发一致性由 ActionLedger + job/dead_letter 承担。

### ReAct 工具失败

- 工具失败不终止回复；保留已成功 Evidence，降级单步生成。
- 工具循环最多 3 步、15 秒；超限/解析失败降级。
- 写/外发工具不能在只读循环内执行，必须走 Operator 审批。
- Reflection 失败保留原稿；延迟与 token 写 metrics。

### 看播/ASR

`[watch]` 默认 `enabled=true`、`auto_start=true`。不想看播时显式关闭。启用后：

- 后台 supervisor 按 `interval_seconds` 主动录制/抽帧/视觉/ASR；
- `Observation.StreamID` 保留数字房间号，`Observation.ThreadID` 固定映射为
  `live:<room>`；`/api/status` 与 `/api/overview` 会同时返回两者；
- 视觉和音频分别产出 Observation；未配置 ASR 时允许视觉-only，视觉关闭时允许音频-only；
- Context 只注入最近摘要，原始帧不进 prompt；
- 视觉/ASR 都失败时不声称看到/听到，文本回复照常；
- 失败有退避、指标和 `/api/status` 的 running/degraded/disabled 状态；
- room/cookie 缺失只使 watch degraded，不阻断私信/评论/QQ；
- 凭据只来自显式环境变量或文件。

`watch_stream` 只看画面，`transcribe_audio` 只听音频；工具预算覆盖
`watch.seconds + vision_timeout + asr_timeout`，不使用旧 6 秒常量。

### 机会/动作死信

```powershell
# 状态概览（含 retry/dead/unknown/watch）
Invoke-WebRequest http://127.0.0.1:8090/api/status

# 只看动作未知
Invoke-WebRequest "http://127.0.0.1:8090/api/actions?status=unknown"
```

dead/unknown 不能静默删除；先核对平台回执与账本，再决定人工补发或关闭。

### 长期运行内存

线程 actor 默认空闲 30 分钟后安全淘汰；用户锁默认空闲 15 分钟后回收。
有引用、排队中或正在处理的 actor/锁不会被删除，重新进入会从持久化场景恢复。

## 6. 备份/恢复

- 备份 PG；
- pgvector 索引可从文本与 embedding 重建；
- 恢复后先跑 `migrate` 再起服务；
- 不做跨旧 schema 的自动迁移。

## 7. 关闭

发送 SIGINT。进程：

1. 停止接收新机会；
2. 等待 worker 有界排空；
3. 关闭通道与 Web；
4. 写 presence shutdown 区间；
5. 释放数据库连接。
