package inmem

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
)

// ContinuityStore 是内存版的离线接续三态存储（采集水位 / 平台已读 / 回复处理账本）。
type ContinuityStore struct{ db *database }

var _ channel.ContinuityStore = (*ContinuityStore)(nil)

func cursorMapKey(accountID string, ch event.Channel, targetKey string) string {
	return strings.TrimSpace(accountID) + "|" + string(ch) + "|" + strings.TrimSpace(targetKey)
}

func cloneCursor(r channel.CursorRecord) channel.CursorRecord {
	if r.CursorTime != nil {
		t := r.CursorTime.UTC()
		r.CursorTime = &t
	}
	return r
}

func cloneReadState(r channel.ReadStateRecord) channel.ReadStateRecord {
	if r.UnreadCount != nil {
		v := *r.UnreadCount
		r.UnreadCount = &v
	}
	if r.LastViewAt != nil {
		t := r.LastViewAt.UTC()
		r.LastViewAt = &t
	}
	return r
}

func cloneInbound(r channel.InboundReplyRecord) channel.InboundReplyRecord {
	if r.ClaimExpiresAt != nil {
		t := r.ClaimExpiresAt.UTC()
		r.ClaimExpiresAt = &t
	}
	if r.OccurredAt != nil {
		t := r.OccurredAt.UTC()
		r.OccurredAt = &t
	}
	return r
}

func (s *ContinuityStore) LoadCursor(_ context.Context, accountID string, ch event.Channel, targetKey string) (channel.CursorRecord, bool, error) {
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	r, ok := s.db.cursors[cursorMapKey(accountID, ch, targetKey)]
	if !ok {
		return channel.CursorRecord{}, false, nil
	}
	return cloneCursor(r), true, nil
}

func (s *ContinuityStore) ListCursors(_ context.Context, accountID string, ch event.Channel) ([]channel.CursorRecord, error) {
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	acc := strings.TrimSpace(accountID)
	out := make([]channel.CursorRecord, 0, len(s.db.cursors))
	for _, r := range s.db.cursors {
		if acc != "" && r.AccountID != acc {
			continue
		}
		if ch != "" && r.Channel != ch {
			continue
		}
		out = append(out, cloneCursor(r))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].TargetKey < out[j].TargetKey
	})
	return out, nil
}

func (s *ContinuityStore) SaveCursor(_ context.Context, rec channel.CursorRecord) error {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if s.db.cursors == nil {
		s.db.cursors = map[string]channel.CursorRecord{}
	}
	key := cursorMapKey(rec.AccountID, rec.Channel, rec.TargetKey)
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = s.db.currentTime()
	}
	if prev, ok := s.db.cursors[key]; ok {
		rec = channel.MergeCursorRecord(prev, rec)
	}
	s.db.cursors[key] = cloneCursor(rec)
	return nil
}

func (s *ContinuityStore) SaveReadState(_ context.Context, rec channel.ReadStateRecord) error {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if s.db.readStates == nil {
		s.db.readStates = map[string]channel.ReadStateRecord{}
	}
	key := cursorMapKey(rec.AccountID, rec.Channel, rec.TargetKey)
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = s.db.currentTime()
	}
	if prev, ok := s.db.readStates[key]; ok {
		if strings.TrimSpace(rec.AckSeq) == "" {
			rec.AckSeq = prev.AckSeq
		}
		if rec.UnreadCount == nil && prev.UnreadCount != nil {
			v := *prev.UnreadCount
			rec.UnreadCount = &v
		}
		if rec.LastViewAt == nil && prev.LastViewAt != nil {
			t := prev.LastViewAt.UTC()
			rec.LastViewAt = &t
		}
	}
	s.db.readStates[key] = cloneReadState(rec)
	return nil
}

func (s *ContinuityStore) ListReadStates(_ context.Context, accountID string, ch event.Channel) ([]channel.ReadStateRecord, error) {
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	acc := strings.TrimSpace(accountID)
	out := make([]channel.ReadStateRecord, 0, len(s.db.readStates))
	for _, r := range s.db.readStates {
		if acc != "" && r.AccountID != acc {
			continue
		}
		if ch != "" && r.Channel != ch {
			continue
		}
		out = append(out, cloneReadState(r))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

func (s *ContinuityStore) UpsertInboundReply(_ context.Context, rec channel.InboundReplyRecord) (channel.InboundReplyRecord, bool, error) {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if s.db.inboundReplies == nil {
		s.db.inboundReplies = map[string]channel.InboundReplyRecord{}
	}
	id := strings.TrimSpace(rec.EventID)
	now := rec.UpdatedAt.UTC()
	if now.IsZero() {
		now = s.db.currentTime()
	}
	if prev, exists := s.db.inboundReplies[id]; exists {
		if rec.Status == channel.InboundManualReplied && (prev.Status == channel.InboundPendingReply || prev.Status == channel.InboundNeedsReview) {
			prev.Status = channel.InboundManualReplied
			if rec.RemoteOutboundID != "" {
				prev.RemoteOutboundID = rec.RemoteOutboundID
			}
			if rec.RemoteOutboundSeq != "" {
				prev.RemoteOutboundSeq = rec.RemoteOutboundSeq
			}
			if rec.ReasonCode != "" {
				prev.ReasonCode = rec.ReasonCode
			}
			if rec.ReasonDetail != "" {
				prev.ReasonDetail = rec.ReasonDetail
			}
			prev.UpdatedAt = now
		}
		if rec.ReadStatus != "" && rec.ReadStatus != "unknown" && prev.ReadStatus != rec.ReadStatus {
			prev.ReadStatus = rec.ReadStatus
			prev.UpdatedAt = now
		}
		s.db.inboundReplies[id] = prev
		return cloneInbound(prev), false, nil
	}
	rec.EventID = id
	if rec.ReadStatus == "" {
		rec.ReadStatus = "unknown"
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	s.db.inboundReplies[id] = cloneInbound(rec)
	return cloneInbound(rec), true, nil
}

func (s *ContinuityStore) GetInboundReply(_ context.Context, eventID string) (channel.InboundReplyRecord, error) {
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	r, ok := s.db.inboundReplies[strings.TrimSpace(eventID)]
	if !ok {
		return channel.InboundReplyRecord{}, channel.ErrContinuityNotFound
	}
	return cloneInbound(r), nil
}

func (s *ContinuityStore) ListInboundReplies(_ context.Context, filter channel.InboundReplyFilter) ([]channel.InboundReplyRecord, error) {
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	acc := strings.TrimSpace(filter.AccountID)
	tid := strings.TrimSpace(filter.ThreadID)
	out := make([]channel.InboundReplyRecord, 0, len(s.db.inboundReplies))
	for _, r := range s.db.inboundReplies {
		if acc != "" && r.AccountID != acc {
			continue
		}
		if filter.Channel != "" && r.Channel != filter.Channel {
			continue
		}
		if filter.Status != "" && r.Status != filter.Status {
			continue
		}
		if tid != "" && r.ThreadID != tid {
			continue
		}
		out = append(out, cloneInbound(r))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *ContinuityStore) ClaimInboundReply(_ context.Context, eventID, owner string, ttl time.Duration, now time.Time) (bool, error) {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	id := strings.TrimSpace(eventID)
	r, ok := s.db.inboundReplies[id]
	if !ok {
		return false, nil
	}
	if now.IsZero() {
		now = s.db.currentTime()
	}
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	owner = strings.TrimSpace(owner)
	canClaim := r.Status == channel.InboundPendingReply ||
		(r.Status == channel.InboundGenerating && (r.ClaimExpiresAt == nil || !r.ClaimExpiresAt.After(now) || r.ClaimedBy == owner))
	if !canClaim {
		return false, nil
	}
	exp := now.UTC().Add(ttl)
	r.Status = channel.InboundGenerating
	r.ClaimedBy = owner
	r.ClaimExpiresAt = &exp
	r.UpdatedAt = now.UTC()
	s.db.inboundReplies[id] = r
	return true, nil
}

func (s *ContinuityStore) ReleaseInboundReply(_ context.Context, eventID, owner string, nextStatus channel.InboundReplyStatus, reasonCode, reasonDetail string, now time.Time) error {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	id := strings.TrimSpace(eventID)
	r, ok := s.db.inboundReplies[id]
	if !ok || r.Status != channel.InboundGenerating {
		return nil
	}
	owner = strings.TrimSpace(owner)
	if owner != "" && r.ClaimedBy != owner {
		return nil
	}
	if now.IsZero() {
		now = s.db.currentTime()
	}
	r.Status = nextStatus
	r.ClaimedBy = ""
	r.ClaimExpiresAt = nil
	if reasonCode != "" {
		r.ReasonCode = reasonCode
	}
	if reasonDetail != "" {
		r.ReasonDetail = reasonDetail
	}
	r.UpdatedAt = now.UTC()
	s.db.inboundReplies[id] = r
	return nil
}

func (s *ContinuityStore) MarkInboundReplied(_ context.Context, eventID, actionID string, now time.Time) error {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	id := strings.TrimSpace(eventID)
	r, ok := s.db.inboundReplies[id]
	if !ok || r.Status == channel.InboundManualReplied {
		return nil
	}
	if now.IsZero() {
		now = s.db.currentTime()
	}
	r.Status = channel.InboundRepliedAuto
	r.ActionID = strings.TrimSpace(actionID)
	r.ClaimedBy = ""
	r.ClaimExpiresAt = nil
	r.UpdatedAt = now.UTC()
	s.db.inboundReplies[id] = r
	return nil
}

func (s *ContinuityStore) MarkInboundManualReplied(_ context.Context, eventID, outboundID, outboundSeq, reasonCode, reasonDetail string, now time.Time) error {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	id := strings.TrimSpace(eventID)
	r, ok := s.db.inboundReplies[id]
	if !ok || r.Status == channel.InboundRepliedAuto {
		return nil
	}
	if now.IsZero() {
		now = s.db.currentTime()
	}
	r.Status = channel.InboundManualReplied
	if outboundID != "" {
		r.RemoteOutboundID = outboundID
	}
	if outboundSeq != "" {
		r.RemoteOutboundSeq = outboundSeq
	}
	if reasonCode != "" {
		r.ReasonCode = reasonCode
	}
	if reasonDetail != "" {
		r.ReasonDetail = reasonDetail
	}
	r.ClaimedBy = ""
	r.ClaimExpiresAt = nil
	r.UpdatedAt = now.UTC()
	s.db.inboundReplies[id] = r
	return nil
}

func (s *ContinuityStore) MarkInboundManualRepliedBeforeSeq(_ context.Context, accountID string, ch event.Channel, targetKey, outboundSeq, outboundID, reasonCode, reasonDetail string, now time.Time) (int64, error) {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	seq := strings.TrimSpace(outboundSeq)
	if seq == "" {
		return 0, nil
	}
	if now.IsZero() {
		now = s.db.currentTime()
	}
	var updated int64
	for id, r := range s.db.inboundReplies {
		if r.AccountID != strings.TrimSpace(accountID) || r.Channel != ch || r.TargetKey != strings.TrimSpace(targetKey) {
			continue
		}
		if r.Status != channel.InboundPendingReply && r.Status != channel.InboundNeedsReview {
			continue
		}
		if r.PlatformSeq == "" || compareDecimalStr(r.PlatformSeq, seq) >= 0 {
			continue
		}
		r.Status = channel.InboundManualReplied
		r.RemoteOutboundID = strings.TrimSpace(outboundID)
		r.RemoteOutboundSeq = seq
		r.ReasonCode = strings.TrimSpace(reasonCode)
		r.ReasonDetail = strings.TrimSpace(reasonDetail)
		r.ClaimedBy = ""
		r.ClaimExpiresAt = nil
		r.UpdatedAt = now.UTC()
		s.db.inboundReplies[id] = r
		updated++
	}
	return updated, nil
}

func (s *ContinuityStore) MarkInboundNeedsReview(_ context.Context, eventID, reasonCode, reasonDetail string, now time.Time) error {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	id := strings.TrimSpace(eventID)
	r, ok := s.db.inboundReplies[id]
	if !ok || r.Status == channel.InboundRepliedAuto || r.Status == channel.InboundManualReplied {
		return nil
	}
	if now.IsZero() {
		now = s.db.currentTime()
	}
	r.Status = channel.InboundNeedsReview
	r.ReasonCode = strings.TrimSpace(reasonCode)
	r.ReasonDetail = strings.TrimSpace(reasonDetail)
	r.ClaimedBy = ""
	r.ClaimExpiresAt = nil
	r.UpdatedAt = now.UTC()
	s.db.inboundReplies[id] = r
	return nil
}

func (s *ContinuityStore) ResolveInboundReply(_ context.Context, eventID string, decision channel.InboundResolveDecision, actor, reason string, now time.Time) (channel.InboundReplyRecord, error) {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	id := strings.TrimSpace(eventID)
	r, ok := s.db.inboundReplies[id]
	if !ok {
		return channel.InboundReplyRecord{}, channel.ErrContinuityNotFound
	}
	if r.Status == channel.InboundRepliedAuto {
		return cloneInbound(r), fmt.Errorf("该入站已完成自动回复（action=%s），无需重复处理", r.ActionID)
	}
	if now.IsZero() {
		now = s.db.currentTime()
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "operator"
	}
	reason = strings.TrimSpace(reason)
	switch decision {
	case channel.ResolveReply:
		if r.Status != channel.InboundNeedsReview || r.ReasonCode == "delivery_unknown" {
			return cloneInbound(r), errors.New("该消息已处理、正在处理或有未知投递回执")
		}
		r.Status = channel.InboundPendingReply
		r.ReasonCode = "manual_selected_reply"
		r.ReasonDetail = "操作者（" + actor + "）在面板明确选择回复该积压/待核对消息"
		if reason != "" {
			r.ReasonDetail += "：" + reason
		}
		r.ManualOverride = true
	case channel.ResolveManualReplied:
		r.Status = channel.InboundManualReplied
		r.ReasonCode = "operator_marked_manual_replied"
		r.ReasonDetail = "操作者（" + actor + "）确认已人工处理"
		if reason != "" {
			r.ReasonDetail += "：" + reason
		}
	case channel.ResolveIgnore:
		r.Status = channel.InboundIgnored
		r.ReasonCode = "operator_ignored"
		r.ReasonDetail = "操作者（" + actor + "）明确选择忽略该消息"
		if reason != "" {
			r.ReasonDetail += "：" + reason
		}
	default:
		return channel.InboundReplyRecord{}, fmt.Errorf("未知处理决定：%s", decision)
	}
	r.ClaimedBy = ""
	r.ClaimExpiresAt = nil
	r.UpdatedAt = now.UTC()
	s.db.inboundReplies[id] = r
	return cloneInbound(r), nil
}

func compareDecimalStr(a, b string) int {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}
