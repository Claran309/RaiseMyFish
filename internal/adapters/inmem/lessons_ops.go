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
	"RaiseMyFish/internal/core/person"
)

// RollbackLesson 原子回滚单条经验并恢复其前序有效版本。
func (s *ShadowStore) RollbackLesson(ctx context.Context, lessonID string, at time.Time) (c.LessonRollbackResult, error) {
	if strings.TrimSpace(lessonID) == "" {
		return c.LessonRollbackResult{}, errors.New("回滚必须提供 lesson_id")
	}
	return s.rollbackLessons(ctx, func(l c.ProceduralLesson) bool { return l.ID == lessonID }, at)
}

// RollbackBatch 按 lineage_batch_id 原子回滚整批经验并恢复各规则前序有效版本。
func (s *ShadowStore) RollbackBatch(ctx context.Context, batchID string, at time.Time) (c.LessonRollbackResult, error) {
	if strings.TrimSpace(batchID) == "" {
		return c.LessonRollbackResult{}, errors.New("批次回滚必须提供 lineage_batch_id")
	}
	return s.rollbackLessons(ctx, func(l c.ProceduralLesson) bool { return l.LineageBatchID == batchID }, at)
}

func (s *ShadowStore) rollbackLessons(ctx context.Context, match func(c.ProceduralLesson) bool, at time.Time) (c.LessonRollbackResult, error) {
	if err := ctx.Err(); err != nil {
		return c.LessonRollbackResult{}, err
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	at = c.Micro(at)

	s.mu.Lock()
	defer s.mu.Unlock()

	var targets []c.ProceduralLesson
	for _, l := range s.lessons {
		if match(l) {
			targets = append(targets, l)
		}
	}
	if len(targets) == 0 {
		return c.LessonRollbackResult{}, c.ErrLessonNotFound
	}
	targetSet := make(map[string]c.ProceduralLesson, len(targets))
	for _, item := range targets {
		if item.Status != c.LessonStatusRolledBack {
			targetSet[item.ID] = item
		}
	}
	if len(targetSet) == 0 {
		return c.LessonRollbackResult{}, nil
	}

	for _, item := range targetSet {
		if item.SupersededBy == "" {
			continue
		}
		if _, inSet := targetSet[item.SupersededBy]; inSet {
			continue
		}
		child, ok := s.lessons[item.SupersededBy]
		if ok && child.Status != c.LessonStatusRolledBack {
			return c.LessonRollbackResult{}, fmt.Errorf("%w: 版本 %s 已被更新版本 %s 取代，请先回滚最新版本", c.ErrConflict, item.ID, child.ID)
		}
	}

	// 使用临时副本应用变更，确保校验与修改原子生效。
	nextMap := make(map[string]c.ProceduralLesson, len(s.lessons))
	maps.Copy(nextMap, s.lessons)

	rolledBackIDs := make([]string, 0, len(targetSet))
	affected := make(map[lessonPartitionKey][]c.ProceduralLesson)
	for idKey, item := range targetSet {
		cp := item
		cp.Status = c.LessonStatusRolledBack
		cp.UpdatedAt = at
		nextMap[idKey] = cp
		rolledBackIDs = append(rolledBackIDs, idKey)
		pk := lessonPartitionOf(item)
		affected[pk] = append(affected[pk], item)
	}

	constitution := strings.TrimSpace(s.lessonOpts.Constitution)
	var restoredIDs []string
	var skippedRestores []c.SkippedLessonRestore
	for pk, items := range affected {
		hasActive := false
		for _, l := range nextMap {
			if l.Status == c.LessonStatusActive && lessonPartitionOf(l) == pk {
				hasActive = true
				break
			}
		}
		if hasActive {
			continue
		}
		var head *c.ProceduralLesson
		for i := range items {
			it := items[i]
			if it.Status != c.LessonStatusActive && it.Status != c.LessonStatusWithheld {
				continue
			}
			if head == nil || it.Version > head.Version {
				cp := it
				head = &cp
			}
		}
		if head == nil {
			continue
		}
		predID := head.SupersedesID
		for predID != "" {
			pred, ok := nextMap[predID]
			if !ok {
				break
			}
			if pred.Status == c.LessonStatusRolledBack {
				predID = pred.SupersedesID
				continue
			}
			if pred.Status == c.LessonStatusSuperseded {
				hardConstraints := s.activeHardConstraintsLocked(pred.Access, at)
				if valErr := c.ValidateLessonForActivation(pred, constitution, hardConstraints, at); valErr != nil {
					skippedRestores = append(skippedRestores, c.SkippedLessonRestore{
						LessonID: pred.ID,
						Reason:   valErr.Error(),
						Err:      valErr,
					})
					break
				}
				pred.Status = c.LessonStatusActive
				pred.SupersededBy = ""
				pred.UpdatedAt = at
				nextMap[pred.ID] = pred
				restoredIDs = append(restoredIDs, pred.ID)
			}
			break
		}
	}

	s.lessons = nextMap
	slices.Sort(rolledBackIDs)
	slices.Sort(restoredIDs)
	slices.SortFunc(skippedRestores, func(a, b c.SkippedLessonRestore) int {
		return strings.Compare(a.LessonID, b.LessonID)
	})
	return c.LessonRollbackResult{
		RolledBackIDs:   rolledBackIDs,
		RestoredIDs:     restoredIDs,
		SkippedRestores: skippedRestores,
	}, nil
}

// GetLesson 按受众隔离规则读取单条可见程序性经验。
func (s *ShadowStore) GetLesson(ctx context.Context, audience person.Audience, lessonID string) (c.ProceduralLesson, error) {
	if err := ctx.Err(); err != nil {
		return c.ProceduralLesson{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	l, ok := s.lessons[lessonID]
	if !ok || !s.visible(l.Access, audience) {
		return c.ProceduralLesson{}, c.ErrLessonNotFound
	}
	return cloneLesson(l), nil
}

// InspectLesson 供可信治理/审计方读取任意状态的经验记录。
func (s *ShadowStore) InspectLesson(ctx context.Context, lessonID string) (c.ProceduralLesson, error) {
	if err := ctx.Err(); err != nil {
		return c.ProceduralLesson{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	l, ok := s.lessons[lessonID]
	if !ok {
		return c.ProceduralLesson{}, c.ErrLessonNotFound
	}
	return cloneLesson(l), nil
}

// RetrieveLessons 执行受众隔离的小表活跃集精确余弦检索与衰减/效用排序，并在 len(rows) < limit 时触发短返回监控告警。
func (s *ShadowStore) RetrieveLessons(ctx context.Context, audience person.Audience, q c.LessonQuery) (c.LessonRetrievalResult, error) {
	if err := ctx.Err(); err != nil {
		return c.LessonRetrievalResult{}, err
	}
	limit := q.NormalizedLimit()
	now := q.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = c.Micro(now)

	queryEmb, err := c.NormalizeLessonEmbedding(q.Embedding)
	if err != nil {
		return c.LessonRetrievalResult{}, err
	}
	queryText := strings.TrimSpace(q.QueryText)
	hasText := queryText != ""

	var tagFilter map[string]struct{}
	if len(q.Tags) > 0 {
		tagFilter = make(map[string]struct{}, len(q.Tags))
		for _, t := range q.Tags {
			if v := strings.ToLower(strings.TrimSpace(t)); v != "" {
				tagFilter[v] = struct{}{}
			}
		}
	}

	s.mu.RLock()
	var scored []c.RetrievedLesson
	candidatePool := 0
	for _, l := range s.lessons {
		if l.Status != c.LessonStatusActive {
			continue
		}
		if !l.ExpiresAt.IsZero() && !l.ExpiresAt.After(now) {
			continue
		}
		if !s.visible(l.Access, audience) {
			continue
		}
		candidatePool++
		var cosineSim float64
		hasCosine := false
		if len(queryEmb) > 0 && len(l.Embedding) == 1024 {
			cosineSim, hasCosine = c.ExactCosineSimilarity(queryEmb, l.Embedding)
		}
		textScore := 0.0
		if hasText {
			textScore = c.LessonTextScore(queryText, l.SearchText, l.Tags)
		}
		scored = append(scored, c.ScoreLesson(cloneLesson(l), cosineSim, hasCosine, textScore, hasText, now))
	}
	onShortReturn := s.lessonOpts.OnShortReturn
	privateVerified := s.verifyPrivateSessionLocked(audience)
	s.mu.RUnlock()

	// 先在完整可见有效活跃集内按 rule_key 执行严格信任仲裁，再对胜出者执行 tag 过滤与截断。
	scored = c.ArbitrateRetrievedLessons(scored)
	if len(tagFilter) > 0 {
		filtered := make([]c.RetrievedLesson, 0, len(scored))
		for _, item := range scored {
			if inmemLessonHasTag(item.Lesson.Tags, tagFilter) {
				filtered = append(filtered, item)
			}
		}
		scored = filtered
	}
	if len(scored) > limit {
		scored = scored[:limit]
	}

	shortReturn := len(scored) < limit
	if shortReturn && onShortReturn != nil {
		scope := event.ScopePublic
		if audience.Channel.Valid() && strings.TrimSpace(audience.ThreadID) != "" {
			scope = event.ScopeRoom
		}
		if privateVerified {
			if audience.PersonID == person.OwnerID {
				scope = event.ScopeSystem
			} else {
				scope = event.ScopeUserPrivate
			}
		}
		onShortReturn(c.LessonShortReturnEvent{
			Scope:         scope,
			Channel:       audience.Channel,
			ThreadID:      strings.TrimSpace(audience.ThreadID),
			Requested:     limit,
			Returned:      len(scored),
			CandidatePool: candidatePool,
			At:            now,
		})
	}
	return c.LessonRetrievalResult{
		Lessons:       scored,
		Requested:     limit,
		CandidatePool: candidatePool,
		ShortReturn:   shortReturn,
	}, nil
}

func inmemLessonHasTag(lessonTags []string, want map[string]struct{}) bool {
	for _, t := range lessonTags {
		if _, ok := want[strings.ToLower(strings.TrimSpace(t))]; ok {
			return true
		}
	}
	return false
}
