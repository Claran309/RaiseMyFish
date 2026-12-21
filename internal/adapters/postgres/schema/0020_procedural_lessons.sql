-- V4-M3-2: procedural_lessons 程序性经验表、防存在性推断唯一约束与 FORCE RLS 四层受众隔离。
-- 严格复用 0018 companion_app 非特权角色与 WithScopedTx 事务级 GUC，严禁向 companion_app 开放写权限或系统旁路。

CREATE TABLE procedural_lessons (
    id                  text PRIMARY KEY,
    rule_key            text NOT NULL CHECK (btrim(rule_key) <> ''),
    version             integer NOT NULL DEFAULT 1 CHECK (version > 0),
    scope               text NOT NULL CHECK (scope IN ('public', 'room', 'user_private', 'system')),
    channel             text NOT NULL DEFAULT '',
    owner_person_id     text NOT NULL DEFAULT '',
    thread_id           text NOT NULL DEFAULT '',
    trust_tier          text NOT NULL CHECK (trust_tier IN ('L1_owner', 'L2_verified', 'L3_candidate')),
    status              text NOT NULL CHECK (status IN ('candidate', 'active', 'withheld', 'superseded', 'quarantined', 'rolled_back')),

    -- 结构化经验（严禁无边界祈使句或逐字话术模板）
    title               text NOT NULL CHECK (btrim(title) <> ''),
    applies_when        text NOT NULL CHECK (btrim(applies_when) <> ''),
    does_not_apply_when text NOT NULL DEFAULT '',
    guidance            text NOT NULL CHECK (btrim(guidance) <> ''),
    tags                text[] NOT NULL DEFAULT '{}',

    embedding           vector(1024) CHECK (embedding IS NULL OR vector_norm(embedding) > 0),
    search_text         text GENERATED ALWAYS AS (title || ' ' || applies_when || ' ' || guidance) STORED,

    -- 效用、衰减、近 5 次命中滑窗与不可变版本血缘
    confidence          real NOT NULL DEFAULT 0.5 CHECK (confidence >= 0 AND confidence <= 1),
    decay_lambda        real NOT NULL DEFAULT 0.023 CHECK (decay_lambda >= 0),
    helpful_count       integer NOT NULL DEFAULT 0 CHECK (helpful_count >= 0),
    harmful_count       integer NOT NULL DEFAULT 0 CHECK (harmful_count >= 0),
    recent_outcomes     text[] NOT NULL DEFAULT '{}' CHECK (
        recent_outcomes <@ ARRAY['helpful', 'harmful']::text[]
        AND coalesce(array_length(recent_outcomes, 1), 0) <= 5
    ),
    evidence_count      integer NOT NULL DEFAULT 1 CHECK (evidence_count >= 0),
    evidence_refs       jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(evidence_refs) = 'array'),
    supersedes_id       text REFERENCES procedural_lessons(id),
    superseded_by       text REFERENCES procedural_lessons(id),
    lineage_batch_id    text,
    expires_at          timestamptz,
    last_applied_at     timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),

    -- 四层受众形态硬约束（与 person.Access.Valid 完全一致）
    CONSTRAINT chk_lesson_scope_shape CHECK (
        (scope = 'public' AND owner_person_id = '' AND channel = '' AND thread_id = '')
        OR (scope = 'room' AND owner_person_id = '' AND channel <> '' AND thread_id <> '')
        OR (scope = 'user_private' AND owner_person_id <> '' AND channel = '' AND thread_id = '')
        OR (scope = 'system' AND owner_person_id = 'person:owner' AND channel = '' AND thread_id = '')
    ),

    -- 唯一键包含 scope / owner_person_id / thread_id（及 channel），防 RLS 存在性推断泄漏
    CONSTRAINT uq_lesson_scope_key_ver UNIQUE (scope, channel, owner_person_id, thread_id, rule_key, version)
);

-- 局部索引：小表精确检索优先，规避 PG17 FORCE RLS 下 HNSW 短返回问题
CREATE INDEX idx_lessons_active_lookup
    ON procedural_lessons (scope, owner_person_id, thread_id, status)
    WHERE status = 'active';

-- 同作用域同规则键同一时刻至多存在一条 active 版本（同样按租户维度隔离，防存在性推断）
CREATE UNIQUE INDEX uq_lesson_single_active
    ON procedural_lessons (scope, channel, owner_person_id, thread_id, rule_key)
    WHERE status = 'active';

CREATE INDEX idx_lessons_lineage_batch
    ON procedural_lessons (lineage_batch_id)
    WHERE lineage_batch_id IS NOT NULL;

-- 最小权限：显式收回 PUBLIC 与 companion_app 全部权限，仅授予 companion_app 只读 SELECT
DO $$
DECLARE
    s text := current_schema();
BEGIN
    EXECUTE format('REVOKE ALL ON TABLE %I.procedural_lessons FROM PUBLIC', s);
    EXECUTE format('REVOKE ALL ON TABLE %I.procedural_lessons FROM companion_app', s);
    EXECUTE format('GRANT SELECT ON TABLE %I.procedural_lessons TO companion_app', s);
END $$;

ALTER TABLE procedural_lessons ENABLE ROW LEVEL SECURITY;
ALTER TABLE procedural_lessons FORCE ROW LEVEL SECURITY;

-- 严格复用 0018 WithScopedTx 的事务级 GUC：app.person_id / app.scope / app.channel / app.thread_id / app.private_verified
-- 所有谓词统一使用 NULLIF(current_setting(..., true), '')，未设上下文时 fail-closed 返回 0 行。
DROP POLICY IF EXISTS procedural_lessons_companion_app_select ON procedural_lessons;
CREATE POLICY procedural_lessons_companion_app_select
    ON procedural_lessons
    FOR SELECT
    TO companion_app
    USING (
        (
            scope = 'public'
            AND NULLIF(current_setting('app.scope', true), '') IN ('public', 'room', 'user_private', 'system')
        )
        OR (
            scope = 'room'
            AND NULLIF(current_setting('app.scope', true), '') IN ('room', 'user_private', 'system')
            AND channel = NULLIF(current_setting('app.channel', true), '')
            AND thread_id = NULLIF(current_setting('app.thread_id', true), '')
        )
        OR (
            scope = 'user_private'
            AND NULLIF(current_setting('app.scope', true), '') IN ('user_private', 'system')
            AND NULLIF(current_setting('app.private_verified', true), '') = 'true'
            AND owner_person_id = NULLIF(current_setting('app.person_id', true), '')
        )
        OR (
            scope = 'system'
            AND NULLIF(current_setting('app.scope', true), '') = 'system'
            AND NULLIF(current_setting('app.private_verified', true), '') = 'true'
            AND owner_person_id = 'person:owner'
            AND NULLIF(current_setting('app.person_id', true), '') = 'person:owner'
        )
    );

-- 表所有者受控后台写入策略：仅事务局部 app.system_context='shadow_write' 下放行，绝不对 companion_app 开放。
DO $$
DECLARE
    s text := current_schema();
BEGIN
    IF current_user <> 'companion_app' THEN
        EXECUTE format('DROP POLICY IF EXISTS procedural_lessons_owner_system ON %I.procedural_lessons', s);
        EXECUTE format(
            'CREATE POLICY procedural_lessons_owner_system ON %I.procedural_lessons FOR ALL TO %I '
            'USING (NULLIF(current_setting(''app.system_context'', true), '''') = ''shadow_write'') '
            'WITH CHECK (NULLIF(current_setting(''app.system_context'', true), '''') = ''shadow_write'')',
            s, current_user
        );
    END IF;
END $$;
