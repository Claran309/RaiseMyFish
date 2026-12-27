package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/self"
)

var _ self.StateSnapshotStore = (*ShadowStore)(nil)

type selfSnapshotRow struct {
	SnapshotKey   string
	Domain        string
	Scope         string
	OwnerPersonID string
	Channel       string
	ThreadID      string
	StateHash     string
	StateJSON     []byte
	ObservedAt    time.Time
	UpdatedAt     time.Time
}

func (r selfSnapshotRow) toDomain() self.StateSnapshot {
	raw := json.RawMessage("{}")
	if len(r.StateJSON) > 0 {
		raw = append(json.RawMessage(nil), r.StateJSON...)
	}
	return self.StateSnapshot{
		SnapshotKey:   r.SnapshotKey,
		Domain:        event.Domain(r.Domain),
		Scope:         event.Scope(r.Scope),
		OwnerPersonID: r.OwnerPersonID,
		Channel:       event.Channel(r.Channel),
		ThreadID:      r.ThreadID,
		StateHash:     r.StateHash,
		StateJSON:     raw,
		ObservedAt:    r.ObservedAt.UTC(),
		UpdatedAt:     r.UpdatedAt.UTC(),
	}
}

const selfSnapshotSelect = `SELECT snapshot_key,domain,scope,owner_person_id,channel,thread_id,state_hash,state_json,observed_at,updated_at FROM self_state_snapshot`

// GetSnapshot 供受控后台生产者/消费者按确定性 key 读取快照。
func (s *ShadowStore) GetSnapshot(ctx context.Context, key string) (self.StateSnapshot, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return self.StateSnapshot{}, self.ErrNotFound
	}
	var out self.StateSnapshot
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		var row selfSnapshotRow
		if err := tx.Raw(selfSnapshotSelect+" WHERE snapshot_key=?", key).Scan(&row).Error; err != nil {
			return fmt.Errorf("读取自身状态快照失败: %w", err)
		}
		if row.SnapshotKey == "" {
			return self.ErrNotFound
		}
		out = row.toDomain()
		return nil
	})
	return out, err
}

// UpsertSnapshot 写入快照；当 state_hash 与作用域元数据未变化时零变更短路返回 Changed=false。
func (s *ShadowStore) UpsertSnapshot(ctx context.Context, snap self.StateSnapshot) (self.SnapshotSaveResult, error) {
	norm, err := snap.Normalize(effectiveNow(ctx))
	if err != nil {
		return self.SnapshotSaveResult{}, err
	}
	var res self.SnapshotSaveResult
	err = s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		var prevRow selfSnapshotRow
		if err := tx.Raw(selfSnapshotSelect+" WHERE snapshot_key=? FOR UPDATE", norm.SnapshotKey).Scan(&prevRow).Error; err != nil {
			return fmt.Errorf("锁定自身状态快照失败: %w", err)
		}
		if prevRow.SnapshotKey != "" {
			prev := prevRow.toDomain()
			res.Previous = &prev
			if prev.StateHash == norm.StateHash &&
				prev.Domain == norm.Domain &&
				prev.Scope == norm.Scope &&
				prev.OwnerPersonID == norm.OwnerPersonID &&
				prev.Channel == norm.Channel &&
				prev.ThreadID == norm.ThreadID {
				res.Snapshot = prev
				res.Changed = false
				return nil
			}
		}
		if err := tx.Exec(`INSERT INTO self_state_snapshot(
			snapshot_key,domain,scope,owner_person_id,channel,thread_id,state_hash,state_json,observed_at,updated_at
		) VALUES (?,?,?,?,?,?,?,?::jsonb,?,?)
		ON CONFLICT (snapshot_key) DO UPDATE SET
			domain=EXCLUDED.domain,
			scope=EXCLUDED.scope,
			owner_person_id=EXCLUDED.owner_person_id,
			channel=EXCLUDED.channel,
			thread_id=EXCLUDED.thread_id,
			state_hash=EXCLUDED.state_hash,
			state_json=EXCLUDED.state_json,
			observed_at=EXCLUDED.observed_at,
			updated_at=EXCLUDED.updated_at`,
			norm.SnapshotKey, string(norm.Domain), string(norm.Scope), norm.OwnerPersonID,
			string(norm.Channel), norm.ThreadID, norm.StateHash, []byte(norm.StateJSON),
			norm.ObservedAt, norm.UpdatedAt,
		).Error; err != nil {
			return fmt.Errorf("保存自身状态快照失败: %w", err)
		}
		res.Snapshot = norm
		res.Changed = true
		return nil
	})
	return res, err
}

// CompareAndSwapSnapshot 仅在当前快照 state_hash 与 expectedHash 一致时原子更新，防止并发覆盖。
// expectedHash == "" 时使用 INSERT ... ON CONFLICT DO NOTHING，杜绝 READ COMMITTED 下首次并发创建覆写胜出者。
func (s *ShadowStore) CompareAndSwapSnapshot(ctx context.Context, expectedHash string, snap self.StateSnapshot) (self.SnapshotSaveResult, bool, error) {
	norm, err := snap.Normalize(effectiveNow(ctx))
	if err != nil {
		return self.SnapshotSaveResult{}, false, err
	}
	var res self.SnapshotSaveResult
	var swapped bool
	err = s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		if expectedHash == "" {
			r := tx.Exec(`INSERT INTO self_state_snapshot(
				snapshot_key,domain,scope,owner_person_id,channel,thread_id,state_hash,state_json,observed_at,updated_at
			) VALUES (?,?,?,?,?,?,?,?::jsonb,?,?)
			ON CONFLICT (snapshot_key) DO NOTHING`,
				norm.SnapshotKey, string(norm.Domain), string(norm.Scope), norm.OwnerPersonID,
				string(norm.Channel), norm.ThreadID, norm.StateHash, []byte(norm.StateJSON),
				norm.ObservedAt, norm.UpdatedAt,
			)
			if r.Error != nil {
				return fmt.Errorf("CAS 首次写入自身状态快照失败: %w", r.Error)
			}
			if r.RowsAffected == 1 {
				res.Snapshot = norm
				res.Changed = true
				swapped = true
				return nil
			}
			var existingRow selfSnapshotRow
			if err := tx.Raw(selfSnapshotSelect+" WHERE snapshot_key=?", norm.SnapshotKey).Scan(&existingRow).Error; err != nil {
				return fmt.Errorf("读取首次并发冲突快照失败: %w", err)
			}
			if existingRow.SnapshotKey != "" {
				prev := existingRow.toDomain()
				res.Previous = &prev
				res.Snapshot = prev
			}
			swapped = false
			return nil
		}

		var prevRow selfSnapshotRow
		if err := tx.Raw(selfSnapshotSelect+" WHERE snapshot_key=? FOR UPDATE", norm.SnapshotKey).Scan(&prevRow).Error; err != nil {
			return fmt.Errorf("锁定自身状态快照失败: %w", err)
		}
		if prevRow.SnapshotKey == "" {
			swapped = false
			return nil
		}
		prev := prevRow.toDomain()
		res.Previous = &prev
		if prev.StateHash != expectedHash {
			res.Snapshot = prev
			swapped = false
			return nil
		}
		if prev.StateHash == norm.StateHash &&
			prev.Domain == norm.Domain &&
			prev.Scope == norm.Scope &&
			prev.OwnerPersonID == norm.OwnerPersonID &&
			prev.Channel == norm.Channel &&
			prev.ThreadID == norm.ThreadID {
			res.Snapshot = prev
			res.Changed = false
			swapped = true
			return nil
		}
		r := tx.Exec(`UPDATE self_state_snapshot SET
			domain=?,scope=?,owner_person_id=?,channel=?,thread_id=?,
			state_hash=?,state_json=?::jsonb,observed_at=?,updated_at=?
		WHERE snapshot_key=? AND state_hash=?`,
			string(norm.Domain), string(norm.Scope), norm.OwnerPersonID,
			string(norm.Channel), norm.ThreadID, norm.StateHash, []byte(norm.StateJSON),
			norm.ObservedAt, norm.UpdatedAt, norm.SnapshotKey, expectedHash,
		)
		if r.Error != nil {
			return fmt.Errorf("CAS 更新自身状态快照失败: %w", r.Error)
		}
		if r.RowsAffected != 1 {
			swapped = false
			return nil
		}
		res.Snapshot = norm
		res.Changed = true
		swapped = true
		return nil
	})
	return res, swapped, err
}

// ListSnapshotsByDomain 供受控后台按域列举快照（按 updated_at DESC）。
func (s *ShadowStore) ListSnapshotsByDomain(ctx context.Context, domain event.Domain, limit int) ([]self.StateSnapshot, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var out []self.StateSnapshot
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		var rows []selfSnapshotRow
		var err error
		if domain == "" {
			err = tx.Raw(selfSnapshotSelect+" ORDER BY updated_at DESC, snapshot_key ASC LIMIT ?", limit).Scan(&rows).Error
		} else {
			err = tx.Raw(selfSnapshotSelect+" WHERE domain=? ORDER BY updated_at DESC, snapshot_key ASC LIMIT ?", string(domain), limit).Scan(&rows).Error
		}
		if err != nil {
			return fmt.Errorf("列举自身状态快照失败: %w", err)
		}
		out = make([]self.StateSnapshot, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.toDomain())
		}
		return nil
	})
	return out, err
}

// ListSnapshotsByPrefix 按 snapshot_key 升序分页扫描指定前缀快照，确保旧键永不被截断饿死。
func (s *ShadowStore) ListSnapshotsByPrefix(ctx context.Context, domain event.Domain, prefix, afterKey string, limit int) ([]self.StateSnapshot, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	pattern := escapeLikePattern(prefix) + "%"
	var out []self.StateSnapshot
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		var rows []selfSnapshotRow
		var err error
		if domain == "" {
			err = tx.Raw(selfSnapshotSelect+` WHERE snapshot_key LIKE ? ESCAPE '\' AND snapshot_key > ? ORDER BY snapshot_key ASC LIMIT ?`,
				pattern, afterKey, limit).Scan(&rows).Error
		} else {
			err = tx.Raw(selfSnapshotSelect+` WHERE domain=? AND snapshot_key LIKE ? ESCAPE '\' AND snapshot_key > ? ORDER BY snapshot_key ASC LIMIT ?`,
				string(domain), pattern, afterKey, limit).Scan(&rows).Error
		}
		if err != nil {
			return fmt.Errorf("按前缀分页扫描自身状态快照失败: %w", err)
		}
		out = make([]self.StateSnapshot, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.toDomain())
		}
		return nil
	})
	return out, err
}

// GetVisibleSnapshot 在 WithScopedTx + companion_app FORCE RLS 边界下读取指定快照。
func (s *ShadowStore) GetVisibleSnapshot(ctx context.Context, audience person.Audience, key string) (self.StateSnapshot, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return self.StateSnapshot{}, self.ErrNotFound
	}
	var out self.StateSnapshot
	err := s.WithScopedTx(ctx, audience, func(tx *gorm.DB) error {
		var row selfSnapshotRow
		if err := tx.Raw(selfSnapshotSelect+" WHERE snapshot_key=?", key).Scan(&row).Error; err != nil {
			return fmt.Errorf("受众查询自身状态快照失败: %w", err)
		}
		if row.SnapshotKey == "" {
			return self.ErrNotFound
		}
		out = row.toDomain()
		return nil
	})
	return out, err
}

// ListVisibleSnapshots 在 WithScopedTx + companion_app FORCE RLS 边界下列举可见快照。
func (s *ShadowStore) ListVisibleSnapshots(ctx context.Context, audience person.Audience, domain event.Domain, limit int) ([]self.StateSnapshot, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var out []self.StateSnapshot
	err := s.WithScopedTx(ctx, audience, func(tx *gorm.DB) error {
		var rows []selfSnapshotRow
		var err error
		if domain == "" {
			err = tx.Raw(selfSnapshotSelect+" ORDER BY updated_at DESC, snapshot_key ASC LIMIT ?", limit).Scan(&rows).Error
		} else {
			err = tx.Raw(selfSnapshotSelect+" WHERE domain=? ORDER BY updated_at DESC, snapshot_key ASC LIMIT ?", string(domain), limit).Scan(&rows).Error
		}
		if err != nil {
			return fmt.Errorf("受众列举自身状态快照失败: %w", err)
		}
		out = make([]self.StateSnapshot, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.toDomain())
		}
		return nil
	})
	return out, err
}
