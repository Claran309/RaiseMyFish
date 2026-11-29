-- 0007_offline_continuity.sql
-- 将私信与评论的「采集水位」「平台已读状态」「回复处理账本」三态分离持久化，
-- 支持进程停机/断网后的可信游标接续、手机只读/已回核对与多端共享账本并发防重。

CREATE TABLE IF NOT EXISTS channel_cursor (
    account_id TEXT NOT NULL,
    channel TEXT NOT NULL CHECK (channel IN ('dm', 'comment')),
    target_key TEXT NOT NULL,
    cursor_seq TEXT NOT NULL DEFAULT '',
    frontier_seq TEXT NOT NULL DEFAULT '',
    pending_from_seq TEXT NOT NULL DEFAULT '',
    cursor_time TIMESTAMPTZ,
    initialized BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, channel, target_key)
);

CREATE TABLE IF NOT EXISTS platform_read_state (
    account_id TEXT NOT NULL,
    channel TEXT NOT NULL CHECK (channel IN ('dm', 'comment')),
    target_key TEXT NOT NULL,
    ack_seq TEXT NOT NULL DEFAULT '',
    unread_count INT,
    last_view_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, channel, target_key)
);

CREATE TABLE IF NOT EXISTS inbound_reply_ledger (
    event_id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL,
    channel TEXT NOT NULL CHECK (channel IN ('dm', 'comment')),
    thread_id TEXT NOT NULL,
    target_key TEXT NOT NULL,
    platform_msg_id TEXT NOT NULL,
    platform_seq TEXT NOT NULL DEFAULT '',
    read_status TEXT NOT NULL DEFAULT 'unknown',
    status TEXT NOT NULL CHECK (status IN ('pending_reply', 'generating', 'replied_auto', 'manual_replied', 'needs_review', 'ignored')),
    reason_code TEXT NOT NULL DEFAULT '',
    reason_detail TEXT NOT NULL DEFAULT '',
    cursor_snapshot TEXT NOT NULL DEFAULT '',
    remote_outbound_id TEXT NOT NULL DEFAULT '',
    remote_outbound_seq TEXT NOT NULL DEFAULT '',
    action_id TEXT NOT NULL DEFAULT '',
    claimed_by TEXT NOT NULL DEFAULT '',
    claim_expires_at TIMESTAMPTZ,
    manual_override BOOLEAN NOT NULL DEFAULT FALSE,
    occurred_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_inbound_reply_platform_msg
    ON inbound_reply_ledger(account_id, channel, target_key, platform_msg_id);

CREATE INDEX IF NOT EXISTS idx_inbound_reply_status_channel
    ON inbound_reply_ledger(status, channel, updated_at DESC);

CREATE INDEX IF NOT EXISTS idx_inbound_reply_thread
    ON inbound_reply_ledger(thread_id, updated_at DESC);
