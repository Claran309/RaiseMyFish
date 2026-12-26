package postgres

import (
	"context"
	"time"

	"RaiseMyFish/internal/core/silence"
	"gorm.io/gorm"
)

func (s *ShadowStore) Load(ctx context.Context, k silence.Room) (silence.Budget, error) {
	var b silence.Budget
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		return tx.Raw("SELECT * FROM room_cooldown_state WHERE channel=? AND thread_id=?", k.Channel, k.Thread).Scan(&b).Error
	})
	return b, err
}

// 条件在冲突行锁内重算；未取得预算时不前移补充时间。
func (s *ShadowStore) Reserve(ctx context.Context, k silence.Room, now time.Time, seq, peer int64) (silence.Budget, bool, error) {
	var b silence.Budget
	var ok bool
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		r := tx.Raw(`INSERT INTO room_cooldown_state AS c(channel,thread_id,tokens,last_spoke,updated_at,consecutive_self,room_seq)
 VALUES(?,?,?,?,?,1,?) ON CONFLICT(channel,thread_id) DO UPDATE SET
 tokens=least(?,c.tokens+extract(epoch FROM excluded.updated_at-c.updated_at)/?)-1,
 updated_at=excluded.updated_at,last_spoke=excluded.updated_at,
 consecutive_self=CASE WHEN ?>c.room_seq THEN 1 ELSE c.consecutive_self+1 END,
 room_seq=excluded.room_seq
 WHERE (c.cooldown_until IS NULL OR c.cooldown_until<=excluded.updated_at)
 AND (c.last_spoke IS NULL OR c.last_spoke+? * interval '1 second'<=excluded.updated_at)
 AND (c.consecutive_self<? OR ?>c.room_seq)
 AND c.room_seq<=excluded.room_seq
 AND c.tokens+extract(epoch FROM excluded.updated_at-c.updated_at)/?>=1
 RETURNING *`, k.Channel, k.Thread, silence.Capacity-1, now, now, seq, silence.Capacity, silence.Refill.Seconds(), peer,
			silence.Gap.Seconds(), silence.TurnLimit, peer, silence.Refill.Seconds()).Scan(&b)
		ok = r.RowsAffected == 1
		return r.Error
	})
	return b, ok, err
}

// RecordDirect 记录公屏显式 @她/直接点名发言，放宽普通冷却、房间令牌桶与连发限制，
// 仅推进最新发言时间与水位供后续公屏泛聊感知，且保留既有普通冷却退避状态。
func (s *ShadowStore) RecordDirect(ctx context.Context, k silence.Room, now time.Time, seq, peer int64) (silence.Budget, error) {
	var b silence.Budget
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		return tx.Raw(`INSERT INTO room_cooldown_state AS c(channel,thread_id,tokens,last_spoke,updated_at,consecutive_self,room_seq)
 VALUES(?,?,?,?,?,1,?) ON CONFLICT(channel,thread_id) DO UPDATE SET
 tokens=least(?,c.tokens+extract(epoch FROM greatest(excluded.updated_at,c.updated_at)-c.updated_at)/?),
 updated_at=greatest(c.updated_at,excluded.updated_at),
 last_spoke=CASE WHEN c.last_spoke IS NULL OR excluded.last_spoke>c.last_spoke THEN excluded.last_spoke ELSE c.last_spoke END,
 consecutive_self=CASE WHEN ?>c.room_seq THEN 1 ELSE c.consecutive_self+1 END,
 room_seq=greatest(c.room_seq,excluded.room_seq)
 RETURNING *`, k.Channel, k.Thread, silence.Capacity, now, now, seq, silence.Capacity, silence.Refill.Seconds(), peer).Scan(&b).Error
	})
	return b, err
}

func (s *ShadowStore) Feedback(ctx context.Context, k silence.Room, now time.Time, miss bool) (silence.Budget, error) {
	var b silence.Budget
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		return tx.Raw(`INSERT INTO room_cooldown_state AS c(channel,thread_id,tokens,updated_at,consecutive_misses,cooldown_until)
 VALUES(?,?,?,?,CASE WHEN ? THEN 1 ELSE 0 END,CASE WHEN ? THEN ?::timestamptz END)
 ON CONFLICT(channel,thread_id) DO UPDATE SET
 consecutive_misses=CASE WHEN ? THEN least(32,c.consecutive_misses+1) ELSE 0 END,
 cooldown_until=CASE WHEN ? THEN greatest(c.cooldown_until,excluded.updated_at+
 least(1800,? * power(2,least(c.consecutive_misses,8))) * interval '1 second') END,
 consecutive_self=CASE WHEN ? THEN c.consecutive_self ELSE 0 END RETURNING *`,
			k.Channel, k.Thread, silence.Capacity, now, miss, miss, now.Add(silence.Backoff(0)), miss, miss, silence.Gap.Seconds(), miss).Scan(&b).Error
	})
	return b, err
}
