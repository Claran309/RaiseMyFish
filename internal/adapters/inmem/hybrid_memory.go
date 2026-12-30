package inmem

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	m "RaiseMyFish/internal/core/memory"
	p "RaiseMyFish/internal/core/person"
)

type roomKey struct {
	channel event.Channel
	thread  string
}
type coreRecord struct {
	m.CoreMemoryIndex
	original       p.Account
	bindingVersion uint64
}

func (s *ShadowStore) SetCrossChannelMode(mode string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sharedAll = mode == "shared_all"
}
func (s *ShadowStore) SharedAll() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sharedAll
}
func (s *ShadowStore) sharedPrivateLocked(u p.Audience) bool {
	return s.sharedAll && (s.isVerifiedPrivateAudienceLocked(u) || u.PrivateSession() && u.Channel == event.ChannelQQ && strings.TrimSpace(u.ThreadID) != "" && strings.TrimSpace(u.ExternalUserID) != "")
}
func (s *ShadowStore) visibleMemory(a p.Access, u p.Audience, participant string) bool {
	if s.sharedAll {
		switch a.Scope {
		case event.ScopeUserPrivate:
			if !u.IsPrivate && (u.Channel == event.ChannelLive || u.Channel == event.ChannelComment) && strings.TrimSpace(u.ThreadID) != "" {
				return true
			}
			if !u.IsPrivate && u.Channel == event.ChannelQQ && strings.Contains(strings.ToLower(u.ThreadID), ":group:") {
				return true
			}
			if u.PrivateSession() && u.Channel == event.ChannelQQ && strings.TrimSpace(u.ThreadID) != "" && strings.TrimSpace(u.ExternalUserID) != "" && !s.isVerifiedPrivateAudienceLocked(u) {
				if ident, ok := s.accounts[u.Account]; ok && ident.PersonID != "" && ident.PersonID != p.OwnerID && a.OwnerPersonID == ident.PersonID {
					return true
				}
			}
		case event.ScopeRoom:
			if (a.Channel == event.ChannelQQ || a.Channel == event.ChannelLive || a.Channel == event.ChannelComment) && s.sharedPrivateLocked(u) {
				return true
			}
		}
	}
	return s.visible(a, u, participant)
}

type hybridState struct {
	sharedAll bool
	vectors   map[string][]float32
	rooms     map[roomKey]m.TrustedOwnerRoom
	core      []coreRecord
}

func newHybridState() hybridState {
	return hybridState{vectors: make(map[string][]float32), rooms: make(map[roomKey]m.TrustedOwnerRoom)}
}

var _ m.CoreMemoryStore = (*ShadowStore)(nil)

// SetTrustedOwnerRoom 只供已鉴权的治理端使用。
func (s *ShadowStore) SetTrustedOwnerRoom(ctx context.Context, r m.TrustedOwnerRoom) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !r.Valid() {
		return errors.New("可信房间配置无效")
	}
	s.rooms[roomKey{r.Channel, r.ThreadID}] = r
	return nil
}

func (s *ShadowStore) UpsertCoreMemory(ctx context.Context, u p.Audience, in m.CoreMemoryInput) (m.CoreMemoryReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return m.CoreMemoryReceipt{}, err
	}
	u.AllowPrivateChannel = s.isVerifiedPrivateAudienceLocked(u)
	now := s.cognitionNow().UTC().Truncate(time.Microsecond)
	in, err := m.PrepareAccountMemory(u, in, now, s.sharedAll, s.accounts[u.Account])
	if err != nil {
		return m.CoreMemoryReceipt{}, err
	}
	if len(in.Embedding) != c.ExperienceEmbeddingDim {
		in.Embedding = nil
	}
	if err := c.ValidateEmbedding(in.Embedding); err != nil {
		return m.CoreMemoryReceipt{}, err
	}
	if _, deleted := s.tombstones[in.SourceEventID]; deleted {
		return m.CoreMemoryReceipt{}, c.ErrConflict
	}
	version := s.accounts[u.Account].Version
	receipt := id.New("receipt")
	if in.WriteKey != "" {
		receipt = in.WriteKey
		for _, old := range s.core {
			if old.SourceReceiptID == receipt {
				if old.original != u.Account || old.bindingVersion != version || old.SourceEventID != in.SourceEventID || old.PersonID != in.PersonID || old.Summary != in.Summary || old.CanonicalKey != in.CanonicalKey || old.Origin != in.Origin {
					return m.CoreMemoryReceipt{}, c.ErrConflict
				}
				return m.CoreMemoryReceipt{ReceiptID: receipt, Status: "committed", Origin: old.Origin, ValidFrom: old.ValidFrom, ValidUntil: cloneEnd(old.ValidUntil)}, nil
			}
		}
	}
	in.Embedding = slices.Clone(in.Embedding)
	for i := range s.core {
		old := &s.core[i]
		if old.Status == "active" && old.Scope == in.Scope && old.PersonID == in.PersonID && old.OwnerPersonID == in.OwnerPersonID && old.CanonicalKey == in.CanonicalKey && old.Channel == in.Channel && old.ThreadID == in.ThreadID {
			old.Status = "superseded"
			old.UpdatedAt = now
			if old.ValidUntil == nil || old.ValidUntil.After(now) {
				old.ValidUntil = &now
			}
		}
	}

	s.core = append(s.core, coreRecord{original: u.Account, bindingVersion: version, CoreMemoryIndex: m.CoreMemoryIndex{ID: id.New("core"), CoreMemoryInput: in, SourceReceiptID: receipt, ValidFrom: now, UpdatedAt: now, Status: "active"}})
	return m.CoreMemoryReceipt{ReceiptID: receipt, Status: "committed", Origin: in.Origin, ValidFrom: now, ValidUntil: cloneEnd(in.ValidUntil)}, nil
}
func cloneEnd(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := *t
	return &v
}

func (s *ShadowStore) ListCoreMemory(ctx context.Context, u p.Audience, limit int) ([]m.CoreMemoryIndex, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 32 {
		limit = 32
	}
	var out []m.CoreMemoryIndex
	s.visitCoreLocked(u, func(v m.CoreMemoryIndex) bool {
		v.SourceEventID, v.WriteKey = "", ""
		v.Embedding = nil
		v.ValidUntil = cloneEnd(v.ValidUntil)
		out = append(out, v)
		return len(out) < limit
	})
	return out, nil
}

// 列表与检索共享可见性检查。调用方持有读锁，原始向量仅在锁内使用。
func (s *ShadowStore) visitCoreLocked(u p.Audience, visit func(m.CoreMemoryIndex) bool) {
	now := s.cognitionNow()
	verified := s.isVerifiedPrivateAudienceLocked(u)
	trusted := !verified && s.rooms[roomKey{u.Channel, u.ThreadID}].Enabled
	for i := len(s.core) - 1; i >= 0; i-- {
		v := s.core[i].CoreMemoryIndex
		if v.Status != "active" || v.ValidFrom.After(now) || v.ValidUntil != nil && !v.ValidUntil.After(now) {
			continue
		}
		switch {
		case v.Scope == event.ScopePublic && v.SharedCrossChannel && v.PersonID == p.OwnerID && v.OwnerPersonID == p.OwnerID:
			// 0026 的显式共享行保留主人归属。
		case v.Scope == event.ScopeRoom && v.PersonID == p.OwnerID && v.OwnerPersonID == p.OwnerID && v.Origin == "owner_shared":
			if !v.SharedCrossChannel && !s.sharedPrivateLocked(u) && !trusted && (!verified || u.PersonID != p.OwnerID) {
				continue
			}
		case !s.visibleMemory(p.Access{Scope: v.Scope, OwnerPersonID: v.OwnerPersonID, Channel: v.Channel, ThreadID: v.ThreadID}, u, v.PersonID):
			continue
		}
		if !visit(v) {
			return
		}
	}
}

// RecallCoreMemory 在可见记录中独立融合两路名次，只返回摘要和展示字段。
func (s *ShadowStore) RecallCoreMemory(ctx context.Context, u p.Audience, q c.RecallQuery) ([]m.CoreMemoryIndex, error) {
	if len(q.Embedding) != c.ExperienceEmbeddingDim {
		q.Embedding = nil
	}
	if err := c.ValidateEmbedding(q.Embedding); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := q.Now
	if now.IsZero() {
		now = s.cognitionNow()
	}
	hours := q.NormalizedTimeWindowHours()
	since := now.Add(-time.Duration(hours) * time.Hour)
	pid, text := strings.TrimSpace(q.PersonID), strings.ToLower(strings.TrimSpace(q.Query))
	tokens := m.BigramTokenizer{}.Tokenize(text)
	words := map[string]bool{}
	for _, w := range tokens[:min(256, len(tokens))] {
		words[w] = true
	}
	type hit struct {
		row                      m.CoreMemoryIndex
		semantic, lexical, score float64
	}
	var semantic, lexical, ranked []*hit
	s.visitCoreLocked(u, func(v m.CoreMemoryIndex) bool {
		if pid != "" && pid != v.PersonID || hours > 0 && v.ValidFrom.Before(since) {
			return true
		}
		h := &hit{row: m.CoreMemoryIndex{ID: v.ID, UpdatedAt: v.UpdatedAt, CoreMemoryInput: m.CoreMemoryInput{Summary: v.Summary, CanonicalKey: v.CanonicalKey, Origin: v.Origin, PersonID: v.PersonID, Scope: v.Scope}}}
		if len(q.Embedding) > 0 && len(v.Embedding) == len(q.Embedding) {
			h.semantic = cosine(v.Embedding, q.Embedding)
			semantic = append(semantic, h)
		}
		if text != "" {
			if strings.Contains(strings.ToLower(v.Summary), text) {
				h.lexical = 1e9
			}
			for _, w := range (m.BigramTokenizer{}).Tokenize(v.Summary) {
				if words[w] {
					h.lexical++
				}
			}
			if h.lexical > 0 {
				lexical = append(lexical, h)
			}
		}
		return true
	})
	add := func(branch []*hit, weight float64, score func(*hit) float64) {
		slices.SortStableFunc(branch, func(a, b *hit) int { return cmp.Compare(score(b), score(a)) })
		for i, h := range branch[:min(len(branch), c.RecallBranchTopK)] {
			if h.score == 0 {
				ranked = append(ranked, h)
			}
			h.score += weight / float64(c.RecallRRFK+i+1)
		}
	}
	add(semantic, c.DefaultRecallVectorWeight, func(h *hit) float64 { return h.semantic })
	add(lexical, c.DefaultRecallTextWeight, func(h *hit) float64 { return h.lexical })
	slices.SortFunc(ranked, func(a, b *hit) int {
		return cmp.Or(cmp.Compare(b.score, a.score), b.row.UpdatedAt.Compare(a.row.UpdatedAt), cmp.Compare(a.row.ID, b.row.ID))
	})
	var out []m.CoreMemoryIndex
	for _, h := range ranked[:min(len(ranked), q.NormalizedLimit())] {
		out = append(out, h.row)
	}
	return out, nil
}

func (s *ShadowStore) RecallExperiences(ctx context.Context, u p.Audience, q c.RecallQuery) ([]c.RecalledExperience, error) {
	if len(q.Embedding) != c.ExperienceEmbeddingDim {
		q.Embedding = nil
	}
	if err := c.ValidateEmbedding(q.Embedding); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := q.Now
	if now.IsZero() {
		now = s.cognitionNow()
	}
	hours := q.NormalizedTimeWindowHours()
	since := now.Add(-time.Duration(hours) * time.Hour)
	text := strings.ToLower(strings.TrimSpace(q.Query))
	personID := strings.TrimSpace(q.PersonID)
	tokens := m.BigramTokenizer{}.Tokenize(text)
	words := map[string]bool{}
	for _, w := range tokens[:min(256, len(tokens))] {
		words[w] = true
	}
	type candidate struct {
		e     c.ExperienceEvent
		score float64
	}
	var semantic, lexical []candidate
	for _, e := range s.experiences {
		if e.Status != c.Active || !s.visibleMemory(e.Access, u, e.PersonID) || personID != "" && personID != e.PersonID || hours > 0 && e.OccurredAt.Before(since) {
			continue
		}
		if v := s.vectors[e.ID]; len(q.Embedding) > 0 && len(v) == len(q.Embedding) {
			semantic = append(semantic, candidate{e, cosine(v, q.Embedding)})
		}
		if text == "" {
			continue
		}
		var score float64
		for _, w := range (m.BigramTokenizer{}).Tokenize(e.Body) {
			if words[w] {
				score++
			}
		}
		if strings.Contains(strings.ToLower(e.Body), text) {
			score += 1e9
		}
		if score > 0 {
			lexical = append(lexical, candidate{e, score})
		}
	}
	rank := func(list []candidate) []c.ExperienceEvent {
		slices.SortFunc(list, func(a, b candidate) int {
			if a.score > b.score {
				return -1
			}
			if a.score < b.score {
				return 1
			}
			return compareExperienceDesc(a.e, b.e)
		})
		var result []c.ExperienceEvent
		for _, v := range list[:min(len(list), c.RecallBranchTopK)] {
			result = append(result, v.e)
		}
		return result
	}
	return c.FuseExperiences(rank(semantic), rank(lexical), now, q.NormalizedLimit()), nil
}

var _ m.LexicalSearcher = (*ShadowStore)(nil)

// SearchLexical 返回按词法名次排序的可见经历 ID，不调用嵌入服务。
func (s *ShadowStore) SearchLexical(ctx context.Context, u p.Audience, text string, limit int) ([]string, error) {
	hits, err := s.RecallExperiences(ctx, u, c.RecallQuery{Query: text, Limit: limit})
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.Experience.ID
	}
	return ids, nil
}
