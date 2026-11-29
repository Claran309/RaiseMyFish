package worker

import (
	"sync"
	"testing"
	"time"
)

func TestUserLocksSerializeSameKeyAndAllowDifferentKeys(t *testing.T) {
	now := time.Date(2026, 11, 26, 7, 0, 0, 0, time.UTC)
	pool := &Pool{
		deps:    Deps{Now: func() time.Time { return now }},
		locks:   map[string]*userLock{},
		lockTTL: time.Minute,
	}
	first := pool.acquireUserLock("same")
	first.mu.Lock()

	started := make(chan struct{})
	acquired := make(chan struct{})
	var once sync.Once
	go func() {
		second := pool.acquireUserLock("same")
		once.Do(func() { close(started) })
		second.mu.Lock()
		close(acquired)
		second.mu.Unlock()
		pool.releaseUserLock(second)
	}()
	<-started
	select {
	case <-acquired:
		t.Fatal("同一用户的第二个任务不应在锁释放前进入")
	case <-time.After(30 * time.Millisecond):
	}

	other := pool.acquireUserLock("other")
	if !other.mu.TryLock() {
		t.Fatal("不同用户锁不应被占用")
	}
	other.mu.Unlock()
	pool.releaseUserLock(other)

	first.mu.Unlock()
	pool.releaseUserLock(first)
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("锁释放后等待者应继续")
	}
}

func TestUserLocksEvictOnlyWhenIdle(t *testing.T) {
	now := time.Date(2026, 11, 26, 7, 10, 0, 0, time.UTC)
	pool := &Pool{
		deps:    Deps{Now: func() time.Time { return now }},
		locks:   map[string]*userLock{},
		lockTTL: 10 * time.Millisecond,
	}
	for i := 0; i < 200; i++ {
		key := string(rune('a' + i%26))
		lock := pool.acquireUserLock(key)
		if !lock.mu.TryLock() {
			t.Fatal("新锁不应被占用")
		}
		lock.mu.Unlock()
		pool.releaseUserLock(lock)
	}
	held := pool.acquireUserLock("busy")
	held.mu.Lock()
	now = now.Add(time.Hour)
	pool.mu.Lock()
	pool.sweepLocksLocked(now)
	pool.mu.Unlock()
	if got := pool.LockCount(); got != 1 {
		t.Fatalf("有引用/持锁的条目不能删除，剩余 %d", got)
	}
	held.mu.Unlock()
	pool.releaseUserLock(held)
	now = now.Add(time.Hour)
	pool.mu.Lock()
	pool.sweepLocksLocked(now)
	pool.mu.Unlock()
	if got := pool.LockCount(); got != 0 {
		t.Fatalf("空闲锁应被淘汰，剩余 %d", got)
	}
}
