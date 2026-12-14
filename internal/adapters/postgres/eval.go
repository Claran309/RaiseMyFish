package postgres

import (
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/person"
	"context"
	"database/sql"
	"gorm.io/gorm"
)

func (s *ShadowStore) EvalSample(ctx context.Context, u person.Audience, a person.Access, through int64) (c.EvalSample, error) {
	var out c.EvalSample
	if !person.Visible(a, u) {
		return out, c.ErrRejected
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		args := []any{a.Scope, a.OwnerPersonID, a.ThreadID, a.Channel}
		const guard = "SELECT coalesce((SELECT safe_seq FROM cog_shadow_watermark),0)=? AND NOT EXISTS(SELECT 1 FROM cog_experience WHERE source_seq>? AND " + partitionFilter + ")"
		var ok bool
		if err := tx.Raw(guard, append([]any{through, through}, args...)...).Row().Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return c.ErrConflict
		}
		const ids = "SELECT id FROM cog_experience d WHERE " + partitionFilter + visibleShadow
		var keys []string
		args = append(args, audienceArgs(u)...)
		if err := tx.Raw(ids, args...).Scan(&keys).Error; err != nil {
			return err
		}
		for _, key := range keys {
			e, err := scanExperience(tx.Raw(experienceByID, key).Row())
			if err != nil {
				return err
			}
			out.Raw = append(out.Raw, e)
		}
		const history = "SELECT id,true AS is_unit FROM cog_unit d WHERE " + partitionFilter + visibleShadow + currentUnit + " UNION ALL SELECT id,false FROM cog_episode d WHERE " + partitionFilter + visibleShadow
		var views []c.Target
		if err := tx.Raw(history, append(args, args...)...).Scan(&views).Error; err != nil {
			return err
		}
		for _, k := range views {
			v, err := loadView(tx, k, nil, false)
			if err != nil {
				return err
			}
			out.Derived = append(out.Derived, v.CognitionUnit)
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return c.EvalSample{}, err
	}
	return out, nil
}
