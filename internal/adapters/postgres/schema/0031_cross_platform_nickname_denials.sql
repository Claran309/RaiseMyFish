-- 只保存主动否认者的账号与当时的公开昵称，不落聊天正文或推测的对方账号。
CREATE TABLE cross_platform_nickname_denials (
    channel text NOT NULL CHECK (channel IN ('qq','comment','live')),
    actor_id text NOT NULL CHECK (actor_id <> ''),
    nickname text NOT NULL CHECK (octet_length(nickname) BETWEEN 1 AND 256),
    denied_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (channel, actor_id, nickname)
);
ALTER TABLE cross_platform_nickname_denials ENABLE ROW LEVEL SECURITY;
ALTER TABLE cross_platform_nickname_denials FORCE ROW LEVEL SECURITY;
REVOKE ALL ON cross_platform_nickname_denials FROM PUBLIC, companion_app;

-- 仅表所有者可在当前事务内按单个账号读取或追加，未设置上下文时默认不可见。
CREATE POLICY nickname_read ON cross_platform_nickname_denials FOR SELECT TO CURRENT_USER
    USING (channel = nullif(current_setting('app.nickname_channel', true), '')
       AND actor_id = nullif(current_setting('app.nickname_actor', true), ''));
CREATE POLICY nickname_deny ON cross_platform_nickname_denials FOR INSERT TO CURRENT_USER
    WITH CHECK (channel = nullif(current_setting('app.nickname_channel', true), '')
       AND actor_id = nullif(current_setting('app.nickname_actor', true), ''));

CREATE INDEX event_log_public_nickname_idx ON event_log (actor_name, channel)
    WHERE scope = 'public' AND kind = 'message' AND actor_id <> '' AND octet_length(actor_name) BETWEEN 1 AND 256;
