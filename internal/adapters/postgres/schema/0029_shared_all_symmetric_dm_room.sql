-- 仅补充普通 QQ 私聊读取房间的权限，不授予任何私有身份或写入能力。
DO $$
DECLARE
    gate text := $gate$(
        current_setting('app.cross_channel_mode',true)='shared_all'
        AND current_setting('app.scope',true)='room'
        AND current_setting('app.channel',true)='qq'
        AND current_setting('app.is_private',true)='true'
        AND NULLIF(current_setting('app.thread_id',true),'') IS NOT NULL
        AND lower(current_setting('app.thread_id',true)) NOT LIKE '%:group:%'
        AND scope='room' AND channel IN ('qq','live','comment')
    )$gate$;
BEGIN
    EXECUTE 'DROP POLICY IF EXISTS experience_shared_qq_dm ON cog_experience';
    EXECUTE 'CREATE POLICY experience_shared_qq_dm ON cog_experience FOR SELECT TO companion_shared_all USING ' || gate;
    EXECUTE 'DROP POLICY IF EXISTS core_shared_qq_dm ON core_memory_index';
    EXECUTE 'CREATE POLICY core_shared_qq_dm ON core_memory_index FOR SELECT TO companion_shared_all USING (
        status=''active'' AND valid_from<=rmf_now() AND (valid_until IS NULL OR valid_until>rmf_now()) AND ' || gate || ')';
END $$;
