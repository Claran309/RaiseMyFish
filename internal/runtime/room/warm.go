package room

import (
	"context"
	"errors"
	"sort"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"go.uber.org/zap"
)

// Warm 使用默认有界参数恢复最近活跃场景。
func (m *Manager) Warm(ctx context.Context) error {
	_, err := m.WarmRecent(ctx, WarmOptions{})
	return err
}

// WarmRecent 恢复最近时间窗或带未结事项的活跃线程，只补快照之后的事件。
func (m *Manager) WarmRecent(ctx context.Context, opts WarmOptions) (WarmResult, error) {
	if ctx == nil {
		return WarmResult{}, errors.New("warm ctx 不能为空")
	}
	if opts.Window <= 0 {
		opts.Window = 72 * time.Hour
	}
	if opts.MaxThreads <= 0 {
		opts.MaxThreads = 32
	}
	if opts.ScanThreads <= 0 {
		opts.ScanThreads = opts.MaxThreads * 8
	}
	if opts.ScanThreads < opts.MaxThreads {
		opts.ScanThreads = opts.MaxThreads
	}
	if opts.ScanThreads > 512 {
		opts.ScanThreads = 512
	}
	if opts.MaxCatchupEvents <= 0 {
		opts.MaxCatchupEvents = 500
	}
	now := m.deps.Clock().UTC()
	cutoff := now.Add(-opts.Window)
	threads, err := m.deps.Scenes.ListThreads(ctx, opts.ScanThreads)
	if err != nil {
		return WarmResult{}, err
	}
	type candidate struct {
		thread   scene.Thread
		snapshot scene.Scene
		score    int
	}
	candidates := make([]candidate, 0, len(threads))
	result := WarmResult{Scanned: len(threads)}
	for _, thread := range threads {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		snapshot, err := m.deps.Scenes.Load(ctx, thread.ID)
		// 快照尚未落盘时保持 actor 未初始化，让第一条回放写入使用期望版本 0。
		if err != nil && !errors.Is(err, scene.ErrNotFound) {
			result.Skipped = append(result.Skipped, thread.ID)
			m.deps.Logger.Warn("跳过损坏的启动恢复线程", zap.String("thread_id", thread.ID))
			continue
		}
		openQuestions := len(scene.OpenQuestionsFor(snapshot))
		openCommitments := len(self.OpenCommitments(snapshot.Commitments, snapshot.ThreadID))
		activeAliases := len(self.ActiveFor(snapshot.Aliases, snapshot.ThreadID, now))
		activeBoundaries := len(self.ActiveBoundaries(snapshot.Boundaries, snapshot.ThreadID))
		recent := !thread.UpdatedAt.Before(cutoff)
		if !recent && openQuestions == 0 && openCommitments == 0 {
			continue
		}
		score := 0
		if recent {
			score += 3
		}
		score += capScore(openQuestions) * 4
		score += capScore(openCommitments) * 4
		score += capScore(activeAliases) * 2
		score += capScore(activeBoundaries) * 2
		candidates = append(candidates, candidate{thread: thread, snapshot: snapshot, score: score})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].thread.UpdatedAt.After(candidates[j].thread.UpdatedAt)
	})
	if len(candidates) > opts.MaxThreads {
		candidates = candidates[:opts.MaxThreads]
	}
	for _, item := range candidates {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		a, err := m.acquireOrCreate(item.thread) //nolint:contextcheck // 恢复阶段使用独立生命周期 context
		if err != nil {
			return result, err
		}
		afterSeq := a.restore(item.snapshot)
		events, err := m.deps.Events.List(ctx, event.Query{
			ThreadIDs: []string{item.thread.ID}, AfterSeq: afterSeq, Limit: opts.MaxCatchupEvents,
		})
		if err != nil {
			m.release(a)
			return result, err
		}
		for _, e := range events {
			msg := message{event: &e}
			a.pending.Add(1)
			select {
			case <-ctx.Done():
				a.pending.Add(-1)
				m.release(a)
				return result, ctx.Err()
			case a.queue <- msg:
			}
		}
		done := make(chan error, 1)
		select {
		case <-ctx.Done():
			m.release(a)
			return result, ctx.Err()
		case a.queue <- message{barrier: done}:
		}
		select {
		case <-ctx.Done():
			m.release(a)
			return result, ctx.Err()
		case err := <-done:
			if err != nil {
				m.release(a)
				m.evict(item.thread.ID, a)
				result.Skipped = append(result.Skipped, item.thread.ID)
				m.deps.Logger.Warn("启动恢复线程回放失败", zap.String("thread_id", item.thread.ID))
				continue
			}
		}
		m.release(a)
		result.Recovered++
		result.CatchupEvents += len(events)
	}
	return result, nil
}

func capScore(value int) int {
	if value > 5 {
		return 5
	}
	return value
}

func (m *Manager) sweepIdle(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, a := range m.actors {
		if a.refs != 0 || a.processing.Load() || a.pending.Load() != 0 || len(a.queue) != 0 {
			continue
		}
		if now.Sub(a.lastUsed) < m.deps.Options.ActorIdleTTL {
			continue
		}
		delete(m.actors, id)
		a.stop()
	}
}

func (m *Manager) evict(threadID string, target *actor) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.actors[threadID] == target {
		delete(m.actors, threadID)
		target.stop()
	}
}
