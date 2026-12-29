package inmem

import (
	"context"
	"sync"
	"time"

	"RaiseMyFish/internal/core/silence"
)

type Cooldowns struct {
	mu    sync.Mutex
	rooms map[silence.Room]silence.Budget
}

func NewCooldowns() *Cooldowns { return &Cooldowns{rooms: make(map[silence.Room]silence.Budget)} }

func (s *Cooldowns) Load(ctx context.Context, k silence.Room) (silence.Budget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rooms[k], ctx.Err()
}

func (s *Cooldowns) Reserve(ctx context.Context, k silence.Room, now time.Time, seq, peer int64) (silence.Budget, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.rooms[k]
	if ctx.Err() != nil || seq < b.RoomSeq || b.Check(now, peer) != "" {
		return silence.Budget{}, false, ctx.Err()
	}
	b = b.Spend(now, seq, peer)
	s.save(k, b, now)
	return b, true, nil
}

// RecordDirect 记录公屏显式 @她/直接点名发言对房间时间与水位的影响，放宽普通冷却与房间令牌桶。
func (s *Cooldowns) RecordDirect(ctx context.Context, k silence.Room, now time.Time, seq, peer int64) (silence.Budget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return silence.Budget{}, ctx.Err()
	}
	b := s.rooms[k]
	b = b.SpendDirect(now, seq, peer)
	s.save(k, b, now)
	return b, nil
}

func (s *Cooldowns) Feedback(ctx context.Context, k silence.Room, now time.Time, miss bool) (silence.Budget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return silence.Budget{}, ctx.Err()
	}
	b := s.rooms[k]
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = now
		b.Tokens = silence.Capacity
	}
	if miss {
		until := now.Add(silence.Backoff(b.ConsecutiveMisses))
		if until.After(b.CooldownUntil) {
			b.CooldownUntil = until
		}
		b.ConsecutiveMisses = min(32, b.ConsecutiveMisses+1)
	} else {
		b.ConsecutiveSelf, b.ConsecutiveMisses = 0, 0
		b.CooldownUntil = time.Time{}
	}
	s.save(k, b, now)
	return b, nil
}

// 内存后端没有数据库定期回收，写入时同步限制房间预算。调用方持有互斥锁。
func (s *Cooldowns) save(key silence.Room, b silence.Budget, now time.Time) {
	var oldest silence.Room
	var first time.Time
	for k, v := range s.rooms {
		if now.Sub(v.UpdatedAt) >= time.Hour && !now.Before(v.CooldownUntil) {
			delete(s.rooms, k)
			continue
		}
		if first.IsZero() || v.UpdatedAt.Before(first) || v.UpdatedAt.Equal(first) && (k.Channel < oldest.Channel || k.Channel == oldest.Channel && k.Thread < oldest.Thread) {
			first, oldest = v.UpdatedAt, k
		}
	}
	if _, ok := s.rooms[key]; !ok && len(s.rooms) >= 1024 {
		delete(s.rooms, oldest)
	}
	s.rooms[key] = b
}
