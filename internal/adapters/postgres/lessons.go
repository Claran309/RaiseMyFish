package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	p "RaiseMyFish/internal/core/person"
)

var (
	_ c.LessonStore     = (*ShadowStore)(nil)
	_ c.LessonRetriever = (*ShadowStore)(nil)
)

const lessonSelectCols = `id, rule_key, version, scope, channel, owner_person_id, thread_id,
 trust_tier, status, title, applies_when, does_not_apply_when, guidance,
 tags, search_text, confidence, decay_lambda, helpful_count, harmful_count,
 recent_outcomes, evidence_count, evidence_refs,
 coalesce(supersedes_id, ''), coalesce(superseded_by, ''), coalesce(lineage_batch_id, ''),
 expires_at, last_applied_at, created_at, updated_at`

func scanLessonRow(row interface{ Scan(...any) error }) (c.ProceduralLesson, error) {
	var l c.ProceduralLesson
	var tags stringArray
	var outcomesRaw stringArray
	var evidenceJSON []byte
	var expiresAt, lastAppliedAt sql.NullTime
	err := row.Scan(
		&l.ID, &l.RuleKey, &l.Version, &l.Access.Scope, &l.Access.Channel, &l.Access.OwnerPersonID, &l.Access.ThreadID,
		&l.TrustTier, &l.Status, &l.Title, &l.AppliesWhen, &l.DoesNotApplyWhen, &l.Guidance,
		&tags, &l.SearchText, &l.Confidence, &l.DecayLambda, &l.HelpfulCount, &l.HarmfulCount,
		&outcomesRaw, &l.EvidenceCount, &evidenceJSON,
		&l.SupersedesID, &l.SupersededBy, &l.LineageBatchID,
		&expiresAt, &lastAppliedAt, &l.CreatedAt, &l.UpdatedAt,
	)
	if err != nil {
		return c.ProceduralLesson{}, err
	}
	l.Tags = []string(tags)
	if len(outcomesRaw) > 0 {
		l.RecentOutcomes = make([]c.LessonOutcome, 0, len(outcomesRaw))
		for _, o := range outcomesRaw {
			l.RecentOutcomes = append(l.RecentOutcomes, c.LessonOutcome(o))
		}
	}
	if len(evidenceJSON) > 0 {
		if err := json.Unmarshal(evidenceJSON, &l.EvidenceRefs); err != nil {
			return c.ProceduralLesson{}, fmt.Errorf("解析 evidence_refs 失败: %w", err)
		}
	}
	if expiresAt.Valid {
		l.ExpiresAt = expiresAt.Time.UTC()
	}
	if lastAppliedAt.Valid {
		l.LastAppliedAt = lastAppliedAt.Time.UTC()
	}
	l.CreatedAt = l.CreatedAt.UTC()
	l.UpdatedAt = l.UpdatedAt.UTC()
	return l, nil
}

func (s *ShadowStore) verifyPrivateSessionTx(tx *gorm.DB, aud p.Audience) (bool, error) {
	if !aud.PrivateSession() || !aud.AllowPrivateChannel || strings.TrimSpace(aud.PersonID) == "" ||
		!aud.Channel.Valid() || strings.TrimSpace(aud.ExternalUserID) == "" {
		return false, nil
	}
	var ok bool
	err := tx.Raw(`SELECT EXISTS(
		SELECT 1 FROM person_channel_identity a
		WHERE a.channel=? AND a.external_user_id=? AND a.person_id=? AND a.allow_private_channel
	)`, aud.Channel, aud.ExternalUserID, strings.TrimSpace(aud.PersonID)).Row().Scan(&ok)
	return ok, err
}

func loadActiveHardConstraintsTx(tx *gorm.DB, acc p.Access, now time.Time) ([]c.StateEdge, error) {
	filter := sourceJoin + ` WHERE x.status='active' AND x.tier='hard_constraint' AND x.superseded_at IS NULL AND d.status='active' AND x.valid_range @> ?::timestamptz AND `
	args := []any{now}
	switch acc.Scope {
	case event.ScopeUserPrivate:
		filter += `((x.scope='user_private' AND x.owner_person_id=?) OR x.scope='public')`
		args = append(args, acc.OwnerPersonID)
	case event.ScopeRoom:
		filter += `((x.scope='room' AND x.channel=? AND x.thread_id=?) OR x.scope='public')`
		args = append(args, acc.Channel, acc.ThreadID)
	case event.ScopeSystem:
		filter += `(x.scope='system' OR x.scope='public')`
	default:
		filter += `x.scope='public'`
	}
	return readEdges(tx, filter+` ORDER BY x.id`, args...)
}

// ProposeLesson 执行写前防投毒、受众防升格、两阶段准入与优先级冲突仲裁，原子落盘新版本经验。
func (s *ShadowStore) ProposeLesson(ctx context.Context, proposal c.LessonProposal) (c.LessonProposalResult, error) {
	proposal.RuleKey = strings.TrimSpace(proposal.RuleKey)
	proposal.Title = strings.TrimSpace(proposal.Title)
	proposal.AppliesWhen = strings.TrimSpace(proposal.AppliesWhen)
	proposal.DoesNotApplyWhen = strings.TrimSpace(proposal.DoesNotApplyWhen)
	proposal.Guidance = strings.TrimSpace(proposal.Guidance)
	proposal.LineageBatchID = strings.TrimSpace(proposal.LineageBatchID)
	if proposal.RuleKey == "" || proposal.Title == "" || proposal.AppliesWhen == "" || proposal.Guidance == "" {
		return c.LessonProposalResult{}, errors.New("程序性经验缺少必填字段（rule_key/title/applies_when/guidance）")
	}
	if err := c.ValidateLessonRuleKey(proposal.RuleKey); err != nil {
		return c.LessonProposalResult{}, err
	}
	if proposal.SourceKind == "" {
		proposal.SourceKind = c.LessonSourceSoftFeedback
	}
	now := proposal.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = c.Micro(now)

	var vectorLiteral string
	var normEmb []float32
	if len(proposal.Embedding) > 0 {
		var err error
		normEmb, err = c.NormalizeLessonEmbedding(proposal.Embedding)
		if err != nil {
			return c.LessonProposalResult{}, err
		}
		vectorLiteral, err = shadowVector(normEmb)
		if err != nil {
			return c.LessonProposalResult{}, fmt.Errorf("%w: %w", c.ErrInvalidEmbedding, err)
		}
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

	gov := s.lessonGovernance()
	constitution := strings.TrimSpace(gov.Constitution)
	operatorVerified := false
	if proposal.SessionAudience.Channel == event.ChannelOperator &&
		proposal.SessionAudience.PersonID == p.OwnerID &&
		gov.OperatorVerifier != nil &&
		strings.TrimSpace(proposal.OperatorProof) != "" {
		operatorVerified = gov.OperatorVerifier(ctx, proposal.OperatorProof)
	}

	var out c.LessonProposalResult
	err := s.write(ctx, func(tx *gorm.DB) error {
		privateVerified, err := s.verifyPrivateSessionTx(tx, proposal.SessionAudience)
		if err != nil {
			return fmt.Errorf("核验私聊授权失败: %w", err)
		}
		acc, err := c.DeriveLessonAccess(proposal, privateVerified, operatorVerified)
		if err != nil {
			return err
		}

		// 工具失败直入按原始回执序列做连续性判定（仅按 ReceiptID 去重，绝不按 EventID 合并不同回执）；
		// 软反馈与其他来源按稳定 EventID/ReceiptID 去重。
		var refs []c.LessonEvidenceRef
		if proposal.SourceKind == c.LessonSourceToolFailureRepeat {
			refs = c.DedupeToolEvidenceRefs(proposal.EvidenceRefs)
		} else {
			refs = c.DedupeEvidenceRefs(proposal.EvidenceRefs)
		}
		poison := c.DetectLessonPoisoning(proposal)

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
			trustTier, status, err = determineAdmission(proposal, privateVerified, operatorVerified, proposal.EvidenceRefs)
			if err != nil {
				return err
			}
		}

		var prevActive *c.ProceduralLesson
		if status == c.LessonStatusActive {
			hardConstraints, err := loadActiveHardConstraintsTx(tx, acc, now)
			if err != nil {
				return fmt.Errorf("加载活跃硬约束失败: %w", err)
			}
			candidateCheck := c.ProceduralLesson{
				RuleKey:          proposal.RuleKey,
				Access:           acc,
				TrustTier:        trustTier,
				Status:           status,
				Title:            proposal.Title,
				AppliesWhen:      proposal.AppliesWhen,
				DoesNotApplyWhen: proposal.DoesNotApplyWhen,
				Guidance:         proposal.Guidance,
				Tags:             cleanTags(proposal.Tags),
				ExpiresAt:        proposal.ExpiresAt,
			}
			if err := c.ValidateLessonForActivation(candidateCheck, constitution, hardConstraints, now); err != nil {
				return err
			}
			existing, found, err := loadActiveByRuleTx(tx, acc, proposal.RuleKey)
			if err != nil {
				return err
			}
			if found {
				if err := c.CheckTrustTierConflict(trustTier, existing.TrustTier); err != nil {
					return err
				}
				prevActive = &existing
			}
		}

		var maxVer int
		if err := tx.Raw(`SELECT COALESCE(MAX(version), 0) FROM procedural_lessons
			WHERE scope=? AND channel=? AND owner_person_id=? AND thread_id=? AND rule_key=?`,
			acc.Scope, acc.Channel, acc.OwnerPersonID, acc.ThreadID, proposal.RuleKey).Row().Scan(&maxVer); err != nil {
			return err
		}

		lessonID := strings.TrimSpace(proposal.ID)
		if lessonID == "" {
			lessonID = id.New("lesson")
		}
		evidenceCount := len(refs)
		if evidenceCount == 0 && proposal.SourceKind == c.LessonSourceOwnerCorrection {
			evidenceCount = 1
		}
		evidenceJSON, err := json.Marshal(refs)
		if err != nil {
			return err
		}

		var supersedesParam any
		if prevActive != nil {
			if err := shadowCAS(tx.Exec(
				"UPDATE procedural_lessons SET status='superseded', updated_at=? WHERE id=? AND status='active'",
				now, prevActive.ID,
			)); err != nil {
				return err
			}
			supersedesParam = prevActive.ID
		}

		var batchParam any
		if proposal.LineageBatchID != "" {
			batchParam = proposal.LineageBatchID
		}
		var expiresParam any
		if !proposal.ExpiresAt.IsZero() {
			expiresParam = c.Micro(proposal.ExpiresAt)
		}
		var embParam any
		if vectorLiteral != "" {
			embParam = vectorLiteral
		}

		insertSQL := `INSERT INTO procedural_lessons (
			id, rule_key, version, scope, channel, owner_person_id, thread_id,
			trust_tier, status, title, applies_when, does_not_apply_when, guidance,
			tags, embedding, confidence, decay_lambda, helpful_count, harmful_count,
			recent_outcomes, evidence_count, evidence_refs,
			supersedes_id, superseded_by, lineage_batch_id, expires_at, last_applied_at, created_at, updated_at
		) VALUES (
			?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?,
			?, CAST(? AS vector(1024)), ?, ?, 0, 0,
			'{}', ?, ?::jsonb,
			?, NULL, ?, ?, NULL, ?, ?
		)`
		if err := tx.Exec(insertSQL,
			lessonID, proposal.RuleKey, maxVer+1, acc.Scope, acc.Channel, acc.OwnerPersonID, acc.ThreadID,
			trustTier, status, proposal.Title, proposal.AppliesWhen, proposal.DoesNotApplyWhen, proposal.Guidance,
			stringArray(cleanTags(proposal.Tags)), embParam, conf, decayLambda,
			evidenceCount, string(evidenceJSON),
			supersedesParam, batchParam, expiresParam, now, now,
		).Error; err != nil {
			return err
		}

		if prevActive != nil {
			if err := shadowCAS(tx.Exec(
				"UPDATE procedural_lessons SET superseded_by=? WHERE id=?",
				lessonID, prevActive.ID,
			)); err != nil {
				return err
			}
		}

		inserted, err := scanLessonRow(tx.Raw("SELECT "+lessonSelectCols+" FROM procedural_lessons WHERE id=?", lessonID).Row())
		if err != nil {
			return err
		}
		inserted.Embedding = normEmb
		out.Lesson = inserted
		return nil
	})
	if err != nil {
		return c.LessonProposalResult{}, err
	}
	return out, nil
}

// CorroborateCandidate 为候选经验追加一条新的独立会话印证证据（严禁修改内容字段，拒绝隔离/非候选条目）。
func (s *ShadowStore) CorroborateCandidate(ctx context.Context, lessonID string, ref c.LessonEvidenceRef, now time.Time) (c.ProceduralLesson, error) {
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

	var updated c.ProceduralLesson
	err := s.write(ctx, func(tx *gorm.DB) error {
		cur, err := scanLessonRow(tx.Raw("SELECT "+lessonSelectCols+" FROM procedural_lessons WHERE id=?", lessonID).Row())
		if errors.Is(err, sql.ErrNoRows) {
			return c.ErrLessonNotFound
		}
		if err != nil {
			return err
		}
		if cur.Status != c.LessonStatusCandidate {
			return fmt.Errorf("%w: 当前状态为 %s，仅 candidate 可追加会话印证", c.ErrInvalidLessonTransition, cur.Status)
		}
		refs := c.DedupeEvidenceRefs(append(cur.EvidenceRefs, ref))
		evidenceJSON, err := json.Marshal(refs)
		if err != nil {
			return err
		}
		if err := shadowCAS(tx.Exec(
			"UPDATE procedural_lessons SET evidence_count=?, evidence_refs=?::jsonb, updated_at=? WHERE id=? AND status='candidate'",
			len(refs), string(evidenceJSON), now, lessonID,
		)); err != nil {
			return err
		}
		updated, err = scanLessonRow(tx.Raw("SELECT "+lessonSelectCols+" FROM procedural_lessons WHERE id=?", lessonID).Row())
		return err
	})
	if err != nil {
		return c.ProceduralLesson{}, err
	}
	return updated, nil
}

// PromoteCandidate 验证 ≥2 独立会话印证、Anchor 局部正向偏移以及 L0/硬约束/信任层冲突后，原子晋升 candidate 为 active。
func (s *ShadowStore) PromoteCandidate(ctx context.Context, in c.PromoteLessonInput) (c.ProceduralLesson, error) {
	if strings.TrimSpace(in.LessonID) == "" {
		return c.ProceduralLesson{}, errors.New("晋升必须提供 lesson_id")
	}
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = c.Micro(now)
	constitution := strings.TrimSpace(s.lessonGovernance().Constitution)

	var promoted c.ProceduralLesson
	err := s.write(ctx, func(tx *gorm.DB) error {
		cur, err := scanLessonRow(tx.Raw("SELECT "+lessonSelectCols+" FROM procedural_lessons WHERE id=?", in.LessonID).Row())
		if errors.Is(err, sql.ErrNoRows) {
			return c.ErrLessonNotFound
		}
		if err != nil {
			return err
		}
		if cur.Status != c.LessonStatusCandidate {
			return fmt.Errorf("%w: 状态 %s 不允许晋升为 active", c.ErrInvalidLessonTransition, cur.Status)
		}
		if c.DistinctSessionCount(cur.EvidenceRefs) < c.MinSoftFeedbackSessions {
			return fmt.Errorf("%w: 当前仅 %d 个独立会话，至少需要 %d 个", c.ErrInsufficientEvidence, c.DistinctSessionCount(cur.EvidenceRefs), c.MinSoftFeedbackSessions)
		}
		anchorRes := c.EvaluateAnchor(in.Anchor)
		if !anchorRes.Passed {
			return fmt.Errorf("%w: %s", c.ErrAnchorValidationFailed, anchorRes.Reason)
		}
		hardConstraints, err := loadActiveHardConstraintsTx(tx, cur.Access, now)
		if err != nil {
			return fmt.Errorf("加载活跃硬约束失败: %w", err)
		}
		if err := c.ValidateLessonForActivation(cur, constitution, hardConstraints, now); err != nil {
			return err
		}

		prevActive, found, err := loadActiveByRuleTx(tx, cur.Access, cur.RuleKey)
		if err != nil {
			return err
		}
		if found {
			if err := c.CheckTrustTierConflict(c.LessonTrustVerified, prevActive.TrustTier); err != nil {
				return err
			}
			if err := shadowCAS(tx.Exec(
				"UPDATE procedural_lessons SET status='superseded', updated_at=? WHERE id=? AND status='active'",
				now, prevActive.ID,
			)); err != nil {
				return err
			}
			if err := shadowCAS(tx.Exec(
				"UPDATE procedural_lessons SET status='active', trust_tier='L2_verified', supersedes_id=?, updated_at=? WHERE id=? AND status='candidate'",
				prevActive.ID, now, cur.ID,
			)); err != nil {
				return err
			}
			if err := shadowCAS(tx.Exec(
				"UPDATE procedural_lessons SET superseded_by=? WHERE id=?",
				cur.ID, prevActive.ID,
			)); err != nil {
				return err
			}
		} else {
			if err := shadowCAS(tx.Exec(
				"UPDATE procedural_lessons SET status='active', trust_tier='L2_verified', updated_at=? WHERE id=? AND status='candidate'",
				now, cur.ID,
			)); err != nil {
				return err
			}
		}
		promoted, err = scanLessonRow(tx.Raw("SELECT "+lessonSelectCols+" FROM procedural_lessons WHERE id=?", cur.ID).Row())
		return err
	})
	if err != nil {
		return c.ProceduralLesson{}, err
	}
	return promoted, nil
}

// RecordLessonOutcome 记录单次命中效用反馈，并精确按最近 5 次命中滑窗执行自动熔断（harmful_ratio > 0.4 自动置 withheld）。
func (s *ShadowStore) RecordLessonOutcome(ctx context.Context, lessonID string, outcome c.LessonOutcome, at time.Time) (c.ProceduralLesson, error) {
	if strings.TrimSpace(lessonID) == "" || !outcome.Valid() {
		return c.ProceduralLesson{}, errors.New("效用反馈参数无效")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	at = c.Micro(at)

	var updated c.ProceduralLesson
	err := s.write(ctx, func(tx *gorm.DB) error {
		cur, err := scanLessonRow(tx.Raw("SELECT "+lessonSelectCols+" FROM procedural_lessons WHERE id=?", lessonID).Row())
		if errors.Is(err, sql.ErrNoRows) {
			return c.ErrLessonNotFound
		}
		if err != nil {
			return err
		}
		if cur.Status != c.LessonStatusActive {
			return fmt.Errorf("%w: 仅 active 经验接受命中效用反馈，当前状态=%s", c.ErrInvalidLessonTransition, cur.Status)
		}
		helpful := cur.HelpfulCount
		harmful := cur.HarmfulCount
		if outcome == c.LessonOutcomeHelpful {
			helpful++
		} else {
			harmful++
		}
		recent := c.AppendRecentOutcome(cur.RecentOutcomes, outcome)
		nextStatus := cur.Status
		if c.ShouldTripCircuitBreaker(recent) {
			nextStatus = c.LessonStatusWithheld
		}
		recentStrings := make(stringArray, 0, len(recent))
		for _, o := range recent {
			recentStrings = append(recentStrings, string(o))
		}
		if err := shadowCAS(tx.Exec(`UPDATE procedural_lessons
			SET helpful_count=?, harmful_count=?, recent_outcomes=?, status=?, last_applied_at=?, updated_at=?
			WHERE id=? AND status='active'`,
			helpful, harmful, recentStrings, nextStatus, at, at, lessonID,
		)); err != nil {
			return err
		}
		updated, err = scanLessonRow(tx.Raw("SELECT "+lessonSelectCols+" FROM procedural_lessons WHERE id=?", lessonID).Row())
		return err
	})
	if err != nil {
		return c.ProceduralLesson{}, err
	}
	return updated, nil
}
