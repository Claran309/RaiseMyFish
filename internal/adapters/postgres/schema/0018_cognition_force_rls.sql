-- V4-M2-3: 非特权应用角色 companion_app、FORCE RLS 强制受众隔离与受控系统维护边界。
-- 严禁赋予 companion_app SUPERUSER / BYPASSRLS / CREATEDB / CREATEROLE / INHERIT 或任何成员提权关系。
DO $$
DECLARE
    r record;
    has_membership boolean;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'companion_app') THEN
        BEGIN
            CREATE ROLE companion_app NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS;
        EXCEPTION
            WHEN duplicate_object THEN NULL;
        END;
    END IF;

    SELECT oid, rolsuper, rolbypassrls, rolcreatedb, rolcreaterole, rolinherit, rolcanlogin
      INTO r
      FROM pg_roles
     WHERE rolname = 'companion_app';

    IF NOT FOUND THEN
        RAISE EXCEPTION 'companion_app role missing after migration initialization';
    END IF;

    IF r.rolsuper OR r.rolbypassrls OR r.rolcreatedb OR r.rolcreaterole OR r.rolinherit OR r.rolcanlogin THEN
        RAISE EXCEPTION 'companion_app role violates least-privilege attributes (super=%, bypassrls=%, createdb=%, createrole=%, inherit=%, login=%)',
            r.rolsuper, r.rolbypassrls, r.rolcreatedb, r.rolcreaterole, r.rolinherit, r.rolcanlogin;
    END IF;

    SELECT EXISTS(SELECT 1 FROM pg_auth_members WHERE member = r.oid) INTO has_membership;
    IF has_membership THEN
        RAISE EXCEPTION 'companion_app role must not inherit or hold membership in any other role';
    END IF;
END $$;

-- 收回当前 schema 全部既有表/序列权限后，仅按最小权限原则授予只读访问：
-- - 严禁授予 cog_episode / cog_evidence_link；
-- - cog_unit 仅授非正文列级 SELECT（禁止 body / summary）并同步启用 FORCE RLS；
-- - person_relationship 启用 FORCE RLS（仅本人授权私聊或主人 system 可读完整快照）。
DO $$
DECLARE
    s text := current_schema();
    is_super boolean;
BEGIN
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO companion_app', s);
    EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM companion_app', s);
    EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM companion_app', s);
    EXECUTE format(
        'GRANT SELECT ON TABLE %I.person_entity, %I.person_channel_identity, %I.person_relationship, %I.cog_experience, %I.cog_state_edge, %I.cog_commitment TO companion_app',
        s, s, s, s, s, s
    );
    EXECUTE format(
        'GRANT SELECT (id, scope, owner_person_id, thread_id, channel, status, valid_from, valid_until, embedding) ON TABLE %I.cog_unit TO companion_app',
        s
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

ALTER TABLE cog_unit ENABLE ROW LEVEL SECURITY;
ALTER TABLE cog_unit FORCE ROW LEVEL SECURITY;

ALTER TABLE person_relationship ENABLE ROW LEVEL SECURITY;
ALTER TABLE person_relationship FORCE ROW LEVEL SECURITY;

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

DROP POLICY IF EXISTS cog_unit_companion_app_select ON cog_unit;
CREATE POLICY cog_unit_companion_app_select
    ON cog_unit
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

-- person_relationship 完整快照（含 TrustBoundary / InteractionStyle / SharedTopics）仅限已验证私聊本人或主人可读；
-- 未设上下文、公开/房间上下文或跨主体私聊一律 fail-closed 返回 0 行。
DROP POLICY IF EXISTS person_relationship_companion_app_select ON person_relationship;
CREATE POLICY person_relationship_companion_app_select
    ON person_relationship
    FOR SELECT
    TO companion_app
    USING (
        NULLIF(current_setting('app.scope', true), '') IN ('user_private', 'system')
        AND NULLIF(current_setting('app.private_verified', true), '') = 'true'
        AND (
            person_id = NULLIF(current_setting('app.person_id', true), '')
            OR (
                NULLIF(current_setting('app.scope', true), '') = 'system'
                AND NULLIF(current_setting('app.person_id', true), '') = 'person:owner'
            )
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
        FOREACH tbl IN ARRAY ARRAY['cog_experience', 'cog_state_edge', 'cog_commitment', 'cog_unit', 'person_relationship'] LOOP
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

-- 公开/房间脱敏关系摘要函数：物理裁剪 TrustBoundary / InteractionStyle / SharedTopics 与私聊通道，
-- 且强制要求当前受众上下文在 cog_experience 中对该主体存在至少一条可见活跃经历，否则返回 0 行。
-- 函数级 SET app.system_context='shadow_write' 在返回时由 PostgreSQL 自动恢复，不污染外层事务。
DO $$
DECLARE
    s text := current_schema();
BEGIN
    EXECUTE format($fn$
        CREATE OR REPLACE FUNCTION %I.cog_public_relationship(target_person_id text)
        RETURNS TABLE(version bigint, role text, disputed boolean, public_last_seen jsonb)
        LANGUAGE sql
        STABLE
        SECURITY DEFINER
        SET search_path = pg_catalog, pg_temp
        SET app.system_context = 'shadow_write'
        AS $body$
            SELECT
                r.version,
                coalesce(r.snapshot->>'Role', ''),
                coalesce((r.snapshot->>'Disputed')::boolean, false),
                (
                    SELECT jsonb_object_agg(kv.key, kv.value)
                    FROM jsonb_each(
                        CASE WHEN jsonb_typeof(r.snapshot->'LastSeenByChannel') = 'object'
                             THEN r.snapshot->'LastSeenByChannel'
                             ELSE '{}'::jsonb
                        END
                    ) AS kv(key, value)
                    WHERE kv.key IN ('live', 'comment')
                )
            FROM %I.person_relationship r
            WHERE r.person_id = target_person_id
              AND NULLIF(current_setting('app.scope', true), '') IN ('public', 'room', 'user_private', 'system')
              AND EXISTS (
                  SELECT 1
                  FROM %I.cog_experience d
                  WHERE d.person_id = target_person_id
                    AND d.status = 'active'
                    AND (
                        d.scope = 'public'
                        OR (
                            d.scope = 'room'
                            AND NULLIF(current_setting('app.scope', true), '') IN ('room', 'user_private', 'system')
                            AND d.channel = NULLIF(current_setting('app.channel', true), '')
                            AND d.thread_id = NULLIF(current_setting('app.thread_id', true), '')
                        )
                        OR (
                            d.scope = 'user_private'
                            AND NULLIF(current_setting('app.scope', true), '') IN ('user_private', 'system')
                            AND NULLIF(current_setting('app.private_verified', true), '') = 'true'
                            AND d.owner_person_id = NULLIF(current_setting('app.person_id', true), '')
                        )
                        OR (
                            d.scope = 'system'
                            AND NULLIF(current_setting('app.scope', true), '') = 'system'
                            AND NULLIF(current_setting('app.private_verified', true), '') = 'true'
                            AND d.owner_person_id = 'person:owner'
                            AND NULLIF(current_setting('app.person_id', true), '') = 'person:owner'
                        )
                    )
              );
        $body$;
    $fn$, s, s, s);

    EXECUTE format('REVOKE ALL ON FUNCTION %I.cog_public_relationship(text) FROM PUBLIC', s);
    EXECUTE format('GRANT EXECUTE ON FUNCTION %I.cog_public_relationship(text) TO companion_app', s);
END $$;
