-- 旧对话仍按正常等级进入；原始审计数据不进入 event_log。
CREATE TABLE event_metadata (
    event_id text PRIMARY KEY REFERENCES event_log(id) ON DELETE CASCADE,
    domain text NOT NULL CHECK (domain IN ('conversation','account','system','environment')),
    severity integer NOT NULL CHECK (severity BETWEEN 1 AND 3),
    coalesce_key text NOT NULL,
    window_seconds integer NOT NULL,
    after_seconds integer NOT NULL,
    delta bigint NOT NULL,
    public_summary text NOT NULL
);
REVOKE ALL ON event_metadata FROM PUBLIC, companion_app;

CREATE TABLE event_outbox (
    id              text PRIMARY KEY,
    domain          text NOT NULL CHECK (domain IN ('conversation', 'account', 'system', 'environment')),
    kind            text NOT NULL,
    scope           text NOT NULL CHECK (scope IN ('public', 'room', 'user_private', 'system')),
    channel         text NOT NULL,
    owner_person_id text NOT NULL,
    thread_id       text NOT NULL,
    severity        integer NOT NULL CHECK (severity IN (1, 2, 3)),
    idempotency_key text UNIQUE NOT NULL,
    raw_payload     jsonb NOT NULL DEFAULT '{}'::jsonb,
    public_summary  text NOT NULL DEFAULT '',
    status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'done', 'dead')),
    envelope jsonb NOT NULL,
    fold_key text NOT NULL,
    available_at timestamptz NOT NULL,
    lease_token text,
    reconsider boolean NOT NULL DEFAULT false,
    CHECK (octet_length(id) BETWEEN 1 AND 128),
    CHECK (scope = 'system' OR raw_payload = '{}'::jsonb),
    lease_until     timestamptz,
    occurred_at     timestamptz NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_event_outbox_pending
    ON event_outbox (created_at)
    WHERE status = 'pending';

CREATE TABLE room_cooldown_state (
    channel             text NOT NULL,
    thread_id           text NOT NULL,
    last_spoke timestamptz,
    tokens              double precision NOT NULL DEFAULT 0,
    cooldown_until      timestamptz,
    consecutive_misses  integer NOT NULL DEFAULT 0,
    consecutive_self    integer NOT NULL DEFAULT 0,
    room_seq            bigint NOT NULL DEFAULT 0,
    updated_at          timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (channel, thread_id)
);

CREATE TABLE gate_decision_log (
    id              bigserial PRIMARY KEY,
    created_at      timestamptz NOT NULL DEFAULT now(),
    event_id        text NOT NULL,
    domain          text NOT NULL CHECK (domain IN ('conversation', 'account', 'system', 'environment')),
    scope           text NOT NULL CHECK (scope IN ('public', 'room', 'user_private', 'system')),
    channel         text NOT NULL,
    owner_person_id text NOT NULL,
    thread_id       text NOT NULL,
    gate_stage      text NOT NULL CHECK (gate_stage IN ('rule_hard', 'fast_score', 'strong_review', 'optimistic_drop')),
    decision        text NOT NULL CHECK (decision IN ('speak', 'stay_silent', 'reconsider', 'dm_owner')),
    silence_reason  text,
    utility_score   real,
    cost_usd        numeric(10, 6) DEFAULT 0,
    latency_ms      integer,
    shadow_mode     boolean NOT NULL DEFAULT false,
    meta            jsonb NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX idx_gate_log_audit ON gate_decision_log (scope, channel, created_at DESC);
CREATE INDEX idx_gate_log_reason ON gate_decision_log (silence_reason, created_at DESC) WHERE decision = 'stay_silent';
CREATE INDEX idx_outbox_fold ON event_outbox(fold_key,available_at) WHERE status='pending';
CREATE INDEX idx_outbox_reclaim ON event_outbox(lease_until) WHERE status='processing';

-- 后台表无普通受众读写路径。事务标志只对实际持有表权限的后台角色有效。
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['event_outbox','room_cooldown_state','gate_decision_log'] LOOP
        EXECUTE format('REVOKE ALL ON %I FROM PUBLIC, companion_app', t);
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY backend_only ON %I USING (
            current_user <> ''companion_app'' AND current_setting(''app.system_context'',true) = ''shadow_write''
        )', t);
    END LOOP;
END $$;
REVOKE ALL ON SEQUENCE gate_decision_log_id_seq FROM PUBLIC, companion_app;
