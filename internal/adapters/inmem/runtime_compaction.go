package inmem

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/person"
)

// 与身份仓储共用锁，复核和访问之间不允许重绑。
type RuntimeStore struct {
	shadow    *ShadowStore
	snapshots map[string]c.CompactionSnapshot
	artifacts map[string]c.ToolArtifact
}

func NewRuntimeStore(shadow *ShadowStore) *RuntimeStore {
	return &RuntimeStore{shadow: shadow, snapshots: make(map[string]c.CompactionSnapshot), artifacts: make(map[string]c.ToolArtifact)}
}

var _ c.CompactionStore = (*RuntimeStore)(nil)
var _ c.ArtifactStore = (*RuntimeStore)(nil)

func (s *RuntimeStore) verified(a person.Audience) bool {
	return !a.IsPrivate || s.shadow.isVerifiedPrivateAudienceLocked(a)
}

func runtimeTime(at time.Time) time.Time {
	if at.IsZero() {
		at = time.Now()
	}
	return at.UTC().Truncate(time.Microsecond)
}

func (s *RuntimeStore) SaveCompaction(ctx context.Context, a person.Audience, x c.CompactionSnapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.shadow.mu.Lock()
	defer s.shadow.mu.Unlock()
	if !x.Normalize() || !x.RuntimeKey.Allows(a) || !s.verified(a) {
		return errors.New("压缩快照或写入范围无效")
	}
	if _, ok := s.snapshots[x.ID]; ok {
		return errors.New("压缩快照重复")
	}
	x.SideConstraints = slices.Clone(x.SideConstraints)
	x.CreatedAt = runtimeTime(x.CreatedAt)
	s.snapshots[x.ID] = x
	return nil
}

func (s *RuntimeStore) ListCompactions(ctx context.Context, a person.Audience, k c.RuntimeKey, limit int) ([]c.CompactionSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !k.Allows(a) || limit <= 0 {
		return nil, errors.New("压缩读取范围无效")
	}
	s.shadow.mu.RLock()
	defer s.shadow.mu.RUnlock()
	if !s.verified(a) {
		return nil, nil
	}
	var out []c.CompactionSnapshot
	for _, x := range s.snapshots {
		if x.RuntimeKey == k {
			x.SideConstraints = slices.Clone(x.SideConstraints)
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b c.CompactionSnapshot) int {
		return cmp.Or(cmp.Compare(b.EndSeq, a.EndSeq), b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID))
	})
	return out[:min(limit, len(out))], nil
}

func (s *RuntimeStore) LatestCompaction(ctx context.Context, a person.Audience, k c.RuntimeKey) (c.CompactionSnapshot, bool, error) {
	rows, err := s.ListCompactions(ctx, a, k, 1)
	if len(rows) == 0 {
		return c.CompactionSnapshot{}, false, err
	}
	return rows[0], true, nil
}
