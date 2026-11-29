CREATE TABLE IF NOT EXISTS channel_runtime_mode (
    channel TEXT PRIMARY KEY,
    mode TEXT NOT NULL CHECK (mode IN ('off', 'collect_only', 'auto_reply')),
    auto_reply_since TIMESTAMPTZ,
    updated_by TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
