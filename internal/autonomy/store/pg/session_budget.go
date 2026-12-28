package pg

import (
	"gorm.io/gorm"
	"time"
)

// 调用方已取得角色事务锁。日期归属由数据库时钟决定，配置只能收紧上限。
func reserveSessionSlot(tx *gorm.DB, owner, world string, now time.Time, p CreateSessionParams) error {
	day := resolveBucketDate(time.Time{}, now)
	if !p.BucketDate.IsZero() && !resolveBucketDate(p.BucketDate, now).Equal(day) {
		return ErrInvalidArgument
	}
	var active bool
	if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM autonomous_sessions WHERE owner_person_id=? AND world_id=? AND status IN ('queued','leased_running','preempting','paused_handoff'))", owner, world).Row().Scan(&active); err != nil {
		return err
	}
	if active {
		return ErrActiveSessionExists
	}
	if h := now.In(shanghaiTZ).Hour(); h >= 1 && h < 8 {
		return ErrBudgetExceeded
	}
	capSessions := p.MaxDailySessions
	if capSessions <= 0 || capSessions > 5 {
		capSessions = 5
	}
	var limited bool
	if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM autonomous_budget_buckets WHERE owner_person_id=? AND
 ((bucket_date=?::date AND sessions_started>=?) OR last_session_at>?))`, owner, bucketDateLiteral(day), capSessions, now.Add(-max(p.MinSessionInterval, 90*time.Minute))).Row().Scan(&limited); err != nil {
		return err
	}
	if limited {
		return ErrBudgetExceeded
	}
	return tx.Exec(`INSERT INTO autonomous_budget_buckets(owner_person_id,bucket_date,sessions_started,last_session_at)
 VALUES(?,?::date,1,?) ON CONFLICT(owner_person_id,bucket_date) DO UPDATE
 SET sessions_started=autonomous_budget_buckets.sessions_started+1,last_session_at=excluded.last_session_at,updated_at=excluded.last_session_at`, owner, bucketDateLiteral(day), now).Error
}

// 所有时长增量在角色事务锁内按实际发生时间记入日桶。跨日只展开相邻两桶的事件。
func chargeActiveTime(tx *gorm.DB, s Session, now time.Time, delta int64) error {
	if delta == 0 {
		return nil
	}
	if delta < 0 || delta > s.ActiveMSBudgetLimit-s.ActiveElapsedMS {
		return ErrBudgetExceeded
	}
	if s.Status != SessionStatusLeasedRunning && s.Status != SessionStatusPreempting {
		return ErrInvalidTransition
	}
	day := bucketDateLiteral(resolveBucketDate(time.Time{}, now))
	var used int64
	if err := tx.Raw(`SELECT coalesce(sum(e.ms),0) FROM autonomous_budget_buckets b,
 LATERAL jsonb_to_recordset(b.active_events) AS e(at_us bigint,ms bigint)
 WHERE owner_person_id=? AND bucket_date BETWEEN ?::date-1 AND ?::date AND e.at_us>?`,
		s.OwnerPersonID, day, day, now.Add(-24*time.Hour).UnixMicro()).Row().Scan(&used); err != nil {
		return err
	}
	if delta > 900000-used {
		return ErrBudgetExceeded
	}
	return tx.Exec(`INSERT INTO autonomous_budget_buckets(owner_person_id,bucket_date,active_ms_committed,active_events,updated_at)
 VALUES(?,?::date,?,jsonb_build_array(jsonb_build_object('at_us',?::bigint,'ms',?::bigint)),?)
 ON CONFLICT(owner_person_id,bucket_date) DO UPDATE SET
 active_ms_committed=autonomous_budget_buckets.active_ms_committed+excluded.active_ms_committed,
 active_events=autonomous_budget_buckets.active_events||excluded.active_events,updated_at=excluded.updated_at`, s.OwnerPersonID, day, delta, now.UnixMicro(), delta, now).Error
}
