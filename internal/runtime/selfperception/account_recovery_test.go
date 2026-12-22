package selfperception

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/account"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
)

type faultAccountStore struct {
	self.StateSnapshotStore
	failRead  bool
	failWrite func(self.StateSnapshot) bool
}

func (s *faultAccountStore) GetSnapshot(ctx context.Context, k string) (self.StateSnapshot, error) {
	if s.failRead {
		return self.StateSnapshot{}, errors.New("模拟读取失败")
	}
	return s.StateSnapshotStore.GetSnapshot(ctx, k)
}
func (s *faultAccountStore) UpsertSnapshot(ctx context.Context, v self.StateSnapshot) (self.SnapshotSaveResult, error) {
	if s.failWrite != nil && s.failWrite(v) {
		return self.SnapshotSaveResult{}, errors.New("模拟写入失败")
	}
	return s.StateSnapshotStore.UpsertSnapshot(ctx, v)
}

func TestSelfPollerRestartBreaker(t *testing.T) {
	p, s, now, _ := newAccountFixture(t)
	restart := func() { p = p.svc.NewSelfPoller(s, "8", "99", s); s.calls = nil }
	s.data[account.Nav].Code = -352
	tickAccount(t, p)
	restart()
	*now = now.Add(5*time.Minute - time.Second)
	tickAccount(t, p)
	if len(s.calls) != 0 {
		t.Fatalf("退避未到期已请求 %v", s.calls)
	}
	*now = now.Add(time.Second)
	tickAccount(t, p)
	if len(s.calls) != 1 || p.level != 2 || p.retryAt.Sub(*now) != 15*time.Minute {
		t.Fatalf("探针或升档错误 %v level=%d", s.calls, p.level)
	}
	restart()
	s.data[account.Nav].Code = 0
	*now = now.Add(15 * time.Minute)
	tickAccount(t, p)
	if p.level != 0 || len(s.calls) != 1 {
		t.Fatal("成功未复位")
	}
	restart()
	tickAccount(t, p)
	if p.level != 0 || !p.verified {
		t.Fatal("复位未持久化")
	}
	s.data[account.Statistics].Code = 412
	tickAccount(t, p)
	restart()
	*now = now.Add(5 * time.Minute)
	tickAccount(t, p)
	if len(s.calls) != 1 || s.calls[0] != account.Nav || p.level != 1 {
		t.Fatal("原探针前应单独校验 nav", s.calls)
	}
	tickAccount(t, p)
	if len(s.calls) != 2 || s.calls[1] != account.Statistics || p.level != 2 {
		t.Fatal("原统计探针丢失", s.calls)
	}
}

func TestSelfPollerFailClosed(t *testing.T) {
	p, s, now, _ := newAccountFixture(t)
	store := &faultAccountStore{StateSnapshotStore: p.svc.accountStore, failRead: true}
	p.svc.accountStore = store
	if p.Tick(t.Context()) == nil || len(s.calls) != 0 {
		t.Fatal("仓储读取失败仍放行")
	}
	store.failRead = false
	store.failWrite = func(v self.StateSnapshot) bool { return strings.HasSuffix(v.SnapshotKey, ":breaker") }
	s.data[account.Nav].Code = -412
	if p.Tick(t.Context()) == nil {
		t.Fatal("未报告熔断持久化错误")
	}
	*now = now.Add(time.Hour)
	if p.Tick(t.Context()) == nil || len(s.calls) != 0 {
		t.Fatal("未写回熔断仍放行")
	}
}

func TestSelfPollerRestartAfterRiskWriteFailure(t *testing.T) {
	p, s, now, _ := newAccountFixture(t)
	store := &faultAccountStore{StateSnapshotStore: p.svc.accountStore, failWrite: func(v self.StateSnapshot) bool {
		return strings.HasSuffix(v.SnapshotKey, ":breaker") && len(s.calls) > 0
	}}
	p.svc.accountStore = store
	s.data[account.Nav].Code = -799
	if p.Tick(t.Context()) == nil || len(s.calls) != 1 {
		t.Fatal("未注入风控响应后的写回故障")
	}
	store.failWrite = nil
	p = p.svc.NewSelfPoller(s, "8", "99", s)
	*now = now.Add(4 * time.Minute)
	tickAccount(t, p)
	if len(s.calls) != 1 || p.level != 1 {
		t.Fatal("重启绕过未写回的冷却")
	}
}

func TestSelfPollerCleanupFailure(t *testing.T) {
	for _, part := range []account.Part{account.LiveRoom, account.Statistics} {
		p, s, now, events := newAccountFixture(t)
		ctx := t.Context()
		observe := func(status int, n int64) error {
			return p.observe(ctx, part, account.Observation{LiveStatus: status, Follower: n}, *now)
		}
		if err := observe(0, 1000); err != nil {
			t.Fatal(err)
		}
		store := &faultAccountStore{StateSnapshotStore: p.svc.accountStore, failWrite: func(_ self.StateSnapshot) bool { return len(events()) == 1 }}
		p.svc.accountStore = store
		if observe(1, 1005) == nil || len(events()) != 1 {
			t.Fatal("未注入发布后清理失败")
		}
		store.failWrite = nil
		p = p.svc.NewSelfPoller(s, "8", "99", s)
		tickAccount(t, p)
		*now = now.Add(time.Minute)
		if err := observe(0, 1010); err != nil {
			t.Fatal(err)
		}
		if err := observe(1, 1010); err != nil {
			t.Fatal(err)
		}
		got := events()
		if part == account.LiveRoom {
			if len(got) != 3 || got[0].Kind != event.KindAccountLiveStarted || got[1].Kind != event.KindAccountLiveEnded || got[2].Kind != event.KindAccountLiveStarted {
				t.Errorf("反向及再次开播丢失，共 %d 条", len(got))
			}
		} else if len(got) != 2 || got[0].Delta != 5 || got[1].Delta != 5 {
			t.Errorf("粉丝重复结算 %v", got)
		}
	}
}

type blockedAccountLog struct{ event.Log }

func (blockedAccountLog) AppendQueued(context.Context, string, event.Event) (event.AppendResult, error) {
	return event.AppendResult{}, errors.New("模拟发布不可用")
}

func TestSelfPollerRestoreWithoutChanges(t *testing.T) {
	p, s, now, events := newAccountFixture(t)
	ctx := t.Context()
	if err := p.observe(ctx, account.Member, account.Observation{Sign: "a"}, *now); err != nil {
		t.Fatal(err)
	}
	log := p.svc.accountPublisher.Events
	p.svc.accountPublisher.Events = blockedAccountLog{log}
	if p.observe(ctx, account.Member, account.Observation{Sign: "b"}, *now) == nil {
		t.Fatal("发布故障未生效")
	}
	p = p.svc.NewSelfPoller(s, "8", "99", s)
	if p.Tick(ctx) == nil || len(s.calls) != 0 {
		t.Fatal("待发未恢复就开始请求")
	}
	p.svc.accountPublisher.Events = log
	tickAccount(t, p)
	if got := events(); len(got) != 1 || !strings.Contains(got[0].PublicSummary, "签名") {
		t.Fatal("未恢复签名事件", got)
	}
}
