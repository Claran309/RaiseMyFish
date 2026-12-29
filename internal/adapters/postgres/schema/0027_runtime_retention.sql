-- 全局按时间分批清理，已有线程、受众及动作前缀索引无法提供全局时间顺序。
CREATE INDEX idx_context_expiry ON context_snapshot(created_at, id);
CREATE INDEX idx_gate_expiry ON gate_decision_log(created_at, id);
CREATE INDEX idx_attempt_expiry ON delivery_attempt(finished_at, id) WHERE finished_at IS NOT NULL;
CREATE INDEX idx_action_warm ON action(acked_at DESC, id DESC) WHERE status='acked';
