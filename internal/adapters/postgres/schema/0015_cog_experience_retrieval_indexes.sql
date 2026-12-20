ALTER TABLE cog_experience ADD COLUMN IF NOT EXISTS occurred_at timestamptz NOT NULL DEFAULT now();

CREATE INDEX IF NOT EXISTS cog_exp_privacy_timeline ON cog_experience (scope, owner_person_id, occurred_at DESC, source_seq DESC) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS cog_exp_person_recent ON cog_experience (person_id, occurred_at DESC, source_seq DESC) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS cog_exp_body_trgm ON cog_experience USING gin (body gin_trgm_ops) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS cog_exp_embedding_hnsw ON cog_experience USING hnsw (embedding vector_cosine_ops) WHERE status = 'active' AND embedding IS NOT NULL;
