CREATE TABLE person_entity (
    person_id text PRIMARY KEY
);
CREATE TABLE person_channel_identity (
    channel text NOT NULL,
    external_user_id text NOT NULL,
    person_id text NOT NULL REFERENCES person_entity,
    version bigint NOT NULL CHECK (version > 0),
    allow_private_channel boolean NOT NULL DEFAULT false,
    PRIMARY KEY (channel, external_user_id)
);
CREATE TABLE person_identity_merge_log (
    channel text NOT NULL,
    external_user_id text NOT NULL,
    version bigint NOT NULL,
    entry jsonb NOT NULL,
    PRIMARY KEY (channel, external_user_id, version),
    FOREIGN KEY (channel, external_user_id) REFERENCES person_channel_identity
);
CREATE TABLE person_relationship (
    person_id text PRIMARY KEY REFERENCES person_entity,
    version bigint NOT NULL CHECK (version >= 0),
    snapshot jsonb NOT NULL
);

CREATE TABLE cog_experience (
    id text PRIMARY KEY,
    source_event_id text UNIQUE NOT NULL,
    source_seq bigint UNIQUE NOT NULL CHECK (source_seq > 0),
    original_channel text NOT NULL,
    external_user_id text NOT NULL,
    person_id text NOT NULL REFERENCES person_entity,
    binding_version bigint NOT NULL CHECK (binding_version > 0),
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    owner_person_id text NOT NULL,
    thread_id text NOT NULL,
    channel text NOT NULL,
    authenticity text NOT NULL,
    veracity text NOT NULL,
    source_type text NOT NULL,
    status text NOT NULL CHECK (status IN ('active','retracted','redacted')),
    receipt_id text NOT NULL,
    supersedes_id text NOT NULL,
    body text NOT NULL,
    embedding vector(1024) CHECK (embedding IS NULL OR vector_norm(embedding) > 0),
    CHECK (status = 'active' OR (body = '' AND embedding IS NULL)),
    FOREIGN KEY (original_channel, external_user_id) REFERENCES person_channel_identity
);
CREATE INDEX cog_original_account ON cog_experience(original_channel, external_user_id);

CREATE TABLE cog_episode (
    id text PRIMARY KEY,
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    owner_person_id text NOT NULL,
    thread_id text NOT NULL,
    channel text NOT NULL,
    version bigint NOT NULL CHECK (version > 0),
    status text NOT NULL,
    governed boolean NOT NULL DEFAULT false,
    body text NOT NULL,
    summary jsonb,
    CHECK (status = 'active' OR body = '')
);
CREATE TABLE cog_unit (
    id text PRIMARY KEY,
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    owner_person_id text NOT NULL,
    thread_id text NOT NULL,
    channel text NOT NULL,
    version bigint NOT NULL CHECK (version > 0),
    status text NOT NULL,
    governed boolean NOT NULL DEFAULT false,
    body text NOT NULL,
    summary jsonb,
    kind text NOT NULL,
    supersedes_id text NOT NULL,
    valid_from timestamptz NOT NULL,
    valid_until timestamptz,
    embedding vector(1024) CHECK (embedding IS NULL OR vector_norm(embedding) > 0),
    CHECK (valid_until IS NULL OR valid_until > valid_from),
    CHECK (status = 'active' OR embedding IS NULL),
    CHECK (status = 'active' OR body = '')
);
CREATE TABLE cog_evidence_link (
    is_unit boolean NOT NULL,
    target_id text NOT NULL,
    ordinal integer NOT NULL,
    experience_id text NOT NULL REFERENCES cog_experience,
    binding_version bigint NOT NULL,
    PRIMARY KEY (is_unit, target_id, experience_id),
    UNIQUE (is_unit, target_id, ordinal)
);
CREATE INDEX cog_evidence_reverse ON cog_evidence_link(experience_id, is_unit, target_id);
CREATE TABLE cog_redaction_tombstone (
    source_event_id text PRIMARY KEY CHECK (source_event_id ~ '^[A-Za-z0-9:._-]{1,128}$'),
    operator_id text NOT NULL CHECK (operator_id IN ('person:owner','system:governance')),
    operation text NOT NULL,
    reason text NOT NULL,
    applied_at timestamptz NOT NULL,
    CHECK ((operation = 'privacy_delete' AND reason = 'privacy_request')
        OR (operation = 'retract' AND reason = 'correction'))
);
CREATE TABLE cog_shadow_watermark (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    fast_seq bigint NOT NULL DEFAULT 0,
    safe_seq bigint NOT NULL DEFAULT 0,
    CHECK (safe_seq >= 0 AND fast_seq >= safe_seq)
);
