package inmem

import (
	"context"
	"sort"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
)

// EventStore 实现 event.Log。
type EventStore struct{ db *database }

// Append 幂等写入事件并分配全局 seq。
func (s *EventStore) Append(ctx context.Context, e event.Event) (event.AppendResult, error) {
	if err := ctx.Err(); err != nil {
		return event.AppendResult{}, err
	}
	now := time.Now().UTC()
	e, err := e.Normalize(now)
	if err != nil {
		return event.AppendResult{}, err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if existing, ok := s.db.eventsByDedupe[e.DedupeKey]; ok {
		return event.AppendResult{Event: existing, Inserted: false}, nil
	}
	s.db.seq++
	e.Seq = s.db.seq
	s.db.events = append(s.db.events, e)
	s.db.eventsByID[e.ID] = e
	s.db.eventsByDedupe[e.DedupeKey] = e
	if _, ok := s.db.threads[e.ThreadID]; !ok {
		kind := sceneKind(e)
		isPrivate := e.Private()
		if e.Domain != "" && e.Domain != event.Conversation && e.Channel == event.ChannelDM {
			isPrivate = true
		}
		s.db.threads[e.ThreadID] = scene.Thread{
			ID: e.ThreadID, Kind: kind, Channel: e.Channel, Private: isPrivate,
			CreatedAt: e.ReceivedAt, UpdatedAt: e.ReceivedAt,
		}
	} else if t := s.db.threads[e.ThreadID]; e.ReceivedAt.After(t.UpdatedAt) {
		t.UpdatedAt = e.ReceivedAt
		s.db.threads[e.ThreadID] = t
	}
	return event.AppendResult{Event: e, Inserted: true}, nil
}

func sceneKind(e event.Event) scene.Kind {
	if e.Channel == event.ChannelDM {
		return scene.KindDM
	}
	if e.Channel == event.ChannelQQ {
		if e.Private() {
			return scene.KindDM
		}
		return scene.KindQQ
	}
	if e.Channel == event.ChannelLive {
		return scene.KindRoom
	}
	return scene.KindThread
}

// Get 返回事件。
func (s *EventStore) Get(ctx context.Context, id string) (event.Event, error) {
	if err := ctx.Err(); err != nil {
		return event.Event{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	e, ok := s.db.eventsByID[id]
	if !ok {
		return event.Event{}, event.ErrNotFound
	}
	return e, nil
}

// List 按过滤条件排序返回事件。
func (s *EventStore) List(ctx context.Context, q event.Query) ([]event.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	limit := q.Limit
	if limit <= 0 || limit > 10000 {
		limit = 1000
	}
	out := make([]event.Event, 0, limit)
	start := sort.Search(len(s.db.events), func(i int) bool { return s.db.events[i].Seq > q.AfterSeq })
	for _, e := range s.db.events[start:] {
		if q.ThroughSeq > 0 && e.Seq > q.ThroughSeq {
			break
		}
		if a := q.HistoryAudience; a != nil {
			if a.ThreadID == "" || a.ThreadID != e.ThreadID || a.Channel != e.Channel || e.Kind != event.KindMessage && e.Kind != event.KindActionSent {
				continue
			}
			if a.Private {
				owner := e.ActorID
				if e.Kind == event.KindActionSent {
					owner = e.AddresseeID
				}
				if e.Scope != event.ScopeUserPrivate || owner == "" || owner != a.ActorID {
					continue
				}
			} else if e.Scope != event.ScopePublic && e.Scope != event.ScopeRoom {
				continue
			}
		}
		if !containsString(q.ThreadIDs, e.ThreadID) {
			continue
		}
		if !containsChannel(q.Channels, e.Channel) {
			continue
		}
		if !containsKind(q.Kinds, e.Kind) {
			continue
		}
		if !containsString(q.ActorIDs, e.ActorID) {
			continue
		}
		if q.Since != nil && e.ReceivedAt.Before(*q.Since) {
			continue
		}
		if q.Until != nil && e.ReceivedAt.After(*q.Until) {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

// LastSeq 返回当前最大全局序号。
func (s *EventStore) LastSeq(ctx context.Context) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	return s.db.seq, nil
}

// ThreadIDs 返回最近出现过的线程。
func (s *EventStore) ThreadIDs(ctx context.Context, limit int) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	last := map[string]int64{}
	for _, e := range s.db.events {
		if e.Seq > last[e.ThreadID] {
			last[e.ThreadID] = e.Seq
		}
	}
	ids := make([]string, 0, len(last))
	for id := range last {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return last[ids[i]] > last[ids[j]] })
	if limit > 0 && len(ids) > limit {
		ids = ids[:limit]
	}
	return ids, nil
}

func containsString(values []string, target string) bool {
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

func containsChannel(values []event.Channel, target event.Channel) bool {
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

func containsKind(values []event.Kind, target event.Kind) bool {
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
