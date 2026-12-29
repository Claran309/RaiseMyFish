package room

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"RaiseMyFish/internal/core/action"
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

// WarmRecent 优先预热活跃线程，再补齐启动时日志上界内的待投影事件。
func (m *Manager) WarmRecent(ctx context.Context, opts WarmOptions) (WarmResult, error) {
	if ctx == nil {
		return WarmResult{}, errors.New("warm ctx 不能为空")
	}
	m.mu.Lock()
	if opts.AutoReplySince.After(m.autoReplySince) {
		m.autoReplySince = opts.AutoReplySince
	}
	m.mu.Unlock()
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
	if opts.MaxCatchupEvents <= 0 || opts.MaxCatchupEvents > 10000 {
		opts.MaxCatchupEvents = 500
	}
	var target int64
	if opts.ThroughSeq != nil {
		target = *opts.ThroughSeq
	} else {
		var err error
		target, err = m.deps.Events.LastSeq(ctx)
		if err != nil {
			return WarmResult{}, err
		}
	}
	now := m.deps.Clock().UTC()
	cutoff := now.Add(-opts.Window)
	threads, err := m.deps.Scenes.ListThreads(ctx, opts.ScanThreads)
	if err != nil {
		return WarmResult{}, err
	}
	type candidate struct {
		thread scene.Thread
		score  int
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
		candidates = append(candidates, candidate{thread: thread, score: score})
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
	warmed := make(map[string]bool, len(candidates))
	for _, item := range candidates {
		if err := m.warmThread(ctx, item.thread.ID, target, opts.MaxCatchupEvents, true, &result); err != nil {
			return result, err
		}
		warmed[item.thread.ID] = true
	}
	// 活跃线程评分只决定预热优先级与常驻范围，日志里剩余的缺口也须补齐。
	const threadPage = 32
	for after := ""; ; {
		queryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		pending, err := m.projections.PendingProjectionThreads(queryCtx, after, target, threadPage)
		cancel()
		if err != nil {
			return result, err
		}
		for _, thread := range pending {
			after = thread.ID
			if warmed[thread.ID] {
				continue
			}
			if err := m.warmThread(ctx, thread.ID, target, opts.MaxCatchupEvents, false, &result); err != nil {
				return result, err
			}
		}
		if len(pending) < threadPage {
			return result, nil
		}
	}
}

func (m *Manager) warmThread(ctx context.Context, threadID string, target int64, pageSize int, keep bool, result *WarmResult) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a, err := m.acquireOrCreate(threadID, keep) //nolint:contextcheck // actor 生命周期独立于预热调用
	if err != nil {
		return err
	}
	a.replaying.Add(1)
	defer func() {
		a.replaying.Add(-1)
		m.release(a)
		if !keep {
			m.evictIdle(a)
		}
	}()
	const maxAttempts = 3
	for attempt := 1; ; attempt++ {
		done := make(chan recoveryResult, 1)
		if err := m.enqueue(ctx, a, message{through: target, pageSize: pageSize, recovery: done}); err != nil {
			return err
		}
		var recovered recoveryResult
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.closed:
			return errors.New("房间管理器已关闭")
		case recovered = <-done:
		}
		result.CatchupEvents += recovered.count
		if recovered.err == nil {
			result.Recovered++
			return nil
		}
		if attempt == maxAttempts {
			result.Skipped = append(result.Skipped, threadID)
			return fmt.Errorf("启动恢复线程 %s 回放失败：%w", threadID, recovered.err)
		}
		timer := time.NewTimer(time.Duration(attempt) * 25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-m.closed:
			timer.Stop()
			return errors.New("房间管理器已关闭")
		case <-timer.C:
		}
	}
}

func (m *Manager) evictIdle(a *actor) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.actors[a.threadID] == a && !a.retainAfterWarm && a.refs == 0 &&
		a.pending.Load() == 0 && !a.processing.Load() && len(a.queue) == 0 {
		delete(m.actors, a.threadID)
		a.stop()
	}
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
	for key, at := range m.warmReplies {
		if now.Sub(at) >= actorCooldown {
			delete(m.warmReplies, key)
		}
	}
	for id, a := range m.actors {
		if a.refs != 0 || a.hasWork.Load() || a.processing.Load() || a.pending.Load() != 0 || len(a.queue) != 0 {
			continue
		}
		if now.Sub(a.lastUsed) < m.deps.Options.ActorIdleTTL {
			continue
		}
		delete(m.actors, id)
		a.stop()
	}
}

const actorCooldown = 8 * time.Second

type replyKey struct {
	channel      event.Channel
	thread, user string
}

// WarmActions 也覆盖未入选活跃场景的线程，只短暂保留冷却键和时间。
func (m *Manager) WarmActions(actions []action.Action) {
	now := m.deps.Clock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.warmReplies = make(map[replyKey]time.Time)
	for _, a := range actions[max(0, len(actions)-512):] {
		if !a.Said() || a.AddresseeID == "" || a.AckedAt.After(now) || now.Sub(*a.AckedAt) >= actorCooldown {
			continue
		}
		key := replyKey{a.Channel, a.ThreadID, a.AddresseeID}
		if a.AckedAt.After(m.warmReplies[key]) {
			m.warmReplies[key] = *a.AckedAt
		}
	}
}

func (m *Manager) cooldowns(a *actor, ch event.Channel, now time.Time) map[string]time.Time {
	out := a.lastOpportunitySnapshot(now)
	m.mu.RLock()
	defer m.mu.RUnlock()
	for k, at := range m.warmReplies {
		if k.channel == ch && k.thread == a.threadID && now.Sub(at) < actorCooldown && at.After(out[k.user]) {
			out[k.user] = at
		}
	}
	return out
}
