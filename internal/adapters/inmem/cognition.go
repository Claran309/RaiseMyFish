package inmem

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/core/person"
)

var (
	_ c.ExperienceService   = (*ShadowStore)(nil)
	_ c.ExperienceRetriever = (*ShadowStore)(nil)
	_ c.IdentityReader      = (*ShadowStore)(nil)
)

func (s *ShadowStore) RecordExperience(ctx context.Context, e c.ExperienceEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, blocked := s.tombstones[e.SourceEventID]; blocked {
		return errors.New("来源已被影子墓碑屏蔽")
	}
	owner, ok := s.accounts[e.Original]
	if !ok || owner.Version != e.BindingVersion || owner.PersonID != e.PersonID || !e.Valid() {
		return errors.New("经历或身份版本无效")
	}
	if old, exists := s.experiences[e.ID]; exists && old.SameContent(e) {
		return nil
	}
	if s.bySource[e.SourceEventID] != "" || s.bySeq[e.SourceSeq] != "" || s.experiences[e.ID].ID != "" {
		return errors.New("经历唯一键冲突")
	}
	if e.SupersedesID != "" {
		prev, exists := s.experiences[e.SupersedesID]
		if !exists || prev.Access != e.Access || prev.SourceSeq >= e.SourceSeq {
			return errors.New("更正链无效")
		}
	}
	if e.OccurredAt.IsZero() {
		e.OccurredAt = s.cognitionNow().UTC().Truncate(time.Microsecond)
	} else {
		e.OccurredAt = e.OccurredAt.UTC().Truncate(time.Microsecond)
	}
	s.experiences[e.ID] = e
	s.bySource[e.SourceEventID] = e.ID
	s.bySeq[e.SourceSeq] = e.ID
	return nil
}

// IngestExperience 提供与 PG17 语义对齐的内存影子经历写入服务。
func (s *ShadowStore) IngestExperience(ctx context.Context, in c.ExperienceIngestInput) (c.ExperienceIngestResult, error) {
	norm, err := in.Validate()
	if err != nil {
		return c.ExperienceIngestResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return c.ExperienceIngestResult{}, err
	}
	if _, blocked := s.tombstones[norm.SourceEventID]; blocked {
		return c.ExperienceIngestResult{}, fmt.Errorf("%w: %s", c.ErrTombstoneBlocked, norm.SourceEventID)
	}
	bySrcID := s.bySource[norm.SourceEventID]
	bySeqID := s.bySeq[norm.SourceSeq]
	if bySrcID != "" || bySeqID != "" {
		if bySrcID != "" && bySrcID == bySeqID {
			existing := s.experiences[bySrcID]
			if existing.Status != c.Active {
				return c.ExperienceIngestResult{}, fmt.Errorf("%w: 经历 %s 已非活跃状态", c.ErrTombstoneBlocked, existing.ID)
			}
			if err := norm.MatchExistingExperience(existing); err != nil {
				return c.ExperienceIngestResult{}, err
			}
			wm := s.advanceFastWatermarkLocked(existing.SourceSeq)
			return c.ExperienceIngestResult{Experience: existing, Inserted: false, Watermark: wm}, nil
		}
		return c.ExperienceIngestResult{}, fmt.Errorf("经历 source_event_id 或 source_seq 冲突: %w", c.ErrConflict)
	}
	if _, exists := s.experiences[norm.ID]; exists {
		return c.ExperienceIngestResult{}, fmt.Errorf("经历 ID 冲突: %w", c.ErrConflict)
	}

	ident, ok := s.accounts[norm.Original]
	needCreateIdentity := !ok
	var newPersonID string
	if ok {
		if norm.PersonID != "" && ident.PersonID != norm.PersonID {
			return c.ExperienceIngestResult{}, fmt.Errorf("经历归属主体与现有账号绑定不一致: %w", c.ErrConflict)
		}
		if norm.BindingVersion != 0 && ident.Version != norm.BindingVersion {
			return c.ExperienceIngestResult{}, fmt.Errorf("经历绑定版本与现有账号不一致: %w", c.ErrConflict)
		}
	} else {
		if norm.PersonID != "" {
			return c.ExperienceIngestResult{}, fmt.Errorf("未绑定账号禁止直接指定主体 %s，请先经身份治理绑定: %w", norm.PersonID, c.ErrConflict)
		}
		if norm.BindingVersion != 0 && norm.BindingVersion != 1 {
			return c.ExperienceIngestResult{}, fmt.Errorf("新建账号初始绑定版本必须为 1: %w", c.ErrConflict)
		}
		newPersonID = "person:" + id.New("p")
		ident = person.ChannelIdentity{Account: norm.Original, PersonID: newPersonID, Version: 1, AllowPrivateChannel: false}
	}

	access := norm.Access
	if access.Scope == event.ScopeUserPrivate && access.OwnerPersonID == "" {
		access.OwnerPersonID = ident.PersonID
	}
	if access.Scope == event.ScopeRoom && access.Channel == "" {
		access.Channel = norm.Original.Channel
	}
	occurredAt := norm.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = s.cognitionNow().UTC().Truncate(time.Microsecond)
	}
	ev := c.ExperienceEvent{
		ID:                norm.ID,
		SourceEventID:     norm.SourceEventID,
		SourceSeq:         norm.SourceSeq,
		OccurredAt:        occurredAt,
		Original:          norm.Original,
		PersonID:          ident.PersonID,
		BindingVersion:    ident.Version,
		Access:            access,
		EventAuthenticity: norm.EventAuthenticity,
		ClaimVeracity:     norm.ClaimVeracity,
		SourceType:        norm.SourceType,
		Status:            c.Active,
		ReceiptID:         norm.ReceiptID,
		SupersedesID:      norm.SupersedesID,
		Body:              norm.Body,
	}
	if !ev.Valid() {
		return c.ExperienceIngestResult{}, errors.New("经历字段组合无效")
	}
	if ev.SupersedesID != "" {
		prev, exists := s.experiences[ev.SupersedesID]
		if !exists || prev.Access != ev.Access || prev.SourceSeq >= ev.SourceSeq {
			return c.ExperienceIngestResult{}, errors.New("更正链无效")
		}
	}

	// 全部校验通过后再一次性提交内存状态，保证失败零残留。
	if needCreateIdentity {
		s.relations[newPersonID] = person.Relationship{PersonID: newPersonID, Role: "stranger"}
		s.accounts[norm.Original] = ident
	}
	s.experiences[ev.ID] = ev
	s.bySource[ev.SourceEventID] = ev.ID
	s.bySeq[ev.SourceSeq] = ev.ID
	wm := s.advanceFastWatermarkLocked(ev.SourceSeq)
	return c.ExperienceIngestResult{Experience: ev, Inserted: true, Watermark: wm}, nil
}

func (s *ShadowStore) advanceFastWatermarkLocked(seq int64) c.WatermarkState {
	if seq > s.watermark.FastSeq {
		s.watermark.FastSeq = seq
	}
	return s.watermark
}

// QueryExperiences 按受众隐私边界与条件过滤经历，并按 occurred_at DESC, source_seq DESC 排序。
func (s *ShadowStore) QueryExperiences(ctx context.Context, q c.ExperienceQuery) ([]c.ExperienceEvent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	personID := strings.TrimSpace(q.PersonID)
	threadID := strings.TrimSpace(q.ThreadID)
	text := strings.ToLower(strings.TrimSpace(q.Text))
	out := make([]c.ExperienceEvent, 0)
	for _, ev := range s.experiences {
		if ev.Status != c.Active || !s.visible(ev.Access, q.Audience) {
			continue
		}
		if personID != "" && ev.PersonID != personID {
			continue
		}
		if threadID != "" && ev.ThreadID != threadID {
			continue
		}
		if !q.Since.IsZero() && ev.OccurredAt.Before(q.Since.UTC()) {
			continue
		}
		if !q.Until.IsZero() && ev.OccurredAt.After(q.Until.UTC()) {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(ev.Body), text) {
			continue
		}
		out = append(out, ev)
	}
	slices.SortFunc(out, func(a, b c.ExperienceEvent) int {
		if !a.OccurredAt.Equal(b.OccurredAt) {
			if a.OccurredAt.After(b.OccurredAt) {
				return -1
			}
			return 1
		}
		if a.SourceSeq > b.SourceSeq {
			return -1
		}
		if a.SourceSeq < b.SourceSeq {
			return 1
		}
		return 0
	})
	limit := q.NormalizedLimit()
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// LookupIdentity 只读查询账号身份，不创建新记录。
func (s *ShadowStore) LookupIdentity(ctx context.Context, account person.Account) (person.ChannelIdentity, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return person.ChannelIdentity{}, false, err
	}
	if !account.Channel.Valid() || strings.TrimSpace(account.ExternalUserID) == "" {
		return person.ChannelIdentity{}, false, nil
	}
	ident, ok := s.accounts[account]
	return ident, ok, nil
}

// RecallExperiences 提供与 PG17 语义对齐的隐私下推检索（文本短词匹配 + 字符相似度归一化 + 时间衰减）。
func (s *ShadowStore) RecallExperiences(ctx context.Context, audience person.Audience, q c.RecallQuery) ([]c.RecalledExperience, error) {
	if err := c.ValidateEmbedding(q.Embedding); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	queryText := strings.TrimSpace(q.Query)
	if queryText == "" && len(q.Embedding) == 0 {
		return []c.RecalledExperience{}, nil
	}
	personID := strings.TrimSpace(q.PersonID)
	now := q.Now.UTC()
	if now.IsZero() {
		now = s.cognitionNow().UTC()
	}
	var since time.Time
	if hours := q.NormalizedTimeWindowHours(); hours > 0 {
		since = now.Add(-time.Duration(hours) * time.Hour)
	}

	type candidate struct {
		ev       c.ExperienceEvent
		rawScore float64
	}
	candidates := make([]candidate, 0)
	queryLower := strings.ToLower(queryText)
	for _, ev := range s.experiences {
		if ev.Status != c.Active || !s.visible(ev.Access, audience) {
			continue
		}
		if personID != "" && ev.PersonID != personID {
			continue
		}
		if !since.IsZero() && ev.OccurredAt.Before(since) {
			continue
		}
		if queryLower == "" {
			continue
		}
		score := inmemTextScore(ev.Body, queryLower)
		if score <= 0 {
			continue
		}
		candidates = append(candidates, candidate{ev: ev, rawScore: score})
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		if a.rawScore != b.rawScore {
			if a.rawScore > b.rawScore {
				return -1
			}
			return 1
		}
		return compareExperienceDesc(a.ev, b.ev)
	})
	if len(candidates) > c.RecallBranchTopK {
		candidates = candidates[:c.RecallBranchTopK]
	}
	var maxRaw float64
	for _, item := range candidates {
		if item.rawScore > maxRaw {
			maxRaw = item.rawScore
		}
	}

	out := make([]c.RecalledExperience, 0, len(candidates))
	for _, item := range candidates {
		textNorm := 0.0
		if maxRaw > 0 {
			textNorm = item.rawScore / maxRaw
		}
		decay := c.RecallDecayFactor(item.ev.OccurredAt, now)
		out = append(out, c.RecalledExperience{
			Experience:  item.ev,
			Score:       textNorm * decay,
			VectorScore: 0,
			TextScore:   textNorm,
			DecayFactor: decay,
		})
	}
	slices.SortFunc(out, func(a, b c.RecalledExperience) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return compareExperienceDesc(a.Experience, b.Experience)
	})
	limit := q.NormalizedLimit()
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// PersonContext 提供与 PG17 语义对齐的人物上下文查询与公开场合隐私裁剪。
func (s *ShadowStore) PersonContext(ctx context.Context, audience person.Audience, q c.PersonContextQuery) (c.PersonContextResult, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return c.PersonContextResult{}, err
	}

	verifiedPrivate := s.isVerifiedPrivateAudienceLocked(audience)
	targetPersonID := strings.TrimSpace(q.PersonID)
	handle := strings.TrimSpace(q.NameOrHandle)
	if targetPersonID == "" && handle != "" {
		if strings.HasPrefix(handle, "person:") {
			targetPersonID = handle
		} else {
			bestChMatch := false
			for acc, ident := range s.accounts {
				if !strings.EqualFold(acc.ExternalUserID, handle) {
					continue
				}
				visible := (verifiedPrivate && (ident.PersonID == audience.PersonID || audience.PersonID == person.OwnerID)) ||
					s.hasVisibleAccountExperienceLocked(acc, ident.PersonID, audience)
				if !visible {
					continue
				}
				chMatch := acc.Channel == audience.Channel
				if targetPersonID == "" || (chMatch && !bestChMatch) || (chMatch == bestChMatch && ident.PersonID < targetPersonID) {
					targetPersonID = ident.PersonID
					bestChMatch = chMatch
				}
			}
		}
	}
	if targetPersonID == "" {
		return c.PersonContextResult{Found: false}, nil
	}

	allowPrivateRel := verifiedPrivate && (audience.PersonID == targetPersonID || audience.PersonID == person.OwnerID)

	recent := make([]c.ExperienceEvent, 0)
	for _, ev := range s.experiences {
		if ev.Status != c.Active || ev.PersonID != targetPersonID || !s.visible(ev.Access, audience) {
			continue
		}
		recent = append(recent, ev)
	}
	slices.SortFunc(recent, compareExperienceDesc)
	limit := q.NormalizedLimit()
	if len(recent) > limit {
		recent = recent[:limit]
	}

	if !allowPrivateRel && len(recent) == 0 {
		return c.PersonContextResult{Found: false}, nil
	}

	rel, exists := s.relations[targetPersonID]
	if !exists {
		if len(recent) == 0 {
			return c.PersonContextResult{Found: false}, nil
		}
		rel = person.Relationship{PersonID: targetPersonID}
	} else {
		rel = cloneRelation(rel)
	}
	if !allowPrivateRel {
		rel = redactPublicRelationshipInmem(rel)
	}

	var channels []person.Account
	if allowPrivateRel {
		for acc, ident := range s.accounts {
			if ident.PersonID == targetPersonID {
				channels = append(channels, acc)
			}
		}
		slices.SortFunc(channels, func(a, b person.Account) int {
			if a.Channel != b.Channel {
				return strings.Compare(string(a.Channel), string(b.Channel))
			}
			return strings.Compare(a.ExternalUserID, b.ExternalUserID)
		})
	} else {
		seen := make(map[person.Account]struct{}, len(recent))
		for _, ev := range recent {
			if _, ok := seen[ev.Original]; !ok {
				seen[ev.Original] = struct{}{}
				channels = append(channels, ev.Original)
			}
		}
	}

	return c.PersonContextResult{
		Found:             true,
		PersonID:          targetPersonID,
		Relationship:      rel,
		Channels:          channels,
		RecentExperiences: recent,
	}, nil
}

// RecentTimeline 按受众隐私过滤返回时间窗内最近的真实经历。
func (s *ShadowStore) RecentTimeline(ctx context.Context, audience person.Audience, q c.TimelineQuery) ([]c.ExperienceEvent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := q.Now.UTC()
	if now.IsZero() {
		now = s.cognitionNow().UTC()
	}
	since := now.Add(-time.Duration(q.NormalizedHours()) * time.Hour)
	threadID := strings.TrimSpace(q.ThreadID)

	out := make([]c.ExperienceEvent, 0)
	for _, ev := range s.experiences {
		if ev.Status != c.Active || !s.visible(ev.Access, audience) {
			continue
		}
		if ev.OccurredAt.Before(since) {
			continue
		}
		if threadID != "" && ev.Access.Scope == event.ScopeRoom && ev.ThreadID != threadID {
			continue
		}
		out = append(out, ev)
	}
	slices.SortFunc(out, compareExperienceDesc)
	limit := q.NormalizedLimit()
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *ShadowStore) isVerifiedPrivateAudienceLocked(u person.Audience) bool {
	if !u.PrivateSession() || !u.AllowPrivateChannel || strings.TrimSpace(u.PersonID) == "" {
		return false
	}
	v, ok := s.accounts[u.Account]
	return ok && v.PersonID == u.PersonID && v.AllowPrivateChannel
}

func (s *ShadowStore) hasVisibleAccountExperienceLocked(acc person.Account, personID string, audience person.Audience) bool {
	for _, ev := range s.experiences {
		if ev.Status == c.Active && ev.PersonID == personID && ev.Original == acc && s.visible(ev.Access, audience) {
			return true
		}
	}
	return false
}

func redactPublicRelationshipInmem(rel person.Relationship) person.Relationship {
	out := person.Relationship{
		PersonID: rel.PersonID,
		Role:     rel.Role,
		Version:  rel.Version,
		Disputed: rel.Disputed,
	}
	if len(rel.LastSeenByChannel) > 0 {
		filtered := make(map[event.Channel]time.Time)
		for ch, ts := range rel.LastSeenByChannel {
			if ch != event.ChannelLive && ch != event.ChannelComment {
				continue
			}
			filtered[ch] = ts
		}
		if len(filtered) > 0 {
			out.LastSeenByChannel = filtered
		}
	}
	return out
}

func compareExperienceDesc(a, b c.ExperienceEvent) int {
	if !a.OccurredAt.Equal(b.OccurredAt) {
		if a.OccurredAt.After(b.OccurredAt) {
			return -1
		}
		return 1
	}
	if a.SourceSeq > b.SourceSeq {
		return -1
	}
	if a.SourceSeq < b.SourceSeq {
		return 1
	}
	return 0
}

func inmemTextScore(body, queryLower string) float64 {
	bodyLower := strings.ToLower(body)
	var score float64
	if strings.Contains(bodyLower, queryLower) {
		score = 0.65
	}
	qRunes := []rune(queryLower)
	bRunes := []rune(bodyLower)
	if len(qRunes) >= 2 && len(bRunes) >= 2 {
		qGrams := make(map[string]struct{}, len(qRunes))
		for i := 0; i < len(qRunes)-1; i++ {
			qGrams[string(qRunes[i:i+2])] = struct{}{}
		}
		bGrams := make(map[string]struct{}, len(bRunes))
		for i := 0; i < len(bRunes)-1; i++ {
			bGrams[string(bRunes[i:i+2])] = struct{}{}
		}
		inter := 0
		for g := range qGrams {
			if _, ok := bGrams[g]; ok {
				inter++
			}
		}
		union := len(qGrams) + len(bGrams) - inter
		if union > 0 {
			jaccard := float64(inter) / float64(union)
			if jaccard > score {
				score = jaccard
			}
		}
	}
	return score
}

func (s *ShadowStore) Experience(ctx context.Context, id string, u person.Audience) (c.ExperienceEvent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return c.ExperienceEvent{}, err
	}
	e := s.experiences[id]
	if e.Status != c.Active || !s.visible(e.Access, u) {
		return c.ExperienceEvent{}, errors.New("经历不存在或不可见")
	}
	return e, nil
}

func (s *ShadowStore) ApplyTombstone(ctx context.Context, t c.RedactionTombstone) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !t.Valid() {
		return errors.New("影子墓碑参数无效")
	}
	old := s.tombstones[t.SourceEventID]
	if old.Operation == c.PrivacyDelete || old.Operation == t.Operation {
		return nil
	}
	s.tombstones[t.SourceEventID] = t
	if id, exists := s.bySource[t.SourceEventID]; exists {
		e := s.experiences[id]
		e.Body = ""
		e.ClaimVeracity = c.RetractedClaim
		e.Status = c.Retracted
		if t.Operation == c.PrivacyDelete {
			e.Status = c.Redacted
		}
		s.experiences[id] = e
		for key, edge := range s.edges {
			if edge.SourceExperienceID == id {
				edge.SummaryText = ""
				edge.ValueJSON = "null"
				edge.DisputedWith = ""
				if edge.Status != "superseded" {
					edge.Status = "retracted"
				}
				s.edges[key] = edge
			}
		}
		for key, v := range s.promises {
			if v.SourceExperienceID == id {
				v.ActionSummary = ""
				if c.CanTransition(v.Status, "cancelled") {
					v.Status = "cancelled"
				}
				s.promises[key] = v
			}
		}
		s.invalidate(id)
	}
	return nil
}

func (s *ShadowStore) Tombstone(ctx context.Context, source string) (c.RedactionTombstone, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return c.RedactionTombstone{}, err
	}
	t, ok := s.tombstones[source]
	if !ok {
		return t, errors.New("影子墓碑不存在")
	}
	return t, nil
}

// view 统一维护两类条目的正文、版本与反向证据索引。
type view struct {
	c.Projection
	kind        c.UnitKind
	supersedes  string
	expected    uint64
	from, until time.Time
	people      []string
	sources     []c.SourceType
	governed    bool // 仅由仓储置位，重建和普通更新均保留。
}

func (s *ShadowStore) invalidate(id string) {
	keys := maps.Clone(s.reverse[id])
	if keys == nil {
		keys = map[c.Target]bool{}
	}
	maps.Copy(keys, s.privacy[id])
	delete(s.privacy, id)
	for key := range keys {
		v := s.views[key]
		v.Projection = v.Invalidate(id)
		v.governed = true
		v.people = nil
		v.sources = nil
		s.views[key] = v
	}
	delete(s.reverse, id)
}

func (s *ShadowStore) UpsertEpisode(ctx context.Context, p c.ParentEpisode) error {
	return s.upsert(ctx, c.Target{ID: p.ID}, view{Projection: p.Projection})
}
func (s *ShadowStore) UpsertUnit(ctx context.Context, u c.CognitionUnit) error {
	// 提案已按原始精度校验 TTL。存储对齐 PG 的微秒精度，让有效期判断与快照预算使用同一时间。
	u.ValidFrom = u.ValidFrom.UTC().Truncate(time.Microsecond)
	if !u.ValidUntil.IsZero() {
		u.ValidUntil = u.ValidUntil.UTC().Truncate(time.Microsecond)
		if u.ValidUntil.IsZero() {
			return errors.New("有效期终点不能截断为无期限")
		}
	}
	if !u.Valid() {
		return errors.New("认知类型或有效期无效")
	}
	return s.upsert(ctx, c.Target{ID: u.ID, IsUnit: true}, view{Projection: u.Projection, kind: u.Kind, expected: u.SupersedesVersion, supersedes: u.SupersedesID, from: u.ValidFrom, until: u.ValidUntil})
}

func (s *ShadowStore) upsert(ctx context.Context, key c.Target, v view) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	old, exists := s.views[key]
	if v.ID == "" || v.Body == "" || v.Status != c.Active || v.Version != old.Version {
		return errors.New("派生条目无效或版本冲突")
	}
	if exists {
		v.governed = old.governed
		if v.governed && v.Body != old.Body {
			return errors.New("受治理条目的正文只能由仓储重建")
		}
		if old.Status != c.Active || v.Access != old.Access || v.kind != old.kind || v.supersedes != old.supersedes {
			return errors.New("禁止覆盖受阻条目或改变归属")
		}
		for _, ref := range old.EvidenceIDs {
			if !slices.Contains(v.EvidenceIDs, ref) {
				return errors.New("禁止静默移除证据")
			}
		}
	}
	events, err := s.evidence(v)
	if err != nil {
		return err
	}
	if len(v.kind.SupportingEvents(events)) == 0 {
		return errors.New("明确事实缺少已核验证据")
	}
	if !exists && v.supersedes != "" {
		prevKey := c.Target{ID: v.supersedes, IsUnit: true}
		prev := s.views[prevKey]
		if prev.governed || prev.Version != v.expected || prev.Status != c.Active || prev.Access != v.Access {
			return c.ErrConflict
		}
		prev.Version++
		prev.Status = c.Superseded
		prev.Body = ""
		s.views[prevKey] = prev
	}
	s.publish(key, v, events)
	return nil
}

// evidence 在同一写锁下读取，连新 ID 的首次写入也校验每份证据的代次。
func (s *ShadowStore) evidence(v view) ([]c.ExperienceEvent, error) {
	if len(v.EvidenceIDs) == 0 {
		return nil, errors.New("缺少证据")
	}
	seen := make(map[string]bool)
	var events []c.ExperienceEvent
	for _, ref := range v.EvidenceIDs {
		e := s.experiences[ref.ID]
		_, blocked := s.tombstones[e.SourceEventID]
		if blocked || seen[ref.ID] || !e.Supports(ref, v.Access) {
			return nil, errors.New("证据重复、失效或越权")
		}
		seen[ref.ID] = true
		events = append(events, e)
	}
	return events, nil
}

func (s *ShadowStore) publish(key c.Target, v view, events []c.ExperienceEvent) {
	v.EvidenceIDs = slices.Clone(v.EvidenceIDs)
	v.Version++
	v.people, v.sources = c.Summarize(events)
	s.views[key] = v
	for _, ref := range v.EvidenceIDs {
		if s.reverse[ref.ID] == nil {
			s.reverse[ref.ID] = make(map[c.Target]bool)
		}
		s.reverse[ref.ID][key] = true
	}
}

func (s *ShadowStore) Rebuild(ctx context.Context, key c.Target, version uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	v := s.views[key]
	if v.Status != c.NeedsRebuild || version != v.Version {
		return errors.New("不可重建或版本冲突")
	}
	events, err := s.evidence(v)
	if err != nil {
		return err
	}
	support := v.kind.SupportingEvents(events)
	if len(support) == 0 {
		v.Status = c.Disputed
		v.Version++
		s.views[key] = v
		return errors.New("明确事实失去核验支撑，已标记为争议")
	}
	v.Body = c.RebuildBody(support)
	v.Status = c.Active
	s.publish(key, v, events)
	return nil
}

func (s *ShadowStore) ProjectionState(ctx context.Context, key c.Target) (c.Projection, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return c.Projection{}, err
	}
	v, ok := s.views[key]
	if !ok {
		return c.Projection{}, errors.New("条目不存在")
	}
	v.Body = ""
	v.EvidenceIDs = slices.Clone(v.EvidenceIDs)
	return v.Projection, nil
}

func (s *ShadowStore) read(ctx context.Context, key c.Target, u person.Audience) (view, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return view{}, err
	}
	v := s.views[key]
	if v.Status != c.Active || !s.visible(v.Access, u) {
		return view{}, errors.New("条目不存在或不可见")
	}
	v.EvidenceIDs = slices.Clone(v.EvidenceIDs)
	return v, nil
}

func (s *ShadowStore) Episode(ctx context.Context, id string, u person.Audience) (c.ParentEpisode, error) {
	v, err := s.read(ctx, c.Target{ID: id}, u)
	if err != nil {
		return c.ParentEpisode{}, err
	}
	return c.ParentEpisode{Projection: v.Projection, Participants: slices.Clone(v.people)}, nil
}

func (s *ShadowStore) Unit(ctx context.Context, id string, u person.Audience) (c.CognitionUnit, error) {
	v, err := s.read(ctx, c.Target{ID: id, IsUnit: true}, u)
	if err != nil {
		return c.CognitionUnit{}, err
	}
	unit := c.CognitionUnit{Projection: v.Projection, Kind: v.kind, SourceTypes: slices.Clone(v.sources), IndependentSourceCount: len(v.people), SupersedesID: v.supersedes, ValidFrom: v.from, ValidUntil: v.until}
	if !unit.Current(s.cognitionNow()) {
		return c.CognitionUnit{}, errors.New("条目不存在或不可见")
	}
	return unit, nil
}

// WatermarkStore 由单个实例维护一个事件日志与影子仓储间的水位，复用影子锁。
type WatermarkStore struct {
	shadow *ShadowStore
	log    *EventStore
}

func NewWatermarkStore(shadow *ShadowStore, log *EventStore) *WatermarkStore {
	return &WatermarkStore{shadow: shadow, log: log}
}

var _ c.WatermarkStore = (*WatermarkStore)(nil)

func (w *WatermarkStore) Watermark(ctx context.Context) (c.WatermarkState, error) {
	w.shadow.mu.RLock()
	defer w.shadow.mu.RUnlock()
	return w.shadow.watermark, ctx.Err()
}
func (w *WatermarkStore) AdvanceFastSeq(ctx context.Context, n int64) error {
	return w.advance(ctx, n, false)
}
func (w *WatermarkStore) AdvanceSafeSeq(ctx context.Context, n int64) error {
	return w.advance(ctx, n, true)
}
func (w *WatermarkStore) advance(ctx context.Context, n int64, safe bool) error {
	w.shadow.mu.Lock()
	defer w.shadow.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	next := w.shadow.watermark
	if safe {
		next.SafeSeq = n
	} else {
		next.FastSeq = n
	}
	if !w.shadow.watermark.CanAdvance(next) {
		return errors.New("水位倒退或越界")
	}
	w.shadow.watermark = next
	return nil
}

// Gaps 不把未提交事务或永久序号空洞当作可见事件，空结果不能证明安全。
func (w *WatermarkStore) Gaps(ctx context.Context) ([]c.Gap, error) {
	s := w.shadow
	s.mu.RLock()
	defer s.mu.RUnlock()
	db := w.log.db
	if &db.mu != s.mu {
		db.mu.RLock()
		defer db.mu.RUnlock()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var gaps []c.Gap
	for _, e := range db.events {
		if e.Seq <= w.shadow.watermark.SafeSeq || e.Seq > w.shadow.watermark.FastSeq {
			continue
		}
		if e.Domain != "" && e.Domain != event.Conversation {
			continue
		}
		if _, ok := s.tombstones[e.ID]; !ok && s.experiences[s.bySource[e.ID]].SourceSeq != e.Seq {
			gaps = append(gaps, c.Gap{SourceEventID: e.ID, SourceSeq: e.Seq})
		}
	}
	return gaps, nil
}
