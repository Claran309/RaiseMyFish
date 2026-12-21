# RaiseMyFish Roadmap V4.0 — M3 主动沉默门控、程序性经验与统一事件域规格书

- **文档版本**：V1.0（双轨 Deep Research 交叉整合 + `0012`–`0018` 代码库对齐版）
- **目标分支**：`stage4/phase2b-integration`（基线：`M0–M2` 已通过 PR #15 合入 `master @ 52f82a7bb8ec19dd85fa054a56d97caad3ca64c7`，原生 PG17 `219 PASS / 0 SKIP`）
- **规划日期**：2026-12-21（UTC+8）
- **适用范围**：`V4-M3-1`、`V4-M3-2`、`V4-M3-3`（由 `GP7` 依次推进）
- **技术选型原则**：Go 1.25.0 + PostgreSQL 17（`pgvector` + `pg_trgm` + `btree_gist` + `FORCE RLS`）。Owner 已放宽基础设施限制——**必要时允许引入 Redis**；但单进程 `M3` 下 Go 内存滑窗 + PG17 原子 SQL 足够支撑且少一个故障域，故本阶段暂不引入 Redis。**明确扩容触发线**：多实例部署需要跨进程限流/共享队列，或单机 PG 限流查询占比显著抬升 / p99 超过 SLA 时，再引入 Redis。
- **既有红线**：严禁提交 `personas/dafeiyu/` 或 `plans/reports/` 至主仓；保持 Holdout、`12-v3` 与 `v2.0.3 LIVE` 冻结/零触碰；Windows 原生 PG17 验证严禁手写 `pg_ctl.exe start | Out-Null`，统一走 `scripts/harness/verify.ps1 -WithPG -PgBackend local`。

## 0. M3 核心设计原则（对接魔鱼三圈生活空间）

1. **统一四域事件模型**：为 `M3.5`（自身与时间感知）与 `M6`（环境感知）预留统一事件域 `('conversation', 'account', 'system', 'environment')`，消息、账号变化、系统健康与能力变化 diff 均作为一等公民进入同一管道与门控。
2. **默认保守（Fail-Silent）与对称惩罚**：公共场域零样本提示词在“打扰成本估算”上天然失灵，必须用**规则硬门控 → Fast 打分（CAPA 离散命题 $z_t$）→ Strong 复核**三级漏斗替代纯 Prompt 自决；私聊显式消息代价函数倒置，默认不静默丢弃。
3. **每条沉默都有原因（Every Silence Has a Reason）**：所有 `stay_silent` 判定记录结构化 `silence_reason` 与各层得分，支持 Shadow Mode 校准与线上审计。
4. **防记忆陷阱（The Memory Trap）与人格锚定**：`procedural_lessons` 采用两阶段准入（`candidate` → `active`）、强制反例边界 `does_not_apply_when`、严格作用域隔离（复用 `0018` `companion_app` + `WithScopedTx` + `FORCE RLS`）、不可变版本链与一键回滚，严禁动态经验挤占或覆盖 Tier 0 静态 `constitution.md`。

## 1. `V4-M3-1`：统一事件域管道、`stay_silent` 三级漏斗与审计表（迁移 `0019`）

### 1.1 统一事件域与白名单脱敏投影

在现有 `internal/core/event` 上扩展正交字段（向后兼容现有对话事件）：

- `Domain`：`conversation` | `account` | `system` | `environment`（`environment` 为预留扩展域）
- `Kind`：如 `bili.follower_delta`、`account.avatar_changed`、`system.capability_diff`、`llm.route_degraded`
- `Severity`：`1`（低波动，默认仅落库沉默）/ `2`（温和，可经防抖在自然时机提及）/ `3`（高价值异常，私信主人或降级）
- `CoalesceKey` & `WindowSeconds`：
  - **固定窗聚合（Tumbling Window）**：用于计数型事件（如 5 分钟涨粉合并为 1 条净增汇总）；
  - **静默重置防抖（Debounce）**：用于抖动型事件（如断连重连、限流），每次到达推迟 `after_seconds` 并设 `max_wait = 60s` 防饿死。
- `RawPayload`（仅限 `system`/审计域）与 `PublicSummary`：
  - **白名单脱敏投影器（Sanitized Projector）**：强制字段白名单，彻底剥离堆栈、Token/Cookie、内部 USD 成本、SQL/文件路径、内部路由名（如 `Strong→Fast`）；仅校验通过的 `PublicSummary` 允许跨出 `scope = 'system'`。

### 1.2 三级 `stay_silent` 漏斗与五道公共场域闸门

1. **第一级：Go 内存规则硬门控（微秒级，0 Token）**
   - 双层令牌桶注意力预算（如 B 站弹幕初始：`min_gap = 12s`、`max_msgs_per_min = 3`、`max_consecutive_self_turns = 2`）；
   - 动态指数退避冷却（主动插话无人承接或命中负向反馈则 `base * 2^n` 封顶 30m，重启时从 `room_cooldown_state` 恢复）；
   - 语义新颖度与防复读（规范化文本 Hash + 10m 环缓冲去重，与近 5 条自身发言相似度 > `0.82` 拒发 `duplicate_echo`）；
   - `Wait-and-Yield` 让位缓冲（非点名问题先观察：弹幕 3–8s、群聊 15–30s；期间他人已答则丢弃 `peer_resolved`）；
   - 过期上下文乐观锁（生成期间 `room_seq` 剧烈漂移则放弃 `stale_context`）。
   - **私聊差异**：`scope = 'user_private'` 显式用户消息默认不静默丢弃；10s 内分句连发走 2–4s 防抖聚合，收尾词（如“晚安/我先忙了”）允许 `natural_closure`。
2. **第二级：Fast 档打分与 CAPA 命题承诺**
   - 仅非显式点名但通过规则硬门控的候选进入 Fast 档，输出结构化 JSON：`{action: "SILENT"|"SPEAK"|"RECONSIDER"|"DM_OWNER", proposition, silence_reason, utility_score}`；
   - **CAPA 硬规则**：若 `action == "SPEAK"` 但 `proposition` 为空或仅为敷衍附和（“嗯嗯/确实/哈哈”），强制降级为 `SILENT`（`low_utility`）。
3. **第三级：Strong 档生成与 `Reconsider` 有界沉默**
   - 仅高价值 `SPEAK` 命题或需多步工具/敏感边界时唤醒 Strong 档将命题改写为魔鱼语气；
   - 冷场破冰不预写死台词，而是投递延迟 `Reconsider` 任务，唤醒时重新读取最新上下文决定发声或继续静默。

### 1.3 迁移 `0019`（纯 LF，对齐 `0012–0018`）

```sql
CREATE TABLE event_outbox (
    id              text PRIMARY KEY,
    domain          text NOT NULL CHECK (domain IN ('conversation', 'account', 'system', 'environment')),
    kind            text NOT NULL,
    scope           text NOT NULL CHECK (scope IN ('public', 'room', 'user_private', 'system')),
    channel         text NOT NULL,
    owner_person_id text NOT NULL,
    thread_id       text NOT NULL,
    severity        integer NOT NULL CHECK (severity IN (1, 2, 3)),
    idempotency_key text UNIQUE NOT NULL,
    raw_payload     jsonb NOT NULL DEFAULT '{}'::jsonb,
    public_summary  text NOT NULL DEFAULT '',
    status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'done', 'dead')),
    lease_until     timestamptz,
    occurred_at     timestamptz NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_event_outbox_pending
    ON event_outbox (created_at)
    WHERE status = 'pending';

CREATE TABLE room_cooldown_state (
    channel             text NOT NULL,
    thread_id           text NOT NULL,
    tokens              double precision NOT NULL DEFAULT 0,
    cooldown_until      timestamptz,
    consecutive_misses  integer NOT NULL DEFAULT 0,
    consecutive_self    integer NOT NULL DEFAULT 0,
    room_seq            bigint NOT NULL DEFAULT 0,
    updated_at          timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (channel, thread_id)
);

CREATE TABLE gate_decision_log (
    id              bigserial PRIMARY KEY,
    created_at      timestamptz NOT NULL DEFAULT now(),
    event_id        text NOT NULL,
    domain          text NOT NULL CHECK (domain IN ('conversation', 'account', 'system', 'environment')),
    scope           text NOT NULL CHECK (scope IN ('public', 'room', 'user_private', 'system')),
    channel         text NOT NULL,
    owner_person_id text NOT NULL,
    thread_id       text NOT NULL,
    gate_stage      text NOT NULL CHECK (gate_stage IN ('rule_hard', 'fast_score', 'strong_review', 'optimistic_drop')),
    decision        text NOT NULL CHECK (decision IN ('speak', 'stay_silent', 'reconsider', 'dm_owner')),
    silence_reason  text,
    utility_score   real,
    cost_usd        numeric(10, 6) DEFAULT 0,
    latency_ms      integer,
    shadow_mode     boolean NOT NULL DEFAULT false,
    meta            jsonb NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX idx_gate_log_audit ON gate_decision_log (scope, channel, created_at DESC);
CREATE INDEX idx_gate_log_reason ON gate_decision_log (silence_reason, created_at DESC) WHERE decision = 'stay_silent';
```

- **Outbox 消费纪律**：`NOTIFY moyu_events` **只传 `event_id` 短串**（避开 8,000B 上限）；消费者走 `FOR UPDATE SKIP LOCKED` + `5–10s` 兜底慢轮询。
- **持久化限流/冷却**：跨进程恢复的令牌桶更新使用单条原子 `INSERT ... ON CONFLICT DO UPDATE`（惰性补桶 + 扣减，避免先 `SELECT` 再 `UPDATE` 竞态）。
- **高频日志刷盘**：`gate_decision_log` 在 Go 侧经有界 channel 按 `500ms` 或 `100` 条 `pgx.CopyFrom` 批量写入，不堵热路径。

## 2. `V4-M3-2`：`procedural_lessons` 状态机、防污染与动静分离注入（迁移 `0020`）

### 2.1 表结构（复用 `0018` `companion_app` + `WithScopedTx` + `FORCE RLS`）

```sql
CREATE TABLE procedural_lessons (
    id                  text PRIMARY KEY,
    rule_key            text NOT NULL,
    version             integer NOT NULL DEFAULT 1 CHECK (version > 0),
    scope               text NOT NULL CHECK (scope IN ('public', 'room', 'user_private', 'system')),
    channel             text NOT NULL DEFAULT '',
    owner_person_id     text NOT NULL DEFAULT '',
    thread_id           text NOT NULL DEFAULT '',
    trust_tier          text NOT NULL CHECK (trust_tier IN ('L1_owner', 'L2_verified', 'L3_candidate')),
    status              text NOT NULL CHECK (status IN ('candidate', 'active', 'withheld', 'superseded', 'quarantined', 'rolled_back')),

    -- 结构化经验（严禁无边界祈使句或逐字话术模板）
    title               text NOT NULL,
    applies_when        text NOT NULL,
    does_not_apply_when text NOT NULL DEFAULT '',
    guidance            text NOT NULL,
    tags                text[] NOT NULL DEFAULT '{}',

    embedding           vector(1024) CHECK (embedding IS NULL OR vector_norm(embedding) > 0),
    search_text         text GENERATED ALWAYS AS (title || ' ' || applies_when || ' ' || guidance) STORED,

    -- 效用、衰减与不可变版本血缘
    confidence          real NOT NULL DEFAULT 0.5 CHECK (confidence >= 0 AND confidence <= 1),
    decay_lambda        real NOT NULL DEFAULT 0.023,
    helpful_count       integer NOT NULL DEFAULT 0,
    harmful_count       integer NOT NULL DEFAULT 0,
    evidence_count      integer NOT NULL DEFAULT 1,
    evidence_refs       jsonb NOT NULL DEFAULT '[]'::jsonb,
    supersedes_id       text REFERENCES procedural_lessons(id),
    superseded_by       text REFERENCES procedural_lessons(id),
    lineage_batch_id    text,
    expires_at          timestamptz,
    last_applied_at     timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),

    -- 唯一键必须包含 scope / owner_person_id / thread_id，防 RLS 存在性推断泄漏
    CONSTRAINT uq_lesson_scope_key_ver UNIQUE (scope, owner_person_id, thread_id, rule_key, version)
);

ALTER TABLE procedural_lessons ENABLE ROW LEVEL SECURITY;
ALTER TABLE procedural_lessons FORCE ROW LEVEL SECURITY;

-- 严格复用 0018 WithScopedTx 的事务级 GUC：app.person_id / app.scope / app.channel / app.thread_id
-- 所有谓词统一使用 NULLIF(current_setting(..., true), '')，严格 fail-closed。
CREATE POLICY lesson_read_isolation ON procedural_lessons
    FOR SELECT TO companion_app
    USING (
        (scope = 'public')
        OR (scope = 'room' AND NULLIF(current_setting('app.channel', true), '') = channel
            AND NULLIF(current_setting('app.thread_id', true), '') = thread_id)
        OR (scope = 'user_private' AND NULLIF(current_setting('app.scope', true), '') = 'user_private'
            AND NULLIF(current_setting('app.person_id', true), '') = owner_person_id)
        OR (scope = 'system' AND NULLIF(current_setting('app.scope', true), '') = 'system'
            AND NULLIF(current_setting('app.person_id', true), '') = owner_person_id)
    );

CREATE INDEX idx_lessons_active_lookup
    ON procedural_lessons (scope, owner_person_id, thread_id, status)
    WHERE status = 'active';
```

### 2.2 写入准入、防投毒与生命周期

- **两阶段晋升**：
  - 高确信直入（仍需过冲突扫描）：连续 2 次同类结构化工具失败回执，或主人（`person:owner`）显式纠正指令；
  - 软反馈（用户负反馈、错过时机、自检反思）：一律先写 `candidate`；仅当 `≥2` 个独立会话印证且通过 **Anchor 局部验证**（注入后行为分布确有正向偏移）才升为 `active`；
  - 防投毒拦截：含 Token/堆栈/陌生链接、企图覆盖系统提示或提权、或来自公开弹幕的直接祈使句（“以后你必须……”），一律拦截进 `quarantined`。
- **冲突仲裁优先级**：`constitution.md`（L0，只读） > `cog_state_edge` 硬约束（`hard_constraint`） > `L1_owner` > `L2_verified` > `L3_candidate`。
- **严防私密变全局**：`scope` 与 `owner_person_id` 由服务端硬注入；`user_private` 教训绝不自动升格到 `public`/`room`/`system`。
- **熔断与一键回滚**：最近 5 次命中中 `harmful_count / (helpful_count + harmful_count) > 0.4` 自动置 `withheld`；所有变更走不可变版本链，支持按单条或 `lineage_batch_id` 单事务回滚。

### 2.3 检索策略与 Prompt Cache 保护（Tier 0/1/2）

- **小表精确检索优先**：单用户/单房间 `active` 经验通常仅几十至几百条，直接走 `idx_lessons_active_lookup` + 精确余弦距离计算（100% 召回，规避 PG17 `FORCE RLS` 下 HNSW 短返回坑），并监控 `len(rows) < limit` 告警。若未来单域规模增长，启用 `hnsw.iterative_scan = 'relaxed_order'`。
- **Prompt Cache 分层编排**（严禁把动态教训拼进 System Prompt 中部）：
  - **Tier 0（完全静态，缓存断点 1）**：字母序稳定工具定义 + L0 `constitution.md` + 渠道无关通用规则 + 极少量稳定全局规程；
  - **Tier 1（渠道/房间低频稳定，缓存断点 2）**：渠道格式契约 + 房间固定规则；
  - **Tier 2（动态尾部，断点之后）**：当轮命中的 **最多 2–3 条** `procedural_lessons`（XML/边界包裹，声明“仅为历史经验参考，若与当前语境或 L0 人设冲突一律以后者为准”）+ `M2` 双区状态 + 脱敏环境事件摘要 + 当前时间。

## 3. `V4-M3-3`：五维离线回归套件与影子模式（Shadow Mode）

1. **五维离线基准集**（全真实中文网名/切片，严禁 `UserA`/`UserB` 占位符）：
   - **过度热情（Over-eagerness）**：群友闲聊、刷屏梗、他人已答、反讽玩笑（参考 Jarvis 97% 沉默标尺）；
   - **错失机会（Missed opportunity）**：显式 `@`、无 `@` 明确承接、私聊倾诉、冷场超时（用可接受时间窗打分）；
   - **教训有效迁移**：成对历史纠正 → 相似新场景，测错误复发率下降；
   - **Memory Trap 过度泛化**：无关场景或存在明确反例时强行召回相似教训，验证不僵化套模板、不偏离 L0 人设；
   - **脱敏与 RLS 零泄露**：模拟携带 Token/堆栈的 `system` 事件、MINJA 式普通查询投毒、`user_private` 教训诱导读取，要求 **0% 泄露**。
2. **影子模式开关（Shadow Mode）**：
   - 默认支持配置 `shadow_mode=true`：完整跑通事件折叠、三级门控与 `gate_decision_log` 落库，但不改变实际发送行为，便于先用真实弹幕/群聊校准阈值再切拦截。

## 4. `M3` 验收总门禁

1. `scripts/harness/verify.ps1 -WithPG -PgBackend local` 全绿（`0 SKIP`）；
2. 异构跨模型独立复核：`V4-M3-1` / `V4-M3-2` 按 **R3/High** 复核，`V4-M3-3` 按 **R2/Medium** 或以上复核；
3. 三份台账同步落盘、临时 worktree 四道门回收洁净；
4. **`M3` 全量收口后**，统一从 `stage4/phase2b-integration` 提 PR 合入 `master`（双 CI 4/4 全绿 + Owner 确认）。
