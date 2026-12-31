package postgres

import (
	"context"
	"strings"
	"time"

	"RaiseMyFish/internal/obs"
	"gorm.io/gorm"
)

// UsageStore 实现 obs.UsageStore，复用现有 llm_usage 表。
type UsageStore struct{ db *gorm.DB }

// RecordUsage 幂等写入一次模型调用记录；dedupe_key 冲突时跳过并返回 inserted=false。
func (s *UsageStore) RecordUsage(ctx context.Context, rec obs.LLMUsageRecord) (bool, error) {
	rec = obs.NormalizeUsageRecord(rec, time.Now().UTC())
	prompt, completion, cached := 0, 0, 0
	if rec.PromptTokens != nil {
		prompt = *rec.PromptTokens
	}
	if rec.CompletionTokens != nil {
		completion = *rec.CompletionTokens
	}
	if rec.CachedPromptTokens != nil {
		cached = *rec.CachedPromptTokens
	}
	res := s.db.WithContext(ctx).Exec(`INSERT INTO llm_usage(
		trace_id,context_id,model,purpose,
		prompt_tokens,completion_tokens,cached_prompt_tokens,
		prompt_tokens_known,completion_tokens_known,cached_known,usage_known,
		request_id,dedupe_key,latency_ms,ok,error_code,created_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT (dedupe_key) WHERE dedupe_key <> '' DO NOTHING`,
		rec.TraceID, rec.ContextID, rec.Model, rec.Purpose,
		prompt, completion, cached,
		rec.PromptKnown, rec.CompletionKnown, rec.CachedKnown, rec.UsageKnown,
		rec.RequestID, rec.DedupeKey, rec.LatencyMS, rec.OK, rec.ErrorCode, rec.CreatedAt,
	)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// SummarizeUsage 在数据库侧按模型和用途聚合并生成总览、分类、用途、模型汇总。
func (s *UsageStore) SummarizeUsage(ctx context.Context, q obs.UsageQuery) (obs.UsageSummary, error) {
	where, args := usageWhere(q)
	var rows []struct {
		Peak                     bool
		Purpose                  string
		Model                    string
		Calls                    int64
		OKCalls                  int64
		FailedCalls              int64
		KnownUsageCalls          int64
		UnknownUsageCalls        int64
		PromptKnownCalls         int64
		CachedKnownCalls         int64
		CompletionKnownCalls     int64
		CacheUnknownPromptCalls  int64
		PromptTokens             int64
		CachedPromptTokens       int64
		UncachedPromptTokens     int64
		CacheUnknownPromptTokens int64
		CompletionTokens         int64
	}
	sql := `SELECT
 (EXTRACT(ISODOW FROM created_at AT TIME ZONE 'Asia/Shanghai')<=5 AND EXTRACT(HOUR FROM created_at AT TIME ZONE 'Asia/Shanghai') IN (9,10,11,14,15,16,17)) AS peak,
		purpose,
		model,
		COUNT(*) AS calls,
		SUM(CASE WHEN ok THEN 1 ELSE 0 END) AS ok_calls,
		SUM(CASE WHEN ok THEN 0 ELSE 1 END) AS failed_calls,
		SUM(CASE WHEN usage_known THEN 1 ELSE 0 END) AS known_usage_calls,
		SUM(CASE WHEN usage_known THEN 0 ELSE 1 END) AS unknown_usage_calls,
		SUM(CASE WHEN prompt_tokens_known THEN 1 ELSE 0 END) AS prompt_known_calls,
		SUM(CASE WHEN cached_known THEN 1 ELSE 0 END) AS cached_known_calls,
		SUM(CASE WHEN completion_tokens_known THEN 1 ELSE 0 END) AS completion_known_calls,
		SUM(CASE WHEN prompt_tokens_known AND NOT cached_known THEN 1 ELSE 0 END) AS cache_unknown_prompt_calls,
		COALESCE(SUM(CASE WHEN prompt_tokens_known THEN prompt_tokens ELSE 0 END), 0) AS prompt_tokens,
		COALESCE(SUM(CASE WHEN cached_known THEN cached_prompt_tokens ELSE 0 END), 0) AS cached_prompt_tokens,
		COALESCE(SUM(CASE WHEN prompt_tokens_known AND cached_known THEN GREATEST(0, prompt_tokens - cached_prompt_tokens) ELSE 0 END), 0) AS uncached_prompt_tokens,
		COALESCE(SUM(CASE WHEN prompt_tokens_known AND NOT cached_known THEN prompt_tokens ELSE 0 END), 0) AS cache_unknown_prompt_tokens,
		COALESCE(SUM(CASE WHEN completion_tokens_known THEN completion_tokens ELSE 0 END), 0) AS completion_tokens
	FROM llm_usage` + where + ` GROUP BY purpose, model, peak`
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return obs.UsageSummary{}, err
	}
	summary := obs.NewUsageSummary()
	for _, row := range rows {
		delta := obs.UsageBucket{
			Calls:                    row.Calls,
			OKCalls:                  row.OKCalls,
			FailedCalls:              row.FailedCalls,
			KnownUsageCalls:          row.KnownUsageCalls,
			UnknownUsageCalls:        row.UnknownUsageCalls,
			PromptKnownCalls:         row.PromptKnownCalls,
			CachedKnownCalls:         row.CachedKnownCalls,
			CompletionKnownCalls:     row.CompletionKnownCalls,
			CacheUnknownPromptCalls:  row.CacheUnknownPromptCalls,
			PromptTokens:             row.PromptTokens,
			CachedPromptTokens:       row.CachedPromptTokens,
			UncachedPromptTokens:     row.UncachedPromptTokens,
			CacheUnknownPromptTokens: row.CacheUnknownPromptTokens,
			CompletionTokens:         row.CompletionTokens,
			TotalTokens:              row.PromptTokens + row.CompletionTokens,
		}
		mergeUsageBucket(&summary.Total, delta)
		purpose := strings.TrimSpace(row.Purpose)
		if purpose == "" {
			purpose = "unknown"
		}
		cat := obs.UsageCategory(purpose)
		catBucket := summary.ByCategory[cat]
		catBucket.Key = cat
		mergeUsageBucket(&catBucket, delta)
		summary.ByCategory[cat] = catBucket

		purposeBucket := summary.ByPurpose[purpose]
		purposeBucket.Key = purpose
		mergeUsageBucket(&purposeBucket, delta)
		summary.ByPurpose[purpose] = purposeBucket

		model := strings.TrimSpace(row.Model)
		modelBucket := summary.ByModel[model]
		modelBucket.Key = model
		mergeUsageBucket(&modelBucket, delta)
		summary.ByModel[model] = modelBucket
		if row.Peak {
			peak := summary.PeakByModel[model]
			mergeUsageBucket(&peak, delta)
			summary.PeakByModel[model] = peak
		}
	}
	return summary, nil
}

// ListUsage 按时间倒序返回最近持久化调用记录。
func (s *UsageStore) ListUsage(ctx context.Context, q obs.UsageQuery) ([]obs.LLMUsageRecord, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	where, args := usageWhere(q)
	args = append(args, limit)
	var rows []struct {
		ID                    int64
		TraceID               string
		ContextID             string
		Model                 string
		Purpose               string
		PromptTokens          int
		CompletionTokens      int
		CachedPromptTokens    int
		PromptTokensKnown     bool
		CompletionTokensKnown bool
		CachedKnown           bool
		UsageKnown            bool
		RequestID             string
		DedupeKey             string
		LatencyMS             int
		OK                    bool
		ErrorCode             string
		CreatedAt             time.Time
	}
	sql := `SELECT id,trace_id,context_id,model,purpose,
		prompt_tokens,completion_tokens,cached_prompt_tokens,
		prompt_tokens_known,completion_tokens_known,cached_known,usage_known,
		request_id,dedupe_key,latency_ms,ok,error_code,created_at
		FROM llm_usage` + where + ` ORDER BY created_at DESC, id DESC LIMIT ?`
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]obs.LLMUsageRecord, 0, len(rows))
	for _, row := range rows {
		rec := obs.LLMUsageRecord{
			ID:              row.ID,
			TraceID:         row.TraceID,
			ContextID:       row.ContextID,
			Model:           row.Model,
			Purpose:         row.Purpose,
			Category:        obs.UsageCategory(row.Purpose),
			RequestID:       row.RequestID,
			DedupeKey:       row.DedupeKey,
			PromptKnown:     row.PromptTokensKnown,
			CompletionKnown: row.CompletionTokensKnown,
			CachedKnown:     row.CachedKnown,
			UsageKnown:      row.UsageKnown,
			LatencyMS:       row.LatencyMS,
			OK:              row.OK,
			ErrorCode:       row.ErrorCode,
			CreatedAt:       row.CreatedAt.UTC(),
		}
		if row.PromptTokensKnown {
			v := row.PromptTokens
			rec.PromptTokens = &v
		}
		if row.CompletionTokensKnown {
			v := row.CompletionTokens
			rec.CompletionTokens = &v
		}
		if row.CachedKnown {
			v := row.CachedPromptTokens
			rec.CachedPromptTokens = &v
		}
		out = append(out, rec)
	}
	return out, nil
}

func usageWhere(q obs.UsageQuery) (string, []any) {
	conds := []string{}
	args := []any{}
	if q.Since != nil {
		conds = append(conds, "created_at >= ?")
		args = append(args, q.Since.UTC())
	}
	if q.Until != nil {
		conds = append(conds, "created_at <= ?")
		args = append(args, q.Until.UTC())
	}
	if purpose := strings.TrimSpace(q.Purpose); purpose != "" {
		conds = append(conds, "purpose = ?")
		args = append(args, purpose)
	}
	if model := strings.TrimSpace(q.Model); model != "" {
		conds = append(conds, "model = ?")
		args = append(args, model)
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func mergeUsageBucket(dst *obs.UsageBucket, src obs.UsageBucket) {
	dst.Calls += src.Calls
	dst.OKCalls += src.OKCalls
	dst.FailedCalls += src.FailedCalls
	dst.KnownUsageCalls += src.KnownUsageCalls
	dst.UnknownUsageCalls += src.UnknownUsageCalls
	dst.PromptKnownCalls += src.PromptKnownCalls
	dst.CachedKnownCalls += src.CachedKnownCalls
	dst.CompletionKnownCalls += src.CompletionKnownCalls
	dst.CacheUnknownPromptCalls += src.CacheUnknownPromptCalls
	dst.PromptTokens += src.PromptTokens
	dst.CachedPromptTokens += src.CachedPromptTokens
	dst.UncachedPromptTokens += src.UncachedPromptTokens
	dst.CacheUnknownPromptTokens += src.CacheUnknownPromptTokens
	dst.CompletionTokens += src.CompletionTokens
	dst.TotalTokens += src.TotalTokens
}

var _ obs.UsageStore = (*UsageStore)(nil)
