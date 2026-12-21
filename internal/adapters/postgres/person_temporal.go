package postgres

import (
	p "RaiseMyFish/internal/core/person"
	"gorm.io/gorm"
)

// 影子写锁覆盖冲突检测和重指。先移出排他索引，再更新主体，避免瞬时重叠。
func reassignTemporal(tx *gorm.DB, v p.ChannelIdentity, moved bool) error {
	args := map[string]any{"ch": v.Channel, "uid": v.ExternalUserID, "pid": v.PersonID, "ver": v.Version, "moved": moved}
	const own = "(x.original_channel,x.external_user_id)=(@ch,@uid)"
	const mixed = `((` + own + ` AND ((x.scope='system' AND @pid <> 'person:owner')
 OR (x.scope='user_private' AND x.owner_person_id<>x.person_id))) OR EXISTS (SELECT 1 FROM cog_experience d WHERE d.id=x.source_experience_id
 AND (d.original_channel,d.external_user_id)<>(x.original_channel,x.external_user_id)
 AND (` + own + ` OR (d.original_channel,d.external_user_id)=(@ch,@uid))))`
	const target = "CASE WHEN x.scope='system' THEN 'person:owner' ELSE @pid END"
	if err := tx.Exec(`UPDATE cog_state_edge x SET status='superseded',superseded_at=clock_timestamp(),
 disputed_with=NULL,superseded_reason='unmerge_isolation'
 WHERE x.status IN ('active','proposed','disputed') AND (`+mixed+` OR (@moved AND (
 EXISTS (SELECT 1 FROM cog_state_edge y WHERE y.id=x.disputed_with AND
 ((`+own+`) <> ((y.original_channel,y.external_user_id)=(@ch,@uid))))
 OR (`+own+` AND x.status='active' AND x.cardinality_mode='exclusive' AND EXISTS(
 SELECT 1 FROM cog_state_edge y WHERE y.person_id=`+target+` AND y.slot_key=x.slot_key
 AND y.status='active' AND y.cardinality_mode='exclusive' AND y.valid_range && x.valid_range
 AND y.id<>x.id)))))`, args).Error; err != nil {
		return err
	}
	if err := tx.Exec(`UPDATE cog_commitment x SET status=CASE WHEN status='active' THEN 'superseded' ELSE 'cancelled' END,
 superseded_reason='unmerge_isolation',lease_locked_until=NULL WHERE status IN ('active','proposed') AND `+mixed, args).Error; err != nil {
		return err
	}
	const fields = ` SET person_id=` + target + `,binding_version=@ver,
 owner_person_id=CASE scope WHEN 'system' THEN 'person:owner' WHEN 'user_private' THEN @pid ELSE owner_person_id END`
	if err := tx.Exec("UPDATE cog_state_edge x"+fields+" WHERE "+own, args).Error; err != nil {
		return err
	}
	return tx.Exec("UPDATE cog_commitment x"+fields+",lease_locked_until=NULL WHERE "+own, args).Error
}
