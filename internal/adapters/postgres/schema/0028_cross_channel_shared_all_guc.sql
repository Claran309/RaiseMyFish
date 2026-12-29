-- A2-S3-H1: 可切换跨渠道互通模式（shared_all）非特权只读角色 companion_shared_all 与独立 FORCE RLS 策略。
-- 严禁修改 0001..0027 或向 companion_app 添加宽泛 OR 策略，确保默认 scheme_c 模式下
-- companion_app 权限面、RLS 策略与 PG17 索引执行计划保持 100% 不变。
DO $$
DECLARE
    r record;
    has_membership boolean;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'companion_shared_all') THEN
        BEGIN
            CREATE ROLE companion_shared_all NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS;
        EXCEPTION
            WHEN duplicate_object THEN NULL;
        END;
    END IF;

    SELECT oid, rolsuper, rolbypassrls, rolcreatedb, rolcreaterole, rolinherit, rolcanlogin
      INTO r
      FROM pg_roles
     WHERE rolname = 'companion_shared_all';

    IF NOT FOUND THEN
        RAISE EXCEPTION 'companion_shared_all role missing after migration initialization';
    END IF;

    IF r.rolsuper OR r.rolbypassrls OR r.rolcreatedb OR r.rolcreaterole OR r.rolinherit OR r.rolcanlogin THEN
        RAISE EXCEPTION 'companion_shared_all role violates least-privilege attributes (super=%, bypassrls=%, createdb=%, createrole=%, inherit=%, login=%)',
            r.rolsuper, r.rolbypassrls, r.rolcreatedb, r.rolcreaterole, r.rolinherit, r.rolcanlogin;
    END IF;

    SELECT EXISTS(SELECT 1 FROM pg_auth_members WHERE member = r.oid) INTO has_membership;
    IF has_membership THEN
        RAISE EXCEPTION 'companion_shared_all role must not inherit or hold membership in any other role';
    END IF;
END $$;

-- 最小权限授权：仅授予 shared_all 跨渠道记忆检索所需表的只读权限，
-- 严禁授予 cog_episode / cog_evidence_link / cog_unit / 0024 growth 限制性表 / event_outbox 或任何写权限。
DO $$
DECLARE
    s text := current_schema();
    is_super boolean;
BEGIN
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO companion_shared_all', s);
    EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM companion_shared_all', s);
    EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM companion_shared_all', s);
    EXECUTE format(
        'GRANT SELECT ON TABLE %I.person_entity, %I.person_channel_identity, %I.person_relationship, %I.trusted_owner_rooms, %I.core_memory_index, %I.cog_experience TO companion_shared_all',
        s, s, s, s, s, s
    );
    EXECUTE format('GRANT EXECUTE ON FUNCTION %I.rmf_now() TO companion_shared_all', s);
    EXECUTE format('GRANT EXECUTE ON FUNCTION %I.cog_public_relationship(text) TO companion_shared_all', s);

    SELECT rolsuper INTO is_super FROM pg_roles WHERE rolname = current_user;
    IF current_user <> 'companion_shared_all' AND NOT COALESCE(is_super, false) THEN
        BEGIN
            EXECUTE format('GRANT companion_shared_all TO %I WITH INHERIT FALSE', current_user);
        EXCEPTION
            WHEN insufficient_privilege THEN NULL;
        END;
    END IF;
END $$;

DROP POLICY IF EXISTS trusted_room_read_shared_all ON trusted_owner_rooms;
CREATE POLICY trusted_room_read_shared_all ON trusted_owner_rooms
    FOR SELECT TO companion_shared_all USING (
        enabled AND current_setting('app.scope', true) = 'room'
        AND channel = NULLIF(current_setting('app.channel', true), '')
        AND thread_id = NULLIF(current_setting('app.thread_id', true), '')
    );

DROP POLICY IF EXISTS person_relationship_shared_all_select ON person_relationship;
CREATE POLICY person_relationship_shared_all_select ON person_relationship
    FOR SELECT TO companion_shared_all USING (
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

DROP POLICY IF EXISTS cog_experience_shared_all_self ON cog_experience;
CREATE POLICY cog_experience_shared_all_self ON cog_experience
    FOR SELECT TO companion_shared_all USING (
        scope = 'self' AND owner_person_id = '' AND person_id = 'person:owner'
        AND EXISTS (
            SELECT 1 FROM person_channel_identity i
            WHERE i.channel = cog_experience.original_channel
              AND i.external_user_id = cog_experience.external_user_id
              AND i.person_id = cog_experience.person_id
              AND i.version = cog_experience.binding_version
              AND i.allow_private_channel
        )
        AND current_setting('app.scope', true) = 'system'
        AND current_setting('app.person_id', true) = 'person:owner'
        AND current_setting('app.private_verified', true) = 'true'
    );

-- 保留 0026 既有矩阵，并仅在显式事务局部 GUC app.cross_channel_mode='shared_all' 下
-- 放行私聊<->群聊双向可见；scope='system' 始终仅限已验证主人可读，绝不跨权泄露。
DO $$
DECLARE
    base_gate text := $gate$(
    scope='public' AND current_setting('app.scope',true) IN ('public','room','user_private','system')
    OR scope='room' AND (
        (current_setting('app.scope',true)='room'
         AND origin<>'owner_shared' AND channel=NULLIF(current_setting('app.channel',true),'')
         AND thread_id=NULLIF(current_setting('app.thread_id',true),''))
        OR (current_setting('app.scope',true) IN ('user_private','system')
            AND current_setting('app.private_verified',true)='true'
            AND channel IN ('qq','live','comment') AND person_id=NULLIF(current_setting('app.person_id',true),''))
        OR (person_id='person:owner' AND (
            (shared_cross_channel AND current_setting('app.scope',true) IN ('public','room','user_private','system'))
            OR (origin='owner_shared' AND owner_person_id='person:owner'
                AND current_setting('app.scope',true)='room'
                AND current_setting('app.trusted_owner_room',true)='true'
                AND EXISTS (SELECT 1 FROM trusted_owner_rooms t
                    WHERE t.enabled AND t.channel=current_setting('app.channel',true)
                      AND t.thread_id=current_setting('app.thread_id',true)))
        ))
    )
    OR scope='user_private' AND current_setting('app.scope',true) IN ('user_private','system')
       AND current_setting('app.private_verified',true)='true'
       AND owner_person_id=NULLIF(current_setting('app.person_id',true),'')
    OR scope='system' AND current_setting('app.scope',true)='system'
       AND current_setting('app.private_verified',true)='true'
       AND owner_person_id='person:owner' AND current_setting('app.person_id',true)='person:owner'
)$gate$;
    shared_gate text := $shared$(
    current_setting('app.cross_channel_mode',true)='shared_all' AND (
        (scope='user_private'
         AND current_setting('app.scope',true)='room'
         AND current_setting('app.channel',true)='qq'
         AND lower(current_setting('app.thread_id',true)) LIKE '%:group:%')
        OR (scope='room'
            AND channel IN ('qq','live','comment')
            AND current_setting('app.private_verified',true)='true'
            AND current_setting('app.scope',true) IN ('user_private','system'))
    )
)$shared$;
BEGIN
    EXECUTE 'DROP POLICY IF EXISTS cog_experience_shared_all_select ON cog_experience';
    EXECUTE 'CREATE POLICY cog_experience_shared_all_select ON cog_experience FOR SELECT TO companion_shared_all USING (' || base_gate || ' OR ' || shared_gate || ')';
    EXECUTE 'DROP POLICY IF EXISTS core_memory_shared_all_select ON core_memory_index';
    EXECUTE 'CREATE POLICY core_memory_shared_all_select ON core_memory_index FOR SELECT TO companion_shared_all USING (
        status=''active'' AND valid_from<=rmf_now() AND (valid_until IS NULL OR valid_until>rmf_now()) AND (' || base_gate || ' OR ' || shared_gate || '))';
END $$;
