ALTER TABLE job
    ADD COLUMN IF NOT EXISTS generation BIGINT NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_job_running_lease
    ON job(lease_until)
    WHERE status = 'running';
