-- V4-M2-3: 非特权应用角色 companion_app、FORCE RLS 强制受众隔离与受控系统维护边界。
-- 严禁赋予 companion_app SUPERUSER / BYPASSRLS / CREATEDB / CREATEROLE 或写权限。
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'companion_app') THEN
        BEGIN
            CREATE ROLE companion_app NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS;
        EXCEPTION
            WHEN duplicate_object THEN NULL;
        END;
    END IF;
END $$;

-- 授予当前 schema 的最小只读权限；若表所有者为非超级用户，显式授予无自动继承的角色切换权。
DO $$
DECLARE
    s text := current_schema();
    is_super boolean;
BEGIN
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO companion_app', s);
    EXECUTE format(
        'REVOKE ALL ON TABLE %I.cog_experience, %I.cog_state_edge, %I.cog_commitment FROM companion_app',
        s, s, s
    );
    EXECUTE format(
        'GRANT SELECT ON TABLE %I.person_entity, %I.person_channel_identity, %I.person_relationship, %I.cog_experience, %I.cog_state_edge, %I.cog_commitment, %I.cog_episode, %I.cog_unit, %I.cog_evidence_link TO companion_app',
        s, s, s, s, s, s, s, s, s
    );

    SELECT rolsuper INTO is_super FROM pg_roles WHERE rolname = current_user;
    IF current_user <> 'companion_app' AND NOT COALESCE(is_super, false) THEN
        BEGIN
            EXECUTE format('GRANT companion_app TO %I WITH INHERIT FALSE', current_user);
        EXCEPTION
            WHEN insufficient_privilege THEN NULL;
        END;
    END IF;
END $$;

ALTER TABLE cog_experience ENABLE ROW LEVEL SECURITY;
ALTER TABLE cog_experience FORCE ROW LEVEL SECURITY;

ALTER TABLE cog_state_edge ENABLE ROW LEVEL SECURITY;
ALTER TABLE cog_state_edge FORCE ROW LEVEL SECURITY;

ALTER TABLE cog_commitment ENABLE ROW LEVEL SECURITY;
ALTER TABLE cog_commitment FORCE ROW LEVEL SECURITY;

-- companion_app 严格 fail-closed 受众只读策略：未设上下文时全部返回 0 行，绝不受系统维护标记放宽。
DROP POLICY IF EXISTS cog_experience_companion_app_select ON cog_experience;
CREATE POLICY cog_experience_companion_app_select
    ON cog_experience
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

DROP POLICY IF EXISTS cog_state_edge_companion_app_select ON cog_state_edge;
CREATE POLICY cog_state_edge_companion_app_select
    ON cog_state_edge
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
            AND person_id = NULLIF(current_setting('app.person_id', true), '')
        )
        OR (
            scope = 'system'
            AND NULLIF(current_setting('app.scope', true), '') = 'system'
            AND NULLIF(current_setting('app.private_verified', true), '') = 'true'
            AND owner_person_id = 'person:owner'
            AND person_id = 'person:owner'
            AND NULLIF(current_setting('app.person_id', true), '') = 'person:owner'
        )
    );

DROP POLICY IF EXISTS cog_commitment_companion_app_select ON cog_commitment;
CREATE POLICY cog_commitment_companion_app_select
    ON cog_commitment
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
            AND person_id = NULLIF(current_setting('app.person_id', true), '')
        )
        OR (
            scope = 'system'
            AND NULLIF(current_setting('app.scope', true), '') = 'system'
            AND NULLIF(current_setting('app.private_verified', true), '') = 'true'
            AND owner_person_id = 'person:owner'
            AND person_id = 'person:owner'
            AND NULLIF(current_setting('app.person_id', true), '') = 'person:owner'
        )
    );

-- 表所有者受控系统写入/后台投影策略：仅在显式事务局部上下文 app.system_context='shadow_write' 下生效。
-- companion_app 不归属此策略，严禁向 companion_app 开放该旁路。
DO $$
DECLARE
    s text := current_schema();
    tbl text;
BEGIN
    IF current_user <> 'companion_app' THEN
        FOREACH tbl IN ARRAY ARRAY['cog_experience', 'cog_state_edge', 'cog_commitment'] LOOP
            EXECUTE format('DROP POLICY IF EXISTS %I ON %I.%I', tbl || '_owner_system', s, tbl);
            EXECUTE format(
                'CREATE POLICY %I ON %I.%I FOR ALL TO %I '
                'USING (NULLIF(current_setting(''app.system_context'', true), '''') = ''shadow_write'') '
                'WITH CHECK (NULLIF(current_setting(''app.system_context'', true), '''') = ''shadow_write'')',
                tbl || '_owner_system', s, tbl, current_user
            );
        END LOOP;
    END IF;
END $$;
