-- 仅补充普通 QQ 私聊在 shared_all 下读取房间与本人 user_private 记忆的权限，
-- 不授予他人私密、system/self 或任何写入能力；companion_app 与 0001..0028 保持零修改。
DO $$
DECLARE
    gate text := $gate$(
        current_setting('app.cross_channel_mode',true)='shared_all'
        AND current_setting('app.scope',true)='room'
        AND current_setting('app.channel',true)='qq'
        AND current_setting('app.is_private',true)='true'
        AND NULLIF(current_setting('app.thread_id',true),'') IS NOT NULL
        AND lower(current_setting('app.thread_id',true)) NOT LIKE '%:group:%'
        AND (
            (scope='room' AND channel IN ('qq','live','comment'))
            OR (scope='user_private'
                AND owner_person_id = NULLIF(current_setting('app.shared_dm_person_id',true),'')
                AND owner_person_id <> 'person:owner')
        )
    )$gate$;
BEGIN
    EXECUTE 'DROP POLICY IF EXISTS experience_shared_qq_dm ON cog_experience';
    EXECUTE 'CREATE POLICY experience_shared_qq_dm ON cog_experience FOR SELECT TO companion_shared_all USING ' || gate;
    EXECUTE 'DROP POLICY IF EXISTS core_shared_qq_dm ON core_memory_index';
    EXECUTE 'CREATE POLICY core_shared_qq_dm ON core_memory_index FOR SELECT TO companion_shared_all USING (
        status=''active'' AND valid_from<=rmf_now() AND (valid_until IS NULL OR valid_until>rmf_now()) AND ' || gate || ')';
END $$;
