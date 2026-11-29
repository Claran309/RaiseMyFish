CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TABLE thread (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    channel TEXT NOT NULL,
    room_id TEXT NOT NULL DEFAULT '',
    peer_id TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    private BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_thread_channel_updated ON thread(channel, updated_at DESC);

CREATE TABLE event_log (
    id TEXT PRIMARY KEY,
    seq BIGINT GENERATED ALWAYS AS IDENTITY UNIQUE,
    dedupe_key TEXT NOT NULL UNIQUE,
    source TEXT NOT NULL DEFAULT '',
    channel TEXT NOT NULL,
    thread_id TEXT NOT NULL,
    actor_id TEXT NOT NULL DEFAULT '',
    actor_name TEXT NOT NULL DEFAULT '',
    addressee_id TEXT NOT NULL DEFAULT '',
    reply_to TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL,
    text TEXT NOT NULL DEFAULT '',
    scope TEXT NOT NULL DEFAULT 'public',
    salience DOUBLE PRECISION NOT NULL DEFAULT 0,
    tags TEXT[] NOT NULL DEFAULT '{}',
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    occurred_at TIMESTAMPTZ NOT NULL,
    received_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_event_thread_seq ON event_log(thread_id, seq);
CREATE INDEX idx_event_channel_time ON event_log(channel, received_at DESC);
CREATE INDEX idx_event_actor_time ON event_log(actor_id, received_at DESC);
CREATE INDEX idx_event_kind_time ON event_log(kind, received_at DESC);

CREATE TABLE room_scene (
    thread_id TEXT PRIMARY KEY REFERENCES thread(id) ON DELETE CASCADE,
    version BIGINT NOT NULL,
    last_seq BIGINT NOT NULL DEFAULT 0,
    as_of TIMESTAMPTZ NOT NULL,
    state JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_room_scene_updated ON room_scene(updated_at DESC);

CREATE TABLE participant (
    thread_id TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    first_seen_at TIMESTAMPTZ NOT NULL,
    last_seen_at TIMESTAMPTZ NOT NULL,
    message_count INT NOT NULL DEFAULT 0,
    PRIMARY KEY (thread_id, actor_id)
);
CREATE INDEX idx_participant_recent ON participant(thread_id, last_seen_at DESC);

CREATE TABLE alias_binding (
    id TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    alias TEXT NOT NULL,
    scope TEXT NOT NULL,
    source TEXT NOT NULL,
    source_event_id TEXT NOT NULL,
    status TEXT NOT NULL,
    effective_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    superseded_by TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_alias_owner ON alias_binding(thread_id, owner_id, effective_at DESC);
CREATE UNIQUE INDEX uq_alias_one_active ON alias_binding(thread_id, owner_id) WHERE status = 'active';

CREATE TABLE boundary (
    id TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    text TEXT NOT NULL,
    source_event_id TEXT NOT NULL,
    status TEXT NOT NULL,
    effective_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ
);
CREATE INDEX idx_boundary_owner ON boundary(thread_id, owner_id, status);

CREATE TABLE commitment (
    id TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    recipient_id TEXT NOT NULL DEFAULT '',
    text TEXT NOT NULL,
    due_at TIMESTAMPTZ,
    status TEXT NOT NULL,
    source_event_id TEXT NOT NULL,
    fulfilled_by_action TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_commitment_open ON commitment(thread_id, status, due_at);

CREATE TABLE relationship (
    thread_id TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    familiarity DOUBLE PRECISION NOT NULL DEFAULT 0,
    trust DOUBLE PRECISION NOT NULL DEFAULT 0,
    affinity DOUBLE PRECISION NOT NULL DEFAULT 0,
    tension DOUBLE PRECISION NOT NULL DEFAULT 0,
    interaction_count BIGINT NOT NULL DEFAULT 0,
    last_interaction TIMESTAMPTZ,
    summary TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (thread_id, actor_id)
);

CREATE TABLE viewer_profile (
    scope TEXT NOT NULL,
    thread_id TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    stable_facts TEXT[] NOT NULL DEFAULT '{}',
    recent_topics TEXT[] NOT NULL DEFAULT '{}',
    confidence DOUBLE PRECISION NOT NULL DEFAULT 0.5,
    source_event_ids TEXT[] NOT NULL DEFAULT '{}',
    updated_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (scope, thread_id, owner_id)
);
CREATE INDEX idx_viewer_profile_owner ON viewer_profile(owner_id, updated_at DESC);

CREATE TABLE social_observation (
    id TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL,
    topic TEXT NOT NULL,
    entity_id TEXT NOT NULL,
    entity_name TEXT NOT NULL DEFAULT '',
    stance TEXT NOT NULL,
    summary TEXT NOT NULL,
    confidence DOUBLE PRECISION NOT NULL,
    sample_count INT NOT NULL,
    window_start TIMESTAMPTZ NOT NULL,
    window_end TIMESTAMPTZ NOT NULL,
    source_event_ids TEXT[] NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_social_entity_window ON social_observation(thread_id, entity_id, window_end DESC);

CREATE TABLE perception_observation (
    id TEXT PRIMARY KEY,
    source TEXT NOT NULL,
    modality TEXT NOT NULL,
    stream_id TEXT NOT NULL DEFAULT '',
    thread_id TEXT NOT NULL,
    start_at TIMESTAMPTZ NOT NULL,
    end_at TIMESTAMPTZ NOT NULL,
    summary TEXT NOT NULL,
    entities TEXT[] NOT NULL DEFAULT '{}',
    ocr_text TEXT NOT NULL DEFAULT '',
    asr_text TEXT NOT NULL DEFAULT '',
    confidence DOUBLE PRECISION NOT NULL,
    salience DOUBLE PRECISION NOT NULL,
    media_ref TEXT NOT NULL DEFAULT '',
    scope TEXT NOT NULL DEFAULT 'room',
    owner_id TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_perception_thread_time ON perception_observation(thread_id, end_at DESC);

CREATE TABLE presence_interval (
    id BIGSERIAL PRIMARY KEY,
    online BOOLEAN NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    last_seen_at TIMESTAMPTZ NOT NULL,
    ended_at TIMESTAMPTZ,
    reason_code TEXT NOT NULL DEFAULT '',
    reason_text TEXT NOT NULL DEFAULT '',
    public_text TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT '',
    confidence DOUBLE PRECISION NOT NULL DEFAULT 0,
    actor TEXT NOT NULL DEFAULT '',
    public_updated_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_presence_started ON presence_interval(started_at DESC);
CREATE INDEX idx_presence_open ON presence_interval(ended_at) WHERE ended_at IS NULL;

CREATE TABLE self_state (
    id TEXT PRIMARY KEY DEFAULT 'self',
    energy DOUBLE PRECISION NOT NULL,
    mood DOUBLE PRECISION NOT NULL,
    arousal DOUBLE PRECISION NOT NULL,
    social_battery DOUBLE PRECISION NOT NULL,
    engagement DOUBLE PRECISION NOT NULL,
    stress DOUBLE PRECISION NOT NULL,
    boredom DOUBLE PRECISION NOT NULL,
    version BIGINT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
INSERT INTO self_state(id, energy, mood, arousal, social_battery, engagement, stress, boredom, version, updated_at)
VALUES ('self', 0.7, 0.6, 0.4, 0.7, 0.5, 0.2, 0.3, 0, now())
ON CONFLICT (id) DO NOTHING;

CREATE TABLE self_narrative (
    id TEXT PRIMARY KEY,
    period_kind TEXT NOT NULL,
    period_start TIMESTAMPTZ NOT NULL,
    period_end TIMESTAMPTZ NOT NULL,
    text TEXT NOT NULL,
    source_event_ids TEXT[] NOT NULL DEFAULT '{}',
    source_action_ids TEXT[] NOT NULL DEFAULT '{}',
    version BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_narrative_latest ON self_narrative(period_kind, created_at DESC);

CREATE TABLE self_growth_log (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    candidate TEXT NOT NULL,
    evidence TEXT[] NOT NULL DEFAULT '{}',
    gate TEXT NOT NULL,
    status TEXT NOT NULL,
    approved_by TEXT NOT NULL DEFAULT '',
    decision_reason TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    decided_at TIMESTAMPTZ
);

CREATE TABLE memory_item (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    scope TEXT NOT NULL,
    owner_id TEXT NOT NULL DEFAULT '',
    thread_id TEXT NOT NULL DEFAULT '',
    content TEXT NOT NULL,
    content_hash TEXT NOT NULL DEFAULT '',
    embedding vector(1024),
    embedding_model TEXT NOT NULL DEFAULT '',
    authority TEXT NOT NULL,
    importance DOUBLE PRECISION NOT NULL,
    confidence DOUBLE PRECISION NOT NULL,
    strength DOUBLE PRECISION NOT NULL,
    valid_from TIMESTAMPTZ NOT NULL,
    valid_to TIMESTAMPTZ,
    status TEXT NOT NULL,
    source_event_ids TEXT[] NOT NULL DEFAULT '{}',
    access_count BIGINT NOT NULL DEFAULT 0,
    last_accessed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_memory_filter ON memory_item(scope, status, kind, owner_id, thread_id);
CREATE INDEX idx_memory_content_trgm ON memory_item USING gin (content gin_trgm_ops);
CREATE INDEX idx_memory_content_fts ON memory_item USING gin (to_tsvector('simple', content));
CREATE INDEX idx_memory_embedding_hnsw ON memory_item USING hnsw (embedding vector_cosine_ops)
    WHERE embedding IS NOT NULL;

CREATE TABLE memory_summary (
    id TEXT PRIMARY KEY,
    resolution TEXT NOT NULL,
    scope TEXT NOT NULL,
    owner_id TEXT NOT NULL DEFAULT '',
    thread_id TEXT NOT NULL DEFAULT '',
    text TEXT NOT NULL,
    source_ids TEXT[] NOT NULL DEFAULT '{}',
    from_at TIMESTAMPTZ NOT NULL,
    to_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_summary_latest ON memory_summary(thread_id, resolution, created_at DESC);

CREATE TABLE memory_link (
    id TEXT PRIMARY KEY,
    from_id TEXT NOT NULL,
    to_id TEXT NOT NULL,
    relation TEXT NOT NULL,
    weight DOUBLE PRECISION NOT NULL DEFAULT 1
);
CREATE INDEX idx_memory_link_from ON memory_link(from_id);

CREATE TABLE memory_evidence (
    id TEXT PRIMARY KEY,
    memory_id TEXT NOT NULL,
    event_id TEXT NOT NULL DEFAULT '',
    quote TEXT NOT NULL DEFAULT '',
    method TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_memory_evidence_memory ON memory_evidence(memory_id);

CREATE TABLE memory_extract_cursor (
    id TEXT PRIMARY KEY,
    last_seq BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL
);
INSERT INTO memory_extract_cursor(id,last_seq,updated_at)
VALUES ('events',0,now()) ON CONFLICT (id) DO NOTHING;

CREATE TABLE legacy_import_record (
    id TEXT PRIMARY KEY,
    source_table TEXT NOT NULL,
    source_id TEXT NOT NULL,
    target_type TEXT NOT NULL,
    target_id TEXT NOT NULL,
    status TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    original_confidence DOUBLE PRECISION NOT NULL DEFAULT 0,
    imported_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_legacy_import_status ON legacy_import_record(status, imported_at DESC);

CREATE TABLE reply_opportunity (
    id TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL,
    channel TEXT NOT NULL,
    addressee_id TEXT NOT NULL DEFAULT '',
    addressee_name TEXT NOT NULL DEFAULT '',
    topic TEXT NOT NULL DEFAULT '',
    salience DOUBLE PRECISION NOT NULL,
    deadline TIMESTAMPTZ NOT NULL,
    mode TEXT NOT NULL,
    status TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    merge_reason TEXT NOT NULL DEFAULT '',
    attempts INT NOT NULL DEFAULT 0,
    next_retry_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_opportunity_open ON reply_opportunity(thread_id, status, created_at);
CREATE INDEX idx_opportunity_retry ON reply_opportunity(status, next_retry_at);

CREATE TABLE reply_opportunity_event (
    opportunity_id TEXT NOT NULL REFERENCES reply_opportunity(id) ON DELETE CASCADE,
    event_id TEXT NOT NULL,
    PRIMARY KEY (opportunity_id, event_id)
);

CREATE TABLE reply_opportunity_trigger (
    opportunity_id TEXT NOT NULL REFERENCES reply_opportunity(id) ON DELETE CASCADE,
    ordinal INT NOT NULL,
    event_id TEXT NOT NULL,
    text TEXT NOT NULL DEFAULT '',
    actor_id TEXT NOT NULL DEFAULT '',
    actor_name TEXT NOT NULL DEFAULT '',
    occurred_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (opportunity_id, ordinal)
);
CREATE INDEX idx_opportunity_trigger_event ON reply_opportunity_trigger(event_id);

CREATE TABLE context_snapshot (
    id TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL,
    event_seq BIGINT NOT NULL,
    scene_version BIGINT NOT NULL,
    snapshot JSONB NOT NULL,
    manifest JSONB NOT NULL,
    rendered TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_context_thread ON context_snapshot(thread_id, created_at DESC);

CREATE TABLE action (
    id TEXT PRIMARY KEY,
    idempotency_key TEXT NOT NULL UNIQUE,
    thread_id TEXT NOT NULL,
    channel TEXT NOT NULL,
    opportunity_id TEXT NOT NULL DEFAULT '',
    actor_id TEXT NOT NULL,
    addressee_id TEXT NOT NULL DEFAULT '',
    reply_to_event_id TEXT NOT NULL DEFAULT '',
    text TEXT NOT NULL,
    mode TEXT NOT NULL,
    status TEXT NOT NULL,
    context_snapshot_id TEXT NOT NULL DEFAULT '',
    risk TEXT NOT NULL DEFAULT '',
    policy_code TEXT NOT NULL DEFAULT '',
    policy_reason TEXT NOT NULL DEFAULT '',
    failure_code TEXT NOT NULL DEFAULT '',
    attempts INT NOT NULL DEFAULT 0,
    next_retry_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    evidence_event_ids TEXT[] NOT NULL DEFAULT '{}',
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    committed_at TIMESTAMPTZ,
    sent_at TIMESTAMPTZ,
    acked_at TIMESTAMPTZ
);
CREATE INDEX idx_action_status ON action(status, created_at);
CREATE INDEX idx_action_retry ON action(status, next_retry_at);
CREATE INDEX idx_action_thread ON action(thread_id, created_at DESC);

CREATE TABLE delivery_attempt (
    id TEXT PRIMARY KEY,
    action_id TEXT NOT NULL,
    number INT NOT NULL,
    status TEXT NOT NULL,
    channel TEXT NOT NULL,
    request_hash TEXT NOT NULL DEFAULT '',
    platform_msg_id TEXT NOT NULL DEFAULT '',
    error_code TEXT NOT NULL DEFAULT '',
    started_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ
);
CREATE INDEX idx_attempt_action ON delivery_attempt(action_id, number);

CREATE TABLE receipt (
    action_id TEXT PRIMARY KEY,
    platform_msg_id TEXT NOT NULL,
    verified BOOLEAN NOT NULL,
    evidence TEXT NOT NULL DEFAULT '',
    received_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE operator_message (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    question TEXT NOT NULL DEFAULT '',
    answer TEXT NOT NULL DEFAULT '',
    internal_fact TEXT NOT NULL DEFAULT '',
    public_text TEXT NOT NULL DEFAULT '',
    sensitivity TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    actor TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_operator_message_time ON operator_message(created_at DESC);

CREATE TABLE approval (
    id TEXT PRIMARY KEY,
    action_id TEXT NOT NULL,
    status TEXT NOT NULL,
    requested_at TIMESTAMPTZ NOT NULL,
    decided_at TIMESTAMPTZ,
    decided_by TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_approval_status ON approval(status, requested_at);

CREATE TABLE audit_log (
    id TEXT PRIMARY KEY,
    actor TEXT NOT NULL,
    action TEXT NOT NULL,
    subject TEXT NOT NULL,
    decision TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '',
    at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_audit_time ON audit_log(at DESC);

CREATE TABLE llm_usage (
    id BIGSERIAL PRIMARY KEY,
    trace_id TEXT NOT NULL DEFAULT '',
    context_id TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    purpose TEXT NOT NULL DEFAULT '',
    prompt_tokens INT NOT NULL DEFAULT 0,
    completion_tokens INT NOT NULL DEFAULT 0,
    latency_ms INT NOT NULL DEFAULT 0,
    ok BOOLEAN NOT NULL DEFAULT TRUE,
    error_code TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_llm_usage_time ON llm_usage(created_at DESC);

CREATE TABLE job (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL,
    attempts INT NOT NULL DEFAULT 0,
    run_at TIMESTAMPTZ NOT NULL,
    lease_owner TEXT NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_job_ready ON job(status, run_at);

CREATE TABLE dead_letter (
    id TEXT PRIMARY KEY,
    source TEXT NOT NULL,
    subject_id TEXT NOT NULL,
    stage TEXT NOT NULL,
    error_code TEXT NOT NULL,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL,
    replayed_at TIMESTAMPTZ
);

CREATE TABLE event_error (
    id TEXT PRIMARY KEY,
    event_id TEXT NOT NULL DEFAULT '',
    stage TEXT NOT NULL,
    error_code TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_event_error_event ON event_error(event_id, created_at DESC);

CREATE TABLE stream_session (
    id TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    ended_at TIMESTAMPTZ,
    source_event_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_stream_session_time ON stream_session(thread_id, started_at DESC);

CREATE TABLE account (
    id TEXT PRIMARY KEY,
    platform TEXT NOT NULL,
    mid TEXT NOT NULL DEFAULT '',
    display_name TEXT NOT NULL DEFAULT '',
    credential_ref TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    health_note TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL
);
