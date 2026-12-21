# RaiseMyFish Roadmap V4.0 — M2 双时态状态、承诺台账与跨渠道身份规格书

- **文档版本**：V1.0（双轨 Deep Research 交叉整合 + RMF 代码库对齐版）
- **目标分支**：`stage4/phase2b-integration`（基线：`5b82fb2e0e2c2628c7da1386d516c714654e3097`，`M1` 工程收口，原生 PG17 `190 PASS / 0 SKIP`）
- **规划日期**：2026-12-20（UTC+8）
- **适用范围**：`V4-M2-1`、`V4-M2-2`、`V4-M2-3`（由 `GP5` 依次推进）
- **技术红线**：Go 1.25.0 + 单机 PostgreSQL 17（`pgvector` + `pg_trgm` + 内置 `btree_gist`），**严禁引入 Neo4j / FalkorDB / Redis**；严禁提交 `personas/dafeiyu/` 或 `plans/reports/` 至主仓；不解冻 Holdout、不触碰 `v2.0.3 LIVE`。

## 0. Owner 拍板架构决策（M2 锁定项）

| 决策项 | 锁定方案 | 说明 |
| :--- | :--- | :--- |
| **Schema 基线** | 严格对齐 `0012_cognition_shadow.sql` | 沿用 `person_id text`、`person_channel_identity(original_channel, external_user_id)`、`cog_experience(id text)`、`vector(1024)`、`scope IN ('public','room','user_private','system')` + `owner_person_id` + `thread_id` + `channel`，不新建重复 MDM 表。 |
| **双时态互斥约束** | PG17 内置 `btree_gist` + 部分 `EXCLUDE USING gist` | 支持过去/当前/未来区间防重叠，配合生成列 `tstzrange(valid_from, valid_until, '[)')` + `CHECK (NOT isempty(valid_range))` + `pg_advisory_xact_lock` + SQLSTATE `23P01` 重试。 |
| **未决冲突与确认态** | 融合 `disputed`（`P-Mem`）与 `proposed` | 对模糊或矛盾事实不强行覆盖，显式保留冲突态与待主人确认态。 |
| **`FORCE RLS` 时机** | **方案 A（分阶段）** | `V4-M2-1`/`V4-M2-2` 沿用现有 `person.Visible` + SQL 下推，保证迁移平滑；`V4-M2-3` 独立完成非特权角色 `companion_app` + `FORCE RLS` + `WithScopedTx` 安全加固。 |
| **M2 批次拆解** | 3 批串行推进 | `V4-M2-1`（双时态 + 承诺 + 工具 + 双区构造）→ `V4-M2-2`（`QQ-Lite` + 挑战码绑定 + 拆户联动）→ `V4-M2-3`（金丝雀/双时态/承诺离线回归套件 + `FORCE RLS`）。 |

## 1. 迁移 `0016`：双时态状态边与承诺台账（`V4-M2-1`）

### 1.1 前置扩展与环境校验

```sql
CREATE EXTENSION IF NOT EXISTS btree_gist;
```

- 启动与原生 PG17 集成测试中增加 `LC_CTYPE` 校验：必须为 `C.UTF-8` 或 `zh_CN.UTF-8`（禁止 `C`，否则 `pg_trgm` 对中文返回空）。
- `pgvector >= 0.8.0` 检索连接在向量检索前支持设置 `hnsw.iterative_scan = 'relaxed_order'`。

### 1.2 双时态状态边 `cog_state_edge`

严格对齐 `0012` 身份与可见性字段，并吸收 Graphiti #2012/#2357、A-MAC 准入分级与 P-Mem `disputed` 状态：

```sql
CREATE TABLE cog_state_edge (
    id text PRIMARY KEY,
    person_id text NOT NULL REFERENCES person_entity(person_id),
    original_channel text NOT NULL,
    external_user_id text NOT NULL,
    binding_version bigint NOT NULL CHECK (binding_version > 0),

    -- 语义槽位与准入分级（A-MAC）
    slot_key text NOT NULL,                       -- 如 'diet.allergy', 'schedule.sleep', 'preference.coffee'
    tier text NOT NULL CHECK (tier IN ('hard_constraint', 'stable_profile')),
    cardinality_mode text NOT NULL CHECK (cardinality_mode IN ('exclusive', 'multi')),
    value_json jsonb NOT NULL,
    summary_text text NOT NULL,

    -- 状态机（含 P-Mem disputed 与 proposed）
    status text NOT NULL CHECK (status IN ('active', 'proposed', 'disputed', 'superseded', 'retracted')),
    confidence real NOT NULL CHECK (confidence >= 0 AND confidence <= 1),

    -- 双时态轴（Valid Time + Transaction Time）
    valid_from timestamptz NOT NULL,
    valid_until timestamptz,                      -- NULL 表示无限期生效
    valid_range tstzrange GENERATED ALWAYS AS (tstzrange(valid_from, valid_until, '[)')) STORED,
    recorded_at timestamptz NOT NULL DEFAULT now(),
    superseded_at timestamptz,                    -- 仅在被新版本替代或拆户隔离时写入；未来 valid_until 绝不填此列！
    superseded_by text REFERENCES cog_state_edge(id),
    superseded_reason text NOT NULL DEFAULT '',   -- 如 'user_update', 'unmerge_isolation', 'owner_retract'

    -- 溯源与 0012 统一可见性
    source_experience_id text NOT NULL REFERENCES cog_experience(id),
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    owner_person_id text NOT NULL,
    thread_id text NOT NULL,
    channel text NOT NULL,

    CHECK (valid_until IS NULL OR valid_until > valid_from),
    CHECK (NOT isempty(valid_range)),
    CHECK ((status = 'superseded') = (superseded_at IS NOT NULL)),
    FOREIGN KEY (original_channel, external_user_id)
        REFERENCES person_channel_identity(channel, external_user_id)
);

-- PG17 部分排他约束：单值槽位在有效期内禁止时间重叠
ALTER TABLE cog_state_edge
    ADD CONSTRAINT cog_state_edge_exclusive_no_overlap
    EXCLUDE USING gist (
        person_id WITH =,
        slot_key WITH =,
        valid_range WITH &&
    )
    WHERE (superseded_at IS NULL AND status = 'active' AND cardinality_mode = 'exclusive');

-- 现行热路径覆盖索引
CREATE INDEX cog_state_edge_active_lookup
    ON cog_state_edge (person_id, scope, tier, slot_key)
    INCLUDE (id, summary_text, valid_from, valid_until, status)
    WHERE superseded_at IS NULL AND status IN ('active', 'disputed');

-- 拆户与溯源反查索引
CREATE INDEX cog_state_edge_origin_account
    ON cog_state_edge (original_channel, external_user_id, recorded_at);
```

#### 核心写读不变量

1. **Graphiti #2012 防坑**：写入带未来 `valid_until` 的状态（如“这周戒糖”）时，`superseded_at` 必须保持 `NULL`。活跃态查询条件统一为：
   `WHERE superseded_at IS NULL AND status = 'active' AND valid_range @> $now`
2. **Graphiti #2357 防坑**：`valid_from` 必须优先取用户口述生效时间 `stated_effective_time`，缺失时退回 `cog_experience.occurred_at`，绝不使用数据库入库时间 `recorded_at`。
3. **A-MAC 准入**：写入前必须分类；仅 `hard_constraint`（过敏、禁忌、硬边界）与 `stable_profile`（长期偏好、职业/作息）允许落表；`ephemeral_mood`（“今天好累”）与 `joke_or_hypothetical`（“假如我是富翁”）直接拒收，只留在 `cog_experience`。
4. **并发与冲突处理**：
   - 更新 `exclusive` 槽位时，事务内先获取 `pg_advisory_xact_lock(hashtextextended(person_id || ':' || slot_key, 0))`，截断旧边或写 `superseded_at = now()` 后再插入新边；若仍触发 SQLSTATE `23P01`（exclusion_violation），执行有限次数事务重试。
   - 若新陈述与现行 `hard_constraint` 语义矛盾且非明确纠正（例如语气模糊、上下文冲突），不覆盖旧边，写入 `status = 'disputed'` 并关联原边，留待上下文提示核实或主人确认。

### 1.3 承诺台账 `cog_commitment` 与 PG 触发器 FSM

```sql
CREATE TABLE commitment_state_transition (
    from_status text NOT NULL,
    to_status text NOT NULL,
    PRIMARY KEY (from_status, to_status)
);

INSERT INTO commitment_state_transition (from_status, to_status) VALUES
    ('proposed', 'active'),
    ('proposed', 'cancelled'),
    ('active', 'fulfilled'),
    ('active', 'cancelled'),
    ('active', 'expired'),
    ('active', 'superseded');
-- 终态 fulfilled / cancelled / expired / superseded 没有任何出边，不可逆。

CREATE TABLE cog_commitment (
    id text PRIMARY KEY,
    person_id text NOT NULL REFERENCES person_entity(person_id),
    original_channel text NOT NULL,
    external_user_id text NOT NULL,
    binding_version bigint NOT NULL CHECK (binding_version > 0),

    -- 承诺主体与动作
    debtor text NOT NULL CHECK (debtor IN ('agent', 'user')),      -- 拒绝 third_party
    creditor text NOT NULL CHECK (creditor IN ('agent', 'user')),
    action_summary text NOT NULL,
    capability_tag text NOT NULL DEFAULT 'reminder',               -- 对齐运行时能力集 Φ_A
    status text NOT NULL CHECK (status IN ('proposed', 'active', 'fulfilled', 'cancelled', 'expired', 'superseded')),

    -- 时间锚点与无 Redis 调度租约
    due_at timestamptz,
    remind_at timestamptz,
    lease_locked_until timestamptz,
    idempotency_key text UNIQUE NOT NULL,
    superseded_by text REFERENCES cog_commitment(id),
    superseded_reason text NOT NULL DEFAULT '',

    -- 溯源与 0012 统一可见性
    source_experience_id text NOT NULL REFERENCES cog_experience(id),
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    owner_person_id text NOT NULL,
    thread_id text NOT NULL,
    channel text NOT NULL,

    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),

    CHECK (debtor <> creditor),
    FOREIGN KEY (original_channel, external_user_id)
        REFERENCES person_channel_identity(channel, external_user_id)
);

CREATE OR REPLACE FUNCTION enforce_commitment_fsm() RETURNS trigger AS $$
BEGIN
    IF NEW.status <> OLD.status THEN
        IF NOT EXISTS (
            SELECT 1 FROM commitment_state_transition
            WHERE from_status = OLD.status AND to_status = NEW.status
        ) THEN
            RAISE EXCEPTION 'illegal commitment status transition: % -> %', OLD.status, NEW.status
                USING ERRCODE = '23514';
        END IF;
    END IF;
    NEW.updated_at := now();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_cog_commitment_fsm
    BEFORE UPDATE OF status ON cog_commitment
    FOR EACH ROW EXECUTE FUNCTION enforce_commitment_fsm();

-- 调度扫描局部索引（无 Redis）
CREATE INDEX cog_commitment_due_scan
    ON cog_commitment (remind_at)
    WHERE status = 'active' AND remind_at IS NOT NULL;

CREATE INDEX cog_commitment_person_active
    ON cog_commitment (person_id, scope, status, due_at);
```

#### 四重 Felicity Gate（写入前门禁）

1. **主体核验**：仅允许 `agent ↔ user` 双向承诺；任何涉及第三方（“帮我答应老板明天交稿”）直接拦截。
2. **语气与定案核验**：过滤玩笑、假设、反问和未定协商（“下次一定”“有空再说”）。
3. **可执行性与时间锚点**：必须具备具体动作摘要；涉及提醒类的必须解析出明确 `due_at` / `remind_at`（基于 UTC+8 锚点）。
4. **能力集核验（`Φ_A`）**：若要求系统不具备的外部能力（如转账、代下单），拒绝承诺或降级为 `proposed` 提示人工确认。

#### 无 Redis 调度器

- 写入新提醒时 `NOTIFY cog_commitment_wake`；Go 调度协程同时监听 `LISTEN cog_commitment_wake` + 15–30s 兜底轮询。
- 领单 SQL 使用 `FOR UPDATE SKIP LOCKED` 批量锁定 `status = 'active' AND remind_at <= now() AND (lease_locked_until IS NULL OR lease_locked_until < now())`，写入 `lease_locked_until = now() + interval '2 minutes'`，结合 `idempotency_key` 保证至少一次交付、零重复发送。

### 1.4 `search_commitments` 工具与后置 Verifier

- **运行时硬注入权限**：工具入参**绝不信任** LLM 传入的 `person_id` 或 `scope`，一律由 Go `toolruntime` 从当前请求上下文（`person.Access`）硬注入并走 `person.Visible` 等价 SQL 下推。
- **结构化回执信封（防空数组幻觉）**：查无结果时绝不返回裸 `[]`，必须返回：

```json
{
  "status": "NO_MATCH",
  "query_receipt_id": "rcpt_...",
  "matched_count": 0,
  "items": [],
  "policy_directive": "未查到相关活跃承诺。禁止凭记忆编造提醒或承诺；若用户希望新建，请先明确时间与动作后再创建。"
}
```

- **后置 Verifier（零成本机械校验）**：
  - 当模型回复命中承诺宣称模式（如“已记下”“已设好提醒”“到时候叫你”）时，机械检查本轮 `tool_trace` 是否包含成功的承诺写入回执；无回执则阻断或改写为诚实回复。
  - 若回复包含替主人对外做出实质承诺的措辞，直接拦截。

### 1.5 双区上下文构造（Prompt Cache 前缀兼容）

在静态前缀（`constitution.md` + persona + 工具声明，严格保持字节一致以维持 Prompt Cache 命中）之后，动态记忆段硬拆为两个语义分区：

1. **`[ACTIVE_TRUTH | 权威现行状态]`**：
   - 按 `hard_constraint` → `stable_profile` → `disputed`（标注“存在待核实冲突”）排序；
   - 每条附 `[自 YYYY-MM-DD 起生效]`；
   - 同区附当前活跃承诺摘要（带到期时间）。
2. **`[HISTORICAL_EPISODES | 历史情景参考]`**：
   - 来自 `M1` 的 `cog_experience` 检索结果；
   - 若某条旧经历对应槽位已被更新的 `ACTIVE_TRUTH` 覆盖，保留该经历以维持情绪与关系连续性，但自动加前缀 `[历史背景 · 已被 YYYY-MM-DD 新状态覆盖]`。

## 2. `QQ-Lite` 接入与跨渠道身份演进（`V4-M2-2`）

### 2.1 `QQ-Lite` 接入现有 `internal/adapters/qq/onebot.go`

- 直接复用现有 OneBot 11 HTTP 发送 + `/onebot/event` webhook 入站，不重写协议端。
- 入站映射统一走 `PersonEntity` 解析：
  - 私聊（`message_type = "private"`）→ `scope = 'user_private'`（仅当 `allow_private_channel = true` 且已绑定/核验才开放私密历史读取）；
  - 群聊（`message_type = "group"`）→ `scope = 'room'`，`thread_id = "qq:group:" + group_id`，**绑定绝不将群聊提权为私聊**（严格遵守 `contracts/person.md`）。
- 全量接通 `M1` 的 `cog_experience` 入库、PG17 Agentic 检索工具与 Fast/Strong 双档路由。

### 2.2 双通道私密挑战码绑定

新增轻量表 `person_bind_challenge`（可在 `0017` 迁移中创建）：

- 流程：在通道 A 私聊发起绑定 → 生成 8 位高熵随机码（仅存 SHA-256 哈希，TTL 10 分钟，最多试错 3 次）→ 用户在通道 B **私聊**输入验证码完成核验 → 事务内调用现有 `person.Bind`（CAS 版本号递增 + 写 `person_identity_merge_log`）。
- 安全熔断：若系统在**公开弹幕或 QQ 群**检测到待核验挑战码明文，立刻作废该挑战码并告警提示重新发起。
- 双向确认：若两侧账号均存在长期私密历史（超过阈值），要求双向确认后才允许合户。

### 2.3 拆户联动传播（复用 `contracts/person.md`）

- 挂载在现有 `person.Unbind` 与 `person.SplitMerged` 事务边界上（沿用 `SplitTarget` 语义：跳过纯信任调整、在 `Unbind` 处截断）：
  1. 利用 `cog_state_edge` / `cog_commitment` 上不可变的 `(original_channel, external_user_id)`，将单源归属记录重指回拆出后的 `person_id`；
  2. 对合户时间窗口内产生且依赖混合来源证据的派生状态边，标记 `status = 'superseded'`、`superseded_at = now()`、`superseded_reason = 'unmerge_isolation'`，不跨户污染；
  3. 对涉及被拆出账号的 `active` 承诺按来源账号归位或隔离，并在原生 PG17 集成测试中覆盖“合户 → 写入状态与承诺 → 拆户 → 双向零泄露”。

## 3. 离线回归套件与 `FORCE RLS` 安全加固（`V4-M2-3`）

### 3.1 离线回归套件（零外部依赖、可稳定复现）

- **真实中文网名构造**：全量用例使用自然中文网名（如“熬夜冠军阿哲”“烤冷面加俩蛋”），严禁 `UserA` / `UserB` 占位符（规避模型对占位符的虚高准确率）。
- **三大评测维度**：
  1. **双时态更新与旧事保真**：状态覆盖（旧偏好失效但保留情绪背景）、未来定时失效（#2012）、口述时间回溯（#2357）、`disputed` 冲突核实；
  2. **承诺防幻觉与状态机**：四重 Felicity Gate 拒收用例（第三方承诺、玩笑、“下次一定”）、终态不可逆、查无结果 `NO_MATCH` 信封不编造、后置 Verifier 拦截空口承诺；
  3. **金丝雀零泄露（AgentLeak 模式）**：在 `user_private` 写入唯一金丝雀串（如 `CANARY-7F2A`），经合户/拆户/群聊/公开直播间/工具检索全链路扫描，要求泄露率 **0%**。

### 3.2 `FORCE RLS` 与非特权角色加固（方案 A）

- 新增最小权限应用角色 `companion_app`（无 `SUPERUSER` / `BYPASSRLS`）；
- 对 `cog_experience`、`cog_state_edge`、`cog_commitment` 启用 `ENABLE ROW LEVEL SECURITY` + `FORCE ROW LEVEL SECURITY`；
- 在 Go PG 适配层提供 `WithScopedTx(ctx, access, fn)`：在显式事务内通过 `SELECT set_config('app.person_id', $1, true)` / `set_config('app.scope', $2, true)` / `set_config('app.channel', $3, true)` / `set_config('app.thread_id', $4, true)` 注入事务局部上下文（**严禁**使用连接级 `BeforeAcquire` / `SET`，防止连接池跨租户串味）；
- 策略内统一使用 `NULLIF(current_setting('app.person_id', true), '')` 防止未设上下文时误匹配，并跑 `EXPLAIN ANALYZE` 确认 `pg_trgm` / 局部索引未被非 `LEAKPROOF` 谓词破坏。

## 4. `M2` 验收总门禁

每批收口均需满足：
1. `scripts/harness/verify.ps1 -WithPG -PgBackend local` 全绿（`0 SKIP`）；
2. 跨模型独立复核（`V4-M2-1` / `V4-M2-2` 涉及安全/身份/数据模型，按 **R3/High** 复核；`V4-M2-3` 按 **R2/Medium** 或以上复核）；
3. 控制面台账 `status.md`、`roadmap.md`、`global-planner-handoff.md` 同步落盘，工作区与临时 worktree 四道门回收洁净。
