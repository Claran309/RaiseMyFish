CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE cog_state_edge (
    id text PRIMARY KEY,
    person_id text NOT NULL REFERENCES person_entity(person_id),
    original_channel text NOT NULL,
    external_user_id text NOT NULL,
    binding_version bigint NOT NULL CHECK (binding_version > 0),

    -- 语义槽位与准入分级（A-MAC）
    slot_key text NOT NULL,                       -- 如 'diet.allergy', 'schedule.sleep', 'preference.coffee'
    tier text NOT NULL CHECK (tier IN ('hard_constraint', 'stable_profile')),
    cardinality_mode text NOT NULL CHECK (cardinality_mode IN ('exclusive', 'multi')),
    value_json jsonb NOT NULL,
    summary_text text NOT NULL CHECK (octet_length(summary_text)<=1600),

    -- 状态机（含 P-Mem disputed 与 proposed）
    status text NOT NULL CHECK (status IN ('active', 'proposed', 'disputed', 'superseded', 'retracted')),
    confidence real NOT NULL CHECK (confidence >= 0 AND confidence <= 1),

    -- 双时态轴（Valid Time + Transaction Time）
    valid_from timestamptz NOT NULL,
    valid_until timestamptz,                      -- NULL 表示无限期生效
    valid_range tstzrange GENERATED ALWAYS AS (tstzrange(valid_from, valid_until, '[)')) STORED,
    recorded_at timestamptz NOT NULL DEFAULT now(),
    superseded_at timestamptz,                    -- 仅在被新版本替代或拆户隔离时写入；未来 valid_until 绝不填此列！
    disputed_with text REFERENCES cog_state_edge(id),
    CHECK ((status='disputed') = (disputed_with IS NOT NULL)),
    superseded_by text REFERENCES cog_state_edge(id),
    superseded_reason text NOT NULL DEFAULT '',   -- 如 'user_update', 'unmerge_isolation', 'owner_retract'

    -- 溯源与 0012 统一可见性
    source_experience_id text NOT NULL REFERENCES cog_experience(id),
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    owner_person_id text NOT NULL,
    thread_id text NOT NULL,
    channel text NOT NULL,

    CHECK (valid_until IS NULL OR valid_until > valid_from),
    CHECK (NOT isempty(valid_range)),
    CHECK ((status = 'superseded') = (superseded_at IS NOT NULL)),
    FOREIGN KEY (original_channel, external_user_id)
        REFERENCES person_channel_identity(channel, external_user_id)
);

-- PG17 部分排他约束：单值槽位在有效期内禁止时间重叠
ALTER TABLE cog_state_edge
    ADD CONSTRAINT cog_state_edge_exclusive_no_overlap
    EXCLUDE USING gist (
        person_id WITH =,
        slot_key WITH =,
        valid_range WITH &&
    )
    WHERE (superseded_at IS NULL AND status = 'active' AND cardinality_mode = 'exclusive');

-- 现行热路径覆盖索引
CREATE INDEX cog_state_edge_active_lookup
    ON cog_state_edge (person_id, scope, tier, slot_key)
    INCLUDE (id, summary_text, valid_from, valid_until, status)
    WHERE superseded_at IS NULL AND status IN ('active', 'disputed');

-- 拆户与溯源反查索引
CREATE INDEX cog_state_edge_origin_account
    ON cog_state_edge (original_channel, external_user_id, recorded_at);

CREATE TABLE commitment_state_transition (
    from_status text NOT NULL,
    to_status text NOT NULL,
    PRIMARY KEY (from_status, to_status)
);

INSERT INTO commitment_state_transition (from_status, to_status) VALUES
    ('proposed', 'active'),
    ('proposed', 'cancelled'),
    ('active', 'fulfilled'),
    ('active', 'cancelled'),
    ('active', 'expired'),
    ('active', 'superseded');
-- 终态 fulfilled / cancelled / expired / superseded 没有任何出边，不可逆。

CREATE TABLE cog_commitment (
    id text PRIMARY KEY,
    person_id text NOT NULL REFERENCES person_entity(person_id),
    original_channel text NOT NULL,
    external_user_id text NOT NULL,
    binding_version bigint NOT NULL CHECK (binding_version > 0),

    -- 承诺主体与动作
    debtor text NOT NULL CHECK (debtor IN ('agent', 'user')),      -- 拒绝 third_party
    creditor text NOT NULL CHECK (creditor IN ('agent', 'user')),
    action_summary text NOT NULL,
    capability_tag text NOT NULL DEFAULT 'reminder',               -- 对齐运行时能力集 Φ_A
    status text NOT NULL CHECK (status IN ('proposed', 'active', 'fulfilled', 'cancelled', 'expired', 'superseded')),

    -- 时间锚点与无 Redis 调度租约
    due_at timestamptz,
    remind_at timestamptz,
    delivery_thread text NOT NULL DEFAULT '',
    initially_proposed boolean NOT NULL DEFAULT false,
    lease_locked_until timestamptz,
    idempotency_key text UNIQUE NOT NULL,
    superseded_by text REFERENCES cog_commitment(id),
    superseded_reason text NOT NULL DEFAULT '',

    -- 溯源与 0012 统一可见性
    source_experience_id text NOT NULL REFERENCES cog_experience(id),
    scope text NOT NULL CHECK (scope IN ('public','room','user_private','system')),
    owner_person_id text NOT NULL,
    thread_id text NOT NULL,
    channel text NOT NULL,

    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),

    CHECK (debtor <> creditor),
    FOREIGN KEY (original_channel, external_user_id)
        REFERENCES person_channel_identity(channel, external_user_id)
);

CREATE OR REPLACE FUNCTION enforce_commitment_fsm() RETURNS trigger AS $$
BEGIN
    IF NEW.status <> OLD.status THEN
        IF NOT EXISTS (
            SELECT 1 FROM commitment_state_transition
            WHERE from_status = OLD.status AND to_status = NEW.status
        ) THEN
            RAISE EXCEPTION 'illegal commitment status transition: % -> %', OLD.status, NEW.status
                USING ERRCODE = '23514';
        END IF;
    END IF;
    NEW.updated_at := now();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_cog_commitment_fsm
    BEFORE UPDATE OF status ON cog_commitment
    FOR EACH ROW EXECUTE FUNCTION enforce_commitment_fsm();

-- 调度扫描局部索引（无 Redis）
CREATE INDEX cog_commitment_due_scan
    ON cog_commitment (remind_at)
    WHERE status = 'active' AND remind_at IS NOT NULL;

CREATE INDEX cog_commitment_person_active
    ON cog_commitment (person_id, scope, status, due_at);

CREATE FUNCTION wake_commitment() RETURNS trigger AS $$
BEGIN
    IF NEW.status = 'active' AND NEW.remind_at IS NOT NULL THEN
        NOTIFY cog_commitment_wake;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_cog_commitment_wake
    AFTER INSERT OR UPDATE OF status, remind_at ON cog_commitment
    FOR EACH ROW EXECUTE FUNCTION wake_commitment();
