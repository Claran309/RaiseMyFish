CREATE TABLE IF NOT EXISTS temporary_injection_history (
    injection_id TEXT NOT NULL REFERENCES temporary_injection(id),
    thread_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    content TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    ended_at TIMESTAMPTZ NOT NULL,
    end_reason TEXT NOT NULL,
    PRIMARY KEY (injection_id, started_at),
    CHECK (ended_at > started_at)
);

CREATE INDEX IF NOT EXISTS idx_temp_injection_history_thread
    ON temporary_injection_history(thread_id, ended_at DESC, injection_id);
