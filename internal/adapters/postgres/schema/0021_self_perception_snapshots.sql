-- V4-M3.5-1: 自身与时间感知状态快照表 self_state_snapshot（FORCE RLS + companion_app 最小权限）
-- 及 event_outbox 非对话域（system/account/environment）独立消费游标列。

CREATE TABLE self_state_snapshot (
    snapshot_key    text PRIMARY KEY CHECK (btrim(snapshot_key) <> ''),
    domain          text NOT NULL CHECK (domain IN ('system', 'account', 'environment')),
    scope           text NOT NULL DEFAULT 'system' CHECK (scope IN ('public', 'room', 'user_private', 'system')),
    owner_person_id text NOT NULL DEFAULT '',
    channel         text NOT NULL DEFAULT '',
    thread_id       text NOT NULL DEFAULT '',
    state_hash      text NOT NULL CHECK (btrim(state_hash) <> ''),
    state_json      jsonb NOT NULL DEFAULT '{}'::jsonb,
    observed_at     timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_self_state_snapshot_domain_updated
    ON self_state_snapshot (domain, updated_at DESC);

CREATE INDEX idx_self_state_snapshot_scope_lookup
    ON self_state_snapshot (scope, domain, channel, thread_id);

-- 最小权限：显式收回 PUBLIC 与 companion_app 全部权限，仅授予 companion_app 只读 SELECT。
DO $$
DECLARE
    s text := current_schema();
BEGIN
    EXECUTE format('REVOKE ALL ON TABLE %I.self_state_snapshot FROM PUBLIC, companion_app', s);
    EXECUTE format('GRANT SELECT ON TABLE %I.self_state_snapshot TO companion_app', s);
END $$;

ALTER TABLE self_state_snapshot ENABLE ROW LEVEL SECURITY;
ALTER TABLE self_state_snapshot FORCE ROW LEVEL SECURITY;

-- 严格复用 0018/0020 WithScopedTx 的事务级 GUC，全部谓词使用 NULLIF(current_setting(..., true), '')。
-- 未设 GUC 时 fail-closed 返回 0 行；公共/房间/普通私聊会话绝不可读取 scope='system' 原始快照。
DROP POLICY IF EXISTS self_state_snapshot_companion_app_select ON self_state_snapshot;
CREATE POLICY self_state_snapshot_companion_app_select
    ON self_state_snapshot
    FOR SELECT
    TO companion_app
    USING (
        (
            scope = 'public'
            AND NULLIF(current_setting('app.scope', true), '') IN ('public', 'room', 'user_private', 'system')
        )
        OR (
            scope = 'room'
            AND NULLIF(current_setting('app.scope', true), '') IN ('room', 'user_private', 'system')
            AND channel = NULLIF(current_setting('app.channel', true), '')
            AND thread_id = NULLIF(current_setting('app.thread_id', true), '')
        )
        OR (
            scope = 'user_private'
            AND NULLIF(current_setting('app.scope', true), '') IN ('user_private', 'system')
            AND NULLIF(current_setting('app.private_verified', true), '') = 'true'
            AND owner_person_id <> ''
            AND owner_person_id = NULLIF(current_setting('app.person_id', true), '')
        )
        OR (
            scope = 'system'
            AND NULLIF(current_setting('app.scope', true), '') = 'system'
            AND NULLIF(current_setting('app.private_verified', true), '') = 'true'
            AND owner_person_id IN ('', 'person:owner')
            AND NULLIF(current_setting('app.person_id', true), '') = 'person:owner'
        )
    );

-- 表所有者受控后台写入/读取策略：仅事务局部 app.system_context='shadow_write' 下放行，严禁向 companion_app 开放。
DO $$
DECLARE
    s text := current_schema();
BEGIN
    IF current_user <> 'companion_app' THEN
        EXECUTE format('DROP POLICY IF EXISTS self_state_snapshot_owner_system ON %I.self_state_snapshot', s);
        EXECUTE format(
            'CREATE POLICY self_state_snapshot_owner_system ON %I.self_state_snapshot FOR ALL TO %I '
            'USING (NULLIF(current_setting(''app.system_context'', true), '''') = ''shadow_write'') '
            'WITH CHECK (NULLIF(current_setting(''app.system_context'', true), '''') = ''shadow_write'')',
            s, current_user
        );
    END IF;
END $$;

-- 为 SelfExperienceIngestor 在 event_outbox 上增加独立的非对话域消费游标与租约列，
-- 确保与 M3 silence.Gate 的 conversation 消费零抢占、零干扰、零重复认领。
ALTER TABLE event_outbox
    ADD COLUMN IF NOT EXISTS self_status text NOT NULL DEFAULT 'pending'
        CHECK (self_status IN ('pending', 'processing', 'done', 'skipped')),
    ADD COLUMN IF NOT EXISTS self_lease_token text,
    ADD COLUMN IF NOT EXISTS self_lease_until timestamptz;

-- 升级已有 event_outbox 存量行时，将历史对话域及已完成/死信行回填为 skipped，避免重放历史已完成项。
DO $$
DECLARE
    prev_ctx text := current_setting('app.system_context', true);
BEGIN
    PERFORM set_config('app.system_context', 'shadow_write', true);
    UPDATE event_outbox
       SET self_status = 'skipped'
     WHERE self_status = 'pending'
       AND (domain = 'conversation' OR status IN ('done', 'dead'));
    PERFORM set_config('app.system_context', COALESCE(prev_ctx, ''), true);
END $$;

CREATE INDEX IF NOT EXISTS idx_event_outbox_self_pending
    ON event_outbox (available_at, id)
    WHERE domain IN ('system', 'account', 'environment')
      AND self_status IN ('pending', 'processing');

CREATE INDEX IF NOT EXISTS idx_event_outbox_domain_due
    ON event_outbox (domain, available_at, id)
    WHERE status IN ('pending', 'processing');
