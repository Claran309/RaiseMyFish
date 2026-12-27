-- 明细版本保留在原表，清单冻结该时刻仍有效的版本、状态及冲突证据。
ALTER TABLE persona_snapshots ADD COLUMN ledger_state jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE persona_tombstones ADD COLUMN target_person_id text NOT NULL DEFAULT '',
    ADD COLUMN statement_key text NOT NULL DEFAULT '';
ALTER TABLE persona_tombstones DROP CONSTRAINT uq_persona_tombstone_scope_key,
    ADD CONSTRAINT uq_persona_tombstone_scope_key UNIQUE
    (scope, channel, owner_person_id, thread_id, layer, canonical_key, target_person_id);
ALTER TABLE persona_ledger DROP CONSTRAINT uq_persona_ledger_scope_key_ver,
    ADD CONSTRAINT uq_persona_ledger_scope_key_ver UNIQUE
    (scope, channel, owner_person_id, thread_id, layer, canonical_key, target_person_id, version);

-- 全局 L3 的同名关系可以指向不同对象，每个对象仍只允许一个活跃版本。
DROP INDEX uq_persona_ledger_single_active;
CREATE UNIQUE INDEX uq_persona_ledger_single_active
    ON persona_ledger (scope, channel, owner_person_id, thread_id, layer, canonical_key, target_person_id)
    WHERE status = 'active';

CREATE FUNCTION guard_persona_snapshot() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR (to_jsonb(NEW) - 'is_current') IS DISTINCT FROM (to_jsonb(OLD) - 'is_current') THEN
        RAISE EXCEPTION 'immutable persona snapshot';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER trg_guard_persona_snapshot BEFORE UPDATE OR DELETE ON persona_snapshots
    FOR EACH ROW EXECUTE FUNCTION guard_persona_snapshot();
