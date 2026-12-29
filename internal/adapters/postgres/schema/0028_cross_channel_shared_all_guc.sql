CREATE POLICY core_memory_index_shared_all ON core_memory_index AS PERMISSIVE FOR SELECT TO companion_app
USING (
 status='active' AND valid_from<=rmf_now() AND (valid_until IS NULL OR valid_until>rmf_now())
 AND current_setting('app.cross_channel_mode',true)='shared_all' AND (
 (scope='user_private' AND current_setting('app.scope',true)='room'
  AND current_setting('app.channel',true)='qq' AND lower(current_setting('app.thread_id',true)) LIKE '%:group:%')
 OR (scope='room' AND channel IN ('qq','live','comment')
  AND current_setting('app.private_verified',true)='true'
  AND current_setting('app.scope',true) IN ('user_private','system'))
)
);

CREATE POLICY cog_experience_shared_all ON cog_experience AS PERMISSIVE FOR SELECT TO companion_app
USING (
 status='active' AND valid_from<=rmf_now() AND (valid_until IS NULL OR valid_until>rmf_now())
 AND current_setting('app.cross_channel_mode',true)='shared_all' AND (
 (scope='user_private' AND current_setting('app.scope',true)='room'
  AND current_setting('app.channel',true)='qq' AND lower(current_setting('app.thread_id',true)) LIKE '%:group:%')
 OR (scope='room' AND channel IN ('qq','live','comment')
  AND current_setting('app.private_verified',true)='true'
  AND current_setting('app.scope',true) IN ('user_private','system'))
)
);
