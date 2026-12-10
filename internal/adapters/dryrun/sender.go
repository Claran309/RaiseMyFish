// Package dryrun 提供只记账、不触达平台的发送器；用于场景回放与压测。
package dryrun

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/core/action"
)

// Sender 实现 action.Sender，幂等且并发安全。
type Sender struct {
	mu         sync.Mutex
	sent       map[string]action.Receipt
	now        func() time.Time
	attempts   int64
	duplicates int64
	delay      time.Duration
	failNext   error
}

// New 构造 dry-run 发送器。
func New() *Sender {
	return NewWithClock(time.Now)
}

// NewWithClock 允许离线回放使用与调度器相同的时间源。
func NewWithClock(now func() time.Time) *Sender {
	return &Sender{sent: map[string]action.Receipt{}, now: now}
}

// SetDelay 模拟平台延迟。
func (s *Sender) SetDelay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delay = d
}

// FailNext 注入下一次发送失败。
func (s *Sender) FailNext(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failNext = err
}

// Send 返回稳定回执；同一动作重复发送只返回同一回执。
func (s *Sender) Send(ctx context.Context, act action.Action) (action.Receipt, error) {
	if s == nil {
		return action.Receipt{}, errors.New("dry-run 发送器未初始化")
	}
	if err := ctx.Err(); err != nil {
		return action.Receipt{}, err
	}
	s.mu.Lock()
	delay := s.delay
	s.mu.Unlock()
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return action.Receipt{}, ctx.Err()
		case <-timer.C:
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	atomic.AddInt64(&s.attempts, 1)
	if s.failNext != nil {
		err := s.failNext
		s.failNext = nil
		return action.Receipt{}, err
	}
	if existing, ok := s.sent[act.ID]; ok {
		atomic.AddInt64(&s.duplicates, 1)
		return existing, nil
	}
	receipt := action.Receipt{
		ActionID: act.ID, PlatformMsgID: fmt.Sprintf("dry-%s", act.ID),
		Verified: true, Evidence: "dryrun", ReceivedAt: s.now().UTC(),
	}
	s.sent[act.ID] = receipt
	return receipt, nil
}

// Verify 返回已发送回执；没有发送记录则未验证。
func (s *Sender) Verify(ctx context.Context, act action.Action) (action.Receipt, error) {
	if err := ctx.Err(); err != nil {
		return action.Receipt{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if receipt, ok := s.sent[act.ID]; ok {
		return receipt, nil
	}
	return action.Receipt{ActionID: act.ID, Verified: false, Evidence: "not_found"}, nil
}

// Stats 是 dry-run 统计。
type Stats struct {
	Attempts   int64 `json:"attempts"`
	Duplicates int64 `json:"duplicates"`
	Sent       int   `json:"sent"`
}

// Stats 返回统计快照。
func (s *Sender) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{Attempts: atomic.LoadInt64(&s.attempts), Duplicates: atomic.LoadInt64(&s.duplicates), Sent: len(s.sent)}
}
