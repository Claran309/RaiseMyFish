package selfperception

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/account"
	"RaiseMyFish/internal/core/event"
)

type scriptedAccount struct {
	data               [5]account.Observation
	calls              []account.Part
	changed, connected bool
	updates            chan int
}

func (s *scriptedAccount) Read(_ context.Context, k account.Part) (account.Observation, error) {
	s.calls = append(s.calls, k)
	return s.data[k], nil
}
func (s *scriptedAccount) ReloadChanged() bool     { return s.changed }
func (s *scriptedAccount) WSConnected() bool       { return s.connected }
func (s *scriptedAccount) LiveUpdates() <-chan int { return s.updates }

func newAccountFixture(t *testing.T) (*SelfPoller, *scriptedAccount, *time.Time, func() []event.Event) {
	t.Helper()
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	db := inmem.New()
	db.DB.SetNow(clock)
	sh := db.Shadow()
	svc, err := NewService(Deps{Events: db.EventLog, Queue: sh, Snapshots: sh, Experiences: sh, Options: Options{Now: clock}})
	if err != nil {
		t.Fatal(err)
	}
	src := &scriptedAccount{updates: make(chan int)}
	p := svc.NewSelfPoller(src, "8", "99", src)
	p.random = func() float64 { return 0.5 }
	return p, src, &now, func() []event.Event {
		evs, err := db.EventLog.List(t.Context(), event.Query{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = sh.Claim(t.Context()); !errors.Is(err, event.ErrNotFound) {
			t.Fatalf("账号事件进入发言队列 %v", err)
		}
		for _, e := range evs {
			if !event.IsContextOnlySelfKind(e.Kind) || len(e.RawPayload) > 0 || len(e.Tags) > 0 || e.Scope != event.ScopeSystem || strings.Contains(e.PublicSummary, "canary") {
				t.Fatal(e)
			}
		}
		return evs
	}
}

func tickAccount(t *testing.T, p *SelfPoller) {
	t.Helper()
	if err := p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestSelfPollerProfileContinuity(t *testing.T) {
	p, s, now, events := newAccountFixture(t)
	ctx := t.Context()
	cycle := func(face, name, sign string) {
		t.Helper()
		p = p.svc.NewSelfPoller(s, "8", "", nil)
		s.data[account.Nav] = account.Observation{Face: face, Uname: name}
		s.data[account.Member] = account.Observation{Uname: name, Sign: sign}
		tickAccount(t, p)
		*now = now.Add(30 * time.Second)
		tickAccount(t, p)
		*now = now.Add(time.Hour)
	}
	cycle("a", "n", "s")
	before, err := p.svc.accountStore.GetSnapshot(ctx, p.key+"profile")
	if err != nil {
		t.Fatal(err)
	}
	cycle("a", "n", "s")
	after, err := p.svc.accountStore.GetSnapshot(ctx, p.key+"profile")
	if err != nil || before.StateHash != after.StateHash || !before.ObservedAt.Equal(after.ObservedAt) || len(events()) != 0 {
		t.Fatal("重复观察改写快照或产生事件", err)
	}
	cycle("b", "m", "t")
	cycle("a", "n", "s")
	cycle("b", "m", "t")
	evs := events()
	if len(evs) != 6 {
		t.Fatal(evs)
	}
	for i, e := range evs {
		if e.Kind != event.KindAccountProfileChanged || e.Severity != 2 {
			t.Fatal(e)
		}
		if i%2 == 0 && (!strings.Contains(e.PublicSummary, "头像") || !strings.Contains(e.PublicSummary, "昵称")) || i%2 == 1 && !strings.Contains(e.PublicSummary, "签名") {
			t.Fatal(e)
		}
	}
}

func TestSelfPollerBreaker(t *testing.T) {
	p, s, now, events := newAccountFixture(t)
	for i, d := range []time.Duration{5, 15, 45, 120, 120} {
		s.data[account.Nav].Code = []int{-352, 412, -412, -799, 412}[i]
		tickAccount(t, p)
		if p.retryAt.Sub(*now) != d*time.Minute {
			t.Fatal(p.retryAt)
		}
		*now = p.retryAt.Add(-time.Second)
		tickAccount(t, p)
		if len(s.calls) != i+1 {
			t.Fatal(s.calls)
		}
		*now = p.retryAt
	}
	evs := events()
	if len(evs) != 3 || evs[0].Severity != 3 || evs[0].Kind != event.KindAccountRiskControlTriggered {
		t.Fatal(evs)
	}
	s.data[account.Nav].Code = 0
	tickAccount(t, p)
	s.data[account.Statistics].Code = -352
	tickAccount(t, p)
	if p.level != 1 || p.probe != account.Statistics || len(s.calls) != 7 {
		t.Fatal(s.calls)
	}
	*now = p.retryAt
	s.data[account.Statistics].Code = -101
	tickAccount(t, p)
	*now = now.Add(3 * time.Hour)
	tickAccount(t, p)
	if !p.expired || len(s.calls) != 8 {
		t.Fatal(s.calls)
	}
	evs = events()
	if e := evs[len(evs)-1]; e.Kind != event.KindAccountAuthExpired || e.Severity != 3 {
		t.Fatal(e)
	}
	s.changed = true
	*now = p.retryAt
	tickAccount(t, p)
	if !p.verified || p.expired || len(s.calls) != 9 || s.calls[8] != account.Nav {
		t.Fatal(s.calls)
	}
}

func TestSelfPollerIntervals(t *testing.T) {
	p, s, now, _ := newAccountFixture(t)
	for _, r := range []float64{0, 0.5, 1} {
		if d := pollInterval(20*time.Minute, 15*time.Minute, 30*time.Minute, r); d < 16*time.Minute || d > 24*time.Minute {
			t.Fatal(d)
		}
		if d := pollInterval(10*time.Minute, 10*time.Minute, 15*time.Minute, r); d < 10*time.Minute || d > 12*time.Minute {
			t.Fatal(d)
		}
	}
	s.data[account.Statistics].Code = -1
	for range 3 {
		tickAccount(t, p)
	}
	if len(s.calls) != 4 || s.calls[2] != account.Relation || p.due[account.LiveRoom].Sub(*now) != 75*time.Second {
		t.Fatal(s.calls)
	}
	*now = now.Add(29 * time.Second)
	tickAccount(t, p)
	if len(s.calls) != 4 {
		t.Fatal(s.calls)
	}
	*now = now.Add(time.Second)
	tickAccount(t, p)
	if s.calls[4] != account.Member {
		t.Fatal(s.calls)
	}
	s.connected = true
	tickAccount(t, p)
	if p.due[account.LiveRoom].Sub(*now) != 5*time.Minute {
		t.Fatal(p.due)
	}
	s.connected = false
	tickAccount(t, p)
	if p.due[account.LiveRoom].Sub(*now) != 45*time.Second {
		t.Fatal(p.due)
	}
}

func TestSelfPollerFixedWindow(t *testing.T) {
	p, s, now, events := newAccountFixture(t)
	run := func(n int64) {
		s.data[account.Statistics].Follower = n
		if err := p.observe(t.Context(), account.Statistics, s.data[account.Statistics], *now); err != nil {
			t.Fatal(err)
		}
	}
	for i := int64(1000); i <= 1004; i++ {
		run(i)
		*now = now.Add(10 * time.Minute)
	}
	if len(events()) != 0 {
		t.Fatal(events())
	}
	*now = now.Add(6 * time.Hour)
	run(1004)
	run(1004)
	*now = now.Add(time.Minute)
	run(999)
	run(999)
	evs := events()
	if len(evs) != 2 || evs[0].Delta != 4 || evs[0].Severity != 1 || evs[1].Delta != -5 || evs[1].Severity != 2 {
		t.Fatal(evs)
	}
	for i := range 2 {
		out, err := p.svc.Ingestor.Step(t.Context())
		if err != nil || out.PersistedExperience != (i == 1) {
			t.Fatal(out, err)
		}
	}
	var st accountState
	st.stats(account.Observation{Follower: 100}, *now, false)
	if st.stats(account.Observation{Follower: 102}, *now, true).Delta != 2 {
		t.Fatal("相对阈值未生效")
	}
}

func TestSelfPollerSmallAccountAndDaily(t *testing.T) {
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	var st accountState
	sample := func(n int64, h time.Duration) event.Event {
		return st.stats(account.Observation{Follower: n}, now.Add(h*time.Hour), st.Day != "")
	}
	sample(50, 0)
	if sample(51, 1).Delta != 1 || sample(52, 2).Kind != "" || sample(53, 3).Kind != "" {
		t.Fatal("小账号相对阈值未折叠")
	}
	st = accountState{}
	sample(1000, 0)
	sample(1002, 6)
	sample(1003, 12)
	if e := sample(1003, 24); e.Severity != 2 || e.Delta != 3 {
		t.Fatal(e)
	}
	if e := sample(1003, 25); e.Kind != "" {
		t.Fatal(e)
	}
}

func TestSelfPollerLiveFeed(t *testing.T) {
	p, s, now, events := newAccountFixture(t)
	for range 3 {
		tickAccount(t, p)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); p.Run(ctx, nil) }()
	for _, status := range []int{1, 1, 0, 0} {
		select {
		case s.updates <- status:
		case <-time.After(2 * time.Second):
			t.Fatal("状态帧阻塞")
		}
	}
	cancel()
	<-done
	*now = now.Add(time.Minute)
	for _, status := range []int{2, 1, 0} {
		if err := p.observe(t.Context(), account.LiveRoom, account.Observation{LiveStatus: status, LiveTime: now.Add(-9 * time.Minute), Title: "Cookie Header Token internal/canary"}, *now); err != nil {
			t.Fatal(err)
		}
	}
	evs := events()
	if len(evs) != 3 || evs[0].Kind != event.KindAccountLiveStarted || evs[1].Kind != event.KindAccountLiveEnded || evs[2].Delta != 9 {
		t.Fatal(evs)
	}
}
