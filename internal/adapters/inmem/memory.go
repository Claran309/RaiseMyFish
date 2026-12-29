package inmem

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
)

// MemoryStore 实现 memory.Repository。
type MemoryStore struct{ db *database }

// Upsert 幂等写入记忆。
func (s *MemoryStore) Upsert(ctx context.Context, item memory.Item) (memory.Item, error) {
	if err := ctx.Err(); err != nil {
		return memory.Item{}, err
	}
	item, err := item.Normalize(s.db.currentTime())
	if err != nil {
		return memory.Item{}, err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if existing, ok := s.db.memories[item.ID]; ok {
		if existing.ContentHash == item.ContentHash || existing.Content == item.Content {
			if item.Importance > existing.Importance || item.Strength > existing.Strength {
				existing.Importance = item.Importance
				existing.Strength = item.Strength
				existing.UpdatedAt = item.UpdatedAt
				s.db.memories[item.ID] = existing
			}
			return existing, nil
		}
	}
	s.db.memories[item.ID] = item
	return item, nil
}

// Get 返回记忆。
func (s *MemoryStore) Get(ctx context.Context, id string) (memory.Item, error) {
	if err := ctx.Err(); err != nil {
		return memory.Item{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	item, ok := s.db.memories[id]
	if !ok {
		return memory.Item{}, memory.ErrNotFound
	}
	return item, nil
}

// Search 按 scope 与混合分数检索。
func (s *MemoryStore) Search(ctx context.Context, q memory.Query) ([]memory.Scored, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := memory.ValidateQuery(q); err != nil {
		return nil, err
	}
	if q.Limit <= 0 {
		q.Limit = 10
	}
	now := q.Now
	if now.IsZero() {
		now = s.db.currentTime()
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	relationshipDist := 0.0
	if q.Audience.ActorID != "" && q.ThreadID != "" {
		rel := s.db.relationships[relationshipKey(q.ThreadID, q.Audience.ActorID)]
		relationshipDist = (rel.Familiarity + rel.Trust + rel.Affinity) / 3
	}
	preferenceOwner := q.PreferenceOwner()
	out := make([]memory.Scored, 0, len(s.db.memories))
	for _, item := range s.db.memories {
		if item.Status != memory.StatusActive {
			continue
		}
		if item.ValidTo != nil && !item.ValidTo.After(now) {
			continue
		}
		if !event.Visible(item.Scope, item.OwnerID, q.Audience) {
			continue
		}
		if preferenceOwner != "" && item.Kind == memory.KindPreference && item.OwnerID != preferenceOwner {
			continue
		}
		if item.Scope == event.ScopeRoom {
			if item.ThreadID == "" {
				continue
			}
			if q.Audience.VerifiedDM() {
				if item.OwnerID != q.Audience.ActorID || strings.HasPrefix(item.ThreadID, "qq:") != (q.Audience.Channel == event.ChannelQQ) {
					continue
				}
				if q.ThreadID != "" && q.ThreadID != q.Audience.ThreadID && q.ThreadID != item.ThreadID {
					continue
				}
			} else if item.ThreadID != q.Audience.ThreadID || q.ThreadID != "" && q.ThreadID != item.ThreadID {
				continue
			}
		}
		if item.Scope == event.ScopeUserPrivate && item.ThreadID != "" && (item.ThreadID != q.Audience.ThreadID || q.ThreadID != "" && q.ThreadID != item.ThreadID) {
			continue
		}
		if !containsMemoryKind(q.Kinds, item.Kind) {
			continue
		}
		textScore := textSimilarity(q.Text, item.Content)
		vectorScore := 0.0
		if len(q.Embedding) > 0 && len(q.Embedding) == len(item.Embedding) {
			vectorScore = cosine(q.Embedding, item.Embedding)
		}
		if q.Text != "" && textScore == 0 && vectorScore == 0 {
			continue
		}
		scored := memory.Scored{
			Item: item, Vector: vectorScore, Text: textScore,
			Freshness: memory.Freshness(item, now), Importance: item.Importance,
			Relationship: relationshipDist, ScopeMatch: 1, Access: memory.AccessBoost(item.AccessCount),
		}
		scored.Score = memory.HybridScore(scored, now)
		if q.Text != "" {
			scored.Score += 0.1 * textScore
		}
		out = append(out, scored)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score == out[j].Score {
			return out[i].Item.ID < out[j].Item.ID
		}
		return out[i].Score > out[j].Score
	})
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

// Archive 归档记忆。
func (s *MemoryStore) Archive(ctx context.Context, id string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	item, ok := s.db.memories[id]
	if !ok {
		return memory.ErrNotFound
	}
	if memory.NeverArchive(item.Kind) {
		item.Strength = 0.1
	} else {
		item.Status = memory.StatusArchived
	}
	item.UpdatedAt = at
	s.db.memories[id] = item
	return nil
}

// Touch 强化访问。
func (s *MemoryStore) Touch(ctx context.Context, ids []string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	for _, id := range ids {
		item, ok := s.db.memories[id]
		if !ok {
			continue
		}
		item.AccessCount++
		item.LastAccessedAt = &at
		item.Strength = math.Min(1, item.Strength+0.05)
		s.db.memories[id] = item
	}
	return nil
}

// SaveEvidence 保存记忆证据。
func (s *MemoryStore) SaveEvidence(ctx context.Context, evidence []memory.Evidence) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	for _, e := range evidence {
		s.db.memoryEvidence[e.MemoryID] = append(s.db.memoryEvidence[e.MemoryID], e)
	}
	return nil
}

// Evidence 返回记忆证据。
func (s *MemoryStore) Evidence(ctx context.Context, memoryID string) ([]memory.Evidence, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	return append([]memory.Evidence(nil), s.db.memoryEvidence[memoryID]...), nil
}

// SaveSummary 保存摘要。
func (s *MemoryStore) SaveSummary(ctx context.Context, summary memory.Summary) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	for i := range s.db.summaries {
		if s.db.summaries[i].ID == summary.ID {
			s.db.summaries[i] = summary
			return nil
		}
	}
	s.db.summaries = append(s.db.summaries, summary)
	return nil
}

// LatestSummaries 返回最近摘要。
func (s *MemoryStore) LatestSummaries(ctx context.Context, threadID, resolution string, limit int) ([]memory.Summary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]memory.Summary, 0, limit)
	for i := len(s.db.summaries) - 1; i >= 0; i-- {
		summary := s.db.summaries[i]
		if threadID != "" && summary.ThreadID != threadID {
			continue
		}
		if resolution != "" && summary.Resolution != resolution {
			continue
		}
		out = append(out, summary)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// SaveLink 保存关系边。
func (s *MemoryStore) SaveLink(ctx context.Context, link memory.Link) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.links[link.FromID] = append(s.db.links[link.FromID], link)
	return nil
}

// Links 返回一跳关系。
func (s *MemoryStore) Links(ctx context.Context, fromID string, limit int) ([]memory.Link, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := append([]memory.Link(nil), s.db.links[fromID]...)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Sweep 执行衰弱/归档；边界、承诺与核心记忆只降强度。
func (s *MemoryStore) Sweep(ctx context.Context, now time.Time, limit int) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if limit <= 0 || limit > 5000 {
		limit = 500
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	n := 0
	for id, item := range s.db.memories {
		if item.Status != memory.StatusActive {
			continue
		}
		next := memory.ApplyForgetting(item, now)
		if next.Status != item.Status || next.Strength != item.Strength {
			s.db.memories[id] = next
			n++
		}
		if n >= limit {
			break
		}
	}
	return n, nil
}

// PendingEmbeddings 返回尚未按当前模型向量化的活跃记忆。
func (s *MemoryStore) PendingEmbeddings(ctx context.Context, model string, limit int) ([]memory.EmbeddingPending, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]memory.EmbeddingPending, 0, limit)
	for _, item := range s.db.memories {
		if item.Status != memory.StatusActive {
			continue
		}
		if len(item.Embedding) > 0 && (model == "" || item.EmbeddingModel == model) {
			continue
		}
		out = append(out, memory.EmbeddingPending{
			ID: item.ID, Content: item.Content, ContentHash: item.ContentHash,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// UpdateEmbedding 仅当内容哈希仍匹配时写入向量，避免覆盖新内容。
func (s *MemoryStore) UpdateEmbedding(ctx context.Context, id, contentHash, model string, embedding []float32, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	item, ok := s.db.memories[id]
	if !ok {
		return memory.ErrNotFound
	}
	if contentHash != "" && item.ContentHash != contentHash {
		return memory.ErrNotFound
	}
	item.Embedding = append([]float32(nil), embedding...)
	item.EmbeddingModel = model
	item.UpdatedAt = at
	s.db.memories[id] = item
	return nil
}

func containsMemoryKind(values []memory.Kind, target memory.Kind) bool {
	if len(values) == 0 {
		return true
	}
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}

func textSimilarity(query, content string) float64 {
	query = strings.ToLower(strings.TrimSpace(query))
	content = strings.ToLower(strings.TrimSpace(content))
	if query == "" {
		return 0
	}
	if strings.Contains(content, query) {
		return 1
	}
	runes := []rune(query)
	if len(runes) < 2 {
		return 0
	}
	hits := 0
	total := 0
	for i := 0; i+1 < len(runes); i++ {
		total++
		if strings.Contains(content, string(runes[i:i+2])) {
			hits++
		}
	}
	if total == 0 {
		return 0
	}
	return float64(hits) / float64(total)
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// ListItems 实现 memory.OperatorStore；公私隔离在查询层强制执行。
func (s *MemoryStore) ListItems(ctx context.Context, f memory.ListFilter) (memory.ListResult, error) {
	if err := ctx.Err(); err != nil {
		return memory.ListResult{}, err
	}
	if f.Scope == event.ScopeUserPrivate && !f.IncludePrivate {
		return memory.ListResult{Items: []memory.Item{}, Total: 0}, nil
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	query := strings.ToLower(strings.TrimSpace(f.Query))
	threadID := strings.TrimSpace(f.ThreadID)
	ownerID := strings.TrimSpace(f.OwnerID)

	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	matched := make([]memory.Item, 0, len(s.db.memories))
	for _, item := range s.db.memories {
		if !f.IncludePrivate && item.Scope == event.ScopeUserPrivate {
			continue
		}
		if f.Scope != "" && item.Scope != f.Scope {
			continue
		}
		if f.Kind != "" && item.Kind != f.Kind {
			continue
		}
		if f.Status != "" && item.Status != f.Status {
			continue
		}
		if threadID != "" && item.ThreadID != threadID {
			continue
		}
		if ownerID != "" && item.OwnerID != ownerID {
			continue
		}
		if query != "" {
			if !strings.Contains(strings.ToLower(item.Content), query) &&
				!strings.Contains(strings.ToLower(item.ID), query) &&
				!strings.Contains(strings.ToLower(item.OwnerID), query) &&
				!strings.Contains(strings.ToLower(item.ThreadID), query) {
				continue
			}
		}
		matched = append(matched, item)
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].UpdatedAt.Equal(matched[j].UpdatedAt) {
			return matched[i].ID > matched[j].ID
		}
		return matched[i].UpdatedAt.After(matched[j].UpdatedAt)
	})
	total := len(matched)
	if offset >= total {
		return memory.ListResult{Items: []memory.Item{}, Total: total}, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return memory.ListResult{Items: append([]memory.Item(nil), matched[offset:end]...), Total: total}, nil
}

var _ memory.Repository = (*MemoryStore)(nil)
var _ memory.EmbeddingStore = (*MemoryStore)(nil)
var _ memory.OperatorStore = (*MemoryStore)(nil)
