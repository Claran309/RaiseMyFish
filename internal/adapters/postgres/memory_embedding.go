package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"RaiseMyFish/internal/core/memory"
)

// PendingEmbeddings 返回尚未按当前模型向量化的活跃记忆。
func (s *MemoryStore) PendingEmbeddings(ctx context.Context, model string, limit int) ([]memory.EmbeddingPending, error) {
	if limit <= 0 {
		limit = 100
	}
	var rows []struct {
		ID          string
		Content     string
		ContentHash string
	}
	sql := `SELECT id,content,content_hash FROM memory_item
		WHERE status='active' AND (embedding IS NULL OR embedding_model <> ?)
		ORDER BY updated_at ASC LIMIT ?`
	if err := s.db.WithContext(ctx).Raw(sql, model, limit).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]memory.EmbeddingPending, 0, len(rows))
	for _, row := range rows {
		out = append(out, memory.EmbeddingPending{ID: row.ID, Content: row.Content, ContentHash: row.ContentHash})
	}
	return out, nil
}

// UpdateEmbedding 仅当内容哈希仍匹配时写入向量，避免覆盖新内容。
func (s *MemoryStore) UpdateEmbedding(ctx context.Context, id, contentHash, model string, embedding []float32, at time.Time) error {
	vec, err := vectorString(embedding)
	if err != nil {
		return err
	}
	if vec == "" {
		return fmt.Errorf("向量不能为空")
	}
	result := s.db.WithContext(ctx).Exec(`UPDATE memory_item
		SET embedding=?::vector,embedding_model=?,updated_at=?
		WHERE id=? AND content_hash=? AND status='active'`, vec, model, at, id, contentHash)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return memory.ErrNotFound
	}
	return nil
}

func vectorString(values []float32) (string, error) {
	if len(values) == 0 {
		return "", nil
	}
	if len(values) != 1024 {
		return "", fmt.Errorf("向量维度为 %d，baseline 要求 1024", len(values))
	}
	var b strings.Builder
	b.Grow(len(values) * 12)
	b.WriteByte('[')
	for i, value := range values {
		if i > 0 {
			b.WriteByte(',')
		}
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return "", errors.New("向量包含 NaN/Inf")
		}
		b.WriteString(strconv.FormatFloat(float64(value), 'f', 6, 32))
	}
	b.WriteByte(']')
	return b.String(), nil
}

var _ memory.EmbeddingStore = (*MemoryStore)(nil)
