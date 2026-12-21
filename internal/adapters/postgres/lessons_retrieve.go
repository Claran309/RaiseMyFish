package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

func determineAdmission(proposal c.LessonProposal, privateVerified, operatorVerified bool, refs []c.LessonEvidenceRef) (c.LessonTrustTier, c.LessonStatus, error) {
	switch proposal.SourceKind {
	case c.LessonSourceOwnerCorrection:
		aud := proposal.SessionAudience
		isOwner := aud.PersonID == p.OwnerID && ((aud.PrivateSession() && aud.AllowPrivateChannel && privateVerified) || (aud.Channel == event.ChannelOperator && operatorVerified))
		if !isOwner {
			return "", "", fmt.Errorf("%w: owner_correction 仅限已验证主人私聊或经服务端认证的控制面调用", c.ErrUnauthorizedSource)
		}
		return c.LessonTrustOwner, c.LessonStatusActive, nil
	case c.LessonSourceToolFailureRepeat:
		if c.HasRepeatedToolFailure(refs) {
			return c.LessonTrustVerified, c.LessonStatusActive, nil
		}
		return c.LessonTrustCandidate, c.LessonStatusCandidate, nil
	case c.LessonSourceSoftFeedback, c.LessonSourcePublicDanmaku:
		return c.LessonTrustCandidate, c.LessonStatusCandidate, nil
	default:
		return "", "", fmt.Errorf("不支持的经验来源类型: %q", proposal.SourceKind)
	}
}

func cleanTags(tags []string) []string {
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

func loadActiveByRuleTx(tx *gorm.DB, acc p.Access, ruleKey string) (c.ProceduralLesson, bool, error) {
	row := tx.Raw(
		"SELECT "+lessonSelectCols+` FROM procedural_lessons
		WHERE scope=? AND channel=? AND owner_person_id=? AND thread_id=? AND rule_key=? AND status='active'`,
		acc.Scope, acc.Channel, acc.OwnerPersonID, acc.ThreadID, ruleKey,
	).Row()
	l, err := scanLessonRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return c.ProceduralLesson{}, false, nil
	}
	if err != nil {
		return c.ProceduralLesson{}, false, err
	}
	return l, true, nil
}

func queryLessonRowsTx(tx *gorm.DB, query string, args ...any) ([]c.ProceduralLesson, error) {
	rows, err := tx.Raw(query, args...).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []c.ProceduralLesson
	for rows.Next() {
		l, err := scanLessonRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// GetLesson 在 companion_app + FORCE RLS 只读事务下按 ID 查询单条受众可见经验。
func (s *ShadowStore) GetLesson(ctx context.Context, audience p.Audience, lessonID string) (c.ProceduralLesson, error) {
	var out c.ProceduralLesson
	err := s.WithScopedTx(ctx, audience, func(tx *gorm.DB) error {
		var err error
		out, err = scanLessonRow(tx.Raw("SELECT "+lessonSelectCols+" FROM procedural_lessons WHERE id=?", lessonID).Row())
		if errors.Is(err, sql.ErrNoRows) {
			return c.ErrLessonNotFound
		}
		return err
	})
	if err != nil {
		return c.ProceduralLesson{}, err
	}
	return out, nil
}

// InspectLesson 仅供可信治理/审计方在受控 system_context 下读取任意状态（含 quarantined/candidate/rolled_back）的经验记录。
func (s *ShadowStore) InspectLesson(ctx context.Context, lessonID string) (c.ProceduralLesson, error) {
	var out c.ProceduralLesson
	err := s.withSystemTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}, func(tx *gorm.DB) error {
		var err error
		out, err = scanLessonRow(tx.Raw("SELECT "+lessonSelectCols+" FROM procedural_lessons WHERE id=?", lessonID).Row())
		if errors.Is(err, sql.ErrNoRows) {
			return c.ErrLessonNotFound
		}
		return err
	})
	if err != nil {
		return c.ProceduralLesson{}, err
	}
	return out, nil
}

// RetrieveLessons 在 companion_app + FORCE RLS 下走 idx_lessons_active_lookup 执行小表精确余弦检索与衰减/效用排序，
// 100% 召回活跃集，规避 HNSW + FORCE RLS 短返回问题，并在 len(rows) < limit 时触发短返回监控回调。
func (s *ShadowStore) RetrieveLessons(ctx context.Context, audience p.Audience, q c.LessonQuery) (c.LessonRetrievalResult, error) {
	limit := q.NormalizedLimit()
	now := q.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = c.Micro(now)

	var vectorLiteral string
	if len(q.Embedding) > 0 {
		normEmb, err := c.NormalizeLessonEmbedding(q.Embedding)
		if err != nil {
			return c.LessonRetrievalResult{}, err
		}
		vectorLiteral, err = shadowVector(normEmb)
		if err != nil {
			return c.LessonRetrievalResult{}, fmt.Errorf("%w: %w", c.ErrInvalidEmbedding, err)
		}
	}

	var scored []c.RetrievedLesson
	var candidatePool int
	var resolvedScope ScopedContext

	err := s.withScopedTx(ctx, audience, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}, func(tx *gorm.DB, sc ScopedContext) error {
		resolvedScope = sc
		var sb strings.Builder
		args := make([]any, 0, 16)

		sb.WriteString("SELECT ")
		sb.WriteString(lessonSelectCols)
		if vectorLiteral != "" {
			sb.WriteString(`, CASE WHEN embedding IS NOT NULL AND vector_norm(embedding) > 0 THEN (embedding <=> ?::vector)::double precision ELSE NULL END AS cosine_dist`)
			args = append(args, vectorLiteral)
		} else {
			sb.WriteString(`, NULL::double precision AS cosine_dist`)
		}
		sb.WriteString(` FROM procedural_lessons WHERE status = 'active' AND (expires_at IS NULL OR expires_at > ?) AND (`)
		args = append(args, now)

		// 显式按 idx_lessons_active_lookup (scope, owner_person_id, thread_id, status) 下推受众分支，与 FORCE RLS 构成双层防线。
		clauses := []string{"(scope = 'public' AND owner_person_id = '' AND thread_id = '')"}
		if sc.Channel.Valid() && sc.ThreadID != "" {
			clauses = append(clauses, "(scope = 'room' AND owner_person_id = '' AND thread_id = ? AND channel = ?)")
			args = append(args, sc.ThreadID, sc.Channel)
		}
		if sc.PrivateVerified && sc.PersonID != "" {
			clauses = append(clauses, "(scope = 'user_private' AND owner_person_id = ? AND thread_id = '')")
			args = append(args, sc.PersonID)
			if sc.Scope == event.ScopeSystem && sc.PersonID == p.OwnerID {
				clauses = append(clauses, "(scope = 'system' AND owner_person_id = 'person:owner' AND thread_id = '')")
			}
		}
		sb.WriteString(strings.Join(clauses, " OR "))
		sb.WriteString(")")

		rows, err := tx.Raw(sb.String(), args...).Rows()
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()

		queryText := strings.TrimSpace(q.QueryText)
		hasText := queryText != ""

		for rows.Next() {
			var l c.ProceduralLesson
			var tags stringArray
			var outcomesRaw stringArray
			var evidenceJSON []byte
			var expiresAt, lastAppliedAt sql.NullTime
			var cosineDist sql.NullFloat64
			if err := rows.Scan(
				&l.ID, &l.RuleKey, &l.Version, &l.Access.Scope, &l.Access.Channel, &l.Access.OwnerPersonID, &l.Access.ThreadID,
				&l.TrustTier, &l.Status, &l.Title, &l.AppliesWhen, &l.DoesNotApplyWhen, &l.Guidance,
				&tags, &l.SearchText, &l.Confidence, &l.DecayLambda, &l.HelpfulCount, &l.HarmfulCount,
				&outcomesRaw, &l.EvidenceCount, &evidenceJSON,
				&l.SupersedesID, &l.SupersededBy, &l.LineageBatchID,
				&expiresAt, &lastAppliedAt, &l.CreatedAt, &l.UpdatedAt,
				&cosineDist,
			); err != nil {
				return err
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
					return fmt.Errorf("解析 evidence_refs 失败: %w", err)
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
			candidatePool++

			var cosineSim float64
			hasCosine := false
			if vectorLiteral != "" && cosineDist.Valid && !math.IsNaN(cosineDist.Float64) && !math.IsInf(cosineDist.Float64, 0) &&
				cosineDist.Float64 >= 0 && cosineDist.Float64 <= 2 {
				cosineSim = 1.0 - cosineDist.Float64/2.0
				if cosineSim < 0 {
					cosineSim = 0
				}
				if cosineSim > 1 {
					cosineSim = 1
				}
				hasCosine = true
			}
			textScore := 0.0
			if hasText {
				textScore = c.LessonTextScore(queryText, l.SearchText, l.Tags)
			}
			scored = append(scored, c.ScoreLesson(l, cosineSim, hasCosine, textScore, hasText, now))
		}
		return rows.Err()
	})
	if err != nil {
		return c.LessonRetrievalResult{}, err
	}

	// 先在完整可见有效活跃集内按 rule_key 执行严格信任仲裁（L1_owner > L2_verified > L3_candidate），
	// 再对胜出者集合执行 q.Tags 过滤与 Limit 截断，杜绝用低信任教训的 tag 绕过高信任压制。
	scored = c.ArbitrateRetrievedLessons(scored)
	if tagFilter := cleanLowerTagSet(q.Tags); len(tagFilter) > 0 {
		filtered := make([]c.RetrievedLesson, 0, len(scored))
		for _, item := range scored {
			if lessonHasAnyTag(item.Lesson.Tags, tagFilter) {
				filtered = append(filtered, item)
			}
		}
		scored = filtered
	}
	if len(scored) > limit {
		scored = scored[:limit]
	}

	shortReturn := len(scored) < limit
	if shortReturn {
		if cb := s.lessonGovernance().OnShortReturn; cb != nil {
			cb(c.LessonShortReturnEvent{
				Scope:         resolvedScope.Scope,
				Channel:       resolvedScope.Channel,
				ThreadID:      resolvedScope.ThreadID,
				Requested:     limit,
				Returned:      len(scored),
				CandidatePool: candidatePool,
				At:            now,
			})
		}
	}
	return c.LessonRetrievalResult{
		Lessons:       scored,
		Requested:     limit,
		CandidatePool: candidatePool,
		ShortReturn:   shortReturn,
	}, nil
}

func cleanLowerTagSet(tags []string) map[string]struct{} {
	if len(tags) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(tags))
	for _, t := range tags {
		if v := strings.ToLower(strings.TrimSpace(t)); v != "" {
			out[v] = struct{}{}
		}
	}
	return out
}

func lessonHasAnyTag(lessonTags []string, want map[string]struct{}) bool {
	for _, t := range lessonTags {
		if _, ok := want[strings.ToLower(strings.TrimSpace(t))]; ok {
			return true
		}
	}
	return false
}
