-- 自主经历沿用原始账号外键和全局事件序号。
ALTER TABLE cog_experience
    DROP CONSTRAINT cog_experience_scope_check,
    ADD CONSTRAINT cog_experience_scope_check CHECK (
        scope IN ('public','room','user_private','system')
        OR (scope='self' AND owner_person_id='' AND channel='' AND thread_id='')
    ),
    ADD COLUMN modality text NOT NULL DEFAULT 'dialogue'
        CHECK (modality IN ('dialogue','media_watch','sandbox_play','local_compute','self_reflect')),
    ADD COLUMN topic_key text NOT NULL DEFAULT '',
    ADD COLUMN shared_at timestamptz;

-- 0015 的全量索引也必须排除冷原件。保留原索引名供公域检索，跨域检索使用 0022。
DROP INDEX cog_exp_embedding_hnsw;
CREATE INDEX cog_exp_embedding_hnsw ON cog_experience USING hnsw (embedding vector_cosine_ops)
    WHERE status='active' AND storage_tier='hot' AND embedding IS NOT NULL AND scope='public';

CREATE POLICY growth_self_read ON cog_experience FOR SELECT TO companion_app USING (
    scope='self' AND owner_person_id='' AND person_id='person:owner'
    AND EXISTS (
        SELECT 1 FROM person_channel_identity i
        WHERE i.channel=cog_experience.original_channel AND i.external_user_id=cog_experience.external_user_id
        AND i.person_id=cog_experience.person_id AND i.version=cog_experience.binding_version AND i.allow_private_channel
    )
    AND current_setting('app.scope',true)='system'
    AND current_setting('app.person_id',true)='person:owner'
    AND current_setting('app.private_verified',true)='true'
);

-- 0022 的宽松策略通过限制性策略收紧，后台写事务不切换到 companion_app。
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['growth_extraction_jobs','growth_consolidation_leases',
        'persona_ledger','persona_snapshots','persona_tombstones','episode_access_stats','episodic_rollups']
    LOOP
        EXECUTE format(
            'CREATE POLICY growth_self_guard ON %I AS RESTRICTIVE FOR SELECT TO companion_app USING (
                current_user <> ''companion_app'' OR scope <> ''self'' OR (
                    current_setting(''app.scope'',true)=''system''
                    AND current_setting(''app.person_id'',true)=''person:owner''
                    AND current_setting(''app.private_verified'',true)=''true''
                ))', t);
    END LOOP;
END $$;

CREATE POLICY growth_stats_guard ON episode_access_stats AS RESTRICTIVE FOR SELECT TO companion_app USING (
    current_user <> 'companion_app' OR EXISTS (
        SELECT 1 FROM cog_experience e JOIN person_channel_identity i
        ON i.channel=e.original_channel AND i.external_user_id=e.external_user_id
        WHERE e.id=episode_access_stats.experience_id AND e.status='active'
        AND (e.scope,e.owner_person_id,e.channel,e.thread_id) =
            (episode_access_stats.scope,episode_access_stats.owner_person_id,episode_access_stats.channel,episode_access_stats.thread_id)
        AND i.person_id=e.person_id AND i.version=e.binding_version
        AND (e.scope<>'user_private' OR (i.allow_private_channel AND i.person_id=e.owner_person_id))
    )
);

-- 汇总只要有一条证据已失效，整条就不可读。主体重绑时清除旧分区的访问历史。
CREATE POLICY growth_rollup_guard ON episodic_rollups AS RESTRICTIVE FOR SELECT TO companion_app USING (
    current_user <> 'companion_app' OR scope <> 'user_private' OR (
        cardinality(source_experience_ids)>0 AND NOT EXISTS (
            SELECT 1 FROM unnest(source_experience_ids) AS src(eid)
            WHERE NOT EXISTS (
                SELECT 1 FROM cog_experience e JOIN person_channel_identity i
                ON i.channel=e.original_channel AND i.external_user_id=e.external_user_id
                WHERE e.id=src.eid AND e.status='active' AND e.scope='user_private'
                AND e.owner_person_id=episodic_rollups.owner_person_id
                AND e.person_id=e.owner_person_id AND i.person_id=e.person_id
                AND i.version=e.binding_version AND i.allow_private_channel
            )
        )
    )
);

CREATE INDEX growth_rollup_sources ON episodic_rollups USING gin(source_experience_ids);

CREATE FUNCTION growth_invalidate_memory() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM episodic_rollups WHERE source_experience_ids @> ARRAY[OLD.id];
    IF NEW.status<>'active' OR NEW.owner_person_id<>OLD.owner_person_id
       OR NEW.person_id<>OLD.person_id OR NEW.scope<>OLD.scope
       OR NEW.channel<>OLD.channel OR NEW.thread_id<>OLD.thread_id THEN
        DELETE FROM episode_access_stats WHERE experience_id=OLD.id;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER growth_invalidate_memory
AFTER UPDATE OF status,owner_person_id,person_id,scope,channel,thread_id,body ON cog_experience
FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status OR OLD.body IS DISTINCT FROM NEW.body
    OR OLD.owner_person_id IS DISTINCT FROM NEW.owner_person_id OR OLD.person_id IS DISTINCT FROM NEW.person_id
    OR OLD.scope IS DISTINCT FROM NEW.scope OR OLD.channel IS DISTINCT FROM NEW.channel
    OR OLD.thread_id IS DISTINCT FROM NEW.thread_id)
EXECUTE FUNCTION growth_invalidate_memory();
