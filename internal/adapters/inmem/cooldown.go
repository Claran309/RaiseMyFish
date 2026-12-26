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
	s.rooms[k] = b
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
	s.rooms[k] = b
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
	s.rooms[k] = b
	return b, nil
}
