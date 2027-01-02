package app

import (
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"github.com/pelletier/go-toml/v2"
)

func TestQQScopeConfig(t *testing.T) {
	for _, tc := range []struct {
		raw          string
		valid, allow bool
	}{
		{"", true, true},
		{"test_threads=[]", true, false},
		{"test_threads=['qq:group:10','qq:42:private:11']", true, true},
		{"test_threads=['qq:43:private:11']", false, false},
		{"test_threads=['qq:group:010']", false, false},
		{"test_threads=['*']", false, false},
	} {
		cfg := config.Default()
		shadowCheck(t, toml.Unmarshal([]byte("[channels.qq]\nself_id='42'\n"+tc.raw), &cfg))
		if (cfg.Validate() == nil) != tc.valid || cfg.Channels.QQ.AllowsTestThread("qq:group:10") != tc.allow {
			t.Fatal(tc.raw, cfg.Validate())
		}
	}
}

func TestQQScopeRecoveryAndPush(t *testing.T) {
	ctx := t.Context()
	s := dryrun.New()
	m := new(pluginFixture)
	a, err := NewDemo(ctx, DemoOptions{SelfID: "42", QQTestThreads: []string{"qq:group:10"}, Sender: s, AutoApproveDM: true, Reasoner: m, LLMEnabled: true})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	if a.publishPlugin(ctx, "daily_group_summary", "qq:group:100", "", "day", "测试") == nil || m.calls.Load() != 0 {
		t.Fatal("定时任务未在润色前拦截")
	}
	g := newDMSendGuard(s, nil, nil, "", nil)
	g.testAllowed = testScope(a.Config.Channels.QQ, "42")
	for _, p := range []action.Proposal{
		{Channel: event.ChannelQQ, ActorID: "42", ThreadID: "qq:group:100"},
		{Channel: event.ChannelQQ, ActorID: "41", ThreadID: "qq:group:10"},
		{Channel: event.ChannelLive, ActorID: "42", ThreadID: "qq:group:10"},
	} {
		if _, err := g.Send(ctx, action.Action{Proposal: p, Status: action.StatusCommitted}); err == nil {
			t.Fatal("已提交旧动作绕过陪测范围")
		}
	}
	if s.Stats().Attempts != 0 {
		t.Fatal("不应投递")
	}
}

func TestQQTestScope(t *testing.T) {
	ctx := t.Context()
	s := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{SelfID: "42", QQTestThreads: []string{"qq:group:10", "qq:42:private:11"}, Sender: s, AutoApproveDM: true})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	for _, thread := range []string{"qq:group:100", "qq:42:private:10", "qq:43:private:11"} {
		e := event.Event{ID: thread, DedupeKey: thread, Channel: event.ChannelQQ, ActorID: "11", ThreadID: thread, Kind: event.KindMessage, Text: "https://example.invalid/demo", OccurredAt: time.Now()}
		res, err := a.Ingest(ctx, e)
		if err != nil || res.Inserted {
			t.Fatal("范围外入站未被过滤", err)
		}
		act, err := a.Dispatcher.Submit(ctx, action.Proposal{IdempotencyKey: thread, Channel: e.Channel, ThreadID: thread, ActorID: "42", Text: "合成回复"})
		if err != nil || act.Status != action.StatusRejected {
			t.Fatal("范围外未被策略拒绝", act.Status, err)
		}
	}
	if s.Stats().Attempts != 0 {
		t.Fatal("范围外进入发送器")
	}
	for _, thread := range []string{"qq:group:10", "qq:42:private:11"} {
		p := action.Proposal{IdempotencyKey: thread, Channel: event.ChannelQQ, ThreadID: thread, ActorID: "42", Text: "模拟消息"}
		s.FailNext(errors.New("模拟未确认"))
		act, _ := a.Dispatcher.Submit(ctx, p)
		if act.Status != action.StatusUnknown || act.Attempts != 1 {
			t.Fatal(act.Status, act.Attempts)
		}
		for range 2 {
			_, err = a.Dispatcher.Resume(ctx)
			shadowCheck(t, err)
		}
		old, err := a.Stores.Actions.GetByKey(ctx, thread)
		if err != nil || old.Status != action.StatusUnknown || old.Attempts != 1 || old.Said() {
			t.Fatal("未确认被重发或误记", err)
		}
	}
	if s.Stats().Attempts != 2 {
		t.Fatal(s.Stats())
	}
}
