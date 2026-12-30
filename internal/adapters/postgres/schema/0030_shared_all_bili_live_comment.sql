-- 仅显式共享模式下的非空直播间、评论线程可以读取私聊记忆。
DO $$
DECLARE
    gate text := $gate$(
        current_setting('app.cross_channel_mode',true)='shared_all'
        AND current_setting('app.scope',true)='room'
        AND current_setting('app.channel',true) IN ('live','comment')
        AND NULLIF(current_setting('app.thread_id',true),'') IS NOT NULL
        AND scope='user_private' AND status='active'
        AND valid_from<=rmf_now() AND (valid_until IS NULL OR valid_until>rmf_now())
    )$gate$;
BEGIN
    EXECUTE 'CREATE POLICY experience_shared_bili_room ON cog_experience FOR SELECT TO companion_shared_all USING ' || gate;
    EXECUTE 'CREATE POLICY core_shared_bili_room ON core_memory_index FOR SELECT TO companion_shared_all USING ' || gate;
END $$;
