package postgres

import (
	"context"
	"errors"
	"math"
	"strconv"

	"gorm.io/gorm"

	p "RaiseMyFish/internal/core/person"
)

// 余弦距离只依赖方向。先用 float64 归一化，避免极端有限值在单精度点积中溢出或下溢。
func shadowVector(values []float32) (string, error) {
	if len(values) != 1024 {
		return "", errors.New("向量维度必须为 1024")
	}
	var squared float64
	for _, v := range values {
		squared += float64(v) * float64(v)
	}
	if squared == 0 || math.IsNaN(squared) || math.IsInf(squared, 0) {
		return "", errors.New("向量非有限或零范数")
	}
	norm := math.Sqrt(squared)
	b := []byte{'['}
	for i, v := range values {
		if i > 0 {
			b = append(b, ',')
		}
		b = strconv.AppendFloat(b, float64(v)/norm, 'g', -1, 32)
	}
	return string(append(b, ']')), nil
}

// SetEmbedding 仅供可信投影端使用，经历用绑定版本，认知用条目版本。
func (s *ShadowStore) SetEmbedding(ctx context.Context, id string, unit bool, version uint64, values []float32) error {
	vector, err := shadowVector(values)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *gorm.DB) error {
		if unit {
			return shadowCAS(tx.Exec("UPDATE cog_unit SET embedding=?::vector WHERE id=? AND version=? AND status='active'", vector, id, version))
		}
		return shadowCAS(tx.Exec("UPDATE cog_experience SET embedding=?::vector WHERE id=? AND binding_version=? AND status='active'", vector, id, version))
	})
}

type ShadowMatch struct {
	ID       string
	Distance float64
}

// Nearest 仅返回当前受众可见的标识及有限距离，无在线向量调用。
func (s *ShadowStore) Nearest(ctx context.Context, unit bool, u p.Audience, values []float32, limit int) ([]ShadowMatch, error) {
	vector, err := shadowVector(values)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		return nil, errors.New("检索数量无效")
	}
	const selectDistance = `SELECT id,distance FROM (
 SELECT d.id,d.embedding <=> ?::vector AS distance FROM `
	const rank = `
 AND d.embedding IS NOT NULL AND vector_norm(d.embedding)>0
 ) ranked WHERE distance BETWEEN 0 AND 2 ORDER BY distance,id LIMIT ?`
	const experiences = selectDistance + "cog_experience d WHERE d.storage_tier='hot'" + visibleMemory + rank
	const units = selectDistance + "cog_unit d WHERE true" + currentUnit + visibleShadow + rank
	query := experiences
	if unit {
		query = units
	}
	args := append([]any{vector}, audienceArgs(u)...)
	var matches []ShadowMatch
	err = s.withScopedVectorTx(ctx, u, true, func(tx *gorm.DB, _ ScopedContext) error {
		return tx.Raw(query, append(args, limit)...).Scan(&matches).Error
	})
	return matches, err
}

// SET LOCAL 仅影响这次检索所在连接的事务。
func vectorRead(db *gorm.DB, vector bool, run func(*gorm.DB) error) error {
	if !vector {
		return run(db)
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var supported bool
		if err := tx.Raw("SELECT string_to_array(extversion,'.')::int[] >= ARRAY[0,8,0] FROM pg_extension WHERE extname='vector'").Row().Scan(&supported); err != nil {
			return err
		}
		if supported {
			if err := tx.Exec("SET LOCAL hnsw.iterative_scan = 'relaxed_order'").Error; err != nil {
				return err
			}
		}
		return run(tx)
	})
}
