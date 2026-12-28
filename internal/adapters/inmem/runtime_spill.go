package inmem

import (
	"context"
	"errors"

	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/person"
)

func (s *RuntimeStore) SaveArtifact(ctx context.Context, a person.Audience, x c.ToolArtifact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.shadow.mu.Lock()
	defer s.shadow.mu.Unlock()
	if !x.RuntimeKey.Allows(a) || !s.verified(a) || x.ID == "" || x.ToolName == "" || x.TokenEst < 0 {
		return errors.New("工具产物或写入范围无效")
	}
	if _, ok := s.artifacts[x.ID]; ok {
		return errors.New("工具产物重复")
	}
	x.ByteSize = len(x.Content)
	x.CreatedAt = runtimeTime(x.CreatedAt)
	s.artifacts[x.ID] = x
	return nil
}

func (s *RuntimeStore) ReadArtifact(ctx context.Context, a person.Audience, k c.RuntimeKey, id string, offset, limit int) (c.ToolArtifact, bool, error) {
	if err := ctx.Err(); err != nil {
		return c.ToolArtifact{}, false, err
	}
	if !k.Allows(a) || offset < 0 || limit <= 0 || offset >= 1<<31-1 || limit >= 1<<31 {
		return c.ToolArtifact{}, false, errors.New("工具产物读取范围无效")
	}
	s.shadow.mu.RLock()
	defer s.shadow.mu.RUnlock()
	x, ok := s.artifacts[id]
	if !ok || x.RuntimeKey != k || !s.verified(a) {
		return c.ToolArtifact{}, false, nil
	}
	r := []rune(x.Content)
	r = r[min(offset, len(r)):]
	x.Content = string(r[:min(limit, len(r))])
	return x, true, nil
}
