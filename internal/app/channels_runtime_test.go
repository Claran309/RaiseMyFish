package app

import (
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/webtools"
)

func TestA2OwnerRoute(t *testing.T) {
	a := &App{}
	c := &a.Config
	c.Identity.OwnerIDs = []string{"owner"}
	c.Channels.QQ.Enabled = true
	c.Channels.QQ.SelfID = "qqbot"
	c.Channels.DM.SelfID = "bili"
	g := newDMSendGuard(nil, nil, nil, "bili", time.Now)
	g.ownerIDs = c.Identity.OwnerIDs
	g.qqSelfID = "qqbot"
	for _, tc := range []struct {
		dm     bool
		ch     event.Channel
		thread string
	}{{false, event.ChannelQQ, "qq:qqbot:private:owner"}, {true, event.ChannelDM, "dm:bili:owner"}} {
		c.Channels.DM.Enabled = tc.dm
		ch, thread, owner, err := a.ownerRoute()
		if err != nil || ch != tc.ch || thread != tc.thread || owner != "owner" {
			t.Fatal(ch, thread, owner, err)
		}
		act := action.Action{Proposal: action.Proposal{Channel: ch, ThreadID: thread, AddresseeID: owner, IdempotencyKey: "silence:dm_owner:e"}}
		if err := g.prepareAndAdmit(t.Context(), act); err != nil {
			t.Fatal(err)
		}
		act.ThreadID += "wrong"
		if g.prepareAndAdmit(t.Context(), act) == nil {
			t.Error("错线程")
		}
		act.ThreadID = thread
		act.AddresseeID = "peer"
		if g.prepareAndAdmit(t.Context(), act) == nil {
			t.Error("非主人")
		}
	}
	c.Channels.DM.Enabled = false
	c.Channels.QQ.Enabled = false
	if _, _, _, err := a.ownerRoute(); err == nil {
		t.Error("未启用私聊")
	}
}

func TestA2ToolCatalog(t *testing.T) {
	b := inmem.New()
	a := &App{}
	d := toolDeps{Config: &a.Config, Stores: Stores{Perception: b.Perception, Experiences: b.Shadow()}, WebSearch: &webtools.HTTP{}}
	if tools := buildTools(d); len(tools) != 0 {
		t.Fatal("关闭时工具泄露", len(tools))
	}
	a.Config.Growth.Enabled = true
	if tools := buildTools(d); len(tools) != 4 {
		t.Fatal("成长工具", len(tools))
	}
}

func TestPlatformOwnerGuard(t *testing.T) {
	a := &App{}
	c := &a.Config
	c.Identity.OwnerIDs = []string{"bili-owner"}
	c.Channels.QQ.Enabled = true
	c.Channels.QQ.SelfID = "bot"
	c.Channels.QQ.OwnerIDs = []string{"qq-owner"}
	g := newDMSendGuard(nil, nil, nil, "bili", time.Now)
	g.qqSelfID = "bot"
	g.ownerIDsFor = c.OwnerIDsFor
	ch, thread, owner, err := a.ownerRoute()
	if err != nil || owner != "qq-owner" {
		t.Fatal(owner, err)
	}
	act := action.Action{Proposal: action.Proposal{Channel: ch, ThreadID: thread, AddresseeID: owner, IdempotencyKey: "silence:dm_owner:fixture"}}
	if !g.ownerNotification(act) {
		t.Fatal("QQ 主人未通过")
	}
	act.ThreadID = "qq:bot:private:bili-owner"
	act.AddresseeID = "bili-owner"
	if g.ownerNotification(act) {
		t.Fatal("错误授信")
	}
}
