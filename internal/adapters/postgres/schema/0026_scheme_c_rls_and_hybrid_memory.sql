-- 原向量由写端归一化。生成列同步处理历史行、补向量、撤权和擦除。
ALTER TABLE cog_experience
    ADD COLUMN embedding_half halfvec(1024) GENERATED ALWAYS AS (embedding::halfvec(1024)) STORED,
    ADD COLUMN lex_tsv tsvector,
    ADD COLUMN valid_from timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN valid_until timestamptz,
    ADD COLUMN origin text NOT NULL DEFAULT 'user_told' CHECK (origin IN
        ('user_told','group_overheard','owner_shared','web_lookup','agent_world_experience','micro_extract')),
    ADD COLUMN shared_cross_channel boolean NOT NULL DEFAULT false,
    ADD CHECK (status='active' OR lex_tsv IS NULL);
CREATE INDEX cog_exp_half_hot ON cog_experience USING hnsw (embedding_half halfvec_cosine_ops)
    WHERE status='active' AND storage_tier='hot' AND embedding_half IS NOT NULL;
CREATE INDEX cog_exp_lex ON cog_experience USING gin (lex_tsv) WHERE status='active';

CREATE TABLE trusted_owner_rooms (
    channel text NOT NULL CHECK (channel='qq'),
    thread_id text NOT NULL CHECK (lower(thread_id) LIKE '%:group:%'),
    enabled boolean NOT NULL DEFAULT true,
    added_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (channel,thread_id)
);

CREATE TABLE core_memory_index (
    id text PRIMARY KEY,
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    channel text NOT NULL DEFAULT '',
    thread_id text NOT NULL DEFAULT '',
    owner_person_id text NOT NULL DEFAULT '',
    person_id text NOT NULL,
    canonical_key text NOT NULL CHECK (btrim(canonical_key)<>''),
    summary text NOT NULL,
    source_event_id text NOT NULL DEFAULT '',
    original_channel text NOT NULL DEFAULT '',
    external_user_id text NOT NULL DEFAULT '',
    binding_version bigint NOT NULL DEFAULT 0,
    origin text NOT NULL DEFAULT 'user_told' CHECK (origin IN
        ('user_told','group_overheard','owner_shared','web_lookup','agent_world_experience','micro_extract')),
    shared_cross_channel boolean NOT NULL DEFAULT false,
    valid_from timestamptz NOT NULL DEFAULT now(),
    valid_until timestamptz CHECK (valid_until IS NULL OR valid_until>=valid_from),
    source_receipt_id text NOT NULL UNIQUE,
    embedding_half halfvec(1024),
    lex_tsv tsvector,
    updated_at timestamptz NOT NULL DEFAULT now(),
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('active','superseded','redacted')),
    CHECK (status<>'active' OR btrim(summary)<>''),
    CHECK (status<>'redacted' OR (summary='' AND embedding_half IS NULL AND lex_tsv IS NULL AND valid_until IS NOT NULL)),
    CHECK (scope<>'user_private' OR (owner_person_id<>'' AND person_id=owner_person_id)),
    CHECK (NOT shared_cross_channel OR (scope IN ('room','public') AND person_id='person:owner' AND owner_person_id='person:owner'))
);
CREATE UNIQUE INDEX core_memory_active_key ON core_memory_index
    (scope,channel,thread_id,owner_person_id,person_id,canonical_key) WHERE status='active';
CREATE INDEX core_memory_source ON core_memory_index (source_event_id);
CREATE INDEX core_memory_account ON core_memory_index (original_channel,external_user_id,binding_version)
    WHERE scope='user_private' AND status='active';
CREATE INDEX core_memory_recent ON core_memory_index (updated_at DESC,id) WHERE status='active';
CREATE INDEX core_memory_lex ON core_memory_index USING gin (lex_tsv) WHERE status='active';

REVOKE ALL ON trusted_owner_rooms,core_memory_index,cog_experience FROM PUBLIC,companion_app;
GRANT SELECT ON trusted_owner_rooms,core_memory_index,cog_experience TO companion_app;
ALTER TABLE trusted_owner_rooms ENABLE ROW LEVEL SECURITY;
ALTER TABLE trusted_owner_rooms FORCE ROW LEVEL SECURITY;
ALTER TABLE core_memory_index ENABLE ROW LEVEL SECURITY;
ALTER TABLE core_memory_index FORCE ROW LEVEL SECURITY;
ALTER TABLE cog_experience ENABLE ROW LEVEL SECURITY;
ALTER TABLE cog_experience FORCE ROW LEVEL SECURITY;

CREATE POLICY trusted_room_read ON trusted_owner_rooms FOR SELECT TO companion_app USING (
    enabled AND current_setting('app.scope',true)='room'
    AND channel=NULLIF(current_setting('app.channel',true),'')
    AND thread_id=NULLIF(current_setting('app.thread_id',true),'')
);
CREATE POLICY trusted_room_write ON trusted_owner_rooms FOR ALL TO CURRENT_USER
    USING (current_setting('app.system_context',true)='shadow_write')
    WITH CHECK (current_setting('app.system_context',true)='shadow_write');
CREATE POLICY core_memory_write ON core_memory_index FOR ALL TO CURRENT_USER
    USING (current_setting('app.system_context',true)='shadow_write')
    WITH CHECK (current_setting('app.system_context',true)='shadow_write');

-- 两表共用可见性矩阵。保留 0024 的独立 self 策略。
DO $$
DECLARE
    gate text := $gate$(
    scope='public' AND current_setting('app.scope',true) IN ('public','room','user_private','system')
    OR scope='room' AND (
        (current_setting('app.scope',true)='room'
         AND origin<>'owner_shared' AND channel=NULLIF(current_setting('app.channel',true),'')
         AND thread_id=NULLIF(current_setting('app.thread_id',true),''))
        OR (current_setting('app.scope',true) IN ('user_private','system')
            AND current_setting('app.private_verified',true)='true'
            AND channel IN ('qq','live','comment') AND person_id=NULLIF(current_setting('app.person_id',true),''))
        OR (person_id='person:owner' AND (
            (shared_cross_channel AND current_setting('app.scope',true) IN ('public','room','user_private','system'))
            OR (origin='owner_shared' AND owner_person_id='person:owner'
                AND current_setting('app.scope',true)='room'
                AND current_setting('app.trusted_owner_room',true)='true'
                AND EXISTS (SELECT 1 FROM trusted_owner_rooms t
                    WHERE t.enabled AND t.channel=current_setting('app.channel',true)
                      AND t.thread_id=current_setting('app.thread_id',true)))
        ))
    )
    OR scope='user_private' AND current_setting('app.scope',true) IN ('user_private','system')
       AND current_setting('app.private_verified',true)='true'
       AND owner_person_id=NULLIF(current_setting('app.person_id',true),'')
    OR scope='system' AND current_setting('app.scope',true)='system'
       AND current_setting('app.private_verified',true)='true'
       AND owner_person_id='person:owner' AND current_setting('app.person_id',true)='person:owner'
)$gate$;
BEGIN
    EXECUTE 'ALTER POLICY cog_experience_companion_app_select ON cog_experience USING (' || gate || ')';
    EXECUTE 'CREATE POLICY core_memory_read ON core_memory_index FOR SELECT TO companion_app USING (
        status=''active'' AND valid_from<=rmf_now() AND (valid_until IS NULL OR valid_until>rmf_now()) AND ' || gate || ')';
END $$;

-- 单源状态与承诺也具备参与者证据，整屋投影不扩权。
CREATE POLICY participant_dm ON cog_state_edge FOR SELECT TO companion_app USING (
    scope='room' AND channel IN ('qq','live','comment') AND current_setting('app.scope',true) IN ('user_private','system')
    AND current_setting('app.private_verified',true)='true'
    AND person_id=NULLIF(current_setting('app.person_id',true),'')
);
CREATE POLICY participant_dm ON cog_commitment FOR SELECT TO companion_app USING (
    scope='room' AND channel IN ('qq','live','comment') AND current_setting('app.scope',true) IN ('user_private','system')
    AND current_setting('app.private_verified',true)='true'
    AND person_id=NULLIF(current_setting('app.person_id',true),'')
);
