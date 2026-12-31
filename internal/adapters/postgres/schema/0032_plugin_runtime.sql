CREATE TABLE plugin_kv (
 plugin_id text NOT NULL,
 scope_key text NOT NULL,
 value_json jsonb NOT NULL,
 expires_at timestamptz,
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (plugin_id,scope_key)
);
CREATE INDEX plugin_kv_expiry ON plugin_kv(plugin_id,expires_at) WHERE expires_at IS NOT NULL;
CREATE TABLE plugin_prototypes (
 id bigserial PRIMARY KEY,
 plugin_id text NOT NULL,
 kind text NOT NULL CHECK(kind IN ('pos','neg')),
 phrase text NOT NULL,
 embedding_half halfvec(1024),
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(plugin_id,kind,phrase)
);
