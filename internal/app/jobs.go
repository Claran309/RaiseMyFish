package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/llmmeta"
	"RaiseMyFish/internal/runtime/jobs"
)

const (
	jobShadowEmbedding = "memory.shadow_embedding"
	jobEmbedding       = "memory.embedding"
	jobSummary         = "memory.summary"
	jobReflection      = "self.reflection"
	jobCleanup         = "memory.cleanup"
	jobExtract         = "memory.extract"
)

type embeddingJobPayload struct {
	MemoryID    string `json:"memory_id"`
	ContentHash string `json:"content_hash"`
}

func (a *App) initJobs() error {
	if a.Stores.Jobs == nil {
		return nil
	}
	a.jobMu.Lock()
	if a.queuedJobs == nil {
		a.queuedJobs = map[string]time.Time{}
	}
	if a.lastJobKey == nil {
		a.lastJobKey = map[string]string{}
	}
	a.jobMu.Unlock()
	runner, err := jobs.NewRunner(a.Stores.Jobs, map[string]jobs.Handler{
		jobEmbedding:       a.handleEmbeddingJob,
		jobShadowEmbedding: a.handleShadowEmbeddingJob,
		jobSummary:         a.handleSummaryJob,
		jobReflection:      a.handleReflectionJob,
		jobCleanup:         a.handleCleanupJob,
		jobExtract:         a.handleExtractJob,
	}, "fishd", 3, a.Metrics, a.Now)
	if err != nil {
		return fmt.Errorf("装配异步任务执行器：%w", err)
	}
	a.Jobs = runner
	return nil
}

// 每轮至多三次尝试，操作和两次退避共用同一个截止时间。
func retryRuntime(ctx context.Context, op func(context.Context) error) error {
	return retryWithin(ctx, 10*time.Second, op)
}

func retryWithin(ctx context.Context, window time.Duration, op func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	for failures := 0; ; failures++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := op(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil || failures >= 2 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond << failures):
		}
	}
}

func (a *App) runJobs(ctx context.Context) error {
	if a.Jobs == nil {
		return nil
	}
	jobTick := time.NewTicker(time.Second)
	defer jobTick.Stop()
	embedEvery := 60 * time.Second
	if a.Config.Memory.EmbeddingBackfillSeconds > 0 {
		embedEvery = time.Duration(a.Config.Memory.EmbeddingBackfillSeconds) * time.Second
	}
	embedTick := time.NewTicker(embedEvery)
	defer embedTick.Stop()
	extractTick := time.NewTicker(30 * time.Second)
	defer extractTick.Stop()
	summaryTick := time.NewTicker(time.Hour)
	defer summaryTick.Stop()
	cleanupTick := time.NewTicker(time.Hour)
	defer cleanupTick.Stop()
	reflectionTick := time.NewTicker(6 * time.Hour)
	defer reflectionTick.Stop()

	// 单轮串行领取最多八个任务，为模型调用保留独立的批次窗口。
	step := func(ctx context.Context) error { _, err := a.Jobs.Step(ctx, 8); return err }
	if err := retryRuntime(ctx, func(ctx context.Context) error { return a.enqueuePeriodicJobs(ctx, true) }); err != nil {
		return fmt.Errorf("入队启动异步任务：%w", err)
	}
	if err := retryWithin(ctx, 10*time.Minute, step); err != nil {
		return fmt.Errorf("执行异步任务：%w", err)
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-jobTick.C:
			if err := retryWithin(ctx, 10*time.Minute, step); err != nil {
				return fmt.Errorf("执行异步任务：%w", err)
			}
		case <-embedTick.C:
			if err := retryRuntime(ctx, func(ctx context.Context) error { return a.enqueuePendingEmbeddings(ctx, 100) }); err != nil {
				return fmt.Errorf("入队记忆向量任务：%w", err)
			}
		case <-extractTick.C:
			if err := retryRuntime(ctx, func(ctx context.Context) error { return a.enqueueMemoryExtract(ctx) }); err != nil {
				return fmt.Errorf("入队记忆提炼任务：%w", err)
			}
		case <-summaryTick.C:
			if err := retryRuntime(ctx, func(ctx context.Context) error {
				return a.enqueueKeyedJob(ctx, jobSummary, "summary:"+a.Now().UTC().Format("20060102"),
					json.RawMessage(`{"resolution":"day"}`), a.Now().UTC())
			}); err != nil {
				return fmt.Errorf("入队日摘要任务：%w", err)
			}
		case <-cleanupTick.C:
			if err := retryRuntime(ctx, func(ctx context.Context) error { return a.enqueueCleanup(ctx) }); err != nil {
				return fmt.Errorf("入队记忆清理任务：%w", err)
			}
		case <-reflectionTick.C:
			if err := retryRuntime(ctx, func(ctx context.Context) error { return a.enqueueReflection(ctx) }); err != nil {
				return fmt.Errorf("入队反思任务：%w", err)
			}
		}
	}
}

func (a *App) enqueuePeriodicJobs(ctx context.Context, startup bool) error {
	if err := a.enqueuePendingEmbeddings(ctx, 100); err != nil {
		return err
	}
	if err := a.enqueueMemoryExtract(ctx); err != nil {
		return err
	}
	now := a.Now().UTC()
	if startup {
		if err := a.enqueueKeyedJob(ctx, jobSummary, "summary:"+now.Format("20060102"),
			json.RawMessage(`{"resolution":"day"}`), now); err != nil {
			return err
		}
		if err := a.enqueueCleanup(ctx); err != nil {
			return err
		}
	}
	return a.enqueueReflection(ctx)
}

func (a *App) enqueuePendingEmbeddings(ctx context.Context, limit int) error {
	if a.Embedder == nil || a.Stores.Jobs == nil {
		return nil
	}
	if s, ok := a.Stores.Experiences.(memory.ShadowEmbeddingStore); ok {
		refs, err := s.PendingShadowEmbeddings(ctx, limit)
		if err != nil {
			return fmt.Errorf("扫描待回填记忆: %w", err)
		}
		for _, ref := range refs {
			payload, err := json.Marshal(ref)
			if err != nil {
				return err
			}
			now := a.Now().UTC()
			key := jobShadowEmbedding + string(payload)
			if !a.reserveEmbedding(key, now) {
				continue
			}
			if _, err = a.Stores.Jobs.Enqueue(ctx, jobShadowEmbedding, payload, now); err != nil {
				a.jobMu.Lock()
				delete(a.queuedJobs, key)
				a.jobMu.Unlock()
				return err
			}
		}
	}
	if a.Stores.Memory == nil {
		return nil
	}
	store, ok := a.Stores.Memory.(memory.EmbeddingStore)
	if !ok {
		return nil
	}
	pending, err := store.PendingEmbeddings(ctx, a.Embedder.Model(), limit)
	if err != nil {
		return err
	}
	for _, item := range pending {
		key := "embedding:" + item.ID + ":" + item.ContentHash
		now := a.Now().UTC()
		if !a.reserveEmbedding(key, now) {
			continue
		}
		payload, _ := json.Marshal(embeddingJobPayload{MemoryID: item.ID, ContentHash: item.ContentHash})
		if _, err := a.Stores.Jobs.Enqueue(ctx, jobEmbedding, payload, now); err != nil {
			a.jobMu.Lock()
			if a.queuedJobs[key].Equal(now) {
				delete(a.queuedJobs, key)
			}
			a.jobMu.Unlock()
			return err
		}
	}
	return nil
}

func (a *App) enqueueCleanup(ctx context.Context) error {
	key := "cleanup:" + a.Now().UTC().Format("2006010215")
	return a.enqueueKeyedJob(ctx, jobCleanup, key, json.RawMessage(`{"action":"sweep"}`), a.Now().UTC())
}

func (a *App) enqueueReflection(ctx context.Context) error {
	if !a.LLMEnabled || a.Reasoner == nil {
		return nil
	}
	now := a.Now().UTC()
	period := fmt.Sprintf("%04d%02d%02d%02d", now.Year(), now.Month(), now.Day(), now.Hour()/6)
	return a.enqueueKeyedJob(ctx, jobReflection, "reflection:"+period,
		json.RawMessage(`{"scope":"self"}`), now)
}

func (a *App) enqueueKeyedJob(ctx context.Context, kind, key string, payload json.RawMessage, runAt time.Time) error {
	if a.Stores.Jobs == nil {
		return nil
	}
	a.jobMu.Lock()
	if a.lastJobKey == nil {
		a.lastJobKey = map[string]string{}
	}
	if a.lastJobKey[kind] == key {
		a.jobMu.Unlock()
		return nil
	}
	a.jobMu.Unlock()
	if _, err := a.Stores.Jobs.Enqueue(ctx, kind, payload, runAt); err != nil {
		return err
	}
	a.jobMu.Lock()
	a.lastJobKey[kind] = key
	a.jobMu.Unlock()
	return nil
}

func (a *App) handleEmbeddingJob(ctx context.Context, job jobs.Job) error {
	if a.Embedder == nil || a.Stores.Memory == nil {
		return nil
	}
	store, ok := a.Stores.Memory.(memory.EmbeddingStore)
	if !ok {
		return nil
	}
	var payload embeddingJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil || strings.TrimSpace(payload.MemoryID) == "" {
		return errors.New("embedding 任务 payload 无效")
	}
	item, err := a.Stores.Memory.Get(ctx, payload.MemoryID)
	if errors.Is(err, memory.ErrNotFound) {
		a.clearEmbeddingQueued(payload)
		return nil
	}
	if err != nil {
		return err
	}
	if payload.ContentHash != "" && payload.ContentHash != item.ContentHash {
		a.clearEmbeddingQueued(payload)
		return nil
	}
	embedCtx := llmmeta.WithCall(ctx, llmmeta.Call{
		Purpose:       llmmeta.PurposeEmbedIndex,
		CorrelationID: llmmeta.SafeCorrelationID(item.ID),
	})
	vectors, err := a.Embedder.Embed(embedCtx, []string{item.Content})
	if err != nil {
		if a.Metrics != nil {
			a.Metrics.IncVectorFailure()
		}
		return err
	}
	if len(vectors) != 1 || len(vectors[0]) == 0 {
		return errors.New("embedding 返回条数为空")
	}
	err = store.UpdateEmbedding(ctx, item.ID, item.ContentHash, a.Embedder.Model(), vectors[0], a.Now().UTC())
	if errors.Is(err, memory.ErrNotFound) {
		a.clearEmbeddingQueued(payload)
		return nil
	}
	if err != nil {
		return err
	}
	a.clearEmbeddingQueued(payload)
	return nil
}

func (a *App) clearEmbeddingQueued(payload embeddingJobPayload) {
	key := "embedding:" + payload.MemoryID + ":" + payload.ContentHash
	a.jobMu.Lock()
	delete(a.queuedJobs, key)
	a.jobMu.Unlock()
}

func (a *App) handleSummaryJob(ctx context.Context, _ jobs.Job) error {
	if err := a.RefreshDaySummary(ctx); err != nil {
		return err
	}
	return a.RefreshModelDaySummary(ctx)
}

func (a *App) handleCleanupJob(ctx context.Context, _ jobs.Job) error {
	now := a.Now().UTC()
	if a.Stores.Memory != nil {
		if _, err := a.Stores.Memory.Sweep(ctx, now, 500); err != nil {
			return err
		}
	}
	if a.Stores.Retention == nil {
		return nil
	}
	r := a.Config.Retention
	cutoff := func(days int) time.Time { return now.AddDate(0, 0, -days) }
	if r.ContextSnapshotDays <= 0 || r.GateDecisionDays <= 0 || r.DeliveryAttemptDays <= 0 {
		return errors.New("缺少有效保留天数")
	}
	for range 20 {
		n, err := a.Stores.Retention.CleanupBatch(ctx, cutoff(r.ContextSnapshotDays), cutoff(r.GateDecisionDays), cutoff(r.DeliveryAttemptDays), 500)
		if err != nil {
			return fmt.Errorf("清理过期运行记录：%w", err)
		}
		if n < 500 {
			break
		}
	}
	return nil
}

func (a *App) handleReflectionJob(ctx context.Context, _ jobs.Job) error {
	if !a.LLMEnabled || a.Reasoner == nil {
		return nil
	}
	return a.reflectOnce(ctx)
}

// 先占位再入队，失败回滚。死信等未走成功回调的键一小时后可重新入队。
func (a *App) reserveEmbedding(key string, now time.Time) bool {
	a.jobMu.Lock()
	defer a.jobMu.Unlock()
	var oldest string
	for k, at := range a.queuedJobs {
		if now.Sub(at) >= time.Hour {
			delete(a.queuedJobs, k)
			continue
		}
		if oldest == "" || at.Before(a.queuedJobs[oldest]) || at.Equal(a.queuedJobs[oldest]) && k < oldest {
			oldest = k
		}
	}
	if _, ok := a.queuedJobs[key]; ok {
		return false
	}
	if len(a.queuedJobs) >= 1024 {
		delete(a.queuedJobs, oldest)
	}
	a.queuedJobs[key] = now
	return true
}

func (a *App) handleShadowEmbeddingJob(ctx context.Context, job jobs.Job) error {
	s, ok := a.Stores.Experiences.(memory.ShadowEmbeddingStore)
	if !ok || a.Embedder == nil {
		return nil
	}
	var ref memory.ShadowEmbeddingRef
	if json.Unmarshal(job.Payload, &ref) != nil || ref.ID == "" {
		return errors.New("影子向量任务无效")
	}
	text, err := s.ShadowEmbeddingText(ctx, ref)
	if err != nil {
		return err
	}
	if text != "" {
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		vectors, err := a.Embedder.Embed(llmmeta.WithCall(call, llmmeta.Call{Purpose: llmmeta.PurposeEmbedIndex, CorrelationID: llmmeta.SafeCorrelationID(ref.ID)}), []string{text})
		if err != nil {
			if a.Metrics != nil {
				a.Metrics.IncVectorFailure()
			}
			return fmt.Errorf("回填记忆向量: %w", err)
		}
		if len(vectors) != 1 {
			return errors.New("向量条数无效")
		}
		if err = s.FillShadowEmbedding(ctx, ref, text, vectors[0]); err != nil {
			return err
		}
	}
	payload, err := json.Marshal(ref)
	if err != nil {
		return err
	}
	a.jobMu.Lock()
	delete(a.queuedJobs, jobShadowEmbedding+string(payload))
	a.jobMu.Unlock()
	return nil
}
