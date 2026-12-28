-- 只追加派生投影。owner_id 存储规范 person_id，不接受平台账号作为私聊授权。
CREATE TABLE tool_artifacts (
    id text PRIMARY KEY,
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    channel text NOT NULL DEFAULT '',
    thread_id text NOT NULL,
    owner_id text NOT NULL DEFAULT '',
    tool_name text NOT NULL,
    content text NOT NULL,
    byte_size integer NOT NULL CHECK (byte_size >= 0),
    token_est integer NOT NULL CHECK (token_est >= 0),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX tool_artifacts_thread_idx ON tool_artifacts (thread_id, created_at DESC);

REVOKE ALL ON tool_artifacts FROM PUBLIC, companion_app;
GRANT SELECT ON tool_artifacts TO companion_app;
ALTER TABLE tool_artifacts ENABLE ROW LEVEL SECURITY;
ALTER TABLE tool_artifacts FORCE ROW LEVEL SECURITY;
CREATE POLICY tool_artifacts_read ON tool_artifacts FOR SELECT TO companion_app
USING (
    channel = NULLIF(current_setting('app.channel', true), '')
    AND thread_id = NULLIF(current_setting('app.thread_id', true), '')
    AND (
        (scope IN ('public','room')
            AND current_setting('app.scope', true) = 'room'
            AND (owner_id = '' OR owner_id = NULLIF(current_setting('app.person_id', true), '')))
        OR (owner_id = NULLIF(current_setting('app.person_id', true), '')
            AND current_setting('app.private_verified', true) = 'true'
            AND ((scope = 'user_private' AND current_setting('app.scope', true) IN ('user_private','system'))
                OR (scope = 'system' AND current_setting('app.scope', true) = 'system' AND owner_id = 'person:owner')))
    )
);
CREATE POLICY tool_artifacts_write ON tool_artifacts FOR INSERT TO CURRENT_USER
WITH CHECK (current_setting('app.system_context', true) = 'shadow_write');

CREATE TABLE session_compactions (
    id text PRIMARY KEY,
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    channel text NOT NULL DEFAULT '',
    thread_id text NOT NULL,
    owner_id text NOT NULL DEFAULT '',
    start_seq bigint NOT NULL,
    end_seq bigint NOT NULL CHECK (end_seq >= start_seq),
    summary_text text NOT NULL,
    side_constraints_json jsonb NOT NULL DEFAULT '[]'::jsonb,
    source_token_count integer NOT NULL CHECK (source_token_count >= 0),
    compacted_token_count integer NOT NULL CHECK (compacted_token_count >= 0),
    tail_keep_turns integer NOT NULL DEFAULT 14 CHECK (tail_keep_turns BETWEEN 12 AND 16),
    thrash_count integer NOT NULL DEFAULT 0 CHECK (thrash_count >= 0),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX session_compactions_thread_idx ON session_compactions (thread_id, end_seq DESC, created_at DESC);

REVOKE ALL ON session_compactions FROM PUBLIC, companion_app;
GRANT SELECT ON session_compactions TO companion_app;
ALTER TABLE session_compactions ENABLE ROW LEVEL SECURITY;
ALTER TABLE session_compactions FORCE ROW LEVEL SECURITY;
CREATE POLICY session_compactions_read ON session_compactions FOR SELECT TO companion_app
USING (
    channel = NULLIF(current_setting('app.channel', true), '')
    AND thread_id = NULLIF(current_setting('app.thread_id', true), '')
    AND (
        (scope IN ('public','room')
            AND current_setting('app.scope', true) = 'room'
            AND (owner_id = '' OR owner_id = NULLIF(current_setting('app.person_id', true), '')))
        OR (owner_id = NULLIF(current_setting('app.person_id', true), '')
            AND current_setting('app.private_verified', true) = 'true'
            AND ((scope = 'user_private' AND current_setting('app.scope', true) IN ('user_private','system'))
                OR (scope = 'system' AND current_setting('app.scope', true) = 'system' AND owner_id = 'person:owner')))
    )
);
CREATE POLICY session_compactions_write ON session_compactions FOR INSERT TO CURRENT_USER
WITH CHECK (current_setting('app.system_context', true) = 'shadow_write');
