package inmem

import (
	"context"

	"RaiseMyFish/internal/adapters/legacy"
)

// LegacyImportStore 保存旧数据导入 provenance。
type LegacyImportStore struct{ db *database }

// SaveLegacyImport 幂等保存。
func (s *LegacyImportStore) SaveLegacyImport(ctx context.Context, p legacy.Provenance) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.legacyImports[p.ID] = p
	return nil
}

// GetLegacyImport 按稳定来源键读取已有的导入记录。
func (s *LegacyImportStore) GetLegacyImport(ctx context.Context, id string) (legacy.Provenance, error) {
	if err := ctx.Err(); err != nil {
		return legacy.Provenance{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	p, ok := s.db.legacyImports[id]
	if !ok {
		return legacy.Provenance{}, legacy.ErrProvenanceNotFound
	}
	return p, nil
}

var _ legacy.ProvenanceStore = (*LegacyImportStore)(nil)
var _ legacy.ProvenanceReader = (*LegacyImportStore)(nil)
