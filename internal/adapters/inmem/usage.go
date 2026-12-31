package inmem

import (
	"context"
	"sort"
	"strings"

	"RaiseMyFish/internal/obs"
)

// UsageStore 实现 obs.UsageStore，与 PostgreSQL llm_usage 去重和聚合语义一致。
type UsageStore struct{ db *database }

// RecordUsage 幂等写入调用用量；dedupe_key 重复时返回 inserted=false。
func (s *UsageStore) RecordUsage(ctx context.Context, rec obs.LLMUsageRecord) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	rec = obs.NormalizeUsageRecord(rec, s.db.currentTime())
	if rec.DedupeKey != "" {
		if _, exists := s.db.usageDedupe[rec.DedupeKey]; exists {
			return false, nil
		}
		s.db.usageDedupe[rec.DedupeKey] = struct{}{}
	}
	s.db.usageSeq++
	rec.ID = s.db.usageSeq
	s.db.usages = append(s.db.usages, cloneUsageRecord(rec))
	return true, nil
}

// SummarizeUsage 按条件聚合用量。
func (s *UsageStore) SummarizeUsage(ctx context.Context, q obs.UsageQuery) (obs.UsageSummary, error) {
	if err := ctx.Err(); err != nil {
		return obs.UsageSummary{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	summary := obs.NewUsageSummary()
	for _, rec := range s.db.usages {
		if !matchUsageQuery(rec, q) {
			continue
		}
		summary.Total.AddRecord(rec)

		cat := obs.UsageCategory(rec.Purpose)
		cb := summary.ByCategory[cat]
		cb.Key = cat
		cb.AddRecord(rec)
		summary.ByCategory[cat] = cb

		purpose := strings.TrimSpace(rec.Purpose)
		if purpose == "" {
			purpose = "unknown"
		}
		pb := summary.ByPurpose[purpose]
		pb.Key = purpose
		pb.AddRecord(rec)
		summary.ByPurpose[purpose] = pb

		model := strings.TrimSpace(rec.Model)
		mb := summary.ByModel[model]
		mb.Key = model
		mb.AddRecord(rec)
		summary.ByModel[model] = mb
		if obs.BeijingPeak(rec.CreatedAt) {
			peak := summary.PeakByModel[model]
			peak.AddRecord(rec)
			summary.PeakByModel[model] = peak
		}
	}
	return summary, nil
}

// ListUsage 按时间倒序返回用量记录。
func (s *UsageStore) ListUsage(ctx context.Context, q obs.UsageQuery) ([]obs.LLMUsageRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]obs.LLMUsageRecord, 0, len(s.db.usages))
	for _, rec := range s.db.usages {
		if matchUsageQuery(rec, q) {
			out = append(out, cloneUsageRecord(rec))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func matchUsageQuery(rec obs.LLMUsageRecord, q obs.UsageQuery) bool {
	if q.Since != nil && rec.CreatedAt.Before(q.Since.UTC()) {
		return false
	}
	if q.Until != nil && rec.CreatedAt.After(q.Until.UTC()) {
		return false
	}
	if p := strings.TrimSpace(q.Purpose); p != "" && rec.Purpose != p {
		return false
	}
	if m := strings.TrimSpace(q.Model); m != "" && rec.Model != m {
		return false
	}
	return true
}

func cloneUsageRecord(rec obs.LLMUsageRecord) obs.LLMUsageRecord {
	if rec.PromptTokens != nil {
		v := *rec.PromptTokens
		rec.PromptTokens = &v
	}
	if rec.CompletionTokens != nil {
		v := *rec.CompletionTokens
		rec.CompletionTokens = &v
	}
	if rec.CachedPromptTokens != nil {
		v := *rec.CachedPromptTokens
		rec.CachedPromptTokens = &v
	}
	return rec
}

var _ obs.UsageStore = (*UsageStore)(nil)
