package inmem

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/core/person"
)

var (
	_ c.LessonStore     = (*ShadowStore)(nil)
	_ c.LessonRetriever = (*ShadowStore)(nil)
)

// SetLessonGovernance 配置内存影子仓储的默认 L0 宪法基线与短返回观测回调。
func (s *ShadowStore) SetLessonGovernance(opts c.LessonGovernanceOptions) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lessonOpts = opts
}

type lessonPartitionKey struct {
	Scope         event.Scope
	Channel       event.Channel
	OwnerPersonID string
	ThreadID      string
	RuleKey       string
}

func lessonPartitionOf(l c.ProceduralLesson) lessonPartitionKey {
	return lessonPartitionKey{
		Scope:         l.Access.Scope,
		Channel:       l.Access.Channel,
		OwnerPersonID: l.Access.OwnerPersonID,
		ThreadID:      l.Access.ThreadID,
		RuleKey:       l.RuleKey,
	}
}

func cloneLesson(l c.ProceduralLesson) c.ProceduralLesson {
	l.Tags = slices.Clone(l.Tags)
	l.Embedding = slices.Clone(l.Embedding)
	l.RecentOutcomes = slices.Clone(l.RecentOutcomes)
	l.EvidenceRefs = slices.Clone(l.EvidenceRefs)
	return l
}

func (s *ShadowStore) verifyPrivateSessionLocked(aud person.Audience) bool {
	if !aud.PrivateSession() || !aud.AllowPrivateChannel || strings.TrimSpace(aud.PersonID) == "" ||
		!aud.Channel.Valid() || strings.TrimSpace(aud.ExternalUserID) == "" {
		return false
	}
	ident, ok := s.accounts[aud.Account]
	return ok && ident.PersonID == strings.TrimSpace(aud.PersonID) && ident.AllowPrivateChannel
}

func (s *ShadowStore) activeHardConstraintsLocked(acc person.Access, now time.Time) []c.StateEdge {
	var out []c.StateEdge
	for _, edge := range s.edges {
		if edge.Status != "active" || edge.Tier != "hard_constraint" || !edge.SupersededAt.IsZero() {
			continue
		}
		if !s.validOrigin(edge.Origin) || !edge.Contains(now) {
			continue
		}
		switch acc.Scope {
		case event.ScopeUserPrivate:
			if (edge.Scope == event.ScopeUserPrivate && edge.OwnerPersonID == acc.OwnerPersonID) || edge.Scope == event.ScopePublic {
				out = append(out, edge)
			}
		case event.ScopeRoom:
			if (edge.Scope == event.ScopeRoom && edge.Channel == acc.Channel && edge.ThreadID == acc.ThreadID) || edge.Scope == event.ScopePublic {
				out = append(out, edge)
			}
		case event.ScopeSystem:
			if edge.Scope == event.ScopeSystem || edge.Scope == event.ScopePublic {
				out = append(out, edge)
			}
		default:
			if edge.Scope == event.ScopePublic {
				out = append(out, edge)
			}
		}
	}
	slices.SortFunc(out, func(a, b c.StateEdge) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func (s *ShadowStore) activeLessonByRuleLocked(acc person.Access, ruleKey string) (c.ProceduralLesson, bool) {
	for _, l := range s.lessons {
		if l.Status == c.LessonStatusActive && l.Access == acc && l.RuleKey == ruleKey {
			return l, true
		}
	}
	return c.ProceduralLesson{}, false
}

func dedupeLessonRefs(refs []c.LessonEvidenceRef) []c.LessonEvidenceRef {
	if len(refs) == 0 {
		return []c.LessonEvidenceRef{}
	}
	seen := make(map[string]struct{}, len(refs))
	out := make([]c.LessonEvidenceRef, 0, len(refs))
	for _, ref := range refs {
		ref.SessionID = strings.TrimSpace(ref.SessionID)
		ref.EventID = strings.TrimSpace(ref.EventID)
		ref.ReceiptID = strings.TrimSpace(ref.ReceiptID)
		ref.ToolName = strings.TrimSpace(ref.ToolName)
		ref.ErrorCode = strings.TrimSpace(ref.ErrorCode)
		ref.Description = strings.TrimSpace(ref.Description)
		key := strings.Join([]string{ref.SessionID, ref.EventID, ref.ReceiptID, ref.ToolName, ref.ErrorCode}, "\x00")
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, ref)
	}
	return out
}

func cleanLessonTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out
}

// ProposeLesson 提供与 PG17 严格对称的防投毒、受众防升格、两阶段准入与冲突仲裁写入实现。
func (s *ShadowStore) ProposeLesson(ctx context.Context, proposal c.LessonProposal) (c.LessonProposalResult, error) {
	if err := ctx.Err(); err != nil {
		return c.LessonProposalResult{}, err
	}
	proposal.RuleKey = strings.TrimSpace(proposal.RuleKey)
	proposal.Title = strings.TrimSpace(proposal.Title)
	proposal.AppliesWhen = strings.TrimSpace(proposal.AppliesWhen)
	proposal.DoesNotApplyWhen = strings.TrimSpace(proposal.DoesNotApplyWhen)
	proposal.Guidance = strings.TrimSpace(proposal.Guidance)
	proposal.LineageBatchID = strings.TrimSpace(proposal.LineageBatchID)
	if proposal.RuleKey == "" || proposal.Title == "" || proposal.AppliesWhen == "" || proposal.Guidance == "" {
		return c.LessonProposalResult{}, errors.New("程序性经验缺少必填字段（rule_key/title/applies_when/guidance）")
	}
	if proposal.SourceKind == "" {
		proposal.SourceKind = c.LessonSourceSoftFeedback
	}
	now := proposal.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = c.Micro(now)

	normEmb, err := c.NormalizeLessonEmbedding(proposal.Embedding)
	if err != nil {
		return c.LessonProposalResult{}, err
	}
	conf := proposal.Confidence
	if conf <= 0 {
		conf = c.DefaultLessonConfidence
	}
	if conf > 1 {
		return c.LessonProposalResult{}, errors.New("置信度必须在 [0, 1] 范围内")
	}
	decayLambda := proposal.DecayLambda
	if decayLambda <= 0 {
		decayLambda = c.DefaultLessonDecayLambda
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	constitution := strings.TrimSpace(proposal.Constitution)
	if constitution == "" {
		constitution = strings.TrimSpace(s.lessonOpts.Constitution)
	}

	privateVerified := s.verifyPrivateSessionLocked(proposal.SessionAudience)
	acc, err := c.DeriveLessonAccess(proposal, privateVerified)
	if err != nil {
		return c.LessonProposalResult{}, err
	}

	refs := dedupeLessonRefs(proposal.EvidenceRefs)
	poison := c.DetectLessonPoisoning(proposal)

	var out c.LessonProposalResult
	var trustTier c.LessonTrustTier
	var status c.LessonStatus
	if poison.Poisoned {
		trustTier = c.LessonTrustCandidate
		status = c.LessonStatusQuarantined
		out.Quarantined = true
		out.QuarantineReason = poison.Reason
		refs = append(refs, c.LessonEvidenceRef{
			SessionID:   "quarantine:" + poison.Category,
			RecordedAt:  now,
			Description: poison.Reason,
		})
	} else {
		switch proposal.SourceKind {
		case c.LessonSourceOwnerCorrection:
			aud := proposal.SessionAudience
			isOwner := aud.PersonID == person.OwnerID && ((aud.PrivateSession() && aud.AllowPrivateChannel && privateVerified) || aud.Channel == event.ChannelOperator)
			if !isOwner {
				return c.LessonProposalResult{}, fmt.Errorf("%w: owner_correction 仅限已验证主人或授权控制面调用", c.ErrUnauthorizedSource)
			}
			trustTier = c.LessonTrustOwner
			status = c.LessonStatusActive
		case c.LessonSourceToolFailureRepeat:
			if c.HasRepeatedToolFailure(refs) {
				trustTier = c.LessonTrustVerified
				status = c.LessonStatusActive
			} else {
				trustTier = c.LessonTrustCandidate
				status = c.LessonStatusCandidate
			}
		case c.LessonSourceSoftFeedback, c.LessonSourcePublicDanmaku:
			trustTier = c.LessonTrustCandidate
			status = c.LessonStatusCandidate
		default:
			return c.LessonProposalResult{}, fmt.Errorf("不支持的经验来源类型: %q", proposal.SourceKind)
		}
	}

	var prevActive *c.ProceduralLesson
	if status == c.LessonStatusActive {
		if err := c.CheckConstitutionConflict(constitution, proposal.Title, proposal.AppliesWhen, proposal.Guidance); err != nil {
			return c.LessonProposalResult{}, err
		}
		hardConstraints := s.activeHardConstraintsLocked(acc, now)
		if err := c.CheckHardConstraintConflict(proposal.RuleKey, proposal.Tags, proposal.Title, proposal.Guidance, hardConstraints); err != nil {
			return c.LessonProposalResult{}, err
		}
		if existing, found := s.activeLessonByRuleLocked(acc, proposal.RuleKey); found {
			if err := c.CheckTrustTierConflict(trustTier, existing.TrustTier); err != nil {
				return c.LessonProposalResult{}, err
			}
			prevActive = &existing
		}
	}

	maxVer := 0
	for _, l := range s.lessons {
		if l.Access == acc && l.RuleKey == proposal.RuleKey && l.Version > maxVer {
			maxVer = l.Version
		}
	}
	lessonID := strings.TrimSpace(proposal.ID)
	if lessonID == "" {
		lessonID = id.New("lesson")
	}
	if _, exists := s.lessons[lessonID]; exists {
		return c.LessonProposalResult{}, fmt.Errorf("程序性经验 ID 冲突: %w", c.ErrConflict)
	}
	evidenceCount := len(refs)
	if evidenceCount == 0 && proposal.SourceKind == c.LessonSourceOwnerCorrection {
		evidenceCount = 1
	}

	lesson := c.ProceduralLesson{
		ID:               lessonID,
		RuleKey:          proposal.RuleKey,
		Version:          maxVer + 1,
		Access:           acc,
		TrustTier:        trustTier,
		Status:           status,
		Title:            proposal.Title,
		AppliesWhen:      proposal.AppliesWhen,
		DoesNotApplyWhen: proposal.DoesNotApplyWhen,
		Guidance:         proposal.Guidance,
		Tags:             cleanLessonTags(proposal.Tags),
		Embedding:        normEmb,
		SearchText:       proposal.Title + " " + proposal.AppliesWhen + " " + proposal.Guidance,
		Confidence:       conf,
		DecayLambda:      decayLambda,
		EvidenceCount:    evidenceCount,
		EvidenceRefs:     refs,
		LineageBatchID:   proposal.LineageBatchID,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if !proposal.ExpiresAt.IsZero() {
		lesson.ExpiresAt = c.Micro(proposal.ExpiresAt)
	}
	if prevActive != nil {
		prev := *prevActive
		prev.Status = c.LessonStatusSuperseded
		prev.SupersededBy = lesson.ID
		prev.UpdatedAt = now
		lesson.SupersedesID = prev.ID
		s.lessons[prev.ID] = prev
	}
	s.lessons[lesson.ID] = lesson
	out.Lesson = cloneLesson(lesson)
	return out, nil
}

// CorroborateCandidate 为候选经验追加独立会话印证。
func (s *ShadowStore) CorroborateCandidate(ctx context.Context, lessonID string, ref c.LessonEvidenceRef, now time.Time) (c.ProceduralLesson, error) {
	if err := ctx.Err(); err != nil {
		return c.ProceduralLesson{}, err
	}
	if strings.TrimSpace(lessonID) == "" || strings.TrimSpace(ref.SessionID) == "" {
		return c.ProceduralLesson{}, errors.New("补充印证必须提供 lesson_id 与非空 session_id")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = c.Micro(now)
	if ref.RecordedAt.IsZero() {
		ref.RecordedAt = now
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.lessons[lessonID]
	if !ok {
		return c.ProceduralLesson{}, c.ErrLessonNotFound
	}
	if cur.Status != c.LessonStatusCandidate {
		return c.ProceduralLesson{}, fmt.Errorf("%w: 当前状态为 %s，仅 candidate 可追加会话印证", c.ErrInvalidLessonTransition, cur.Status)
	}
	cur.EvidenceRefs = dedupeLessonRefs(append(cur.EvidenceRefs, ref))
	cur.EvidenceCount = len(cur.EvidenceRefs)
	cur.UpdatedAt = now
	s.lessons[lessonID] = cur
	return cloneLesson(cur), nil
}

// PromoteCandidate 校验跨会话印证、Anchor 局部正向偏移与冲突仲裁后原子晋升 candidate 为 active。
func (s *ShadowStore) PromoteCandidate(ctx context.Context, in c.PromoteLessonInput) (c.ProceduralLesson, error) {
	if err := ctx.Err(); err != nil {
		return c.ProceduralLesson{}, err
	}
	if strings.TrimSpace(in.LessonID) == "" {
		return c.ProceduralLesson{}, errors.New("晋升必须提供 lesson_id")
	}
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = c.Micro(now)

	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.lessons[in.LessonID]
	if !ok {
		return c.ProceduralLesson{}, c.ErrLessonNotFound
	}
	if cur.Status != c.LessonStatusCandidate {
		return c.ProceduralLesson{}, fmt.Errorf("%w: 状态 %s 不允许晋升为 active", c.ErrInvalidLessonTransition, cur.Status)
	}
	if c.DistinctSessionCount(cur.EvidenceRefs) < c.MinSoftFeedbackSessions {
		return c.ProceduralLesson{}, fmt.Errorf("%w: 当前仅 %d 个独立会话，至少需要 %d 个", c.ErrInsufficientEvidence, c.DistinctSessionCount(cur.EvidenceRefs), c.MinSoftFeedbackSessions)
	}
	anchorRes := c.EvaluateAnchor(in.Anchor)
	if !anchorRes.Passed {
		return c.ProceduralLesson{}, fmt.Errorf("%w: %s", c.ErrAnchorValidationFailed, anchorRes.Reason)
	}
	if poison := c.DetectLessonPoisoning(c.LessonProposal{
		Title: cur.Title, AppliesWhen: cur.AppliesWhen, DoesNotApplyWhen: cur.DoesNotApplyWhen,
		Guidance: cur.Guidance, Tags: cur.Tags,
	}); poison.Poisoned {
		return c.ProceduralLesson{}, fmt.Errorf("%w: 晋升复检命中投毒特征（%s）", c.ErrInvalidLessonTransition, poison.Reason)
	}
	constitution := strings.TrimSpace(in.Constitution)
	if constitution == "" {
		constitution = strings.TrimSpace(s.lessonOpts.Constitution)
	}
	if err := c.CheckConstitutionConflict(constitution, cur.Title, cur.AppliesWhen, cur.Guidance); err != nil {
		return c.ProceduralLesson{}, err
	}
	hardConstraints := s.activeHardConstraintsLocked(cur.Access, now)
	if err := c.CheckHardConstraintConflict(cur.RuleKey, cur.Tags, cur.Title, cur.Guidance, hardConstraints); err != nil {
		return c.ProceduralLesson{}, err
	}

	if prev, found := s.activeLessonByRuleLocked(cur.Access, cur.RuleKey); found {
		if err := c.CheckTrustTierConflict(c.LessonTrustVerified, prev.TrustTier); err != nil {
			return c.ProceduralLesson{}, err
		}
		prev.Status = c.LessonStatusSuperseded
		prev.SupersededBy = cur.ID
		prev.UpdatedAt = now
		cur.SupersedesID = prev.ID
		s.lessons[prev.ID] = prev
	}
	cur.Status = c.LessonStatusActive
	cur.TrustTier = c.LessonTrustVerified
	cur.UpdatedAt = now
	s.lessons[cur.ID] = cur
	return cloneLesson(cur), nil
}

// RecordLessonOutcome 记录单次命中效用反馈，并精确按最近 5 次命中滑窗执行自动熔断。
func (s *ShadowStore) RecordLessonOutcome(ctx context.Context, lessonID string, outcome c.LessonOutcome, at time.Time) (c.ProceduralLesson, error) {
	if err := ctx.Err(); err != nil {
		return c.ProceduralLesson{}, err
	}
	if strings.TrimSpace(lessonID) == "" || !outcome.Valid() {
		return c.ProceduralLesson{}, errors.New("效用反馈参数无效")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	at = c.Micro(at)

	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.lessons[lessonID]
	if !ok {
		return c.ProceduralLesson{}, c.ErrLessonNotFound
	}
	if cur.Status != c.LessonStatusActive {
		return c.ProceduralLesson{}, fmt.Errorf("%w: 仅 active 经验接受命中效用反馈，当前状态=%s", c.ErrInvalidLessonTransition, cur.Status)
	}
	if outcome == c.LessonOutcomeHelpful {
		cur.HelpfulCount++
	} else {
		cur.HarmfulCount++
	}
	cur.RecentOutcomes = c.AppendRecentOutcome(cur.RecentOutcomes, outcome)
	if c.ShouldTripCircuitBreaker(cur.RecentOutcomes) {
		cur.Status = c.LessonStatusWithheld
	}
	cur.LastAppliedAt = at
	cur.UpdatedAt = at
	s.lessons[lessonID] = cur
	return cloneLesson(cur), nil
}
