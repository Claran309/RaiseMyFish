package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/action"
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type bindingSender struct{ last string }

func (s *bindingSender) Send(_ context.Context, a action.Action) (action.Receipt, error) {
	s.last = a.Text
	return action.Receipt{ActionID: a.ID, PlatformMsgID: "synthetic-" + a.ID, Verified: true, Evidence: "platform_ack", ReceivedAt: time.Now()}, nil
}
func (s *bindingSender) Verify(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{}, nil
}

func TestBindingIngress(t *testing.T) {
	ctx := t.Context()
	spy := &bindingSender{}
	a, err := NewDemo(ctx, DemoOptions{ActionSender: spy, AutoApproveDM: true})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	now := time.Now().UTC()
	e := event.Event{Channel: event.ChannelQQ, ActorID: "21", Source: "onebot", ThreadID: "qq:bot:private:21", Scope: event.ScopeUserPrivate, Kind: event.KindMessage, OccurredAt: now, ReceivedAt: now, ID: "issue", Text: "/bind 42"}
	ingest := func(e event.Event) {
		t.Helper()
		_, err := a.Ingest(ctx, e)
		shadowCheck(t, err)
	}
	issue := func() string {
		t.Helper()
		ingest(e)
		fields := strings.Fields(spy.last)
		if len(fields) == 0 || len(fields[0]) != 8 {
			t.Fatal("未下发")
		}
		act, err := a.Stores.Actions.GetByKey(ctx, "binding:"+e.ID)
		shadowCheck(t, err)
		raw, err := json.Marshal(act)
		shadowCheck(t, err)
		if strings.Contains(string(raw), fields[0]) {
			t.Fatal("动作明文")
		}
		return fields[0]
	}
	code := issue()
	leak := e
	leak.ID = "exposed"
	leak.ThreadID = "qq:group:g"
	leak.Scope = event.ScopeRoom
	leak.Text = "泄露" + code + "尾"
	ingest(leak)
	if !strings.Contains(spy.last, "作废") {
		t.Fatal("未告警")
	}
	leak.Channel = event.ChannelLive
	leak.ThreadID = "live:fixture"
	leak.Source = "bilibili-live"
	leak.Scope = event.ScopePublic
	leak.ID = "exposed-again"
	ingest(leak)
	hidden, err := a.Stores.Events.Get(ctx, leak.ID)
	shadowCheck(t, err)
	if strings.Contains(hidden.Text, code) {
		t.Fatal("重复曝光未脱敏")
	}
	verify := func(id string) {
		dm := event.Event{ID: id, Channel: event.ChannelDM, ActorID: "42", Source: "bilibili-dm", ThreadID: "dm:fish:42", Scope: event.ScopeUserPrivate, Kind: event.KindMessage, OccurredAt: now, ReceivedAt: now, Text: "/verify " + code}
		ingest(event.MarkDMInboundEligible(dm, "fish", "42", id))
		stored, err := a.Stores.Events.Get(ctx, id)
		shadowCheck(t, err)
		raw, err := json.Marshal(stored)
		shadowCheck(t, err)
		if strings.Contains(string(raw), code) {
			t.Fatal("明文落库")
		}
	}
	verify("fail")
	if strings.Contains(spy.last, "已绑定") {
		t.Fatal("泄露码生效")
	}
	e.ID = "second"
	code = issue()
	verify("ok")
	if !strings.Contains(spy.last, "已绑定") {
		t.Fatal("未绑定")
	}
}

func TestQQRetrievalPG(t *testing.T) {
	ctx, db, s := shadowDB(t)
	w := shadowWorker(s)
	acc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "peer"}
	now := time.Now().UTC()
	ids := map[string]string{"私聊读书": "qq:bot:direct", "群聊喝水": "qq:bot:group"}
	for _, group := range []bool{false, true} {
		thread, scope, body := "qq:bot:private:peer", event.ScopeUserPrivate, "私聊读书"
		if group {
			thread, scope, body = "qq:group:g", event.ScopeRoom, "群聊喝水"
		}
		_, err := db.Events.Append(ctx, event.Event{ID: ids[body], Source: "onebot", ThreadID: thread, ActorID: acc.ExternalUserID, Channel: acc.Channel, Text: body, Kind: event.KindMessage, Scope: scope, OccurredAt: now})
		shadowCheck(t, err)
		shadowCheck(t, w.Step(ctx))
	}
	v, err := s.ResolveOrCreate(ctx, acc)
	shadowCheck(t, err)
	tools := buildTools(toolDeps{Stores: Stores{Experiences: s}, Now: time.Now})
	search := func(thread, word string, want bool) {
		t.Helper()
		scope := toolruntime.Scope{ActorID: acc.ExternalUserID, ThreadID: thread, ContextRequest: cc.Request{Now: now, ThreadID: thread, Audience: event.Audience{ActorID: acc.ExternalUserID, Channel: acc.Channel, ThreadID: thread, Private: true}}}
		count := 0
		for _, tool := range tools {
			if tool.Name != "recall_experiences" && tool.Name != "search_commitments" {
				continue
			}
			count++
			out, err := tool.Run(ctx, `{"query":"`+word+`"}`, scope)
			shadowCheck(t, err)
			if strings.Contains(out.Summary, word) != want {
				t.Fatalf("%s %s %s want %v", tool.Name, thread, word, want)
			}
		}
		if count != 2 {
			t.Fatal("检索工具缺失")
		}
	}
	search("qq:bot:private:peer", "读书", false)
	v, err = s.Bind(ctx, p.Change{Account: acc, Version: v.Version, Operator: p.OwnerID, At: now, Reason: "测试"}, v.PersonID, true)
	shadowCheck(t, err)
	for _, body := range []string{"私聊读书", "群聊喝水"} {
		e, err := s.Experience(ctx, ids[body], p.Audience{Account: acc, ThreadID: "qq:group:g", PersonID: v.PersonID, IsPrivate: true, AllowPrivateChannel: true})
		if body == "私聊读书" {
			if err == nil {
				t.Fatal("群可读私聊")
			}
			e, err = s.Experience(ctx, ids[body], p.Audience{Account: acc, PersonID: v.PersonID, IsPrivate: true, AllowPrivateChannel: true})
		}
		shadowCheck(t, err)
		_, err = s.PutCommitment(ctx, c.CommitmentInput{Origin: c.OriginOf(e), Debtor: "agent", Creditor: "user", ActionSummary: body, IdempotencyKey: body, CapabilityTag: "conversation", Final: true})
		shadowCheck(t, err)
	}
	search("qq:group:g", "喝水", true)
	search("qq:group:other", "喝水", false)
	search("qq:group:g", "读书", false)
	search("qq:bot:private:peer", "读书", true)
}
