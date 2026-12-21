CREATE TABLE cog_consolidation_trigger_state (
    scope text NOT NULL, owner_person_id text NOT NULL, thread_id text NOT NULL, channel text NOT NULL,
    level text NOT NULL CHECK (level IN ('l2','l3')),
    trigger_kind text NOT NULL CHECK (trigger_kind IN ('experience','state','intent')),
    last_signal_key text NOT NULL DEFAULT '',
    last_triggered_at timestamptz,
    cooldown_until timestamptz,
    consecutive_noops integer NOT NULL DEFAULT 0 CHECK (consecutive_noops >= 0),
    intent_chain_depth integer NOT NULL DEFAULT 0 CHECK (intent_chain_depth >= 0),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (scope,owner_person_id,thread_id,channel,level,trigger_kind)
);

CREATE TABLE cog_experiment_budget (
    phase text PRIMARY KEY CHECK (phase IN ('dev','holdout')),
    hard_limit_cost_micros bigint NOT NULL CHECK (hard_limit_cost_micros >= 0),
    used_cost_micros bigint NOT NULL DEFAULT 0 CHECK (used_cost_micros >= 0),
    reserved_cost_micros bigint NOT NULL DEFAULT 0 CHECK (reserved_cost_micros >= 0),
    used_tokens bigint NOT NULL DEFAULT 0 CHECK (used_tokens >= 0),
    reserved_tokens bigint NOT NULL DEFAULT 0 CHECK (reserved_tokens >= 0),
    call_count bigint NOT NULL DEFAULT 0 CHECK (call_count >= 0),
    failed_call_count bigint NOT NULL DEFAULT 0 CHECK (failed_call_count >= 0),
    unknown_call_count bigint NOT NULL DEFAULT 0 CHECK (unknown_call_count >= 0),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE cog_experiment_reservation (
    reservation_id text PRIMARY KEY CHECK (reservation_id ~ '^[A-Za-z0-9:._-]{1,128}$'),
    phase text NOT NULL REFERENCES cog_experiment_budget(phase),
    purpose text NOT NULL CHECK (purpose IN ('probe','l2_reflect','g0_reply','g1_reply','judge')),
    run_tag text NOT NULL, attempt_id text NOT NULL,
    state text NOT NULL CHECK (state IN ('reserved','in_flight','settled','released','unknown_settled')),
    est_tokens bigint NOT NULL DEFAULT 0 CHECK (est_tokens >= 0),
    est_cost_micros bigint NOT NULL DEFAULT 0 CHECK (est_cost_micros >= 0),
    actual_tokens bigint NOT NULL DEFAULT 0 CHECK (actual_tokens >= 0),
    actual_cost_micros bigint NOT NULL DEFAULT 0 CHECK (actual_cost_micros >= 0),
    reconciled boolean NOT NULL DEFAULT false,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (phase,run_tag,attempt_id)
);
CREATE INDEX cog_experiment_expiry ON cog_experiment_reservation(state,expires_at);
