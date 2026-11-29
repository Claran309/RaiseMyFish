ALTER TABLE llm_usage
    ADD COLUMN request_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN dedupe_key TEXT NOT NULL DEFAULT '',
    ADD COLUMN cached_prompt_tokens INT NOT NULL DEFAULT 0,
    ADD COLUMN prompt_tokens_known BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN completion_tokens_known BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN cached_known BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN usage_known BOOLEAN NOT NULL DEFAULT FALSE;

CREATE UNIQUE INDEX uq_llm_usage_dedupe_key
    ON llm_usage(dedupe_key)
    WHERE dedupe_key <> '';

CREATE INDEX idx_llm_usage_purpose_time
    ON llm_usage(purpose, created_at DESC);

CREATE INDEX idx_llm_usage_model_time
    ON llm_usage(model, created_at DESC);
