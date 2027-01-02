package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/plugin"
)

type digestSpy struct{ prompt string }

func (s *digestSpy) Complete(_ context.Context, _, prompt string) (string, error) {
	s.prompt = prompt
	if len(prompt) > 16384 || !utf8.ValidString(prompt) || strings.Contains(prompt, "禁入") {
		return "", errors.New("材料越界")
	}
	return "话题 3", nil
}

type checkedReader struct{ event.Log }

func (r checkedReader) List(ctx context.Context, q event.Query) ([]event.Event, error) {
	a := q.HistoryAudience
	if a == nil || a.Private || a.Channel != event.ChannelQQ || len(q.ThreadIDs) != 1 || a.ThreadID != q.ThreadIDs[0] || a.ThreadID != "qq:group:test" {
		return nil, errors.New("查询越权")
	}
	return r.Log.List(ctx, q)
}
func appendChat(t *testing.T, log event.Log, v event.Event) event.Event {
	t.Helper()
	row, err := log.Append(t.Context(), v)
	if err != nil {
		t.Fatal(err)
	}
	return row.Event
}
func TestDigestWindows(t *testing.T) {
	log := inmem.New().EventLog
	spy := &digestSpy{}
	o := Options{Config: config.Plugins{Enabled: true}, LLM: spy}
	if err := AddDigestPlugins(&o, checkedReader{log}, nil); err != nil {
		t.Fatal(err)
	}
	r, err := NewRegistryContext(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	v := event.Event{Channel: event.ChannelQQ, Scope: event.ScopeRoom, ThreadID: "qq:group:test", ActorID: "other"}
	for i := range 600 {
		v.Text = fmt.Sprintf("消息%03d%s", i, strings.Repeat("哈", 100))
		appendChat(t, log, v)
	}
	v.ActorID = "caller"
	v.Text = "上次发言"
	appendChat(t, log, v)
	v.ActorID = "other"
	v.Text = "禁入"
	for _, scope := range []event.Scope{event.ScopeSystem, event.ScopeUserPrivate} {
		v.Scope = scope
		appendChat(t, log, v)
	}
	v.Scope = event.ScopeRoom
	v.ThreadID = "qq:group:other"
	for range 550 {
		appendChat(t, log, v)
	}
	v.ThreadID = "qq:group:test"
	v.Text = "新话题"
	for range 4 {
		appendChat(t, log, v)
	}
	v.ActorID = "caller"
	v.Text = "我离线这几小时错过了啥"
	e := appendChat(t, log, v)
	v.Text = "禁入"
	appendChat(t, log, v)
	for _, tc := range []struct {
		cmd, arg string
		n        int
	}{{"/digest", "", 50}, {"/digest", "200", 200}, {"", "", 4}, {"/digest", "2", 0}, {"/digest", "201", 0}, {"/digest", "qq:group:other", 0}} {
		spy.prompt = ""
		res, err := r.Invoke(WithDigestEvent(t.Context(), e), "thread_digest", p.Request{Access: p.Access{Channel: "qq", Scope: "group", Role: "anyone"}, Command: tc.cmd, Args: tc.arg})
		if err != nil || res.Text == "" || strings.Count(spy.prompt, "\n") != map[bool]int{true: tc.n + 1}[tc.n > 0] || tc.n > 0 && strings.Count(spy.prompt, "新话题") != 4 {
			t.Fatalf("%+v %v %v", tc, res, err)
		}
	}
	e.Text = "离线半小时错过了什么"
	spy.prompt = ""
	res, err := r.Invoke(WithDigestEvent(t.Context(), e), "thread_digest", p.Request{Access: p.Access{Channel: "qq", Scope: "group", Role: "anyone"}, Args: "30"})
	if err != nil || !strings.Contains(res.Text, "按条数") || spy.prompt != "" {
		t.Error(res, err)
	}
}
func TestDigestDailyRetry(t *testing.T) {
	log := inmem.New().EventLog
	kv := inmem.NewPluginStore()
	cfg := map[string]any{"groups": []any{"qq:group:test"}, "timezone": "Asia/Shanghai"}
	o := Options{Config: config.Plugins{Enabled: true, Items: map[string]config.PluginOptions{dailyID: {Config: cfg}}}, LLM: &digestSpy{}, KV: kv, OnSchedule: func(context.Context, string, string) {}}
	attempts := 0
	publish := func(_ context.Context, thread, key, fact string) error {
		attempts++
		if attempts == 1 {
			return errors.New("发布未确认")
		}
		if thread != "qq:group:test" || key != dailyID+":qq:group:test:2026-04-02" || fact != "话题 3" {
			return errors.New("目标错误")
		}
		return nil
	}
	if err := AddDigestPlugins(&o, checkedReader{log}, publish); err != nil {
		t.Fatal(err)
	}
	r, err := NewRegistryContext(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	now := time.Date(2026, 4, 2, 15, 0, 0, 0, time.UTC)
	v := event.Event{Channel: event.ChannelQQ, Scope: event.ScopeRoom, ThreadID: "qq:group:test", ActorID: "peer", Text: "禁入", ReceivedAt: now.Add(-23*time.Hour - time.Second)}
	appendChat(t, log, v)
	v.ReceivedAt = now.Add(time.Second)
	appendChat(t, log, v)
	v.Text = "讨论"
	v.ReceivedAt = now.Add(-23 * time.Hour)
	for range 9 {
		appendChat(t, log, v)
	}
	ctx := t.Context()
	if err = RunDailySummary(ctx, r, now); err != nil || attempts != 0 {
		t.Fatal("少于十条", err)
	}
	appendChat(t, log, v)
	if err = RunDailySummary(ctx, r, now.Add(-time.Minute)); err != nil || attempts != 0 {
		t.Fatal("提前发布", err)
	}
	if err = RunDailySummary(ctx, r, now); err == nil || attempts != 1 {
		t.Fatal("发布失败未上报")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := RunDailySummary(ctx, r, now); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if attempts != 2 {
		t.Fatal(attempts)
	}
}
