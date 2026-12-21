-- 仅存摘要和两端身份快照。写事务共用影子锁，任一账号只参与一个未过期挑战。
CREATE TABLE person_bind_challenge (
    digest text PRIMARY KEY CHECK (digest ~ '^[0-9a-f]{64}$'),
    a_channel text NOT NULL,
    a_uid text NOT NULL,
    b_channel text NOT NULL,
    b_uid text NOT NULL,
    expires_at timestamptz NOT NULL,
    failures integer NOT NULL CHECK (failures BETWEEN 0 AND 3),
    snapshot jsonb NOT NULL,
    CHECK (a_channel <> b_channel),
    FOREIGN KEY (a_channel,a_uid) REFERENCES person_channel_identity(channel,external_user_id),
    FOREIGN KEY (b_channel,b_uid) REFERENCES person_channel_identity(channel,external_user_id)
);
-- 已作废的码仍用于重复曝光脱敏，释放账号以便立即重新发起。
CREATE UNIQUE INDEX person_bind_initiator ON person_bind_challenge(a_channel,a_uid) WHERE failures<3;
CREATE UNIQUE INDEX person_bind_peer ON person_bind_challenge(b_channel,b_uid) WHERE failures<3;
CREATE INDEX person_bind_expiry ON person_bind_challenge(expires_at);
