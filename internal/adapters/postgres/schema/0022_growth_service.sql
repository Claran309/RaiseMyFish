-- V4-M4-1: GrowthService 虚拟时钟 rmf_now()、7 张核心表、FORCE RLS 隔离与 L0 物理保护触发器。
-- 严格对齐 RMF 0012-0021 约定：text 主键、owner_person_id/channel/thread_id/scope、
-- companion_app 最小只读权限、WithScopedTx 事务级 GUC 与 1024 维向量部分 HNSW 索引。

CREATE OR REPLACE FUNCTION rmf_now() RETURNS timestamptz
LANGUAGE sql STABLE AS $$
    SELECT COALESCE(
        NULLIF(current_setting('app.sim_now', true), '')::timestamptz,
        now()
    );
$$;

-- 为既有 cog_experience 幂等补充冷温热三层生命周期标记及 hot 层部分 HNSW 索引。
ALTER TABLE cog_experience
    ADD COLUMN IF NOT EXISTS storage_tier text NOT NULL DEFAULT 'hot'
        CHECK (storage_tier IN ('hot', 'warm_summary', 'cold_archive'));

CREATE INDEX IF NOT EXISTS idx_cog_experience_hot_hnsw
    ON cog_experience USING hnsw (embedding vector_cosine_ops)
    WHERE status = 'active' AND storage_tier = 'hot' AND embedding IS NOT NULL;

-- 1. Phase 1 轻量提取任务队列与提取产物表
CREATE TABLE growth_extraction_jobs (
    id                    text PRIMARY KEY CHECK (btrim(id) <> ''),
    owner_person_id       text NOT NULL DEFAULT '',
    channel               text NOT NULL DEFAULT '',
    thread_id             text NOT NULL DEFAULT '',
    scope                 text NOT NULL CHECK (scope IN ('public', 'room', 'user_private', 'system', 'self')),
    consolidation_scope   text NOT NULL CHECK (consolidation_scope = 'global_self' OR consolidation_scope LIKE 'private_dm:%'),
    window_start          timestamptz NOT NULL,
    window_end            timestamptz NOT NULL CHECK (window_end >= window_start),
    source_experience_ids text[] NOT NULL DEFAULT '{}',
    trigger_signal_keys   text[] NOT NULL DEFAULT '{}',
    raw_payload           text NOT NULL DEFAULT '',
    status                text NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'running', 'extracted', 'noop', 'consolidated', 'failed', 'dead_letter')),
    fencing_token         bigint NOT NULL DEFAULT 0 CHECK (fencing_token >= 0),
    ownership_token       text NOT NULL DEFAULT '',
    lease_until           timestamptz,
    attempts              integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_retry_at         timestamptz,
    last_error            text NOT NULL DEFAULT '',
    extracted_json        jsonb NOT NULL DEFAULT '{}'::jsonb,
    noop_reason           text NOT NULL DEFAULT '',
    input_tokens          integer NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    output_tokens         integer NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    extracted_at          timestamptz,
    consolidated_at       timestamptz,
    created_at            timestamptz NOT NULL DEFAULT rmf_now(),
    updated_at            timestamptz NOT NULL DEFAULT rmf_now(),
    storage_tier          text NOT NULL DEFAULT 'hot' CHECK (storage_tier IN ('hot', 'warm_summary', 'cold_archive')),
    embedding             vector(1024) CHECK (embedding IS NULL OR vector_norm(embedding) > 0),

    CONSTRAINT chk_growth_job_scope_isolation CHECK (
        (scope = 'user_private' AND owner_person_id <> '' AND consolidation_scope = 'private_dm:' || owner_person_id)
        OR (scope IN ('public', 'room', 'self') AND consolidation_scope = 'global_self')
    )
);

CREATE INDEX idx_growth_jobs_claimable
    ON growth_extraction_jobs (status, next_retry_at, lease_until, created_at)
    WHERE status IN ('pending', 'running', 'failed');

CREATE INDEX idx_growth_jobs_unconsolidated
    ON growth_extraction_jobs (owner_person_id, consolidation_scope, extracted_at ASC)
    WHERE status = 'extracted' AND consolidated_at IS NULL;

CREATE INDEX idx_growth_extraction_jobs_hot_hnsw
    ON growth_extraction_jobs USING hnsw (embedding vector_cosine_ops)
    WHERE storage_tier = 'hot' AND embedding IS NOT NULL;

-- 2. Phase 2 按作用域隔离单行租约与毒丸退避表
CREATE TABLE growth_consolidation_leases (
    owner_person_id      text NOT NULL,
    consolidation_scope  text NOT NULL CHECK (consolidation_scope = 'global_self' OR consolidation_scope LIKE 'private_dm:%'),
    channel              text NOT NULL DEFAULT '',
    thread_id            text NOT NULL DEFAULT '',
    scope                text NOT NULL DEFAULT 'system' CHECK (scope IN ('public', 'room', 'user_private', 'system', 'self')),
    status               text NOT NULL DEFAULT 'idle' CHECK (status IN ('idle', 'running', 'backoff', 'dead_letter')),
    fencing_token        bigint NOT NULL DEFAULT 0 CHECK (fencing_token >= 0),
    ownership_token      text NOT NULL DEFAULT '',
    lease_until          timestamptz,
    heartbeat_at         timestamptz,
    last_consolidated_at timestamptz,
    consecutive_failures integer NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    next_retry_at        timestamptz,
    last_error           text NOT NULL DEFAULT '',
    dead_letter_payload  jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at           timestamptz NOT NULL DEFAULT rmf_now(),
    updated_at           timestamptz NOT NULL DEFAULT rmf_now(),
    storage_tier         text NOT NULL DEFAULT 'hot' CHECK (storage_tier IN ('hot', 'warm_summary', 'cold_archive')),
    embedding            vector(1024) CHECK (embedding IS NULL OR vector_norm(embedding) > 0),

    PRIMARY KEY (owner_person_id, consolidation_scope),
    CONSTRAINT chk_growth_lease_scope_isolation CHECK (
        (consolidation_scope = 'global_self' AND owner_person_id = 'person:owner' AND scope = 'system')
        OR (consolidation_scope = 'private_dm:' || owner_person_id AND owner_person_id <> '' AND scope = 'user_private')
    )
);

CREATE INDEX idx_growth_leases_due
    ON growth_consolidation_leases (status, next_retry_at, lease_until);

CREATE INDEX idx_growth_consolidation_leases_hot_hnsw
    ON growth_consolidation_leases USING hnsw (embedding vector_cosine_ops)
    WHERE storage_tier = 'hot' AND embedding IS NOT NULL;

-- 3. 六层人格账本（L0-L5）
CREATE TABLE persona_ledger (
    id                    text PRIMARY KEY CHECK (btrim(id) <> ''),
    owner_person_id       text NOT NULL DEFAULT '',
    channel               text NOT NULL DEFAULT '',
    thread_id             text NOT NULL DEFAULT '',
    scope                 text NOT NULL CHECK (scope IN ('public', 'room', 'user_private', 'system', 'self')),
    layer                 text NOT NULL CHECK (layer IN ('L0_CORE', 'L1_TRAIT', 'L2_PREF', 'L3_RELATION', 'L4_HABIT', 'L5_STATE')),
    canonical_key         text NOT NULL CHECK (btrim(canonical_key) <> ''),
    target_person_id      text NOT NULL DEFAULT '',
    statement             text NOT NULL CHECK (btrim(statement) <> ''),
    stance                real NOT NULL DEFAULT 0 CHECK (stance >= -1 AND stance <= 1),
    confidence            real NOT NULL DEFAULT 0.5 CHECK (confidence >= 0 AND confidence <= 1),
    curiosity_valence     real NOT NULL DEFAULT 0 CHECK (curiosity_valence >= -1 AND curiosity_valence <= 1),
    status                text NOT NULL DEFAULT 'active'
        CHECK (status IN ('active', 'pending_approval', 'tentative', 'contested', 'superseded', 'archived', 'rejected')),
    evidence_episode_ids  text[] NOT NULL DEFAULT '{}',
    conflict_evidence_ids text[] NOT NULL DEFAULT '{}',
    supersedes_id         text REFERENCES persona_ledger(id),
    version               integer NOT NULL DEFAULT 1 CHECK (version > 0),
    storage_tier          text NOT NULL DEFAULT 'hot' CHECK (storage_tier IN ('hot', 'warm_summary', 'cold_archive')),
    embedding             vector(1024) CHECK (embedding IS NULL OR vector_norm(embedding) > 0),
    last_acted_at         timestamptz,
    created_at            timestamptz NOT NULL DEFAULT rmf_now(),
    updated_at            timestamptz NOT NULL DEFAULT rmf_now(),

    CONSTRAINT chk_persona_private_layer CHECK (
        scope <> 'user_private' OR layer = 'L3_RELATION'
    ),
    CONSTRAINT uq_persona_ledger_scope_key_ver UNIQUE (scope, channel, owner_person_id, thread_id, layer, canonical_key, version)
);

CREATE INDEX idx_persona_ledger_active
    ON persona_ledger (owner_person_id, scope, layer, status)
    WHERE status IN ('active', 'pending_approval', 'contested');

CREATE UNIQUE INDEX uq_persona_ledger_single_active
    ON persona_ledger (scope, channel, owner_person_id, thread_id, layer, canonical_key)
    WHERE status = 'active';

CREATE INDEX idx_persona_ledger_hot_hnsw
    ON persona_ledger USING hnsw (embedding vector_cosine_ops)
    WHERE storage_tier = 'hot' AND embedding IS NOT NULL;

-- 物理级 L0 保护触发器：growth_service 严禁新增、篡改或删除任何 L0_CORE 行。
CREATE OR REPLACE FUNCTION guard_l0_persona_fn() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF COALESCE(current_setting('app.actor', true), '') = 'growth_service' THEN
        IF TG_OP = 'INSERT' THEN
            IF NEW.layer = 'L0_CORE' THEN
                RAISE EXCEPTION 'L0_CORE is immutable for growth_service';
            END IF;
        ELSIF TG_OP = 'UPDATE' THEN
            IF OLD.layer = 'L0_CORE' OR NEW.layer = 'L0_CORE' THEN
                RAISE EXCEPTION 'L0_CORE is immutable for growth_service';
            END IF;
        ELSIF TG_OP = 'DELETE' THEN
            IF OLD.layer = 'L0_CORE' THEN
                RAISE EXCEPTION 'L0_CORE is immutable for growth_service';
            END IF;
        END IF;
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS trg_guard_l0_persona ON persona_ledger;
CREATE TRIGGER trg_guard_l0_persona
    BEFORE INSERT OR UPDATE OR DELETE ON persona_ledger
    FOR EACH ROW
    EXECUTE FUNCTION guard_l0_persona_fn();

-- 4. 不可变人格渲染快照表（支持原子一键回滚）
CREATE TABLE persona_snapshots (
    snapshot_id           text PRIMARY KEY CHECK (btrim(snapshot_id) <> ''),
    parent_snapshot_id    text REFERENCES persona_snapshots(snapshot_id),
    owner_person_id       text NOT NULL DEFAULT '',
    channel               text NOT NULL DEFAULT '',
    thread_id             text NOT NULL DEFAULT '',
    scope                 text NOT NULL DEFAULT 'self' CHECK (scope IN ('public', 'room', 'user_private', 'system', 'self')),
    rendered_static_block text NOT NULL,
    content_sha256        text NOT NULL CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
    ledger_ids            text[] NOT NULL DEFAULT '{}',
    is_current            boolean NOT NULL DEFAULT false,
    rollback_reason       text NOT NULL DEFAULT '',
    storage_tier          text NOT NULL DEFAULT 'hot' CHECK (storage_tier IN ('hot', 'warm_summary', 'cold_archive')),
    embedding             vector(1024) CHECK (embedding IS NULL OR vector_norm(embedding) > 0),
    created_at            timestamptz NOT NULL DEFAULT rmf_now()
);

CREATE UNIQUE INDEX uq_persona_snapshots_current
    ON persona_snapshots (scope, channel, owner_person_id, thread_id)
    WHERE is_current = true;

CREATE INDEX idx_persona_snapshots_created
    ON persona_snapshots (owner_person_id, scope, created_at DESC);

CREATE INDEX idx_persona_snapshots_hot_hnsw
    ON persona_snapshots USING hnsw (embedding vector_cosine_ops)
    WHERE storage_tier = 'hot' AND embedding IS NOT NULL;

-- 5. 人格墓碑防复活表
CREATE TABLE persona_tombstones (
    id               text PRIMARY KEY CHECK (btrim(id) <> ''),
    owner_person_id  text NOT NULL DEFAULT '',
    channel          text NOT NULL DEFAULT '',
    thread_id        text NOT NULL DEFAULT '',
    scope            text NOT NULL CHECK (scope IN ('public', 'room', 'user_private', 'system', 'self')),
    layer            text NOT NULL CHECK (layer IN ('L0_CORE', 'L1_TRAIT', 'L2_PREF', 'L3_RELATION', 'L4_HABIT', 'L5_STATE')),
    canonical_key    text NOT NULL CHECK (btrim(canonical_key) <> ''),
    tombstone_reason text NOT NULL CHECK (btrim(tombstone_reason) <> ''),
    operator_id      text NOT NULL DEFAULT 'person:owner' CHECK (btrim(operator_id) <> ''),
    storage_tier     text NOT NULL DEFAULT 'hot' CHECK (storage_tier IN ('hot', 'warm_summary', 'cold_archive')),
    embedding        vector(1024) CHECK (embedding IS NULL OR vector_norm(embedding) > 0),
    created_at       timestamptz NOT NULL DEFAULT rmf_now(),

    CONSTRAINT uq_persona_tombstone_scope_key UNIQUE (scope, channel, owner_person_id, thread_id, layer, canonical_key)
);

CREATE INDEX idx_persona_tombstones_hot_hnsw
    ON persona_tombstones USING hnsw (embedding vector_cosine_ops)
    WHERE storage_tier = 'hot' AND embedding IS NOT NULL;

-- 6. 经历访问统计侧表（解耦高频统计更新与 HNSW 向量主表）
CREATE TABLE episode_access_stats (
    experience_id          text PRIMARY KEY REFERENCES cog_experience(id) ON DELETE CASCADE,
    owner_person_id        text NOT NULL DEFAULT '',
    channel                text NOT NULL DEFAULT '',
    thread_id              text NOT NULL DEFAULT '',
    scope                  text NOT NULL CHECK (scope IN ('public', 'room', 'user_private', 'system', 'self')),
    storage_tier           text NOT NULL DEFAULT 'hot' CHECK (storage_tier IN ('hot', 'warm_summary', 'cold_archive')),
    importance             real NOT NULL DEFAULT 0.5 CHECK (importance >= 0 AND importance <= 1),
    emotional_salience     real NOT NULL DEFAULT 0 CHECK (emotional_salience >= 0 AND emotional_salience <= 1),
    is_emotional_milestone boolean NOT NULL DEFAULT false,
    usage_count            integer NOT NULL DEFAULT 1 CHECK (usage_count >= 0),
    daily_access_buckets   jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(daily_access_buckets) = 'object'),
    current_activation     real NOT NULL DEFAULT 0,
    recall_prob            real NOT NULL DEFAULT 0.5 CHECK (recall_prob >= 0 AND recall_prob <= 1),
    embedding              vector(1024) CHECK (embedding IS NULL OR vector_norm(embedding) > 0),
    last_accessed_at       timestamptz NOT NULL DEFAULT rmf_now(),
    created_at             timestamptz NOT NULL DEFAULT rmf_now(),
    updated_at             timestamptz NOT NULL DEFAULT rmf_now()
);

CREATE INDEX idx_episode_access_stats_tier
    ON episode_access_stats (storage_tier, recall_prob, last_accessed_at);

CREATE INDEX idx_episode_access_stats_hot_hnsw
    ON episode_access_stats USING hnsw (embedding vector_cosine_ops)
    WHERE storage_tier = 'hot' AND embedding IS NOT NULL;

-- 7. 温层经历滚动摘要表（1024 维向量 + hot 部分 HNSW 索引）
CREATE TABLE episodic_rollups (
    id                    text PRIMARY KEY CHECK (btrim(id) <> ''),
    owner_person_id       text NOT NULL DEFAULT '',
    channel               text NOT NULL DEFAULT '',
    thread_id             text NOT NULL DEFAULT '',
    scope                 text NOT NULL CHECK (scope IN ('public', 'room', 'user_private', 'system', 'self')),
    storage_tier          text NOT NULL DEFAULT 'warm_summary' CHECK (storage_tier IN ('hot', 'warm_summary', 'cold_archive')),
    topic_key             text NOT NULL DEFAULT '',
    window_start          timestamptz NOT NULL,
    window_end            timestamptz NOT NULL CHECK (window_end >= window_start),
    summary_text          text NOT NULL CHECK (btrim(summary_text) <> ''),
    source_experience_ids text[] NOT NULL DEFAULT '{}',
    embedding             vector(1024) CHECK (embedding IS NULL OR vector_norm(embedding) > 0),
    created_at            timestamptz NOT NULL DEFAULT rmf_now(),
    updated_at            timestamptz NOT NULL DEFAULT rmf_now()
);

CREATE INDEX idx_episodic_rollups_scope_window
    ON episodic_rollups (owner_person_id, scope, window_end DESC);

CREATE INDEX idx_episodic_rollups_hot_hnsw
    ON episodic_rollups USING hnsw (embedding vector_cosine_ops)
    WHERE storage_tier = 'hot' AND embedding IS NOT NULL;

-- 最小权限与 FORCE ROW LEVEL SECURITY：
-- 全部 7 张表仅授予 companion_app 只读 SELECT，严格对齐 WithScopedTx 真实事务级 GUC：
-- app.person_id / app.scope / app.channel / app.thread_id / app.private_verified；
-- 表所有者写入与后台维护仅在事务局部 app.system_context='shadow_write' 下放行。
DO $$
DECLARE
    s text := current_schema();
    tbl text;
    tables text[] := ARRAY[
        'growth_extraction_jobs',
        'growth_consolidation_leases',
        'persona_ledger',
        'persona_snapshots',
        'persona_tombstones',
        'episode_access_stats',
        'episodic_rollups'
    ];
BEGIN
    EXECUTE format('GRANT EXECUTE ON FUNCTION %I.rmf_now() TO companion_app', s);

    FOREACH tbl IN ARRAY tables LOOP
        EXECUTE format('REVOKE ALL ON TABLE %I.%I FROM PUBLIC, companion_app', s, tbl);
        EXECUTE format('GRANT SELECT ON TABLE %I.%I TO companion_app', s, tbl);
        EXECUTE format('ALTER TABLE %I.%I ENABLE ROW LEVEL SECURITY', s, tbl);
        EXECUTE format('ALTER TABLE %I.%I FORCE ROW LEVEL SECURITY', s, tbl);

        EXECUTE format('DROP POLICY IF EXISTS %I ON %I.%I', tbl || '_companion_app_select', s, tbl);
        EXECUTE format(
            'CREATE POLICY %I ON %I.%I FOR SELECT TO companion_app USING ('
            ' (scope = ''public'' AND NULLIF(current_setting(''app.scope'', true), '''') IN (''public'', ''room'', ''user_private'', ''system'', ''self''))'
            ' OR (scope = ''self'' AND NULLIF(current_setting(''app.scope'', true), '''') IN (''public'', ''room'', ''user_private'', ''system'', ''self''))'
            ' OR (scope = ''room'' AND NULLIF(current_setting(''app.scope'', true), '''') IN (''room'', ''user_private'', ''system'')'
            '     AND channel = NULLIF(current_setting(''app.channel'', true), '''')'
            '     AND thread_id = NULLIF(current_setting(''app.thread_id'', true), ''''))'
            ' OR (scope = ''user_private'' AND NULLIF(current_setting(''app.scope'', true), '''') IN (''user_private'', ''system'')'
            '     AND NULLIF(current_setting(''app.private_verified'', true), '''') = ''true'''
            '     AND owner_person_id <> '''''
            '     AND owner_person_id = NULLIF(current_setting(''app.person_id'', true), ''''))'
            ' OR (scope = ''system'' AND NULLIF(current_setting(''app.scope'', true), '''') = ''system'''
            '     AND NULLIF(current_setting(''app.private_verified'', true), '''') = ''true'''
            '     AND owner_person_id IN ('''', ''person:owner'')'
            '     AND NULLIF(current_setting(''app.person_id'', true), '''') = ''person:owner'')'
            ')',
            tbl || '_companion_app_select', s, tbl
        );

        IF current_user <> 'companion_app' THEN
            EXECUTE format('DROP POLICY IF EXISTS %I ON %I.%I', tbl || '_owner_system', s, tbl);
            EXECUTE format(
                'CREATE POLICY %I ON %I.%I FOR ALL TO %I '
                'USING (NULLIF(current_setting(''app.system_context'', true), '''') = ''shadow_write'') '
                'WITH CHECK (NULLIF(current_setting(''app.system_context'', true), '''') = ''shadow_write'')',
                tbl || '_owner_system', s, tbl, current_user
            );
        END IF;
    END LOOP;
END $$;
