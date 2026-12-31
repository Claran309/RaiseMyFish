package app

import (
	"RaiseMyFish/internal/core/event"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPokeCooldown(t *testing.T) {
	makePoke := func(user, group string) event.Event {
		n := event.QQNotice{MessageType: "private", NoticeType: "notify", SubType: "poke", SelfID: "1", UserID: user, TargetID: "1", GroupID: group}
		e := event.Event{ID: "test", Kind: event.KindMessage, Source: "onebot", Channel: event.ChannelQQ, ActorID: user, AddresseeID: "1", ThreadID: "qq:1:private:" + user, Scope: event.ScopeUserPrivate, Tags: []string{"qq_poke"}, Text: "戳了戳你"}
		if group != "" {
			n.MessageType = "group"
			e.ThreadID = "qq:group:" + group
			e.Scope = event.ScopeRoom
		}
		e.Payload, _ = json.Marshal(n)
		return e
	}
	now := time.Unix(10, 0)
	c := NewPokeCooldown()
	e := makePoke("2", "")
	if microInbound(e) {
		t.Fatal("poke 进入微记忆")
	}
	var wg sync.WaitGroup
	var hits atomic.Int32
	for range 20 {
		wg.Go(func() {
			if fact, ok := c.Handle(e, now); ok && json.Valid([]byte(fact)) {
				hits.Add(1)
			}
		})
	}
	wg.Wait()
	if hits.Load() != 1 {
		t.Fatal(hits.Load())
	}
	for _, other := range []event.Event{makePoke("2", "3"), makePoke("4", "3")} {
		if _, ok := c.Handle(other, now); !ok {
			t.Fatal("串冷却")
		}
	}
	if _, ok := c.Handle(e, now.Add(44*time.Second)); ok {
		t.Fatal("冷却提前")
	}
	if _, ok := c.Handle(e, now.Add(45*time.Second)); !ok {
		t.Fatal("未解禁")
	}
	e.Tags = nil
	e.Payload = nil
	if !microInbound(e) || event.IsQQPoke(e) {
		t.Fatal("正文伪造")
	}
}
