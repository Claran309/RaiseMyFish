package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

type lessonPartitionKey struct {
	Scope         event.Scope
	Channel       event.Channel
	OwnerPersonID string
	ThreadID      string
	RuleKey       string
}

func partitionKeyOf(l c.ProceduralLesson) lessonPartitionKey {
	return lessonPartitionKey{
		Scope:         l.Access.Scope,
		Channel:       l.Access.Channel,
		OwnerPersonID: l.Access.OwnerPersonID,
		ThreadID:      l.Access.ThreadID,
		RuleKey:       l.RuleKey,
	}
}

// RollbackLesson 在单个原子事务内回滚指定 ID 的程序性经验并恢复其前序有效版本。
func (s *ShadowStore) RollbackLesson(ctx context.Context, lessonID string, at time.Time) (c.LessonRollbackResult, error) {
	if strings.TrimSpace(lessonID) == "" {
		return c.LessonRollbackResult{}, errors.New("回滚必须提供 lesson_id")
	}
	return s.rollbackLessons(ctx, "WHERE id = ?", []any{lessonID}, at)
}

// RollbackBatch 在单个原子事务内按 lineage_batch_id 一键回滚整批经验并恢复各规则前序有效版本。
func (s *ShadowStore) RollbackBatch(ctx context.Context, batchID string, at time.Time) (c.LessonRollbackResult, error) {
	if strings.TrimSpace(batchID) == "" {
		return c.LessonRollbackResult{}, errors.New("批次回滚必须提供 lineage_batch_id")
	}
	return s.rollbackLessons(ctx, "WHERE lineage_batch_id = ?", []any{batchID}, at)
}

func (s *ShadowStore) rollbackLessons(ctx context.Context, whereSQL string, whereArgs []any, at time.Time) (c.LessonRollbackResult, error) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	at = c.Micro(at)

	var res c.LessonRollbackResult
	err := s.write(ctx, func(tx *gorm.DB) error {
		targets, err := queryLessonRowsTx(tx, "SELECT "+lessonSelectCols+" FROM procedural_lessons "+whereSQL+" ORDER BY version DESC, id ASC", whereArgs...)
		if err != nil {
			return err
		}
		if len(targets) == 0 {
			return c.ErrLessonNotFound
		}

		targetSet := make(map[string]c.ProceduralLesson, len(targets))
		for _, item := range targets {
			if item.Status != c.LessonStatusRolledBack {
				targetSet[item.ID] = item
			}
		}
		if len(targetSet) == 0 {
			return nil
		}

		// 校验不存在位于回滚集合之外且尚未回滚的后续版本，防止孤立版本链。
		for _, item := range targetSet {
			if item.SupersededBy == "" {
				continue
			}
			if _, inSet := targetSet[item.SupersededBy]; inSet {
				continue
			}
			child, err := scanLessonRow(tx.Raw("SELECT "+lessonSelectCols+" FROM procedural_lessons WHERE id=?", item.SupersededBy).Row())
			if err != nil {
				return err
			}
			if child.Status != c.LessonStatusRolledBack {
				return fmt.Errorf("%w: 版本 %s 已被更新版本 %s 取代，请先回滚最新版本", c.ErrConflict, item.ID, child.ID)
			}
		}

		// 1. 先将全部目标置为 rolled_back（不删除行，完整保留外键与血缘审计）。
		rolledBackIDs := make([]string, 0, len(targetSet))
		affected := make(map[lessonPartitionKey][]c.ProceduralLesson)
		for _, item := range targetSet {
			if err := shadowCAS(tx.Exec(
				"UPDATE procedural_lessons SET status='rolled_back', updated_at=? WHERE id=? AND status<>'rolled_back'",
				at, item.ID,
			)); err != nil {
				return err
			}
			rolledBackIDs = append(rolledBackIDs, item.ID)
			pk := partitionKeyOf(item)
			affected[pk] = append(affected[pk], item)
		}

		// 2. 对每个受影响规则分区，若原活跃/熔断头部被回滚且分区内无其他 active，则沿 supersedes_id 查找最近未回滚的前序版本，
		//    并在恢复为 active 前强制重检当前 L0 宪法、当前 hard_constraint、有效期与反例边界。
		constitution := strings.TrimSpace(s.lessonGovernance().Constitution)
		var restoredIDs []string
		var skippedRestores []c.SkippedLessonRestore
		for pk, items := range affected {
			_, hasActive, err := loadActiveByRuleTx(tx, p.Access{
				Scope: pk.Scope, Channel: pk.Channel, OwnerPersonID: pk.OwnerPersonID, ThreadID: pk.ThreadID,
			}, pk.RuleKey)
			if err != nil {
				return err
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
				pred, err := scanLessonRow(tx.Raw("SELECT "+lessonSelectCols+" FROM procedural_lessons WHERE id=?", predID).Row())
				if errors.Is(err, sql.ErrNoRows) {
					break
				}
				if err != nil {
					return err
				}
				if pred.Status == c.LessonStatusRolledBack {
					predID = pred.SupersedesID
					continue
				}
				if pred.Status == c.LessonStatusSuperseded {
					hardConstraints, hcErr := loadActiveHardConstraintsTx(tx, pred.Access, at)
					if hcErr != nil {
						return fmt.Errorf("回滚恢复加载活跃硬约束失败: %w", hcErr)
					}
					if valErr := c.ValidateLessonForActivation(pred, constitution, hardConstraints, at); valErr != nil {
						skippedRestores = append(skippedRestores, c.SkippedLessonRestore{
							LessonID: pred.ID,
							Reason:   valErr.Error(),
							Err:      valErr,
						})
						break
					}
					if err := shadowCAS(tx.Exec(
						"UPDATE procedural_lessons SET status='active', superseded_by=NULL, updated_at=? WHERE id=? AND status='superseded'",
						at, pred.ID,
					)); err != nil {
						return err
					}
					restoredIDs = append(restoredIDs, pred.ID)
				}
				break
			}
		}

		slices.Sort(rolledBackIDs)
		slices.Sort(restoredIDs)
		slices.SortFunc(skippedRestores, func(a, b c.SkippedLessonRestore) int {
			return strings.Compare(a.LessonID, b.LessonID)
		})
		res = c.LessonRollbackResult{
			RolledBackIDs:   rolledBackIDs,
			RestoredIDs:     restoredIDs,
			SkippedRestores: skippedRestores,
		}
		return nil
	})
	if err != nil {
		return c.LessonRollbackResult{}, err
	}
	return res, nil
}
