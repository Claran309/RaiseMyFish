package app

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
)

func TestQQHelpFailedSend(t *testing.T) {
	ctx := t.Context()
	sender := dryrun.New()
	sender.FailNext(&action.Error{Permanent: true})
	a, err := NewDemo(ctx, DemoOptions{Sender: sender, AutoApproveDM: true})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	a.Config.Channels.QQ.Enabled = true
	for _, id := range []string{"failed", "next"} {
		_, err = a.Ingest(ctx, event.Event{ID: id, ActorID: "peer", Channel: event.ChannelQQ, ThreadID: "qq:bot:private:peer", Source: "onebot", Scope: event.ScopeUserPrivate, Kind: event.KindMessage, Text: "/help", OccurredAt: time.Now(), ReceivedAt: time.Now()})
		shadowCheck(t, err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatal(sender.Stats())
	}
}

func TestQQHelpBounded(t *testing.T) {
	now := time.Now()
	a := &App{Now: func() time.Time { return now }}
	for i := range 1100 {
		key := fmt.Sprintf("group-%d", i)
		if !a.reserveQQHelp(key) {
			t.Fatal(i)
		}
		a.finishQQHelp(key, false, true)
		if len(a.qqHelpThreads) > 1024 {
			t.Fatal(len(a.qqHelpThreads))
		}
		now = now.Add(time.Millisecond)
	}
	if a.reserveQQHelp("group-1099") || !a.reserveQQHelp("group-0") {
		t.Fatal("应驱逐最旧线程")
	}
	a.finishQQHelp("group-0", false, false)
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if a.reserveQQHelp("group-0") {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	if admitted.Load() != 1 {
		t.Fatal("提交失败后应允许一次重试", admitted.Load())
	}
}

func TestQQHelpBareGroup(t *testing.T) {
	ctx := t.Context()
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{Sender: sender, AutoApproveDM: true})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	a.Config.Channels.QQ.Enabled = true
	e := event.Event{ID: "bare", ActorID: "peer", Channel: event.ChannelQQ, ThreadID: "qq:group:g", Source: "onebot", Scope: event.ScopeRoom, Kind: event.KindMessage, Text: "/help", OccurredAt: time.Now(), ReceivedAt: time.Now()}
	res, err := a.Ingest(ctx, e)
	shadowCheck(t, err)
	shadowCheck(t, a.Room.Wait(ctx, e.ThreadID))
	if !res.Inserted || sender.Stats().Attempts != 0 {
		t.Fatal(res, sender.Stats())
	}
}

func TestQQHelpCooldown(t *testing.T) {
	for _, group := range []bool{false, true} {
		t.Run(fmt.Sprintf("group=%t", group), func(t *testing.T) {
			ctx := t.Context()
			base := time.Now().UTC()
			var elapsed atomic.Int64
			now := func() time.Time { return base.Add(time.Duration(elapsed.Load())) }
			sender := dryrun.NewWithClock(now)
			var calls atomic.Int32
			a, err := NewDemo(ctx, DemoOptions{Sender: sender, Now: now, AutoApproveDM: true, Script: func(reasoner.Request) (reasoner.Response, error) {
				calls.Add(1)
				return reasoner.Response{}, nil
			}})
			shadowCheck(t, err)
			defer func() { shadowCheck(t, a.Close(ctx)) }()
			a.Config.Channels.QQ.Enabled = true
			e := event.Event{ActorID: "peer", Channel: event.ChannelQQ, ThreadID: "qq:bot:private:peer", Source: "onebot", Scope: event.ScopeUserPrivate, Kind: event.KindMessage, Text: "/help", AddresseeID: a.channelSelfID(event.ChannelQQ)}
			e.Salience, e.Tags = 1, []string{"direct", "other"}
			delay := 8 * time.Second
			if group {
				e.ThreadID, e.Scope, e.Text = "qq:group:g", event.ScopeRoom, "【@我】 /help"
				delay = 20 * time.Second
			}
			for i, offset := range []time.Duration{0, delay - time.Millisecond, delay} {
				elapsed.Store(int64(offset))
				e.ID, e.OccurredAt, e.ReceivedAt = fmt.Sprintf("help-%d", i), now(), now()
				res, err := a.Ingest(ctx, e)
				shadowCheck(t, err)
				shadowCheck(t, a.Room.DispatchPersisted(ctx, res.Event))
				shadowCheck(t, a.Room.Wait(ctx, e.ThreadID))
				tick, err := a.Tick(ctx)
				shadowCheck(t, err)
				if tick.Opportunities != 0 {
					t.Fatal(tick)
				}
				if !res.Inserted || res.Event.AddresseeID != "" || res.Event.Salience != 0 || !slices.Equal(res.Event.Tags, []string{"other"}) || sender.Stats().Sent != 1+i/2 || sender.Stats().Attempts != int64(1+i/2) || calls.Load() != 0 {
					t.Fatal(i, res, sender.Stats(), calls.Load())
				}
			}
		})
	}
}

func TestQQHelp(t *testing.T) {
	ctx := t.Context()
	spy := &bindingSender{}
	var calls atomic.Int32
	a, err := NewDemo(ctx, DemoOptions{ActionSender: spy, AutoApproveDM: true, Script: func(reasoner.Request) (reasoner.Response, error) {
		calls.Add(1)
		return reasoner.Response{Text: "模型回复"}, nil
	}})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	a.Config.Channels.QQ.Enabled = true
	a.Config.Channels.Live.Enabled = false
	a.Config.LLM.Enabled = false
	a.Config.Tools.WebSearchURL = ""
	now := time.Now().UTC()
	e := event.Event{ID: "help-private", ActorID: "peer", Channel: event.ChannelQQ, ThreadID: "qq:bot:private:peer", Source: "onebot", Scope: event.ScopeUserPrivate, Kind: event.KindMessage, Text: " /HeLp ", OccurredAt: now, ReceivedAt: now}
	e.AddresseeID = a.channelSelfID(e.Channel)
	for _, group := range []bool{false, true} {
		if group {
			e.ID = "help-group"
			e.ThreadID = "qq:bot:group:g"
			e.Scope = event.ScopeRoom
			e.Text = "【@我】 /HELP"
			a.Config.LLM.Enabled = true
			a.Config.Channels.Live.Enabled = true
			a.Config.Watch.Enabled = true
			a.Config.Tools.WebSearchURL = "https://example.invalid"
			a.Config.Tools.WebSearchKeyEnv = "TEST_HELP_KEY"
			t.Setenv("TEST_HELP_KEY", "fixture")
		}
		_, err = a.Ingest(ctx, e)
		shadowCheck(t, err)
		act, err := a.Stores.Actions.GetByKey(ctx, "qqhelp:"+e.ID)
		shadowCheck(t, err)
		if !act.Said() || act.Text != spy.last || !strings.Contains(act.Text, "/help") || !strings.Contains(act.Text, "QQ") {
			t.Fatal(act)
		}
		if !strings.Contains(act.Text, "定时提醒") || strings.Contains(act.Text, "**") {
			t.Fatal(act.Text)
		}
		for _, s := range []string{"看播", "原生识图", "搜索", "B站直播"} {
			if strings.Contains(act.Text, s) != group {
				t.Fatal(s, act.Text)
			}
		}
		res, err := a.Ingest(ctx, e)
		if err != nil || res.Inserted {
			t.Fatal(res, err)
		}
	}
	shadowCheck(t, a.Room.Wait(ctx, e.ThreadID))
	if _, err := a.Tick(ctx); err != nil || calls.Load() != 0 {
		t.Fatal(err, calls.Load())
	}
}

func TestQQHelpGuards(t *testing.T) {
	for _, bad := range []string{"【@他人】 /help", "[CQ:at,qq=other] /help", "/help me", "say /help"} {
		if isQQHelp(event.Event{Text: bad, Scope: event.ScopeUserPrivate}, "bot") {
			t.Error(bad)
		}
	}
	for _, e := range []event.Event{
		{Scope: event.ScopeRoom, Text: "【@我】 /help"},
		{Scope: event.ScopeRoom, Text: "[CQ:at,qq=bot] /help"},
		{Scope: event.ScopeRoom, Text: "/help", AddresseeID: "bot"},
		{Scope: event.ScopeUserPrivate, Text: "【@我】 /help"},
	} {
		if !isQQHelp(e, "bot") {
			t.Error(e)
		}
	}
	ctx := t.Context()
	spy := &bindingSender{}
	a, err := NewDemo(ctx, DemoOptions{ActionSender: spy, AutoApproveDM: true})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	a.Config.Channels.QQ.Enabled = true
	a.channelModes = &channelModeController{enforced: true, states: map[event.Channel]channelModeState{event.ChannelQQ: {Mode: channel.ModeCollectOnly}}}
	now := time.Now().UTC()
	e := event.Event{ID: "help-blocked", ActorID: "peer", AddresseeID: a.channelSelfID(event.ChannelQQ), Channel: event.ChannelQQ, ThreadID: "qq:bot:group:g", Source: "onebot", Scope: event.ScopeRoom, Kind: event.KindMessage, Text: "/help", OccurredAt: now, ReceivedAt: now}
	res, err := a.Ingest(ctx, e)
	shadowCheck(t, err)
	if res.Event.AddresseeID != "" {
		t.Fatal("命令不能在补投影时产生点名")
	}
	a.channelModes = nil
	shadowCheck(t, a.Operator.Pause(ctx, "owner", "测试暂停"))
	e.ID = "help-paused"
	_, err = a.Ingest(ctx, e)
	shadowCheck(t, err)
	if spy.last != "" {
		t.Fatal(spy.last)
	}
}

func TestW1Ping(t *testing.T) {
	ctx := t.Context()
	spy := &bindingSender{}
	var calls atomic.Int32
	a, err := NewDemo(ctx, DemoOptions{ActionSender: spy, AutoApproveDM: true, Script: func(reasoner.Request) (reasoner.Response, error) {
		calls.Add(1)
		return reasoner.Response{Text: "模型回复"}, nil
	}})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	a.Config.Channels.QQ.Enabled = true
	a.Config.Channels.Live.Enabled = false
	a.Config.LLM.Enabled = false
	a.Config.Tools.WebSearchURL = ""
	now := time.Now().UTC()
	e := event.Event{ID: "help-private", ActorID: "peer", Channel: event.ChannelQQ, ThreadID: "qq:bot:private:peer", Source: "onebot", Scope: event.ScopeUserPrivate, Kind: event.KindMessage, Text: " /PiNg ", OccurredAt: now, ReceivedAt: now}
	e.AddresseeID = a.channelSelfID(e.Channel)

	e.Salience = 1
	res, err := a.Ingest(ctx, e)
	shadowCheck(t, err)
	act, err := a.Stores.Actions.GetByKey(ctx, "ping:"+e.ID)
	shadowCheck(t, err)
	if !act.Said() || act.Text != spy.last || !strings.Contains(act.Text, "在线") || res.Event.Salience != 0 || res.Event.AddresseeID != "" {
		t.Fatal(act)
	}
	e.ID = "ping-repeat"
	_, err = a.Ingest(ctx, e)
	shadowCheck(t, err)
	_, err = a.Tick(ctx)
	shadowCheck(t, err)
	if _, err := a.Stores.Actions.GetByKey(ctx, "ping:"+e.ID); calls.Load() != 0 || err == nil {
		t.Fatal(calls.Load(), err)
	}
}

func TestW1PingDM(t *testing.T) {
	ctx := t.Context()
	sender := dryrun.New()
	var calls atomic.Int32
	a, err := NewDemo(ctx, DemoOptions{SelfID: "bot", Sender: sender, AutoApproveDM: true, Script: func(reasoner.Request) (reasoner.Response, error) { calls.Add(1); return reasoner.Response{}, nil }})
	shadowCheck(t, err)
	defer a.Close(ctx)
	now := time.Now()
	e := eligibleDMEvent("ping-dm", "bot", "peer", "fixture", "/ping", now, now)
	res, err := a.Ingest(ctx, e)
	shadowCheck(t, err)
	if res.Event.Salience != 0 || res.Event.AddresseeID != "" {
		t.Fatal("命令仍会触发注意力")
	}
	act, err := a.Stores.Actions.GetByKey(ctx, "ping:"+e.ID)
	shadowCheck(t, err)
	_, err = a.Tick(ctx)
	shadowCheck(t, err)
	if !act.Said() || sender.Stats().Sent != 1 || calls.Load() != 0 {
		t.Fatal(act.Status, sender.Stats(), calls.Load())
	}
}
