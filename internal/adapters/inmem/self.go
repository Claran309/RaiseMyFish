package inmem

import (
	"context"
	"errors"
	"slices"
	"sort"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
)

// SelfStore 实现 self.Repository。
type SelfStore struct{ db *database }

// ActiveAliases 返回线程当前有效称呼。
func (s *SelfStore) ActiveAliases(ctx context.Context, threadID string, at time.Time) ([]self.AliasBinding, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := append([]self.AliasBinding(nil), s.db.aliases[threadID]...)
	if threadID != "" {
		out = append(out, s.db.aliases[""]...)
	}
	return out, nil
}

// SaveAliases 替换线程称呼绑定。
func (s *SelfStore) SaveAliases(ctx context.Context, aliases []self.AliasBinding) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	grouped := map[string][]self.AliasBinding{}
	for _, a := range aliases {
		grouped[a.ThreadID] = append(grouped[a.ThreadID], a)
	}
	for threadID, values := range grouped {
		s.db.aliases[threadID] = append([]self.AliasBinding(nil), values...)
	}
	return nil
}

// ActiveBoundaries 返回线程有效边界。
func (s *SelfStore) ActiveBoundaries(ctx context.Context, threadID string) ([]self.Boundary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	return self.ActiveBoundaries(s.db.boundaries[threadID], threadID), nil
}

// SaveBoundaries 替换线程边界。
func (s *SelfStore) SaveBoundaries(ctx context.Context, boundaries []self.Boundary) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	grouped := map[string][]self.Boundary{}
	for _, b := range boundaries {
		grouped[b.ThreadID] = append(grouped[b.ThreadID], b)
	}
	for threadID, values := range grouped {
		s.db.boundaries[threadID] = append([]self.Boundary(nil), values...)
	}
	return nil
}

// OpenCommitments 返回线程未结清承诺。
func (s *SelfStore) OpenCommitments(ctx context.Context, threadID string) ([]self.Commitment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	return self.OpenCommitments(s.db.commitments[threadID], threadID), nil
}

// SaveCommitments 替换线程承诺。
func (s *SelfStore) SaveCommitments(ctx context.Context, commitments []self.Commitment) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	grouped := map[string][]self.Commitment{}
	for _, c := range commitments {
		grouped[c.ThreadID] = append(grouped[c.ThreadID], c)
	}
	for threadID, values := range grouped {
		s.db.commitments[threadID] = append([]self.Commitment(nil), values...)
	}
	return nil
}

// GetRelationship 返回关系卡。
func (s *SelfStore) GetRelationship(ctx context.Context, threadID, actorID string) (self.Relationship, error) {
	if err := ctx.Err(); err != nil {
		return self.Relationship{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	r, ok := s.db.relationships[relationshipKey(threadID, actorID)]
	if !ok && threadID != "" {
		r, ok = s.db.relationships[relationshipKey("", actorID)]
	}
	if !ok {
		return self.Relationship{}, self.ErrNotFound
	}
	return r, nil
}

// SaveRelationship 保存关系卡。
func (s *SelfStore) SaveRelationship(ctx context.Context, r self.Relationship) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	r = self.NormalizeRelationship(r)
	s.db.relationships[relationshipKey(r.ThreadID, r.ActorID)] = r
	return nil
}

// UpdateRelationshipSummary 更新精确的关系行，保留互动字段。
func (s *SelfStore) UpdateRelationshipSummary(ctx context.Context, threadID, actorID, displayName, summary string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	next := self.NormalizeRelationship(self.Relationship{
		ThreadID: threadID, ActorID: actorID, DisplayName: displayName, Summary: summary, UpdatedAt: at,
	})
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	key := relationshipKey(next.ThreadID, next.ActorID)
	if current, ok := s.db.relationships[key]; ok {
		current.Summary = next.Summary
		if at.After(current.UpdatedAt) {
			current.UpdatedAt = at
		}
		next = current
	}
	s.db.relationships[key] = next
	return nil
}

// OpenPresence 打开在线区间。
func (s *SelfStore) OpenPresence(ctx context.Context, p self.PresenceInterval) (self.PresenceInterval, error) {
	if err := ctx.Err(); err != nil {
		return self.PresenceInterval{}, err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.presenceSeq++
	p.ID = s.db.presenceSeq
	if p.CreatedAt.IsZero() {
		p.CreatedAt = p.StartedAt
	}
	s.db.presence = append(s.db.presence, p)
	return p, nil
}

// TouchPresence 刷新在线区间。
func (s *SelfStore) TouchPresence(ctx context.Context, id int64, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	for i := range s.db.presence {
		if s.db.presence[i].ID == id {
			s.db.presence[i].LastSeenAt = at
			return nil
		}
	}
	return self.ErrNotFound
}

// ClosePresence 关闭区间。
func (s *SelfStore) ClosePresence(ctx context.Context, id int64, at time.Time, code, text, source string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	for i := range s.db.presence {
		if s.db.presence[i].ID == id {
			ended := at
			s.db.presence[i].EndedAt = &ended
			s.db.presence[i].LastSeenAt = at
			s.db.presence[i].ReasonCode = code
			s.db.presence[i].ReasonText = text
			s.db.presence[i].Source = source
			return nil
		}
	}
	return self.ErrNotFound
}

// CurrentPresence 返回未结束区间（供控制面与在场维护使用）。
func (s *SelfStore) CurrentPresence(ctx context.Context) (self.PresenceInterval, error) {
	return s.CurrentPresenceFor(ctx, true)
}

// CurrentPresenceFor 按授权边界投影未结束区间；未授权时屏蔽 ReasonText。
func (s *SelfStore) CurrentPresenceFor(ctx context.Context, includeInternalReason bool) (self.PresenceInterval, error) {
	if err := ctx.Err(); err != nil {
		return self.PresenceInterval{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	for i := len(s.db.presence) - 1; i >= 0; i-- {
		if s.db.presence[i].EndedAt == nil {
			p := s.db.presence[i]
			if !includeInternalReason {
				p.ReasonText = ""
			}
			return p, nil
		}
	}
	return self.PresenceInterval{}, self.ErrNotFound
}

// LastPresence 返回最后一条区间。
func (s *SelfStore) LastPresence(ctx context.Context) (self.PresenceInterval, error) {
	if err := ctx.Err(); err != nil {
		return self.PresenceInterval{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	if len(s.db.presence) == 0 {
		return self.PresenceInterval{}, self.ErrNotFound
	}
	return s.db.presence[len(s.db.presence)-1], nil
}

// RecordGap 记录离线区间。
func (s *SelfStore) RecordGap(ctx context.Context, p self.PresenceInterval) (self.PresenceInterval, error) {
	if err := ctx.Err(); err != nil {
		return self.PresenceInterval{}, err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.presenceSeq++
	p.ID = s.db.presenceSeq
	s.db.presence = append(s.db.presence, p)
	return p, nil
}

// InjectPresenceReason 更新 gap 原因。
func (s *SelfStore) InjectPresenceReason(ctx context.Context, id int64, internal, public, actor, at string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	for i := range s.db.presence {
		if s.db.presence[i].ID == id {
			s.db.presence[i].ReasonCode = "owner_injected"
			s.db.presence[i].ReasonText = internal
			s.db.presence[i].PublicText = public
			s.db.presence[i].Actor = actor
			s.db.presence[i].Confidence = 1
			return nil
		}
	}
	return self.ErrNotFound
}

// ListPresence 返回时间区间（供控制面与在场维护使用）。
func (s *SelfStore) ListPresence(ctx context.Context, from, to time.Time, limit int) ([]self.PresenceInterval, error) {
	return s.ListPresenceFor(ctx, from, to, limit, true)
}

// ListPresenceFor 按授权边界投影时间区间；未授权时在查询层屏蔽 ReasonText。
func (s *SelfStore) ListPresenceFor(ctx context.Context, from, to time.Time, limit int, includeInternalReason bool) ([]self.PresenceInterval, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]self.PresenceInterval, 0, limit)
	for _, p := range s.db.presence {
		if !from.IsZero() && p.StartedAt.Before(from) {
			continue
		}
		if !to.IsZero() && p.StartedAt.After(to) {
			continue
		}
		if !includeInternalReason {
			p.ReasonText = ""
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// LoadState 读取自我状态。
func (s *SelfStore) LoadState(ctx context.Context) (self.State, error) {
	if err := ctx.Err(); err != nil {
		return self.State{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	if !s.db.stateSet {
		return self.State{}, self.ErrNotFound
	}
	return s.db.state, nil
}

// SaveState 以乐观版本保存自我状态。
func (s *SelfStore) SaveState(ctx context.Context, state self.State, expectedVersion int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if s.db.stateSet && s.db.state.Version != expectedVersion {
		return self.ErrNotFound
	}
	if !s.db.stateSet && expectedVersion != 0 {
		return self.ErrNotFound
	}
	s.db.state = self.NormalizeState(state)
	s.db.stateSet = true
	return nil
}

// SaveNarrative 保存叙事。
func (s *SelfStore) SaveNarrative(ctx context.Context, n self.Narrative) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	n.SourceEventIDs = slices.Clone(n.SourceEventIDs)
	n.SourceActionIDs = slices.Clone(n.SourceActionIDs)
	s.db.narratives = append(s.db.narratives, n)
	return nil
}

// LatestNarrative 返回最近的归档叙事。
func (s *SelfStore) LatestNarrative(ctx context.Context, kind string) (self.Narrative, error) {
	return s.latestNarrative(ctx, kind, "", false)
}

// LatestSharedNarrative 跳过旧版本和任何来源不可核验的共享叙事。
func (s *SelfStore) LatestSharedNarrative(ctx context.Context, kind, selfID string) (self.Narrative, error) {
	if selfID == "" {
		return self.Narrative{}, self.ErrNotFound
	}
	return s.latestNarrative(ctx, kind, selfID, true)
}

func (s *SelfStore) latestNarrative(ctx context.Context, kind, selfID string, shared bool) (self.Narrative, error) {
	if err := ctx.Err(); err != nil {
		return self.Narrative{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	var latest self.Narrative
	for _, n := range s.db.narratives {
		if kind != "" && n.PeriodKind != kind {
			continue
		}
		if shared && (n.Version != self.SharedNarrativeVersion || len(n.SourceActionIDs) > 0 ||
			slices.ContainsFunc(n.SourceEventIDs, func(id string) bool {
				return !isSharedNarrativeEvent(s.db.eventsByID[id], selfID)
			})) {
			continue
		}
		if latest.ID == "" || n.CreatedAt.After(latest.CreatedAt) || (n.CreatedAt.Equal(latest.CreatedAt) && n.ID > latest.ID) {
			latest = n
		}
	}
	if latest.ID == "" {
		return self.Narrative{}, self.ErrNotFound
	}
	latest.SourceEventIDs = slices.Clone(latest.SourceEventIDs)
	latest.SourceActionIDs = slices.Clone(latest.SourceActionIDs)
	return latest, nil
}

// ListSharedNarrativeEvents 在取最近记录前按鱼的身份、已确认动作和公开受众过滤。
func (s *SelfStore) ListSharedNarrativeEvents(ctx context.Context, selfID string, limit int) ([]event.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if selfID == "" || limit <= 0 {
		return nil, nil
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	var out []event.Event
	for i := len(s.db.events) - 1; i >= 0 && len(out) < limit; i-- {
		e := s.db.events[i]
		if isSharedNarrativeEvent(e, selfID) {
			out = append(out, e)
		}
	}
	return out, nil
}

func isSharedNarrativeEvent(e event.Event, selfID string) bool {
	return e.ActorID == selfID && e.Kind == event.KindActionSent && e.Scope == event.ScopePublic &&
		(e.Channel == event.ChannelLive || e.Channel == event.ChannelComment)
}

// SaveGrowth 保存成长日志。
func (s *SelfStore) SaveGrowth(ctx context.Context, g self.GrowthLog) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.growth = append(s.db.growth, g)
	return nil
}

// ListGrowth 返回成长日志。
func (s *SelfStore) ListGrowth(ctx context.Context, limit int) ([]self.GrowthLog, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := append([]self.GrowthLog(nil), s.db.growth...)
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// GetGrowth 返回一条成长日志。
func (s *SelfStore) GetGrowth(ctx context.Context, id string) (self.GrowthLog, error) {
	if err := ctx.Err(); err != nil {
		return self.GrowthLog{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	for _, log := range s.db.growth {
		if log.ID == id {
			return log, nil
		}
	}
	return self.GrowthLog{}, self.ErrNotFound
}

// UpdateGrowthDecision 只允许 pending → approved/rejected。
func (s *SelfStore) UpdateGrowthDecision(ctx context.Context, id, status, actor, reason string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if status != "approved" && status != "rejected" {
		return errors.New("成长决策状态无效")
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	for i := range s.db.growth {
		if s.db.growth[i].ID != id {
			continue
		}
		if s.db.growth[i].Status != "pending" {
			return self.ErrGrowthNotPending
		}
		s.db.growth[i].Status = status
		s.db.growth[i].ApprovedBy = actor
		s.db.growth[i].DecisionReason = reason
		s.db.growth[i].DecidedAt = &at
		return nil
	}
	return self.ErrNotFound
}
