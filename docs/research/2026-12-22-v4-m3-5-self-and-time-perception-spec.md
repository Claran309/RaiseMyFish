# V4-M3.5 自身与时间感知一等公民事件规格书

- **文档日期**：2026-12-22（UTC+8）
- **适用分支**：`stage4/phase2b-integration`（基线：`master @ 67d51a2d` / `stage4/phase2b-integration @ 69310a01`）
- **前置依赖**：M0–M2（PR #15）、M3（PR #16：统一四域 `event.Event`、`0019` `event_outbox` + `Sanitized Projector` + `stay_silent` 三级漏斗、`0020` `procedural_lessons`）
- **定位**：直接解决头号产品痛点——**缺乏连续的自身体验**（换头像、改签名、断线重启、模型降级、新增能力、涨粉与时间流逝对智能体来说像“从未发生”）。

---

## 0. 核心设计原则与现有代码锚点

### 0.1 现有代码锚点（已核对 `stage4/phase2b-integration` 目录）
- **四域事件与 Outbox**：`internal/core/event/domain.go`、`internal/core/event/outbox.go`、`internal/core/event/event.go`、`internal/adapters/postgres/outbox.go`
- **既有自身/感知/时间模块（必须复用与对齐，严禁重复造表或平行状态机）**：
  - 仓储层：`internal/adapters/postgres/self.go`、`internal/adapters/postgres/perception.go`、`internal/adapters/postgres/temporal.go`、`internal/adapters/postgres/experience_service.go`
  - 运行时注入层：`internal/runtime/contextproviders/self_provider.go`、`internal/runtime/contextproviders/perception_provider.go`、`internal/runtime/contextproviders/temporal.go`、`internal/runtime/contextproviders/lessons.go`
  - 行为测试锚点：`internal/app/self_state_replay_test.go`、`internal/app/scenario_self_test.go`
- **B 站适配器**：`internal/adapters/bilibili/live.go`、`internal/adapters/bilibili/credentials.go`、`internal/adapters/bilibili/continuity_cursor.go`
- **迁移目录**：`internal/adapters/postgres/schema/0001_baseline.sql` .. `0020_procedural_lessons.sql`（下一序号：`0021`）

### 0.2 四条硬约束
1. **100% 复用 M3 四域管道**：所有自身感知与时间感知一律作为一等公民 `event.Event` 进入 `event_outbox`（`Domain` 为 `system` / `account` / `environment`），严格经过 M3 `Sanitized Projector` 脱敏后再投影出 `scope='system'`。
2. **默认被动上下文（Context-Only）与克制红线**：M3.5 事件默认**绝不绕过 `stay_silent` 主动向公共房间或私聊刷屏**。它们的作用是沉淀到 `cog_experience` 与既有 `self_provider.go` / `temporal.go` 的运行时动态上下文（`PromptTier2Dynamic`），让智能体在下次自然对话时“心里有数”。仅 Severity 3 严重运维告警（如 Cookie 失效 `-101`、账号风控 `-352`）可按配置路由给主人私聊或本地告警。
3. **防记忆膨胀（Write Filter）**：高频或例行节律信号（如每天 4 次时段切换）只更新轻量快照与运行时上下文，**不写入 `cog_experience`**；只有高信息量状态跃迁（能力增删、资料变更、有效时长断线恢复、显著涨粉汇总、开播/下播、风控告警）才幂等写入 `cog_experience`。
4. **工程与安全红线**：
   - 沿用 Go 1.25.0 + PG17（不引入 Redis）；
   - 新迁移 `internal/adapters/postgres/schema/0021_self_perception_snapshots.sql` 必须纯 LF，严格对齐 `0012–0020` 规范（`text` 主键、`owner_person_id`、`channel`、`thread_id`、`scope IN ('public','room','user_private','system')`、`REVOKE ALL FROM PUBLIC, companion_app`、`ENABLE/FORCE ROW LEVEL SECURITY`、`WithScopedTx` fail-closed）；
   - 严禁触碰 Holdout、`12-v3`、`v2.0.3 LIVE`，严禁提交 `personas/dafeiyu/` 或 `plans/reports/`；
   - Windows 原生 PG17 验证统一走 `scripts/harness/verify.ps1 -WithPG -PgBackend local`。

---

## 1. 数据持久化：迁移 `0021_self_perception_snapshots.sql`

> **Phase 0 核对要求**：实现前先检查 `internal/adapters/postgres/self.go` 与 `perception.go` 现有表结构；若已有快照表缺少跨重启哈希对比或隔离列，优先在 `0021` 新增独立 `self_state_snapshot` 侧表（零破坏旧表与 `self_state_replay_test.go` 兼容）。

### 1.1 `self_state_snapshot` 表结构要点

| 字段 | 类型 | 说明 |
|---|---|---|
| `snapshot_key` | `text PRIMARY KEY` | 确定性键，如 `system:heartbeat`、`system:capability_manifest`、`account:bilibili:<mid>:profile`、`account:bilibili:<mid>:stat`、`account:bilibili:<mid>:live:<room_id>`、`env:time:last_segment` |
| `domain` | `text NOT NULL` | `CHECK (domain IN ('system', 'account', 'environment'))` |
| `scope` | `text NOT NULL DEFAULT 'system'` | `CHECK (scope IN ('public', 'room', 'user_private', 'system'))` |
| `owner_person_id` | `text NOT NULL DEFAULT ''` | 对齐 `0012–0020` 隔离列 |
| `channel` | `text NOT NULL DEFAULT ''` | 渠道标识（如 `bilibili` / `qq` / `system`） |
| `thread_id` | `text NOT NULL DEFAULT ''` | 房间或线程标识（全局自身状态为空串） |
| `state_hash` | `text NOT NULL` | 规范化 JSON 的 SHA-256，用于快速零变更短路 |
| `state_json` | `jsonb NOT NULL DEFAULT '{}'::jsonb` | 上一次观测到的结构化快照（严禁存放 Cookie/Token/明文密钥） |
| `observed_at` | `timestamptz NOT NULL` | 本次观测时间 |
| `updated_at` | `timestamptz NOT NULL DEFAULT now()` | 更新时间 |

### 1.2 安全与 RLS 约束

- 显式 `REVOKE ALL ON TABLE self_state_snapshot FROM PUBLIC, companion_app;`
- 仅授予 `companion_app` 所需的最小权限（对齐 `0018–0020`），开启 `ENABLE ROW LEVEL SECURITY` 与 `FORCE ROW LEVEL SECURITY`。
- 策略与 `WithScopedTx` GUC（`NULLIF(current_setting(...), '')`）保持 fail-closed 一致，确保公共会话事务无法读取 `scope='system'` 的原始快照。

---

## 2. 三大一等公民事件源规格

### 2.1 `system` 域：运行时健康与能力自省

| Event Kind | Severity | 触发与折叠策略 | `PublicSummary` 脱敏投影示例 | 是否写入 `cog_experience` |
|---|---|---|---|---|
| `system.restart_recovered` | 2（停机 ≥ 5m） / 1（短重启） | 启动时对比 `system:heartbeat` 快照计算 `downtime_seconds`；运行中每 60s 刷一次心跳 | `刚刚短暂离线重连了（约 18 分钟），现在已经恢复在线` | 仅当 `downtime_seconds >= 300`（5 分钟）写入 |
| `system.channel_disconnected` / `system.channel_reconnected` | 2 | 接入 B 站 / QQ 适配器断连与重连钩子；走 M3 Debounce（`window=30s, max_wait=60s`）过滤瞬时闪断 | `刚刚直播间连接晃了一下，现在已经重新连上了` | 断连持续 ≥ 60s 或最终恢复时合并写入一条 |
| `system.routing_degraded` / `system.routing_recovered` | 2 | LLM 路由发生主备降级/限流回退时触发；按 `CoalesceKey="sys:route:<tier>"` 5m 固定窗折叠 | `刚刚反应有点卡顿，现在恢复正常了`（严格剥离供应商名、URL、HTTP 码、USD 成本、堆栈） | 仅持续降级 ≥ 2m 或恢复时写入 |
| `system.capability_changed` | 2 | 启动时生成规范化能力清单（已注册工具名、启用渠道、关键特性开关），与 `system:capability_manifest` 做集合 Diff（`added` / `removed`） | `今天新解锁了能力：xxx` / `暂时下线了能力：yyy`（只暴露人类可读能力标签，不暴露内部包名/路由） | 只要 `added` 或 `removed` 非空即写入 |

### 2.2 `account` 域：B 站账号自感知与防风控规范

**核心防风控原则**：绝不高频拉取 `x/space/wbi/acc/info`（强 WBI 校验且极易触发 `412` / `-352`）。统一采用**自查 Cookie 免 WBI 接口**，并通过 `SelfAccountSource` 接口抽象，确保单测、inmem 与 PG17 集成测试 100% 离线可控、零外网依赖。

#### 接口选型与轮询节律

| 观测维度 | 推荐接口（免 WBI） | 关键字段 | 默认轮询间隔（带 ±20% 随机抖动） |
|---|---|---|---|
| 登录态 / 头像 / 昵称 | `GET https://api.bilibili.com/x/web-interface/nav` | `isLogin`, `mid`, `uname`, `face` | 20 分钟（范围 15–30m） |
| 个人简介 / 签名 | `GET https://api.bilibili.com/x/member/web/account` | `uname`, `sign` | 20 分钟（与 `nav` 错峰 30s） |
| 粉丝数 / 关注数 / 动态数 | `GET https://api.bilibili.com/x/web-interface/nav/stat`（兜底 `x/relation/stat?vmid={mid}`） | `follower`, `following`, `dynamic_count` | 10 分钟（范围 10–15m） |
| 直播间开播状态 | `GET https://api.live.bilibili.com/room/v1/Room/get_info?room_id={room_id}` | `live_status` (`0/1/2`), `title`, `live_time` | 未连直播 WS 时 60–90s；已连 WS 时优先消费 `LIVE`/`PREPARING` 推送，HTTP 降频至 5m 兜底 |

#### 防风控熔断与退避状态机

- **风控码识别**：HTTP `412` 或 B 站响应 `code IN (-352, -412, -799)` → 立即触发 `account.risk_control_triggered`（Severity 3），进入指数退避（`5m → 15m → 45m → 2h` 封顶），退避期内暂停所有非必要资料/统计轮询。
- **鉴权失效识别**：`code == -101` 或 `isLogin == false` → 立即触发 `account.auth_expired`（Severity 3），暂停轮询直到凭据更新/重载，避免反复用失效 Cookie 撞风控。
- **零变更静默**：`state_hash` 未变时不产生事件。

#### `account` 域事件清单

| Event Kind | Severity | 触发规则 | 是否写入 `cog_experience` |
|---|---|---|---|
| `account.profile_changed` | 2 | `face`（头像 URL 变更）/ `uname` / `sign` 任一字段变化即触发，记录 `changed_fields` | 是（高价值自身体验） |
| `account.follower_delta_summary` | 1–2 | 固定窗（默认 6h）或显著阈值（`abs(delta) >= 5` 或相对变化 `>= 2%`）汇总触发，严禁逐粉刷屏 | 仅显著变化或每日非零汇总写入 |
| `account.live_started` / `account.live_ended` | 2 | `live_status` 状态跃迁（`0→1` / `1→0`），携带脱敏标题与直播时长 | 是 |
| `account.risk_control_triggered` / `account.auth_expired` | 3 | 触发熔断或 Cookie 失效时按 1h 窗折叠发出；`RawPayload` 保留错误码，`PublicSummary` 严禁泄露 Cookie/Header | 是（`scope='system'`，仅主人可见） |

### 2.3 `environment` 域：基础时间节律感知

| Event Kind | Severity | 触发规则 | 是否写入 `cog_experience` |
|---|---|---|---|
| `environment.time_segment_changed` | 1 | 按配置时区（默认 `Asia/Shanghai` UTC+8）划分 4 段：`morning` (06:00)、`noon` (12:00)、`evening` (18:00)、`late_night` (23:00)；`CoalesceKey="env:time:<YYYY-MM-DD>:<segment>"` + 快照去重，同段重启不重复发 | **否**（仅更新 `temporal.go` 运行时时间上下文，防记忆膨胀） |
| `environment.new_day_started` | 1 | 跨自然日 `00:00` 触发一次（按日期去重） | 仅更新快照与上下文（不污染 `cog_experience`） |
| `environment.channel_idle_milestone` | 1 | 追踪活跃房间/私聊距上次互动时长，越过粗粒度阶梯（`6h` / `24h` / `72h`）时各触发一次（有新对话即重置阶梯） | 仅更新被动上下文，**不主动发消息** |

---

## 3. 闭环消费：`SelfExperienceIngestor` 与被动上下文注入

1. **Outbox 消费**：订阅 M3 `event_outbox` 中 `Domain IN ('system', 'account', 'environment')` 的事件，保持幂等（按 `event.ID` / `CoalesceKey` 去重）。
2. **强制脱敏闸门**：所有事件必须先过 M3 `Sanitized Projector`，校验 `PublicSummary` 不含 Cookie/Token/URL 凭据/内部路径/SQL/USD 成本/堆栈。
3. **双路落地**：
   - **短期自身状态快照（Runtime Self-Context）**：对接 `internal/runtime/contextproviders/self_provider.go` 与 `temporal.go`，维护最近 24h 的精简自身状态摘要（当前时段、最近一次换头像/改名、当前能力变更、最近一次断连恢复或开播状态），以低 Token 预算注入 M3 `PromptTier2Dynamic`（绝不污染 `PromptTier0Static` / `PromptTier1Channel` 前缀缓存！）。
   - **长期经历沉淀（`cog_experience`）**：仅对上述标记“写入 `cog_experience`”的高价值事件落库，确保“昨天换了头像/刚开了直播/新学会了某个工具”在跨天检索时能自然被回忆起来。

---

## 4. 两步拆分与验收门禁（GP8 执行计划）

### `V4-M3.5-1`：快照迁移 `0021` + `system`/`environment` 感知 + `SelfExperienceIngestor`
- 迁移 `internal/adapters/postgres/schema/0021_self_perception_snapshots.sql`（纯 LF + `FORCE RLS` + `WithScopedTx`）；
- `system` 域四大生产者（心跳与停机时长、渠道断连防抖、路由降级脱敏、能力清单 Diff）；
- `environment` 域时间段（UTC+8）、跨日与静默时长阶梯（仅被动上下文）；
- `SelfExperienceIngestor`（Outbox → Sanitized Projector → Write Filter → `cog_experience` + `self_provider.go`/`temporal.go` 注入 `PromptTier2Dynamic`，断言跨渠道 `Tier 0` / 同渠道 `Tier 0+1` 字节 100% 不变）；
- 完整单测 + inmem + 原生 PG17 集成测试。

### `V4-M3.5-2`：B 站 `account` 域防风控感知 + 离线回归套件 + M3.5 里程碑 PR
- `SelfAccountSource` 接口 + B 站 `SelfPoller`（免 WBI 自查接口、±20% 抖动、`-352`/`412`/`-799` 指数退避熔断、`-101` 鉴权暂停、头像/昵称/签名 Diff、粉丝 6h/阈值固定窗汇总、开播/下播状态机）；
- 离线故障注入与回归套件（模拟 `-352` 风控熔断、`-101` Cookie 失效、跨重启头像变更与能力新增连续性、Sanitized Projector 零敏感泄露、全场景零未授权主动公屏发言）；
- 本地全量 `scripts/harness/verify.ps1 -WithPG -PgBackend local`（0 SKIP）+ `golangci-lint v2.15.0`（0 issues）；
- 发起 M3.5 里程碑 PR 至 `master`（合并前确认 `origin/master` 祖先链零冲突，等待主人审阅授权后合并）。
