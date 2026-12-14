CREATE TABLE cog_consolidation_cursor (
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    owner_person_id text NOT NULL,
    thread_id text NOT NULL,
    channel text NOT NULL,
    l2_watermark_seq bigint NOT NULL DEFAULT 0 CHECK (l2_watermark_seq >= 0),
    l3_watermark_seq bigint NOT NULL DEFAULT 0 CHECK (l3_watermark_seq >= 0),
    l2_version bigint NOT NULL DEFAULT 1 CHECK (l2_version > 0),
    l3_version bigint NOT NULL DEFAULT 1 CHECK (l3_version > 0),
    l2_last_run_at timestamptz,
    l3_last_run_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (scope, owner_person_id, thread_id, channel)
);

CREATE TABLE cog_consolidation_run (
    run_id text NOT NULL CHECK (run_id ~ '^[A-Za-z0-9:._-]{1,128}$'),
    attempt_id text NOT NULL CHECK (attempt_id ~ '^[A-Za-z0-9:._-]{1,128}$'),
    job_id text NOT NULL CHECK (job_id ~ '^[A-Za-z0-9:._-]{1,128}$'),
    job_generation bigint NOT NULL CHECK (job_generation > 0),
    level text NOT NULL CHECK (level IN ('l2','l3')),
    trigger_kind text NOT NULL CHECK (trigger_kind IN ('experience','state','intent')),
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    owner_person_id text NOT NULL,
    thread_id text NOT NULL,
    channel text NOT NULL,
    from_seq bigint NOT NULL CHECK (from_seq >= 0),
    to_seq bigint NOT NULL CHECK (to_seq >= from_seq),
    cursor_version_before bigint NOT NULL CHECK (cursor_version_before > 0),
    status text NOT NULL CHECK (status IN ('committed','noop','rejected','conflict','budget_blocked','failed')),
    error_code text NOT NULL DEFAULT '' CHECK (error_code ~ '^[a-z0-9_]{0,64}$'),
    input_evidence_ids text[] NOT NULL DEFAULT '{}' CHECK (array_position(input_evidence_ids,NULL) IS NULL AND
        NOT jsonb_path_exists(to_jsonb(input_evidence_ids), '$[*] ? (!(@ like_regex "^[A-Za-z0-9:._-]{1,128}$"))')),
    applied_ops jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(applied_ops)='array' AND
        NOT jsonb_path_exists(applied_ops, '$[*] ? (@.type() != "object" || !exists(@.target_id) || @.target_id.type() != "string" || !(@.target_id like_regex "^[A-Za-z0-9:._-]{1,128}$") || !exists(@.version) || @.version.type() != "number" || !exists(@.op) || @.op.type() != "string" || !(@.op like_regex "^(upsert|expire|supersede)$") || !exists(@.target_type) || @.target_type.type() != "string" || !(@.target_type like_regex "^(episode|unit)$"))') AND
        NOT jsonb_path_exists(applied_ops, '$[*].keyvalue() ? (!(@.key like_regex "^(target_id|target_type|version|op)$"))')),
    prompt_tokens bigint NOT NULL DEFAULT 0 CHECK (prompt_tokens >= 0),
    completion_tokens bigint NOT NULL DEFAULT 0 CHECK (completion_tokens >= 0),
    estimated_cost_micros bigint NOT NULL DEFAULT 0 CHECK (estimated_cost_micros >= 0),
    duration_ms bigint NOT NULL DEFAULT 0 CHECK (duration_ms >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (run_id, attempt_id)
);
CREATE UNIQUE INDEX cog_consolidation_run_success_uq ON cog_consolidation_run(run_id) WHERE status IN ('committed','noop');

CREATE TABLE cog_privacy_dependency (
    is_unit boolean NOT NULL,
    target_id text NOT NULL,
    experience_id text NOT NULL REFERENCES cog_experience(id),
    PRIMARY KEY (is_unit, target_id, experience_id)
);
CREATE INDEX cog_privacy_reverse ON cog_privacy_dependency(experience_id, is_unit, target_id);

CREATE TABLE cog_budget_ledger (
    window_kind text NOT NULL CHECK (window_kind IN ('hourly','daily')),
    window_key text NOT NULL,
    hard_limit_tokens bigint NOT NULL DEFAULT 0 CHECK (hard_limit_tokens >= 0),
    hard_limit_cost_micros bigint NOT NULL DEFAULT 0 CHECK (hard_limit_cost_micros >= 0),
    used_tokens bigint NOT NULL DEFAULT 0 CHECK (used_tokens >= 0),
    reserved_tokens bigint NOT NULL DEFAULT 0 CHECK (reserved_tokens >= 0),
    used_cost_micros bigint NOT NULL DEFAULT 0 CHECK (used_cost_micros >= 0),
    reserved_cost_micros bigint NOT NULL DEFAULT 0 CHECK (reserved_cost_micros >= 0),
    call_count bigint NOT NULL DEFAULT 0 CHECK (call_count >= 0),
    failed_call_count bigint NOT NULL DEFAULT 0 CHECK (failed_call_count >= 0),
    unknown_call_count bigint NOT NULL DEFAULT 0 CHECK (unknown_call_count >= 0),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (window_kind, window_key)
);

CREATE TABLE cog_budget_reservation (
    reservation_id text NOT NULL CHECK (reservation_id ~ '^[A-Za-z0-9:._-]{1,128}$') PRIMARY KEY,
    run_id text NOT NULL CHECK (run_id ~ '^[A-Za-z0-9:._-]{1,128}$'),
    attempt_id text NOT NULL CHECK (attempt_id ~ '^[A-Za-z0-9:._-]{1,128}$'),
    hourly_window_key text NOT NULL,
    daily_window_key text NOT NULL,
    state text NOT NULL CHECK (state IN ('reserved','in_flight','settled','released','unknown_settled')),
    est_tokens bigint NOT NULL DEFAULT 0 CHECK (est_tokens >= 0),
    est_cost_micros bigint NOT NULL DEFAULT 0 CHECK (est_cost_micros >= 0),
    actual_tokens bigint NOT NULL DEFAULT 0 CHECK (actual_tokens >= 0),
    actual_cost_micros bigint NOT NULL DEFAULT 0 CHECK (actual_cost_micros >= 0),
    reconciled boolean NOT NULL DEFAULT false,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (run_id, attempt_id)
);
CREATE INDEX cog_budget_expiry ON cog_budget_reservation(state, expires_at);
