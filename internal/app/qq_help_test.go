package app

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
)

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
		if isQQHelp(bad, "bot") {
			t.Error(bad)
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
