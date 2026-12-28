-- V4-M5-1: 通用自主经历与受控自主性 PG17 底座（6 张表、FORCE RLS、复合租户 FK、Ticket-Only Dispatch）。
-- 严格对齐 RMF 0001-0024 约定：text 主键、owner_person_id、scope='self'、rmf_now()、halfvec(1024)、
-- companion_app 最小权限、InitPlan fail-closed RLS，以及无业务载荷泄露的 SECURITY DEFINER 领票函数。

CREATE SEQUENCE autonomous_fence_seq AS bigint START WITH 1 INCREMENT BY 1 NO CYCLE;

-- 1. 自主经历会话状态机、租约、单调围栏与断点快照表
CREATE TABLE autonomous_sessions (
    id                     text PRIMARY KEY CHECK (btrim(id) <> ''),
    owner_person_id        text NOT NULL CHECK (btrim(owner_person_id) <> '' AND owner_person_id <> '*'),
    scope                  text NOT NULL DEFAULT 'self' CHECK (scope = 'self'),
    world_id               text NOT NULL CHECK (btrim(world_id) <> ''),
    status                 text NOT NULL DEFAULT 'queued'
        CHECK (status IN (
            'queued',
            'leased_running',
            'preempting',
            'paused_handoff',
            'completed',
            'budget_exceeded',
            'killed_switch',
            'abandoned_stale',
            'dead_letter'
        )),
    goal_hint              text NOT NULL DEFAULT '',
    intention_json         jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(intention_json) = 'object'),
    lease_owner            text NOT NULL DEFAULT '',
    lease_until            timestamptz,
    fencing_token          bigint NOT NULL DEFAULT 0 CHECK (fencing_token >= 0),
    attempt_count          integer NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    max_attempts           integer NOT NULL DEFAULT 3 CHECK (max_attempts > 0),
    preempt_requested_at   timestamptz,
    preempt_reason         text NOT NULL DEFAULT '',
    handoff_brief          text NOT NULL DEFAULT '',
    checkpoint_json        jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(checkpoint_json) = 'object'),
    step_seq               integer NOT NULL DEFAULT 0 CHECK (step_seq >= 0),
    tokens_used            integer NOT NULL DEFAULT 0 CHECK (tokens_used >= 0),
    tokens_reserved        integer NOT NULL DEFAULT 0 CHECK (tokens_reserved >= 0),
    calls_used             integer NOT NULL DEFAULT 0 CHECK (calls_used >= 0),
    calls_reserved         integer NOT NULL DEFAULT 0 CHECK (calls_reserved >= 0),
    active_elapsed_ms      bigint NOT NULL DEFAULT 0 CHECK (active_elapsed_ms >= 0),
    token_budget_limit     integer NOT NULL DEFAULT 12000 CHECK (token_budget_limit > 0),
    call_budget_limit      integer NOT NULL DEFAULT 5 CHECK (call_budget_limit > 0),
    active_ms_budget_limit bigint NOT NULL DEFAULT 180000 CHECK (active_ms_budget_limit > 0),
    hard_deadline_at       timestamptz,
    last_error             text NOT NULL DEFAULT '',
    paused_at              timestamptz,
    completed_at           timestamptz,
    created_at             timestamptz NOT NULL DEFAULT rmf_now(),
    updated_at             timestamptz NOT NULL DEFAULT rmf_now(),

    CHECK (tokens_used + tokens_reserved <= token_budget_limit),
    CHECK (calls_used + calls_reserved <= call_budget_limit),
    CHECK (active_elapsed_ms <= active_ms_budget_limit),
    CONSTRAINT uq_autonomous_sessions_owner_id UNIQUE (owner_person_id, id)
);

-- 同角色同世界至多 1 个活跃或待恢复会话。
CREATE UNIQUE INDEX uq_autonomous_sessions_active_owner_world
    ON autonomous_sessions (owner_person_id, world_id)
    WHERE status IN ('queued', 'leased_running', 'preempting', 'paused_handoff');

CREATE INDEX idx_autonomous_sessions_claimable
    ON autonomous_sessions (status, lease_until, created_at, id)
    WHERE status IN ('queued', 'leased_running', 'preempting');

-- System 1 前台抢占 P99 <= 5ms 近况点查索引。
CREATE INDEX idx_autonomous_sessions_owner_handoff
    ON autonomous_sessions (owner_person_id, updated_at DESC)
    WHERE status IN ('leased_running', 'preempting', 'paused_handoff');

-- 2. 幂等 Flight Recorder 宏步骤存证表
CREATE TABLE autonomous_step_attempts (
    id                   text PRIMARY KEY CHECK (btrim(id) <> ''),
    owner_person_id      text NOT NULL CHECK (btrim(owner_person_id) <> '' AND owner_person_id <> '*'),
    scope                text NOT NULL DEFAULT 'self' CHECK (scope = 'self'),
    session_id           text NOT NULL CHECK (btrim(session_id) <> ''),
    step_seq             integer NOT NULL CHECK (step_seq > 0),
    idempotency_key      text NOT NULL CHECK (btrim(idempotency_key) <> ''),
    fencing_token        bigint NOT NULL CHECK (fencing_token > 0),
    affordance_id        text NOT NULL CHECK (btrim(affordance_id) <> ''),
    verb                 text NOT NULL DEFAULT '',
    params_json          jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(params_json) = 'object'),
    side_effect          text NOT NULL DEFAULT 'none'
        CHECK (side_effect IN ('none', 'idempotent_write', 'non_idempotent')),
    status               text NOT NULL DEFAULT 'in_flight'
        CHECK (status IN ('in_flight', 'ok', 'partial_degraded', 'rejected', 'failed', 'interrupted_verify_before_retry')),
    source_uri           text NOT NULL DEFAULT '',
    fidelity_level       text NOT NULL DEFAULT 'metadata_only'
        CHECK (fidelity_level IN ('full_text', 'metadata_only', 'state_delta')),
    evidence_digest      text NOT NULL DEFAULT '',
    objective_facts_json jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(objective_facts_json) = 'array'),
    error_detail         text NOT NULL DEFAULT '',
    started_at           timestamptz NOT NULL DEFAULT rmf_now(),
    finished_at          timestamptz,
    created_at           timestamptz NOT NULL DEFAULT rmf_now(),
    updated_at           timestamptz NOT NULL DEFAULT rmf_now(),

    CONSTRAINT fk_autonomous_steps_session
        FOREIGN KEY (owner_person_id, session_id)
        REFERENCES autonomous_sessions (owner_person_id, id)
        ON DELETE CASCADE,
    CONSTRAINT uq_autonomous_steps_owner_idem UNIQUE (owner_person_id, idempotency_key)
);

CREATE UNIQUE INDEX idx_autonomous_steps_owner_session_seq
    ON autonomous_step_attempts (owner_person_id, session_id, step_seq ASC);

-- 3. 经检疫的自主经历主表（halfvec(1024) + 生成列大小写无关域名检索 + 模型隔离）
CREATE TABLE autonomous_episodes (
    id                  text PRIMARY KEY CHECK (btrim(id) <> ''),
    owner_person_id     text NOT NULL CHECK (btrim(owner_person_id) <> '' AND owner_person_id <> '*'),
    scope               text NOT NULL DEFAULT 'self' CHECK (scope = 'self'),
    session_id          text NOT NULL CHECK (btrim(session_id) <> ''),
    world_id            text NOT NULL CHECK (btrim(world_id) <> ''),
    topic_key           text NOT NULL DEFAULT '',
    evidence_step_ids   text[] NOT NULL DEFAULT '{}' CHECK (cardinality(evidence_step_ids) > 0),
    evidence_digest     text NOT NULL CHECK (btrim(evidence_digest) <> ''),
    source_domain       text NOT NULL DEFAULT '',
    source_domain_lower text GENERATED ALWAYS AS (lower(source_domain)) STORED,
    fidelity_level      text NOT NULL CHECK (fidelity_level IN ('full_text', 'metadata_only', 'state_delta')),
    trust_tier          text NOT NULL DEFAULT 'self_observed'
        CHECK (trust_tier IN ('self_observed', 'quarantined', 'user_corroborated')),
    memory_gist         text NOT NULL CHECK (btrim(memory_gist) <> ''),
    personal_angle      text NOT NULL DEFAULT '',
    share_urge          real NOT NULL DEFAULT 0.5 CHECK (share_urge >= 0 AND share_urge <= 1),
    surfaced_count      integer NOT NULL DEFAULT 0 CHECK (surfaced_count >= 0),
    last_surfaced_at    timestamptz,
    growth_ingested_at  timestamptz,
    embedding_model_id  text NOT NULL DEFAULT '',
    embedding           halfvec(1024) CHECK (embedding IS NULL OR l2_norm(embedding) > 0),
    created_at          timestamptz NOT NULL DEFAULT rmf_now(),
    updated_at          timestamptz NOT NULL DEFAULT rmf_now(),

    CONSTRAINT fk_autonomous_episodes_session
        FOREIGN KEY (owner_person_id, session_id)
        REFERENCES autonomous_sessions (owner_person_id, id)
        ON DELETE CASCADE,
    CONSTRAINT chk_autonomous_episodes_embed_model
        CHECK (embedding IS NULL OR btrim(embedding_model_id) <> '')
);

-- 小库（<500 条）精确余弦过滤优先走此 B-Tree 索引。
CREATE INDEX idx_autonomous_episodes_owner_created
    ON autonomous_episodes (owner_person_id, created_at DESC, id DESC);

CREATE INDEX idx_autonomous_episodes_owner_model_surface
    ON autonomous_episodes (owner_person_id, embedding_model_id, trust_tier, surfaced_count, created_at DESC);

CREATE INDEX idx_autonomous_episodes_owner_domain
    ON autonomous_episodes (owner_person_id, source_domain_lower, created_at DESC);

CREATE INDEX idx_autonomous_episodes_embedding_hnsw
    ON autonomous_episodes USING hnsw (embedding halfvec_cosine_ops)
    WHERE trust_tier <> 'quarantined';

-- 4. 多维预算按日聚合桶表
CREATE TABLE autonomous_budget_buckets (
    id                  text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    owner_person_id     text NOT NULL CHECK (btrim(owner_person_id) <> '' AND owner_person_id <> '*'),
    bucket_date         date NOT NULL,
    scope               text NOT NULL DEFAULT 'self' CHECK (scope = 'self'),
    tokens_committed    integer NOT NULL DEFAULT 0 CHECK (tokens_committed >= 0),
    tokens_reserved     integer NOT NULL DEFAULT 0 CHECK (tokens_reserved >= 0),
    calls_committed     integer NOT NULL DEFAULT 0 CHECK (calls_committed >= 0),
    calls_reserved      integer NOT NULL DEFAULT 0 CHECK (calls_reserved >= 0),
    active_events jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(active_events) = 'array'),
    active_ms_committed bigint NOT NULL DEFAULT 0 CHECK (active_ms_committed >= 0),
    sessions_started    integer NOT NULL DEFAULT 0 CHECK (sessions_started >= 0),
    last_session_at     timestamptz,
    created_at          timestamptz NOT NULL DEFAULT rmf_now(),
    updated_at          timestamptz NOT NULL DEFAULT rmf_now(),

    UNIQUE (owner_person_id, bucket_date)
);

-- 5. 两阶段预算预留流水表（Reserve -> Settle / Expire）
CREATE TABLE autonomous_budget_reservations (
    id              text PRIMARY KEY CHECK (btrim(id) <> ''),
    owner_person_id text NOT NULL CHECK (btrim(owner_person_id) <> '' AND owner_person_id <> '*'),
    scope           text NOT NULL DEFAULT 'self' CHECK (scope = 'self'),
    session_id      text NOT NULL CHECK (btrim(session_id) <> ''),
    bucket_date     date NOT NULL,
    fencing_token   bigint NOT NULL CHECK (fencing_token > 0),
    idempotency_key text NOT NULL CHECK (btrim(idempotency_key) <> ''),
    tokens_reserved integer NOT NULL DEFAULT 0 CHECK (tokens_reserved >= 0),
    tokens_actual   integer NOT NULL DEFAULT 0 CHECK (tokens_actual >= 0),
    calls_reserved  integer NOT NULL DEFAULT 0 CHECK (calls_reserved >= 0),
    calls_actual    integer NOT NULL DEFAULT 0 CHECK (calls_actual >= 0),
    status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'settled', 'expired')),
    expires_at      timestamptz NOT NULL,
    settled_at      timestamptz,
    created_at      timestamptz NOT NULL DEFAULT rmf_now(),
    updated_at      timestamptz NOT NULL DEFAULT rmf_now(),

    CHECK (tokens_actual <= tokens_reserved AND calls_actual <= calls_reserved),
    CONSTRAINT fk_autonomous_budget_res_session
        FOREIGN KEY (owner_person_id, session_id)
        REFERENCES autonomous_sessions (owner_person_id, id)
        ON DELETE CASCADE,
    CONSTRAINT fk_autonomous_budget_res_bucket
        FOREIGN KEY (owner_person_id, bucket_date)
        REFERENCES autonomous_budget_buckets (owner_person_id, bucket_date)
        ON DELETE RESTRICT,
    CONSTRAINT uq_autonomous_budget_res_owner_idem UNIQUE (owner_person_id, idempotency_key)
);

CREATE INDEX idx_autonomous_budget_res_rolling
    ON autonomous_budget_reservations (owner_person_id, settled_at)
    WHERE status IN ('pending', 'settled');

CREATE INDEX idx_autonomous_budget_res_pending_exp
    ON autonomous_budget_reservations (owner_person_id, expires_at)
    WHERE status = 'pending';

-- 6. 三级急停开关表（global / world / owner）
CREATE TABLE autonomous_kill_switches (
    id              text PRIMARY KEY CHECK (btrim(id) <> ''),
    switch_scope    text NOT NULL CHECK (switch_scope IN ('global', 'world', 'owner')),
    owner_person_id text NOT NULL CHECK (btrim(owner_person_id) <> ''),
    world_id        text NOT NULL DEFAULT '',
    scope           text NOT NULL DEFAULT 'self' CHECK (scope = 'self'),
    active          boolean NOT NULL DEFAULT false,
    reason          text NOT NULL DEFAULT '',
    updated_by      text NOT NULL DEFAULT '',
    activated_at    timestamptz,
    created_at      timestamptz NOT NULL DEFAULT rmf_now(),
    updated_at      timestamptz NOT NULL DEFAULT rmf_now(),

    CONSTRAINT chk_autonomous_kill_switch_scope_binding CHECK (
        (switch_scope = 'global' AND owner_person_id = '*' AND world_id = '')
        OR (switch_scope = 'world' AND owner_person_id = '*' AND btrim(world_id) <> '')
        OR (switch_scope = 'owner' AND owner_person_id <> '*' AND btrim(owner_person_id) <> '' AND world_id = '')
    ),
    CONSTRAINT uq_autonomous_kill_switches_target UNIQUE (switch_scope, owner_person_id, world_id)
);

CREATE INDEX idx_autonomous_kill_switches_active
    ON autonomous_kill_switches (switch_scope, owner_person_id, world_id)
    WHERE active = true;

-- 最小权限、ENABLE & FORCE ROW LEVEL SECURITY 与 InitPlan fail-closed 策略。
-- 严禁向 companion_app 开放任何 system_context 旁路或跨租户读写；
-- 表所有者策略同样要求显式事务局部上下文，绝不依赖表主绕过 RLS。
DO $$
DECLARE
    s text := current_schema();
    tbl text;
    tenant_tables text[] := ARRAY[
        'autonomous_sessions',
        'autonomous_step_attempts',
        'autonomous_episodes',
        'autonomous_budget_buckets',
        'autonomous_budget_reservations'
    ];
    all_tables text[] := ARRAY[
        'autonomous_sessions',
        'autonomous_step_attempts',
        'autonomous_episodes',
        'autonomous_budget_buckets',
        'autonomous_budget_reservations',
        'autonomous_kill_switches'
    ];
BEGIN
    EXECUTE format('REVOKE ALL ON SEQUENCE %I.autonomous_fence_seq FROM PUBLIC, companion_app', s);
    EXECUTE format('GRANT USAGE ON SEQUENCE %I.autonomous_fence_seq TO companion_app', s);

    FOREACH tbl IN ARRAY all_tables LOOP
        EXECUTE format('REVOKE ALL ON TABLE %I.%I FROM PUBLIC, companion_app', s, tbl);
        EXECUTE format('GRANT SELECT, INSERT, UPDATE ON TABLE %I.%I TO companion_app', s, tbl);
        EXECUTE format('ALTER TABLE %I.%I ENABLE ROW LEVEL SECURITY', s, tbl);
        EXECUTE format('ALTER TABLE %I.%I FORCE ROW LEVEL SECURITY', s, tbl);
    END LOOP;

    -- 前 5 张纯租户表：严格按 app.person_id InitPlan 单次求值隔离，空串/未设 GUC 全部 fail-closed。
    FOREACH tbl IN ARRAY tenant_tables LOOP
        EXECUTE format('DROP POLICY IF EXISTS %I ON %I.%I', tbl || '_companion_app_tenant', s, tbl);
        EXECUTE format(
            'CREATE POLICY %I ON %I.%I FOR ALL TO companion_app '
            'USING (owner_person_id = (SELECT nullif(pg_catalog.current_setting(''app.person_id'', true), ''''))) '
            'WITH CHECK (owner_person_id = (SELECT nullif(pg_catalog.current_setting(''app.person_id'', true), '''')))',
            tbl || '_companion_app_tenant', s, tbl
        );
    END LOOP;

    -- autonomous_kill_switches：companion_app 在 app.person_id 非空时可读本人与 '*'（空 GUC 返回 0 行），
    -- 且仅允许 INSERT/UPDATE 本人的 switch_scope='owner' 行。
    EXECUTE format('DROP POLICY IF EXISTS autonomous_kill_switches_companion_app_select ON %I.autonomous_kill_switches', s);
    EXECUTE format(
        'CREATE POLICY autonomous_kill_switches_companion_app_select ON %I.autonomous_kill_switches '
        'FOR SELECT TO companion_app '
        'USING ('
        '  (SELECT nullif(pg_catalog.current_setting(''app.person_id'', true), '''')) IS NOT NULL '
        '  AND (owner_person_id = (SELECT nullif(pg_catalog.current_setting(''app.person_id'', true), '''')) OR owner_person_id = ''*'')'
        ')',
        s
    );

    EXECUTE format('DROP POLICY IF EXISTS autonomous_kill_switches_companion_app_insert ON %I.autonomous_kill_switches', s);
    EXECUTE format(
        'CREATE POLICY autonomous_kill_switches_companion_app_insert ON %I.autonomous_kill_switches '
        'FOR INSERT TO companion_app '
        'WITH CHECK ('
        '  switch_scope = ''owner'' '
        '  AND owner_person_id = (SELECT nullif(pg_catalog.current_setting(''app.person_id'', true), ''''))'
        ')',
        s
    );

    EXECUTE format('DROP POLICY IF EXISTS autonomous_kill_switches_companion_app_update ON %I.autonomous_kill_switches', s);
    EXECUTE format(
        'CREATE POLICY autonomous_kill_switches_companion_app_update ON %I.autonomous_kill_switches '
        'FOR UPDATE TO companion_app '
        'USING ('
        '  switch_scope = ''owner'' '
        '  AND owner_person_id = (SELECT nullif(pg_catalog.current_setting(''app.person_id'', true), ''''))'
        ') '
        'WITH CHECK ('
        '  switch_scope = ''owner'' '
        '  AND owner_person_id = (SELECT nullif(pg_catalog.current_setting(''app.person_id'', true), ''''))'
        ')',
        s
    );

    -- 表所有者受控策略：仅服务于 SECURITY DEFINER 领票函数（autonomy_dispatch）及受控全局急停运维（shadow_write）。
    IF current_user <> 'companion_app' THEN
        FOREACH tbl IN ARRAY ARRAY['autonomous_sessions', 'autonomous_kill_switches'] LOOP
            EXECUTE format('DROP POLICY IF EXISTS %I ON %I.%I', tbl || '_owner_system', s, tbl);
            EXECUTE format(
                'CREATE POLICY %I ON %I.%I FOR ALL TO %I '
                'USING ((SELECT nullif(pg_catalog.current_setting(''app.system_context'', true), '''')) IN (''shadow_write'', ''autonomy_dispatch'')) '
                'WITH CHECK ((SELECT nullif(pg_catalog.current_setting(''app.system_context'', true), '''')) IN (''shadow_write'', ''autonomy_dispatch''))',
                tbl || '_owner_system', s, tbl, current_user
            );
        END LOOP;

        FOREACH tbl IN ARRAY ARRAY['autonomous_step_attempts', 'autonomous_episodes', 'autonomous_budget_buckets', 'autonomous_budget_reservations'] LOOP
            EXECUTE format('DROP POLICY IF EXISTS %I ON %I.%I', tbl || '_owner_system', s, tbl);
            EXECUTE format(
                'CREATE POLICY %I ON %I.%I FOR ALL TO %I '
                'USING ((SELECT nullif(pg_catalog.current_setting(''app.system_context'', true), '''')) = ''shadow_write'') '
                'WITH CHECK ((SELECT nullif(pg_catalog.current_setting(''app.system_context'', true), '''')) = ''shadow_write'')',
                tbl || '_owner_system', s, tbl, current_user
            );
        END LOOP;
    END IF;
END $$;

-- Ticket-Only Dispatch：SECURITY DEFINER + search_path=''，仅经 FOR UPDATE SKIP LOCKED 原子认领并返回纯票据，
-- 同步将租约过期且达到 max_attempts 的毒丸会话迁至 dead_letter，绝不返回任何业务正文。
DO $$
DECLARE
    s text := current_schema();
    fence_seq_fq text := format('%I.%I', s, 'autonomous_fence_seq');
BEGIN
    EXECUTE format($fn$
        CREATE OR REPLACE FUNCTION %I.autonomous_claim_next_ticket(
            p_lease_owner text,
            p_lease_ttl interval DEFAULT interval '90 seconds'
        )
        RETURNS TABLE(
            owner_person_id text,
            session_id text
        )
        LANGUAGE plpgsql
        SECURITY DEFINER
        SET search_path = ''
        SET app.system_context = 'autonomy_dispatch'
        AS $body$
        DECLARE
            v_now timestamptz;
        BEGIN
            IF p_lease_owner IS NULL OR pg_catalog.btrim(p_lease_owner) = '' THEN
                RAISE EXCEPTION 'lease_owner must not be empty';
            END IF;
            IF p_lease_ttl IS NULL OR p_lease_ttl <= interval '0 seconds' OR p_lease_ttl > interval '90 seconds' THEN
                RAISE EXCEPTION 'lease_ttl must be in (0, 90s]';
            END IF;

            v_now := %I.rmf_now();

            RETURN QUERY
            WITH poison AS (
                SELECT s.id
                FROM %I.autonomous_sessions s
                WHERE (s.status IN ('leased_running', 'preempting')
                       AND s.lease_until <= v_now AND s.attempt_count >= s.max_attempts)
                   OR (s.status = 'queued' AND s.attempt_count >= s.max_attempts)
                   OR (s.status IN ('queued', 'leased_running', 'preempting', 'paused_handoff')
                       AND s.hard_deadline_at <= v_now)
                FOR UPDATE OF s SKIP LOCKED
            ),
            dead_lettered AS (
                UPDATE %I.autonomous_sessions s
                   SET status = 'dead_letter',
                       lease_owner = '',
                       lease_until = NULL,
                       last_error = CASE WHEN s.hard_deadline_at <= v_now THEN 'hard_deadline_exceeded' ELSE 'lease_expired_max_attempts' END,
                       completed_at = v_now,
                       updated_at = v_now
                FROM poison p
                WHERE s.id = p.id
                RETURNING s.id
            ),
            candidate AS (
                SELECT s.id
                FROM %I.autonomous_sessions s
                WHERE (
                        s.status = 'queued'
                        OR (
                            s.status IN ('leased_running', 'preempting')
                            AND s.lease_until IS NOT NULL
                            AND s.lease_until <= v_now
                        )
                      )
                  AND s.attempt_count < s.max_attempts
                  AND (s.hard_deadline_at IS NULL OR s.hard_deadline_at > v_now)
                  AND NOT EXISTS (
                      SELECT 1
                      FROM %I.autonomous_kill_switches k
                      WHERE k.active = true
                        AND (
                            k.switch_scope = 'global'
                            OR (k.switch_scope = 'world' AND k.world_id = s.world_id)
                            OR (k.switch_scope = 'owner' AND k.owner_person_id = s.owner_person_id)
                        )
                  )
                ORDER BY s.created_at ASC, s.id ASC
                LIMIT 1
                FOR UPDATE OF s SKIP LOCKED
            )
            UPDATE %I.autonomous_sessions s
               SET status = 'leased_running',
                   lease_owner = p_lease_owner,
                   lease_until = v_now + p_lease_ttl,
                   fencing_token = pg_catalog.nextval(%L::pg_catalog.regclass),
                   attempt_count = s.attempt_count + 1,
                   updated_at = v_now
            FROM candidate c
            WHERE s.id = c.id
            RETURNING s.owner_person_id, s.id;
        END;
        $body$;
    $fn$, s, s, s, s, s, s, s, fence_seq_fq);

    EXECUTE format('REVOKE ALL ON FUNCTION %I.autonomous_claim_next_ticket(text, interval) FROM PUBLIC', s);
    EXECUTE format('GRANT EXECUTE ON FUNCTION %I.autonomous_claim_next_ticket(text, interval) TO companion_app', s);
END $$;

-- 全局与世界开关由受控运维事务写入，也须在提交时同步废止旧租约。
-- 调用者权限执行，角色级开关由仓储在同一事务内更新并回报受影响行数。
DO $ddl$
DECLARE
    ns text := current_schema();
BEGIN
    EXECUTE format($fn$
        CREATE FUNCTION %1$I.autonomous_stop_scope() RETURNS trigger
        LANGUAGE plpgsql SECURITY INVOKER SET search_path = ''
        AS $body$
        BEGIN
            UPDATE %1$I.autonomous_sessions
               SET status = 'killed_switch', lease_owner = '', lease_until = NULL,
                   fencing_token = nextval(%2$L::regclass),
                   completed_at = %1$I.rmf_now(), updated_at = %1$I.rmf_now()
             WHERE status IN ('queued','leased_running','preempting','paused_handoff')
               AND (NEW.switch_scope = 'global' OR world_id = NEW.world_id);
            PERFORM pg_notify('autonomous_kill_switch', NEW.switch_scope);
            RETURN NEW;
        END
        $body$;
    $fn$, ns, format('%I.autonomous_fence_seq', ns));
END $ddl$;
REVOKE ALL ON FUNCTION autonomous_stop_scope() FROM PUBLIC;
CREATE TRIGGER autonomous_system_stop
    AFTER INSERT OR UPDATE OF active ON autonomous_kill_switches
    FOR EACH ROW WHEN (NEW.active AND NEW.switch_scope IN ('global','world'))
    EXECUTE FUNCTION autonomous_stop_scope();
